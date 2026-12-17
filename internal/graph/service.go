package graph

import (
	"context"
	"log/slog"
	"sort"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

const impactNodeLimit = 200

// Store читает снимок графа. Правил сборки здесь нет.
type Store interface {
	Load(ctx context.Context) (Facts, error)
}

// UseCase это операции графа, которые вызывает HTTP.
type UseCase interface {
	Graph(ctx context.Context, tenant *uuid.UUID) (View, error)
	Pair(ctx context.Context, sourceServiceID, targetNodeID uuid.UUID) (Pair, error)
	Integrations(ctx context.Context, serviceID uuid.UUID) ([]Integration, error)
	Impact(ctx context.Context, serviceID uuid.UUID, depth int) (Impact, error)
}

// Service собирает граф, список интеграций и impact.
type Service struct {
	store Store
	depth int
}

// NewService собирает use case. Глубина вне 1..5 заменяется на 3.
func NewService(store Store, depth int) *Service {
	if depth < 1 || depth > 5 {
		depth = 3
	}
	return &Service{store: store, depth: depth}
}

// Graph возвращает все живые узлы и по одной линии на пару.
func (s *Service) Graph(ctx context.Context, tenant *uuid.UUID) (View, error) {
	facts, err := s.load(ctx)
	if err != nil {
		return View{}, err
	}
	built := assemble(facts, tenant)
	view := View{Nodes: built.nodes, Edges: built.edges}
	slog.Info("graph", "op", "view", "trace_id", httpx.TraceID(ctx), "tenant_id", idText(tenant), "nodes", len(view.Nodes), "edges", len(view.Edges))
	return view, nil
}

// Pair возвращает интеграции линии и тот же ui_state, что у ребра.
func (s *Service) Pair(ctx context.Context, sourceServiceID, targetNodeID uuid.UUID) (Pair, error) {
	facts, err := s.load(ctx)
	if err != nil {
		return Pair{}, err
	}
	built := assemble(facts, nil)
	left, ok := resolveRef(sourceServiceID, built)
	if !ok {
		return Pair{}, pairNotFound()
	}
	if _, ok := built.byID[targetNodeID]; !ok {
		return Pair{}, pairNotFound()
	}
	items := linksOf(built.links, pairKey(left, targetNodeID))
	if len(items) == 0 {
		return Pair{}, pairNotFound()
	}
	sortLinks(items)
	pair := Pair{UIState: edgeUI(items), Items: presentLinks(items)}
	slog.Info("graph", "op", "pair", "trace_id", httpx.TraceID(ctx), "source_service_id", sourceServiceID.String(), "target_node_id", targetNodeID.String(), "items", len(pair.Items))
	return pair, nil
}

// Integrations возвращает активные интеграции, где сервис источник или цель.
func (s *Service) Integrations(ctx context.Context, serviceID uuid.UUID) ([]Integration, error) {
	facts, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	built := assemble(facts, nil)
	if _, ok := built.live[serviceID]; !ok {
		return nil, serviceNotFound()
	}
	raws := make([]RecordedIntegration, 0)
	for _, item := range facts.Integrations {
		if !usable(item, built.live) || !involves(serviceID, item, built) {
			continue
		}
		raws = append(raws, item)
	}
	sort.Slice(raws, func(i, j int) bool {
		return raws[i].ID.String() < raws[j].ID.String()
	})
	items := make([]Integration, 0, len(raws))
	for _, raw := range raws {
		items = append(items, presentIntegration(raw))
	}
	slog.Info("graph", "op", "integrations", "trace_id", httpx.TraceID(ctx), "service_id", serviceID.String(), "items", len(items))
	return items, nil
}

// Impact обходит соседей в ширину в обе стороны. Ноль в depth берёт глубину сервиса.
func (s *Service) Impact(ctx context.Context, serviceID uuid.UUID, depth int) (Impact, error) {
	depth, err := s.resolveDepth(depth)
	if err != nil {
		return Impact{}, err
	}
	facts, err := s.load(ctx)
	if err != nil {
		return Impact{}, err
	}
	built := assemble(facts, nil)
	if _, ok := built.live[serviceID]; !ok {
		return Impact{}, serviceNotFound()
	}
	result := walk(built, serviceID, depth)
	slog.Info("graph", "op", "impact", "trace_id", httpx.TraceID(ctx), "service_id", serviceID.String(), "depth", result.Depth, "items", len(result.Items), "truncated", result.Truncated)
	return result, nil
}

func (s *Service) load(ctx context.Context) (Facts, error) {
	facts, err := s.store.Load(ctx)
	if err != nil {
		slog.Error("graph", "op", "load", "trace_id", httpx.TraceID(ctx))
		return Facts{}, httpx.NewError("INTERNAL", "", nil)
	}
	return facts, nil
}

func (s *Service) resolveDepth(depth int) (int, error) {
	if depth == 0 {
		depth = s.depth
	}
	if depth < 1 || depth > 5 {
		return 0, httpx.NewError("VALIDATION_ERROR", "Поле depth заполнено неверно", map[string]any{"field": "depth"})
	}
	return depth, nil
}

type directed struct {
	from uuid.UUID
	to   uuid.UUID
	raw  RecordedIntegration
}

type built struct {
	nodes       []Node
	edges       []Edge
	links       []directed
	byID        map[uuid.UUID]Node
	recorded    map[uuid.UUID]RecordedNode
	serviceNode map[uuid.UUID]uuid.UUID
	live        map[uuid.UUID]struct{}
}

func assemble(facts Facts, tenant *uuid.UUID) built {
	live := liveSet(facts.Live)
	kept := make([]RecordedNode, 0, len(facts.Nodes))
	for _, node := range facts.Nodes {
		if nodeKept(node, live) {
			kept = append(kept, node)
		}
	}
	serviceNode := map[uuid.UUID]uuid.UUID{}
	recorded := make(map[uuid.UUID]RecordedNode, len(kept))
	for _, node := range kept {
		recorded[node.ID] = node
		if node.Kind == "service" && node.ServiceID != nil {
			serviceNode[*node.ServiceID] = node.ID
		}
	}
	candidates := candidatesByNode(facts.Candidates, live)
	nodes := make([]Node, 0, len(kept))
	byID := make(map[uuid.UUID]Node, len(kept))
	for _, node := range kept {
		view := Node{
			ID:         node.ID,
			Kind:       node.Kind,
			Label:      node.Label,
			ServiceID:  node.ServiceID,
			TenantID:   node.TenantID,
			TenantName: node.TenantName,
			StubKey:    node.StubKey,
			Foreign:    foreignOf(node.TenantID, tenant),
			Stale:      node.Stale,
			Ambiguous:  node.Ambiguous,
			Candidates: candidates[node.ID],
		}
		if view.Candidates == nil {
			view.Candidates = []Candidate{}
		}
		if node.Kind == "database" && node.OwnerServiceID != nil {
			if parent, ok := serviceNode[*node.OwnerServiceID]; ok {
				view.ParentID = &parent
			}
		}
		nodes = append(nodes, view)
		byID[view.ID] = view
	}
	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i].ID.String() < nodes[j].ID.String()
	})
	links := make([]directed, 0, len(facts.Integrations))
	for _, item := range facts.Integrations {
		if !usable(item, live) {
			continue
		}
		from, ok := serviceNode[item.SourceServiceID]
		if !ok {
			continue
		}
		to, ok := resolveTarget(item, byID, serviceNode)
		if !ok {
			continue
		}
		links = append(links, directed{from: from, to: to, raw: item})
	}
	return built{
		nodes:       nodes,
		edges:       edgesOf(links),
		links:       links,
		byID:        byID,
		recorded:    recorded,
		serviceNode: serviceNode,
		live:        live,
	}
}

