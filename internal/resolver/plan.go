package resolver

import (
	"sort"
	"strings"

	"github.com/google/uuid"
)

const (
	labelMissing   = "не инициализирован"
	labelAmbiguous = "неоднозначно"
)

// Plan считает исходящие интеграции сервиса и чужие заглушки, чей ключ с ним совпал.
// Повтор на том же снимке не добавляет второе ребро той же пары.
func Plan(world World, focus uuid.UUID) Delta {
	cat := indexWorld(world)
	updates := map[uuid.UUID]LinkUpdate{}
	stubs := map[string]StubSpec{}
	var inserts []LinkInsert
	for _, id := range singleIDs(cat, focus) {
		place, ok := decide(cat, cat.linkByID[id])
		if !ok {
			continue
		}
		updates[id] = place.update(id)
		if place.stub != nil {
			stubs[place.stub.Key] = *place.stub
		}
	}
	for _, key := range groupKeys(cat, focus) {
		groupUpdates, groupInserts, spec := resolveGroup(cat, key)
		for _, item := range groupUpdates {
			updates[item.ID] = item
		}
		inserts = append(inserts, groupInserts...)
		if spec != nil {
			stubs[spec.Key] = *spec
		}
	}
	return finalize(cat, updates, inserts, stubs)
}

type placement struct {
	confidence string
	serviceID  *uuid.UUID
	stub       *StubSpec
}

func (p placement) update(id uuid.UUID) LinkUpdate {
	item := LinkUpdate{ID: id, Active: true, Confidence: p.confidence}
	if p.serviceID != nil {
		idCopy := *p.serviceID
		item.TargetServiceID = &idCopy
		return item
	}
	if p.stub != nil {
		item.StubKey = p.stub.Key
	}
	return item
}

type catalog struct {
	byID     map[uuid.UUID]ServiceInfo
	links    []Link
	linkByID map[uuid.UUID]Link
	stubKey  map[uuid.UUID]string
}

func indexWorld(world World) catalog {
	cat := catalog{
		byID:     make(map[uuid.UUID]ServiceInfo, len(world.Services)),
		links:    world.Integrations,
		linkByID: make(map[uuid.UUID]Link, len(world.Integrations)),
		stubKey:  make(map[uuid.UUID]string, len(world.Stubs)),
	}
	for _, svc := range world.Services {
		cat.byID[svc.ID] = svc
	}
	for _, link := range world.Integrations {
		cat.linkByID[link.ID] = link
	}
	for _, stub := range world.Stubs {
		cat.stubKey[stub.ID] = stub.Key
	}
	return cat
}

func (c catalog) keyOf(nodeID *uuid.UUID) string {
	if nodeID == nil {
		return ""
	}
	return c.stubKey[*nodeID]
}

func singleIDs(cat catalog, focus uuid.UUID) []uuid.UUID {
	focusSvc, hasFocus := cat.byID[focus]
	ids := make([]uuid.UUID, 0)
	for _, link := range cat.links {
		if !link.Active || link.Kind == "db" || link.Kind == "broker" {
			continue
		}
		if link.SourceServiceID == focus || (hasFocus && relevant(cat, link, focusSvc)) {
			ids = append(ids, link.ID)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		return ids[i].String() < ids[j].String()
	})
	return ids
}

func relevant(cat catalog, link Link, svc ServiceInfo) bool {
	token := strings.TrimSpace(link.TargetAlias)
	if token != "" && (token == svc.Name || hasAlias(svc, token)) {
		return true
	}
	kind := fingerprintKind(link.Kind)
	if kind != "" && link.Fingerprint != "" && hasFingerprint(svc, kind, link.Fingerprint) {
		return true
	}
	key := cat.keyOf(link.TargetNodeID)
	if key == "" {
		return false
	}
	for _, item := range keysOf(svc) {
		if item == key {
			return true
		}
	}
	return false
}

