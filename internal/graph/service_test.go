package graph_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/graph"
	"github.com/t1menar/daas-core/internal/platform/httpx"
	"github.com/t1menar/daas-core/internal/platform/log"
)

const (
	shopID   = "00000000-0000-4000-8000-000000000010"
	payID    = "00000000-0000-4000-8000-000000000020"
	svcA     = "00000000-0000-4000-8000-0000000000a1"
	nodeA    = "00000000-0000-4000-8000-0000000000a2"
	dbNode   = "00000000-0000-4000-8000-0000000000a3"
	svcB     = "00000000-0000-4000-8000-0000000000b1"
	nodeB    = "00000000-0000-4000-8000-0000000000b2"
	svcC     = "00000000-0000-4000-8000-0000000000c1"
	nodeC    = "00000000-0000-4000-8000-0000000000c2"
	svcD     = "00000000-0000-4000-8000-0000000000d1"
	nodeD    = "00000000-0000-4000-8000-0000000000d2"
	stubNode = "00000000-0000-4000-8000-0000000000e1"
	httpEdge = "00000000-0000-4000-8000-0000000000f1"
	grpcEdge = "00000000-0000-4000-8000-0000000000f2"
	httpBack = "00000000-0000-4000-8000-0000000000f3"
	grpcBack = "00000000-0000-4000-8000-0000000000f4"
	deadEdge = "00000000-0000-4000-8000-0000000000f5"
)

func TestACCore014OneLineBidirectionalBadge(t *testing.T) {
	logs := captureLog(t)
	svc := graph.NewService(mem{facts: bothWays()}, 3)
	view, err := svc.Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	edge := mustEdge(t, view, nodeA+":"+nodeB)
	if edge.ID != nodeA+":"+nodeB {
		t.Fatalf("id %s", edge.ID)
	}
	if !edge.Bidirectional {
		t.Fatal("линия не двусторонняя")
	}
	if edge.Badge.HTTP != 2 || edge.Badge.GRPC != 2 || edge.Badge.Broker != 0 || edge.Badge.DB != 0 {
		t.Fatalf("бейдж %+v", edge.Badge)
	}
	if edge.UIState != "confirmed" {
		t.Fatalf("ui_state %s", edge.UIState)
	}
	if edge.Source.String() != nodeA || edge.Target.String() != nodeB {
		t.Fatalf("концы %s %s", edge.Source, edge.Target)
	}
	if strings.Contains(logs.String(), "вызов оформления") || strings.Contains(logs.String(), "pay-api") {
		t.Fatalf("описание интеграции в логе %s", logs.String())
	}
}

func TestUIStateAssumedWhenAnyNotHigh(t *testing.T) {
	facts := bothWays()
	facts.Integrations[1].Confidence = "low"
	svc := graph.NewService(mem{facts: facts}, 3)
	view, err := svc.Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	edge := mustEdge(t, view, nodeA+":"+nodeB)
	if edge.UIState != "assumed" {
		t.Fatalf("ребро %+v", edge)
	}
	if edge.Badge.HTTP != 2 || edge.Badge.GRPC != 2 {
		t.Fatalf("бейдж не должен терять medium/low %+v", edge.Badge)
	}
}

func TestInactiveDoesNotChangeLine(t *testing.T) {
	facts := bothWays()
	facts.Integrations = append(facts.Integrations, link("00000000-0000-4000-8000-0000000000f6", svcA, svcB, nodeB, "http", "low", false))
	svc := graph.NewService(mem{facts: facts}, 3)
	view, err := svc.Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	edge := mustEdge(t, view, nodeA+":"+nodeB)
	if !edge.Bidirectional || edge.UIState != "confirmed" || edge.Badge.HTTP != 2 {
		t.Fatalf("ребро %+v", edge)
	}
}

func TestUnidirectionalKeepsArrow(t *testing.T) {
	highA := "ffffffff-ffff-4fff-8fff-ffffffffffff"
	lowB := "00000000-0000-4000-8000-000000000001"
	facts := graph.Facts{
		Live: []uuid.UUID{uid(svcA), uid(svcB)},
		Nodes: []graph.RecordedNode{
			serviceNode(highA, svcA, shopID, "checkout"),
			serviceNode(lowB, svcB, payID, "billing"),
		},
		Integrations: []graph.RecordedIntegration{
			link(httpEdge, svcA, svcB, lowB, "http", "high", true),
		},
	}
	view, err := graph.NewService(mem{facts: facts}, 3).Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Edges) != 1 {
		t.Fatalf("линий %d", len(view.Edges))
	}
	edge := view.Edges[0]
	if edge.Bidirectional {
		t.Fatal("одна сторона стала двусторонней")
	}
	if edge.Source.String() != highA || edge.Target.String() != lowB {
		t.Fatalf("стрелка %s -> %s", edge.Source, edge.Target)
	}
	if edge.ID != lowB+":"+highA {
		t.Fatalf("id %s", edge.ID)
	}
}