func edgesOf(links []directed) []Edge {
	groups := map[string][]directed{}
	keys := make([]string, 0)
	for _, link := range links {
		key := pairKey(link.from, link.to)
		if _, ok := groups[key]; !ok {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], link)
	}
	sort.Strings(keys)
	edges := make([]Edge, 0, len(keys))
	for _, key := range keys {
		items := groups[key]
		sortLinks(items)
		source, target := endpoints(items)
		edges = append(edges, Edge{
			ID:            key,
			Source:        source,
			Target:        target,
			UIState:       edgeUI(items),
			Bidirectional: bidirectional(items),
			Badge:         badgeOf(items),
		})
	}
	return edges
}

func walk(b built, serviceID uuid.UUID, depth int) Impact {
	items := make([]ImpactItem, 0)
	result := Impact{OriginServiceID: serviceID, Depth: depth, Items: items}
	origin, ok := b.serviceNode[serviceID]
	if !ok {
		return result
	}
	adj := adjacency(b.links)
	type step struct {
		id   uuid.UUID
		dist int
	}
	queue := []step{{id: origin, dist: 0}}
	seen := map[uuid.UUID]bool{origin: true}
	count := 0
	for len(queue) > 0 && !result.Truncated {
		cur := queue[0]
		queue = queue[1:]
		if cur.dist >= depth {
			continue
		}
		for _, group := range groupHalves(adj[cur.id]) {
			if seen[group.id] {
				continue
			}
			if count >= impactNodeLimit {
				result.Truncated = true
				break
			}
			seen[group.id] = true
			count++
			node := b.byID[group.id]
			for _, hop := range group.links {
				direction := "in"
				if hop.from == cur.id {
					direction = "out"
				}
				result.Items = append(result.Items, ImpactItem{
					ServiceID:  node.ServiceID,
					StubKey:    stubOf(node),
					Direction:  direction,
					Kind:       hop.raw.Kind,
					Confidence: hop.raw.Confidence,
					UIState:    uiOf(hop.raw.Confidence),
					Distance:   cur.dist + 1,
				})
			}
			queue = append(queue, step{id: group.id, dist: cur.dist + 1})
		}
	}
	if result.Items == nil {
		result.Items = []ImpactItem{}
	}
	return result
}