func keysOf(svc ServiceInfo) []string {
	out := []string{"alias:" + svc.Name}
	for _, alias := range svc.Aliases {
		out = append(out, "alias:"+alias)
	}
	for _, fp := range svc.Fingerprints {
		if fp.Kind == "" || fp.Value == "" || fp.Kind == "topic" {
			continue
		}
		out = append(out, fp.Kind+":"+fp.Value, "fingerprint:"+fp.Kind+":"+fp.Value)
	}
	return out
}

func decide(cat catalog, link Link) (placement, bool) {
	source, ok := cat.byID[link.SourceServiceID]
	if !ok {
		return placement{}, false
	}
	token := strings.TrimSpace(link.TargetAlias)
	if token != "" {
		own, all := aliasHits(cat, source, token)
		if len(own) == 1 {
			return servicePlace(own[0], aliasConfidence(link, own[0])), true
		}
		if len(own) > 1 {
			return ambiguousAlias(link, token, own), true
		}
		if len(all) == 1 {
			return servicePlace(all[0], aliasConfidence(link, all[0])), true
		}
		if len(all) > 1 {
			return ambiguousAlias(link, token, all), true
		}
	}
	kind := fingerprintKind(link.Kind)
	if kind == "" || link.Fingerprint == "" {
		return placement{}, false
	}
	own, all := fingerprintHits(cat, source, kind, link.Fingerprint)
	if len(own) == 1 {
		return servicePlace(own[0], matchConfidence(link, own[0])), true
	}
	if len(own) > 1 {
		return ambiguousFingerprint(link, kind, own), true
	}
	if len(all) == 1 {
		return servicePlace(all[0], matchConfidence(link, all[0])), true
	}
	if len(all) > 1 {
		return ambiguousFingerprint(link, kind, all), true
	}
	spec := StubSpec{Key: kind + ":" + link.Fingerprint, Label: labelMissing}
	return placement{confidence: missConfidence(link), stub: &spec}, true
}

func servicePlace(target ServiceInfo, confidence string) placement {
	id := target.ID
	return placement{confidence: confidence, serviceID: &id}
}

func ambiguousAlias(link Link, token string, hits []ServiceInfo) placement {
	spec := StubSpec{
		Key:        "alias:" + token,
		Label:      labelAmbiguous,
		Ambiguous:  true,
		Candidates: idsOf(hits),
	}
	return placement{confidence: capRank(link.Confidence), stub: &spec}
}

func ambiguousFingerprint(link Link, kind string, hits []ServiceInfo) placement {
	spec := StubSpec{
		Key:        "fingerprint:" + kind + ":" + link.Fingerprint,
		Label:      labelAmbiguous,
		Ambiguous:  true,
		Candidates: idsOf(hits),
	}
	// Совпадение отпечатка даёт medium, потолок ранга 2 не пускает high.
	return placement{confidence: capRank(fingerprintAmbiguous(link)), stub: &spec}
}

func fingerprintAmbiguous(link Link) string {
	if hasContract(link) || link.PeerConfirmed {
		return "high"
	}
	return "medium"
}

type brokerGroup struct {
	source   uuid.UUID
	topic    string
	protocol string
}

func groupKeys(cat catalog, focus uuid.UUID) []brokerGroup {
	seen := map[brokerGroup]struct{}{}
	add := func(source uuid.UUID, topic, protocol string) {
		if topic == "" || protocol == "" {
			return
		}
		seen[brokerGroup{source: source, topic: topic, protocol: protocol}] = struct{}{}
	}
	for _, link := range cat.links {
		if !link.Active || link.Kind != "broker" || link.SourceServiceID != focus {
			continue
		}
		if link.Direction == "out" {
			add(focus, link.Fingerprint, link.BrokerProtocol)
		}
	}
	for _, link := range cat.links {
		if !link.Active || link.Kind != "broker" || link.Direction != "in" || link.SourceServiceID != focus {
			continue
		}
		for _, other := range cat.links {
			if !other.Active || other.Kind != "broker" || other.Direction != "out" {
				continue
			}
			if other.SourceServiceID == focus || other.Fingerprint != link.Fingerprint || other.BrokerProtocol != link.BrokerProtocol {
				continue
			}
			add(other.SourceServiceID, other.Fingerprint, other.BrokerProtocol)
		}
	}
	keys := make([]brokerGroup, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].source != keys[j].source {
			return keys[i].source.String() < keys[j].source.String()
		}
		if keys[i].topic != keys[j].topic {
			return keys[i].topic < keys[j].topic
		}
		return keys[i].protocol < keys[j].protocol
	})
	return keys
}