func TestACCore015Foreign(t *testing.T) {
	shop := uid(shopID)
	view, err := graph.NewService(mem{facts: bothWays()}, 3).Graph(context.Background(), &shop)
	if err != nil {
		t.Fatal(err)
	}
	billing := mustNode(t, view, nodeB)
	checkout := mustNode(t, view, nodeA)
	if !billing.Foreign || billing.TenantName != "payments" {
		t.Fatalf("billing %+v", billing)
	}
	if checkout.Foreign || checkout.TenantName != "shop" {
		t.Fatalf("checkout %+v", checkout)
	}
	stub := mustNode(t, view, stubNode)
	if !stub.Foreign || stub.TenantID != nil {
		t.Fatalf("stub %+v", stub)
	}
	plain, err := graph.NewService(mem{facts: bothWays()}, 3).Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range plain.Nodes {
		if node.Foreign {
			t.Fatalf("без query foreign у %s", node.ID)
		}
	}
}

func TestDatabaseParentAndStubCandidates(t *testing.T) {
	view, err := graph.NewService(mem{facts: bothWays()}, 3).Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	db := mustNode(t, view, dbNode)
	if db.Kind != "database" || db.ParentID == nil || db.ParentID.String() != nodeA || db.ServiceID != nil {
		t.Fatalf("бд %+v", db)
	}
	stub := mustNode(t, view, stubNode)
	if !stub.Ambiguous || stub.StubKey != "alias:ledger" || len(stub.Candidates) != 2 {
		t.Fatalf("stub %+v", stub)
	}
	if stub.Candidates[0].ServiceID.String() != svcC || stub.Candidates[1].ServiceID.String() != svcD {
		t.Fatalf("порядок кандидатов %+v", stub.Candidates)
	}
	if stub.Label != "неоднозначно" {
		t.Fatalf("подпись %s", stub.Label)
	}
}

func TestDeletedServiceExcluded(t *testing.T) {
	facts := bothWays()
	facts.Live = []uuid.UUID{uid(svcA), uid(svcC), uid(svcD)}
	facts.Nodes[1].Dropped = true
	svc := graph.NewService(mem{facts: facts}, 3)
	view, err := svc.Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range view.Nodes {
		if node.ID.String() == nodeB || (node.ServiceID != nil && node.ServiceID.String() == svcB) {
			t.Fatalf("удалённый узел остался %+v", node)
		}
	}
	for _, edge := range view.Edges {
		if edge.Source.String() == nodeB || edge.Target.String() == nodeB {
			t.Fatalf("ребро на удалённый %s", edge.ID)
		}
	}
	db := mustEdge(t, view, nodeA+":"+dbNode)
	if db.Badge.DB != 1 {
		t.Fatalf("ребро бд %+v", db)
	}
}

func TestTargetNodeWinsOverService(t *testing.T) {
	facts := graph.Facts{
		Live: []uuid.UUID{uid(svcA), uid(svcB)},
		Nodes: []graph.RecordedNode{
			serviceNode(nodeA, svcA, shopID, "checkout"),
			serviceNode(nodeB, svcB, payID, "billing"),
			{ID: uid(stubNode), Kind: "stub", Label: "не инициализирован", StubKey: "http_host:missing"},
		},
		Integrations: []graph.RecordedIntegration{
			link(httpEdge, svcA, svcB, stubNode, "http", "medium", true),
		},
	}
	view, err := graph.NewService(mem{facts: facts}, 3).Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Edges) != 1 || view.Edges[0].Target.String() != stubNode || view.Edges[0].UIState != "assumed" {
		t.Fatalf("рёбра %+v", view.Edges)
	}
}

func TestTargetServiceFallback(t *testing.T) {
	item := link(httpEdge, svcA, svcB, "", "grpc", "high", true)
	item.TargetNodeID = nil
	facts := graph.Facts{
		Live: []uuid.UUID{uid(svcA), uid(svcB)},
		Nodes: []graph.RecordedNode{
			serviceNode(nodeA, svcA, shopID, "checkout"),
			serviceNode(nodeB, svcB, payID, "billing"),
		},
		Integrations: []graph.RecordedIntegration{item},
	}
	view, err := graph.NewService(mem{facts: facts}, 3).Graph(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Edges) != 1 || view.Edges[0].Target.String() != nodeB || view.Edges[0].Badge.GRPC != 1 {
		t.Fatalf("рёбра %+v", view.Edges)
	}
}