type half struct {
	neighbor uuid.UUID
	from     uuid.UUID
	to       uuid.UUID
	raw      RecordedIntegration
}

type halfGroup struct {
	id    uuid.UUID
	links []half
}

func adjacency(links []directed) map[uuid.UUID][]half {
	adj := map[uuid.UUID][]half{}
	for _, link := range links {
		adj[link.from] = append(adj[link.from], half{neighbor: link.to, from: link.from, to: link.to, raw: link.raw})
		if link.to != link.from {
			adj[link.to] = append(adj[link.to], half{neighbor: link.from, from: link.from, to: link.to, raw: link.raw})
		}
	}
	return adj
}

func groupHalves(hops []half) []halfGroup {
	order := make([]uuid.UUID, 0)
	by := map[uuid.UUID][]half{}
	for _, hop := range hops {
		if _, ok := by[hop.neighbor]; !ok {
			order = append(order, hop.neighbor)
		}
		by[hop.neighbor] = append(by[hop.neighbor], hop)
	}
	sort.Slice(order, func(i, j int) bool {
		return order[i].String() < order[j].String()
	})
	groups := make([]halfGroup, 0, len(order))
	for _, id := range order {
		links := by[id]
		sort.Slice(links, func(i, j int) bool {
			return links[i].raw.ID.String() < links[j].raw.ID.String()
		})
		groups = append(groups, halfGroup{id: id, links: links})
	}
	return groups
}

func nodeKept(node RecordedNode, live map[uuid.UUID]struct{}) bool {
	if node.Dropped {
		return false
	}
	switch node.Kind {
	case "service":
		if node.ServiceID == nil {
			return false
		}
		_, ok := live[*node.ServiceID]
		return ok
	case "database", "broker":
		if node.OwnerServiceID == nil {
			return false
		}
		_, ok := live[*node.OwnerServiceID]
		return ok
	case "stub":
		return true
	default:
		return false
	}
}

func usable(item RecordedIntegration, live map[uuid.UUID]struct{}) bool {
	if !item.Active || item.SourceDropped {
		return false
	}
	_, ok := live[item.SourceServiceID]
	return ok
}

func resolveTarget(item RecordedIntegration, byID map[uuid.UUID]Node, serviceNode map[uuid.UUID]uuid.UUID) (uuid.UUID, bool) {
	if item.TargetNodeID != nil {
		node, ok := byID[*item.TargetNodeID]
		if !ok {
			return uuid.Nil, false
		}
		return node.ID, true
	}
	if item.TargetServiceID != nil {
		id, ok := serviceNode[*item.TargetServiceID]
		return id, ok
	}
	return uuid.Nil, false
}

func involves(serviceID uuid.UUID, item RecordedIntegration, b built) bool {
	if item.SourceServiceID == serviceID {
		return true
	}
	if item.TargetServiceID != nil && *item.TargetServiceID == serviceID {
		return true
	}
	if item.TargetNodeID == nil {
		return false
	}
	node, ok := b.recorded[*item.TargetNodeID]
	if !ok {
		return false
	}
	if node.ServiceID != nil && *node.ServiceID == serviceID {
		return true
	}
	return node.OwnerServiceID != nil && *node.OwnerServiceID == serviceID
}

func resolveRef(id uuid.UUID, b built) (uuid.UUID, bool) {
	if _, ok := b.byID[id]; ok {
		return id, true
	}
	node, ok := b.serviceNode[id]
	return node, ok
}