func resolveGroup(cat catalog, key brokerGroup) ([]LinkUpdate, []LinkInsert, *StubSpec) {
	rows := producerRows(cat, key)
	if len(rows) == 0 {
		return nil, nil, nil
	}
	consumers := consumerIDs(cat, key)
	if len(consumers) == 0 {
		spec := StubSpec{Key: "topic:" + key.topic, Label: labelMissing}
		updates := []LinkUpdate{{
			ID:         rows[0].ID,
			Active:     true,
			Confidence: missConfidence(rows[0]),
			StubKey:    spec.Key,
		}}
		for _, row := range rows[1:] {
			updates = append(updates, deactivate(row))
		}
		return updates, nil, &spec
	}
	assigned := map[uuid.UUID]Link{}
	var unused []Link
	for _, row := range rows {
		if row.TargetServiceID == nil {
			unused = append(unused, row)
			continue
		}
		target := *row.TargetServiceID
		if _, ok := assigned[target]; ok || !containsID(consumers, target) {
			unused = append(unused, row)
			continue
		}
		assigned[target] = row
	}
	var updates []LinkUpdate
	var inserts []LinkInsert
	template := rows[0]
	for _, consumerID := range consumers {
		target := cat.byID[consumerID]
		if row, ok := assigned[consumerID]; ok {
			id := consumerID
			updates = append(updates, LinkUpdate{
				ID:              row.ID,
				Active:          true,
				Confidence:      matchConfidence(row, target),
				TargetServiceID: &id,
			})
			continue
		}
		if len(unused) > 0 {
			row := unused[0]
			unused = unused[1:]
			id := consumerID
			updates = append(updates, LinkUpdate{
				ID:              row.ID,
				Active:          true,
				Confidence:      matchConfidence(row, target),
				TargetServiceID: &id,
			})
			continue
		}
		id := consumerID
		inserts = append(inserts, LinkInsert{
			ID:              uuid.New(),
			Template:        template,
			Confidence:      matchConfidence(template, target),
			TargetServiceID: &id,
		})
	}
	for _, row := range unused {
		updates = append(updates, deactivate(row))
	}
	return updates, inserts, nil
}

func deactivate(row Link) LinkUpdate {
	return LinkUpdate{ID: row.ID, Active: false, Confidence: row.Confidence}
}

func producerRows(cat catalog, key brokerGroup) []Link {
	rows := make([]Link, 0)
	for _, link := range cat.links {
		if !link.Active || link.SourceServiceID != key.source || link.Kind != "broker" || link.Direction != "out" {
			continue
		}
		if link.Fingerprint != key.topic || link.BrokerProtocol != key.protocol {
			continue
		}
		rows = append(rows, link)
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].ID.String() < rows[j].ID.String()
	})
	return rows
}