func TestPairReturnsSameUIState(t *testing.T) {
	facts := bothWays()
	facts.Integrations[0].Confidence = "medium"
	svc := graph.NewService(mem{facts: facts}, 3)
	byNode, err := svc.Pair(context.Background(), uid(nodeB), uid(nodeA))
	if err != nil {
		t.Fatal(err)
	}
	byService, err := svc.Pair(context.Background(), uid(svcA), uid(nodeB))
	if err != nil {
		t.Fatal(err)
	}
	if byNode.UIState != "assumed" || byService.UIState != "assumed" || len(byNode.Items) != 4 || len(byService.Items) != 4 {
		t.Fatalf("пары %+v %+v", byNode, byService)
	}
	if byNode.Items[0].ID.String() != httpEdge || byNode.Items[0].UIState != "assumed" {
		t.Fatalf("первая %+v", byNode.Items[0])
	}
	if byNode.Items[1].UIState != "confirmed" {
		t.Fatalf("вторая %+v", byNode.Items[1])
	}
	_, err = svc.Pair(context.Background(), uid(svcC), uid(nodeA))
	assertCode(t, err, "SERVICE_NOT_FOUND")
}

func TestServiceIntegrationsBothSides(t *testing.T) {
	svc := graph.NewService(mem{facts: bothWays()}, 3)
	items, err := svc.Integrations(context.Background(), uid(svcA))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 5 {
		t.Fatalf("число %d %+v", len(items), items)
	}
	if items[0].DescriptionRU != "вызов оформления" || items[0].Method != "POST" || !items[0].PeerConfirmed {
		t.Fatalf("поля %+v", items[0])
	}
	_, err = svc.Integrations(context.Background(), uid("00000000-0000-4000-8000-00000000ffff"))
	assertCode(t, err, "SERVICE_NOT_FOUND")
}