func linksOf(links []directed, key string) []directed {
	out := make([]directed, 0)
	for _, link := range links {
		if pairKey(link.from, link.to) == key {
			out = append(out, link)
		}
	}
	return out
}

func pairKey(left, right uuid.UUID) string {
	a, b := left.String(), right.String()
	if a > b {
		a, b = b, a
	}
	return a + ":" + b
}

func endpoints(items []directed) (uuid.UUID, uuid.UUID) {
	if bidirectional(items) {
		a, b := items[0].from, items[0].to
		if a.String() > b.String() {
			return b, a
		}
		return a, b
	}
	return items[0].from, items[0].to
}

func bidirectional(items []directed) bool {
	if len(items) == 0 || items[0].from == items[0].to {
		return false
	}
	from, to := items[0].from, items[0].to
	forward, back := false, false
	for _, item := range items {
		if item.from == from && item.to == to {
			forward = true
		}
		if item.from == to && item.to == from {
			back = true
		}
	}
	return forward && back
}

func edgeUI(items []directed) string {
	for _, item := range items {
		if item.raw.Confidence != "high" {
			return "assumed"
		}
	}
	return "confirmed"
}

func uiOf(confidence string) string {
	if confidence == "high" {
		return "confirmed"
	}
	return "assumed"
}

func badgeOf(items []directed) Badge {
	var badge Badge
	for _, item := range items {
		switch item.raw.Kind {
		case "http":
			badge.HTTP++
		case "grpc":
			badge.GRPC++
		case "broker":
			badge.Broker++
		case "db":
			badge.DB++
		}
	}
	return badge
}

func foreignOf(tenantID, query *uuid.UUID) bool {
	if query == nil {
		return false
	}
	if tenantID == nil {
		return true
	}
	return *tenantID != *query
}

func candidatesByNode(items []Candidate, live map[uuid.UUID]struct{}) map[uuid.UUID][]Candidate {
	grouped := map[uuid.UUID][]Candidate{}
	for _, item := range items {
		if _, ok := live[item.ServiceID]; !ok {
			continue
		}
		grouped[item.NodeID] = append(grouped[item.NodeID], item)
	}
	for id, list := range grouped {
		sort.Slice(list, func(i, j int) bool {
			return list[i].ServiceID.String() < list[j].ServiceID.String()
		})
		out := make([]Candidate, 0, len(list))
		var prev uuid.UUID
		for i, item := range list {
			if i > 0 && item.ServiceID == prev {
				continue
			}
			out = append(out, item)
			prev = item.ServiceID
		}
		grouped[id] = out
	}
	return grouped
}

func liveSet(ids []uuid.UUID) map[uuid.UUID]struct{} {
	out := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

func sortLinks(items []directed) {
	sort.Slice(items, func(i, j int) bool {
		return items[i].raw.ID.String() < items[j].raw.ID.String()
	})
}

func presentLinks(items []directed) []Integration {
	out := make([]Integration, 0, len(items))
	for _, item := range items {
		out = append(out, presentIntegration(item.raw))
	}
	return out
}

func presentIntegration(raw RecordedIntegration) Integration {
	return Integration{
		ID:             raw.ID,
		Kind:           raw.Kind,
		BrokerProtocol: raw.BrokerProtocol,
		APIStyle:       raw.APIStyle,
		SyncMode:       raw.SyncMode,
		Direction:      raw.Direction,
		Method:         raw.Method,
		Endpoint:       raw.Endpoint,
		DescriptionRU:  raw.DescriptionRU,
		ContractKind:   raw.ContractKind,
		ContractRef:    raw.ContractRef,
		CodePath:       raw.CodePath,
		CodeStart:      raw.CodeStart,
		CodeEnd:        raw.CodeEnd,
		Confidence:     raw.Confidence,
		TargetAlias:    raw.TargetAlias,
		UIState:        uiOf(raw.Confidence),
		PeerConfirmed:  raw.PeerConfirmed,
	}
}

func stubOf(node Node) string {
	if node.Kind != "stub" {
		return ""
	}
	return node.StubKey
}

func idText(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}

func serviceNotFound() error {
	return httpx.NewError("SERVICE_NOT_FOUND", "Сервис не найден", nil)
}

func pairNotFound() error {
	return httpx.NewError("SERVICE_NOT_FOUND", "Пара не найдена", nil)
}

var (
	_ UseCase = (*Service)(nil)
	_ Store   = (*Repo)(nil)
)