func consumerIDs(cat catalog, key brokerGroup) []uuid.UUID {
	seen := map[uuid.UUID]struct{}{}
	ids := make([]uuid.UUID, 0)
	for _, link := range cat.links {
		if !link.Active || link.Kind != "broker" || link.Direction != "in" {
			continue
		}
		if link.Fingerprint != key.topic || link.BrokerProtocol != key.protocol || link.SourceServiceID == key.source {
			continue
		}
		if _, ok := cat.byID[link.SourceServiceID]; !ok {
			continue
		}
		if _, ok := seen[link.SourceServiceID]; ok {
			continue
		}
		seen[link.SourceServiceID] = struct{}{}
		ids = append(ids, link.SourceServiceID)
	}
	sort.Slice(ids, func(i, j int) bool {
		return ids[i].String() < ids[j].String()
	})
	return ids
}

func aliasHits(cat catalog, source ServiceInfo, token string) (own, all []ServiceInfo) {
	for _, svc := range cat.services() {
		if svc.ID == source.ID {
			continue
		}
		if svc.Name != token && !hasAlias(svc, token) {
			continue
		}
		all = append(all, svc)
		if svc.TenantID == source.TenantID {
			own = append(own, svc)
		}
	}
	sortServices(own)
	sortServices(all)
	return own, all
}

func fingerprintHits(cat catalog, source ServiceInfo, kind, value string) (own, all []ServiceInfo) {
	for _, svc := range cat.services() {
		if svc.ID == source.ID || !hasFingerprint(svc, kind, value) {
			continue
		}
		all = append(all, svc)
		if svc.TenantID == source.TenantID {
			own = append(own, svc)
		}
	}
	sortServices(own)
	sortServices(all)
	return own, all
}

func (c catalog) services() []ServiceInfo {
	out := make([]ServiceInfo, 0, len(c.byID))
	for _, svc := range c.byID {
		out = append(out, svc)
	}
	sortServices(out)
	return out
}

func sortServices(items []ServiceInfo) {
	sort.Slice(items, func(i, j int) bool {
		return items[i].ID.String() < items[j].ID.String()
	})
}

func idsOf(items []ServiceInfo) []uuid.UUID {
	ids := make([]uuid.UUID, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	sort.Slice(ids, func(i, j int) bool {
		return ids[i].String() < ids[j].String()
	})
	return ids
}

func hasAlias(svc ServiceInfo, token string) bool {
	for _, alias := range svc.Aliases {
		if alias == token {
			return true
		}
	}
	return false
}

func hasFingerprint(svc ServiceInfo, kind, value string) bool {
	for _, fp := range svc.Fingerprints {
		if fp.Kind == kind && fp.Value == value {
			return true
		}
	}
	return false
}

func containsID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, item := range ids {
		if item == id {
			return true
		}
	}
	return false
}

func fingerprintKind(integrationKind string) string {
	switch integrationKind {
	case "http":
		return "http_host"
	case "grpc":
		return "grpc_service"
	case "db":
		return "db"
	case "broker":
		return "topic"
	default:
		return ""
	}
}

func aliasConfidence(link Link, target ServiceInfo) string {
	if hasContract(link) || link.PeerConfirmed || exactName(link, target) {
		return "high"
	}
	return "medium"
}

func matchConfidence(link Link, target ServiceInfo) string {
	if hasContract(link) || link.PeerConfirmed || exactName(link, target) {
		return "high"
	}
	return "medium"
}

func missConfidence(link Link) string {
	if hasContract(link) || link.PeerConfirmed {
		return "high"
	}
	return "low"
}

func capRank(level string) string {
	if level == "high" {
		return "medium"
	}
	if level == "medium" || level == "low" {
		return level
	}
	return "low"
}

func hasContract(link Link) bool {
	return link.ContractKind != "" && link.ContractRef != ""
}

func exactName(link Link, target ServiceInfo) bool {
	token := strings.TrimSpace(link.TargetAlias)
	if token != "" && (token == target.Name || hasAlias(target, token)) {
		return true
	}
	host := clientHost(link.Endpoint)
	if host == "" {
		host = link.Fingerprint
	}
	return hostMatches(host, target)
}