func TestACCore049ImpactChain(t *testing.T) {
	svc := graph.NewService(mem{facts: chain()}, 3)
	got, err := svc.Impact(context.Background(), uid(svcA), 3)
	if err != nil {
		t.Fatal(err)
	}
	if got.OriginServiceID.String() != svcA || got.Depth != 3 || got.Truncated || len(got.Items) != 3 {
		t.Fatalf("impact %+v", got)
	}
	want := []struct {
		id   string
		dist int
	}{
		{svcB, 1},
		{svcC, 2},
		{svcD, 3},
	}
	for i, item := range want {
		if got.Items[i].ServiceID == nil || got.Items[i].ServiceID.String() != item.id || got.Items[i].Distance != item.dist {
			t.Fatalf("шаг %d %+v", i, got.Items[i])
		}
		if got.Items[i].Direction != "out" || got.Items[i].Kind != "http" || got.Items[i].UIState != "confirmed" {
			t.Fatalf("поля шага %+v", got.Items[i])
		}
	}
	short, err := svc.Impact(context.Background(), uid(svcA), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(short.Items) != 2 || short.Items[0].Distance != 1 || short.Items[1].Distance != 2 || short.Depth != 2 {
		t.Fatalf("глубина 2 %+v", short)
	}
}

func TestImpactIncomingAndStub(t *testing.T) {
	facts := graph.Facts{
		Live: []uuid.UUID{uid(svcA), uid(svcB)},
		Nodes: []graph.RecordedNode{
			serviceNode(nodeA, svcA, shopID, "checkout"),
			serviceNode(nodeB, svcB, payID, "billing"),
			{ID: uid(stubNode), Kind: "stub", Label: "не инициализирован", StubKey: "topic:stock.reserved"},
		},
		Integrations: []graph.RecordedIntegration{
			link(httpEdge, svcB, svcA, nodeA, "http", "low", true),
			link(grpcEdge, svcA, "", stubNode, "broker", "medium", true),
		},
	}
	facts.Integrations[1].TargetServiceID = nil
	got, err := graph.NewService(mem{facts: facts}, 3).Impact(context.Background(), uid(svcA), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Depth != 3 || got.Truncated || len(got.Items) != 2 {
		t.Fatalf("impact %+v", got)
	}
	var sawIn, sawStub bool
	for _, item := range got.Items {
		if item.Distance != 1 {
			t.Fatalf("дистанция %+v", item)
		}
		if item.ServiceID != nil && item.ServiceID.String() == svcB && item.Direction == "in" && item.UIState == "assumed" {
			sawIn = true
		}
		if item.ServiceID == nil && item.StubKey == "topic:stock.reserved" && item.Direction == "out" && item.Kind == "broker" {
			sawStub = true
		}
	}
	if !sawIn || !sawStub {
		t.Fatalf("шаги %+v", got.Items)
	}
}

func TestImpactVisitsNodeOnce(t *testing.T) {
	facts := chain()
	facts.Integrations = append(facts.Integrations, link("00000000-0000-4000-8000-0000000000f6", svcC, svcD, nodeD, "grpc", "low", true))
	facts.Integrations = append(facts.Integrations, link("00000000-0000-4000-8000-0000000000f7", svcB, svcD, nodeD, "http", "high", true))
	got, err := graph.NewService(mem{facts: facts}, 3).Impact(context.Background(), uid(svcA), 3)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, item := range got.Items {
		if item.ServiceID == nil {
			t.Fatalf("пустой сервис %+v", item)
		}
		seen[item.ServiceID.String()]++
	}
	if seen[svcD] != 1 || got.Items[len(got.Items)-1].Distance != 2 {
		t.Fatalf("повтор %+v", got.Items)
	}
}

func TestImpactTruncatesAt200(t *testing.T) {
	centerSvc := uuid.New()
	centerNode := uuid.New()
	facts := graph.Facts{
		Live:  []uuid.UUID{centerSvc},
		Nodes: []graph.RecordedNode{{ID: centerNode, Kind: "service", Label: "center", ServiceID: &centerSvc, TenantID: uidPtr(shopID), TenantName: "shop"}},
	}
	for i := 0; i < 201; i++ {
		sid := uuid.New()
		nid := uuid.New()
		facts.Live = append(facts.Live, sid)
		facts.Nodes = append(facts.Nodes, graph.RecordedNode{
			ID: nid, Kind: "service", Label: "n", ServiceID: &sid, TenantID: uidPtr(shopID), TenantName: "shop",
		})
		item := link(uuid.NewString(), centerSvc.String(), sid.String(), nid.String(), "http", "high", true)
		facts.Integrations = append(facts.Integrations, item)
	}
	got, err := graph.NewService(mem{facts: facts}, 3).Impact(context.Background(), centerSvc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || len(got.Items) != 200 {
		t.Fatalf("truncated %v узлов %d", got.Truncated, len(got.Items))
	}
	for _, item := range got.Items {
		if item.Distance != 1 {
			t.Fatalf("дистанция %+v", item)
		}
	}
}

func TestImpactMissingService(t *testing.T) {
	_, err := graph.NewService(mem{facts: chain()}, 3).Impact(context.Background(), uid(payID), 3)
	assertCode(t, err, "SERVICE_NOT_FOUND")
	_, err = graph.NewService(mem{facts: chain()}, 4).Impact(context.Background(), uid(svcA), 6)
	assertCode(t, err, "VALIDATION_ERROR")
}

func TestEmptyLiveServiceHasNoNeighbors(t *testing.T) {
	facts := graph.Facts{Live: []uuid.UUID{uid(svcA)}}
	got, err := graph.NewService(mem{facts: facts}, 2).Impact(context.Background(), uid(svcA), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Depth != 2 || got.Truncated || len(got.Items) != 0 || got.OriginServiceID.String() != svcA {
		t.Fatalf("пустой %+v", got)
	}
}

func TestStoreErrorHidesSecret(t *testing.T) {
	logs := captureLog(t)
	secret := "postgres://daas:super-secret-token@127.0.0.1/db"
	svc := graph.NewService(mem{err: errors.New(secret)}, 3)
	ctx := context.Background()
	_, err := svc.Graph(ctx, nil)
	assertCode(t, err, "INTERNAL")
	if strings.Contains(err.Error(), "super-secret-token") || strings.Contains(logs.String(), "super-secret-token") {
		t.Fatalf("секрет в ошибке или логе %v %s", err, logs.String())
	}
}

func TestRepoConnectHidesDSN(t *testing.T) {
	repo := graph.NewRepo("postgres://daas_core:super-secret-token@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := repo.Load(ctx)
	if err == nil {
		t.Fatal("ожидали ошибку")
	}
	if strings.Contains(err.Error(), "super-secret-token") || strings.Contains(err.Error(), "postgres://") {
		t.Fatalf("секрет в ошибке %v", err)
	}
}

type mem struct {
	facts graph.Facts
	err   error
}

func (m mem) Load(context.Context) (graph.Facts, error) {
	if m.err != nil {
		return graph.Facts{}, m.err
	}
	return m.facts, nil
}

func bothWays() graph.Facts {
	return graph.Facts{
		Live: []uuid.UUID{uid(svcA), uid(svcB), uid(svcC), uid(svcD)},
		Nodes: []graph.RecordedNode{
			serviceNode(nodeA, svcA, shopID, "checkout"),
			serviceNode(nodeB, svcB, payID, "billing"),
			{
				ID: uid(dbNode), Kind: "database", Label: "checkout db",
				TenantID: uidPtr(shopID), TenantName: "shop", OwnerServiceID: uidPtr(svcA),
			},
			{ID: uid(stubNode), Kind: "stub", Label: "неоднозначно", StubKey: "alias:ledger", Ambiguous: true},
		},
		Integrations: []graph.RecordedIntegration{
			described(link(httpEdge, svcA, svcB, nodeB, "http", "high", true)),
			link(grpcEdge, svcA, svcB, nodeB, "grpc", "high", true),
			link(httpBack, svcB, svcA, nodeA, "http", "high", true),
			link(grpcBack, svcB, svcA, nodeA, "grpc", "high", true),
			link(deadEdge, svcA, "", dbNode, "db", "high", true),
		},
		Candidates: []graph.Candidate{
			{NodeID: uid(stubNode), ServiceID: uid(svcD), ServiceName: "reporter", TenantID: uid(payID), TenantName: "payments"},
			{NodeID: uid(stubNode), ServiceID: uid(svcC), ServiceName: "inventory", TenantID: uid(shopID), TenantName: "shop"},
		},
	}
}

func chain() graph.Facts {
	return graph.Facts{
		Live: []uuid.UUID{uid(svcA), uid(svcB), uid(svcC), uid(svcD)},
		Nodes: []graph.RecordedNode{
			serviceNode(nodeA, svcA, shopID, "a"),
			serviceNode(nodeB, svcB, shopID, "b"),
			serviceNode(nodeC, svcC, shopID, "c"),
			serviceNode(nodeD, svcD, shopID, "d"),
		},
		Integrations: []graph.RecordedIntegration{
			link(httpEdge, svcA, svcB, nodeB, "http", "high", true),
			link(grpcEdge, svcB, svcC, nodeC, "http", "high", true),
			link(httpBack, svcC, svcD, nodeD, "http", "high", true),
		},
	}
}

func serviceNode(node, service, tenant, label string) graph.RecordedNode {
	return graph.RecordedNode{
		ID: uid(node), Kind: "service", Label: label,
		ServiceID: uidPtr(service), TenantID: uidPtr(tenant), TenantName: tenantName(tenant),
	}
}

func tenantName(id string) string {
	if id == payID {
		return "payments"
	}
	return "shop"
}

func link(id, source, targetService, targetNode, kind, confidence string, active bool) graph.RecordedIntegration {
	item := graph.RecordedIntegration{
		ID: uid(id), SourceServiceID: uid(source), Kind: kind, SyncMode: "sync",
		Direction: "out", Confidence: confidence, Active: active, Method: "POST", Endpoint: "/pay",
	}
	if targetService != "" {
		item.TargetServiceID = uidPtr(targetService)
	}
	if targetNode != "" {
		item.TargetNodeID = uidPtr(targetNode)
	}
	return item
}

func described(item graph.RecordedIntegration) graph.RecordedIntegration {
	item.DescriptionRU = "вызов оформления"
	item.PeerConfirmed = true
	item.TargetAlias = "pay-api"
	return item
}

func mustEdge(t *testing.T, view graph.View, id string) graph.Edge {
	t.Helper()
	var found *graph.Edge
	for i := range view.Edges {
		if view.Edges[i].ID == id {
			if found != nil {
				t.Fatalf("линия %s повторилась", id)
			}
			found = &view.Edges[i]
		}
	}
	if found == nil {
		t.Fatalf("нет линии %s в %+v", id, view.Edges)
	}
	return *found
}

func mustNode(t *testing.T, view graph.View, id string) graph.Node {
	t.Helper()
	for _, node := range view.Nodes {
		if node.ID.String() == id {
			return node
		}
	}
	t.Fatalf("нет узла %s", id)
	return graph.Node{}
}

func uid(value string) uuid.UUID {
	return uuid.MustParse(value)
}

func uidPtr(value string) *uuid.UUID {
	id := uid(value)
	return &id
}

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var domain *httpx.Error
	if !errors.As(err, &domain) || domain == nil || domain.Code != code {
		t.Fatalf("код %s, ошибка %v", code, err)
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(log.New(&buf, "info"))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}