func hostMatches(host string, target ServiceInfo) bool {
	if host == "" {
		return false
	}
	if host == target.Name || hasAlias(target, host) {
		return true
	}
	bare := host
	if i := strings.LastIndex(host, ":"); i > 0 {
		bare = host[:i]
	}
	return bare != host && (bare == target.Name || hasAlias(target, bare))
}

func clientHost(endpoint string) string {
	host := strings.TrimSpace(endpoint)
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	return host
}

func finalize(cat catalog, updates map[uuid.UUID]LinkUpdate, inserts []LinkInsert, stubs map[string]StubSpec) Delta {
	keep := map[string]struct{}{}
	released := map[string]struct{}{}
	for _, link := range cat.links {
		if !link.Active {
			continue
		}
		key := cat.keyOf(link.TargetNodeID)
		if key == "" {
			continue
		}
		if _, ok := updates[link.ID]; ok {
			released[key] = struct{}{}
			continue
		}
		if _, ok := stubs[key]; !ok {
			keep[key] = struct{}{}
		}
	}
	drops := make([]string, 0)
	for key := range released {
		if _, ok := stubs[key]; ok {
			continue
		}
		if _, ok := keep[key]; ok {
			continue
		}
		drops = append(drops, key)
	}
	sort.Strings(drops)
	dropSet := map[string]struct{}{}
	for _, key := range drops {
		dropSet[key] = struct{}{}
	}
	events := make([]Replacement, 0)
	seenEvent := map[string]struct{}{}
	for _, link := range cat.links {
		upd, ok := updates[link.ID]
		if !ok || !upd.Active || upd.TargetServiceID == nil {
			continue
		}
		key := cat.keyOf(link.TargetNodeID)
		if _, dropped := dropSet[key]; key == "" || !dropped {
			continue
		}
		token := key + "|" + upd.TargetServiceID.String()
		if _, ok := seenEvent[token]; ok {
			continue
		}
		seenEvent[token] = struct{}{}
		events = append(events, Replacement{StubKey: key, ServiceID: *upd.TargetServiceID})
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].StubKey != events[j].StubKey {
			return events[i].StubKey < events[j].StubKey
		}
		return events[i].ServiceID.String() < events[j].ServiceID.String()
	})
	ensureSeen := map[uuid.UUID]struct{}{}
	ensure := make([]uuid.UUID, 0)
	addEnsure := func(id *uuid.UUID) {
		if id == nil {
			return
		}
		if _, ok := ensureSeen[*id]; ok {
			return
		}
		ensureSeen[*id] = struct{}{}
		ensure = append(ensure, *id)
	}
	updateList := make([]LinkUpdate, 0, len(updates))
	for _, item := range updates {
		updateList = append(updateList, item)
		if item.Active {
			addEnsure(item.TargetServiceID)
		}
	}
	sort.Slice(updateList, func(i, j int) bool {
		return updateList[i].ID.String() < updateList[j].ID.String()
	})
	for i := range inserts {
		addEnsure(inserts[i].TargetServiceID)
	}
	sort.Slice(inserts, func(i, j int) bool {
		left := ""
		right := ""
		if inserts[i].TargetServiceID != nil {
			left = inserts[i].TargetServiceID.String()
		}
		if inserts[j].TargetServiceID != nil {
			right = inserts[j].TargetServiceID.String()
		}
		if left != right {
			return left < right
		}
		return inserts[i].ID.String() < inserts[j].ID.String()
	})
	sort.Slice(ensure, func(i, j int) bool {
		return ensure[i].String() < ensure[j].String()
	})
	stubList := make([]StubSpec, 0, len(stubs))
	for _, spec := range stubs {
		stubList = append(stubList, spec)
	}
	sort.Slice(stubList, func(i, j int) bool {
		return stubList[i].Key < stubList[j].Key
	})
	return Delta{
		Updates:        updateList,
		Inserts:        inserts,
		Stubs:          stubList,
		DropStubs:      drops,
		Events:         events,
		EnsureServices: ensure,
	}
}
