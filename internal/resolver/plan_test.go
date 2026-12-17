package resolver_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/resolver"
)

var (
	shopID      = uuid.MustParse("00000000-0000-4000-8000-000000000010")
	paymentsID  = uuid.MustParse("00000000-0000-4000-8000-000000000011")
	auditID     = uuid.MustParse("00000000-0000-4000-8000-000000000012")
	checkoutID  = uuid.MustParse("00000000-0000-4000-8000-000000000020")
	inventoryID = uuid.MustParse("00000000-0000-4000-8000-000000000021")
	billingID   = uuid.MustParse("00000000-0000-4000-8000-000000000022")
	reporterID  = uuid.MustParse("00000000-0000-4000-8000-000000000023")
	notifierID  = uuid.MustParse("00000000-0000-4000-8000-000000000024")
	linkPay     = uuid.MustParse("00000000-0000-4000-8000-000000000030")
	linkFraud   = uuid.MustParse("00000000-0000-4000-8000-000000000031")
	linkLedger  = uuid.MustParse("00000000-0000-4000-8000-000000000032")
	linkHost    = uuid.MustParse("00000000-0000-4000-8000-000000000033")
	linkOut     = uuid.MustParse("00000000-0000-4000-8000-000000000034")
	linkIn      = uuid.MustParse("00000000-0000-4000-8000-000000000035")
	linkIn2     = uuid.MustParse("00000000-0000-4000-8000-000000000036")
	linkDB      = uuid.MustParse("00000000-0000-4000-8000-000000000037")
	stubNode    = uuid.MustParse("00000000-0000-4000-8000-000000000040")
)

func TestPlanOwnAliasBeatsForeign(t *testing.T) {
	world := aliasWorld()
	world.Integrations = []resolver.Link{aliasLink(linkPay, "pay-api", "low")}
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkPay)
	if upd.TargetServiceID == nil || *upd.TargetServiceID != checkoutID {
		t.Fatalf("цель %+v", upd.TargetServiceID)
	}
	if len(delta.Stubs) != 0 || upd.Confidence != "high" {
		t.Fatalf("заглушка или уверенность %+v %s", delta.Stubs, upd.Confidence)
	}
}

func TestPlanAmbiguousAliasCapsHigh(t *testing.T) {
	world := aliasWorld()
	world.Integrations = []resolver.Link{aliasLink(linkLedger, "ledger", "high")}
	delta := resolver.Plan(world, inventoryID)
	if len(delta.Stubs) != 1 {
		t.Fatalf("заглушек %d", len(delta.Stubs))
	}
	stub := delta.Stubs[0]
	if stub.Key != "alias:ledger" || !stub.Ambiguous || stub.Label != "неоднозначно" {
		t.Fatalf("заглушка %+v", stub)
	}
	if len(stub.Candidates) != 2 || stub.Candidates[0] != billingID || stub.Candidates[1] != reporterID {
		t.Fatalf("кандидаты %+v", stub.Candidates)
	}
	upd := oneUpdate(t, delta, linkLedger)
	if upd.TargetServiceID != nil || upd.Confidence != "medium" || upd.StubKey != "alias:ledger" {
		t.Fatalf("интеграция %+v", upd)
	}
}

func TestPlanAmbiguousAliasKeepsLow(t *testing.T) {
	world := aliasWorld()
	world.Integrations = []resolver.Link{aliasLink(linkLedger, "ledger", "low")}
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkLedger)
	if upd.Confidence != "low" {
		t.Fatalf("уверенность %s", upd.Confidence)
	}
}

func TestPlanSingleForeignAlias(t *testing.T) {
	world := aliasWorld()
	world.Integrations = []resolver.Link{aliasLink(linkFraud, "fraud-api", "low")}
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkFraud)
	if upd.TargetServiceID == nil || *upd.TargetServiceID != billingID || len(delta.Stubs) != 0 {
		t.Fatalf("цель %+v заглушки %d", upd.TargetServiceID, len(delta.Stubs))
	}
	if upd.Confidence != "high" {
		t.Fatalf("уверенность %s", upd.Confidence)
	}
}

func TestPlanUnknownAliasFallsThroughToFingerprint(t *testing.T) {
	world := aliasWorld()
	link := aliasLink(linkHost, "missing-api", "low")
	link.Kind = "http"
	link.Fingerprint = "shared:8080"
	world.Integrations = []resolver.Link{link}
	world.Services = append(world.Services, resolver.ServiceInfo{
		ID: billingID, TenantID: paymentsID, Name: "billing",
		Fingerprints: []resolver.Fingerprint{{Kind: "http_host", Value: "shared:8080"}},
	})
	// billing уже есть в aliasWorld. Заменяем его отпечаток.
	for i := range world.Services {
		if world.Services[i].ID == billingID {
			world.Services[i].Fingerprints = []resolver.Fingerprint{{Kind: "http_host", Value: "shared:8080"}}
		}
	}
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkHost)
	if upd.TargetServiceID == nil || *upd.TargetServiceID != billingID {
		t.Fatalf("цель %+v", upd.TargetServiceID)
	}
}

func TestPlanFingerprintAmbiguous(t *testing.T) {
	world := hostWorld(false)
	delta := resolver.Plan(world, inventoryID)
	if len(delta.Stubs) != 1 {
		t.Fatalf("заглушек %d", len(delta.Stubs))
	}
	stub := delta.Stubs[0]
	if stub.Key != "fingerprint:http_host:shared:8080" || !stub.Ambiguous || stub.Label != "неоднозначно" {
		t.Fatalf("заглушка %+v", stub)
	}
	if len(stub.Candidates) != 2 || stub.Candidates[0] != billingID || stub.Candidates[1] != reporterID {
		t.Fatalf("кандидаты %+v", stub.Candidates)
	}
	upd := oneUpdate(t, delta, linkHost)
	if upd.Confidence != "medium" || upd.TargetServiceID != nil {
		t.Fatalf("интеграция %+v", upd)
	}
}

func TestPlanFingerprintOwnTenantWins(t *testing.T) {
	world := hostWorld(true)
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkHost)
	if upd.TargetServiceID == nil || *upd.TargetServiceID != checkoutID || len(delta.Stubs) != 0 {
		t.Fatalf("цель %+v заглушки %+v", upd.TargetServiceID, delta.Stubs)
	}
	if upd.Confidence != "medium" {
		t.Fatalf("уверенность %s", upd.Confidence)
	}
}

func TestPlanFingerprintContractStaysHigh(t *testing.T) {
	world := hostWorld(true)
	for i := range world.Integrations {
		world.Integrations[i].ContractKind = "openapi"
		world.Integrations[i].ContractRef = "paths./pay.get"
		world.Integrations[i].Confidence = "low"
	}
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkHost)
	if upd.Confidence != "high" {
		t.Fatalf("уверенность %s", upd.Confidence)
	}
}

func TestPlanMissingFingerprintCreatesStub(t *testing.T) {
	world := resolver.World{
		Services: []resolver.ServiceInfo{{
			ID: inventoryID, TenantID: shopID, Name: "inventory",
		}},
		Integrations: []resolver.Link{hostLink("low")},
	}
	delta := resolver.Plan(world, inventoryID)
	if len(delta.Stubs) != 1 || delta.Stubs[0].Key != "http_host:shared:8080" || delta.Stubs[0].Ambiguous || delta.Stubs[0].Label != "не инициализирован" {
		t.Fatalf("заглушка %+v", delta.Stubs)
	}
	upd := oneUpdate(t, delta, linkHost)
	if upd.Confidence != "low" || upd.TargetServiceID != nil {
		t.Fatalf("интеграция %+v", upd)
	}
}

func TestPlanNewServiceReplacesStub(t *testing.T) {
	stubID := stubNode
	world := resolver.World{
		Services: []resolver.ServiceInfo{
			{ID: inventoryID, TenantID: shopID, Name: "inventory"},
			{ID: billingID, TenantID: paymentsID, Name: "billing", Fingerprints: []resolver.Fingerprint{{Kind: "http_host", Value: "shared:8080"}}},
		},
		Integrations: []resolver.Link{hostLink("low")},
		Stubs:        []resolver.StubNode{{ID: stubID, Key: "http_host:shared:8080"}},
	}
	world.Integrations[0].TargetNodeID = &stubID
	delta := resolver.Plan(world, billingID)
	upd := oneUpdate(t, delta, linkHost)
	if upd.TargetServiceID == nil || *upd.TargetServiceID != billingID {
		t.Fatalf("цель %+v", upd.TargetServiceID)
	}
	if len(delta.DropStubs) != 1 || delta.DropStubs[0] != "http_host:shared:8080" {
		t.Fatalf("снятие %+v", delta.DropStubs)
	}
	if len(delta.Events) != 1 || delta.Events[0].ServiceID != billingID || delta.Events[0].StubKey != "http_host:shared:8080" {
		t.Fatalf("событие %+v", delta.Events)
	}
}

func TestPlanBrokerEdgeAndFanout(t *testing.T) {
	world := brokerWorld(false)
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkOut)
	if upd.TargetServiceID == nil || *upd.TargetServiceID != billingID {
		t.Fatalf("цель %+v", upd.TargetServiceID)
	}
	if len(delta.Stubs) != 0 || len(delta.Inserts) != 0 {
		t.Fatalf("заглушки %+v вставки %d", delta.Stubs, len(delta.Inserts))
	}
	world.Services = append(world.Services, resolver.ServiceInfo{ID: notifierID, TenantID: paymentsID, Name: "notifier"})
	world.Integrations = append(world.Integrations, brokerLink(linkIn2, notifierID, "in"))
	delta = resolver.Plan(world, inventoryID)
	if len(delta.Inserts) != 1 {
		t.Fatalf("вставок %d", len(delta.Inserts))
	}
	targets := map[uuid.UUID]int{}
	for _, item := range delta.Updates {
		if item.ID == linkOut && item.Active && item.TargetServiceID != nil {
			targets[*item.TargetServiceID]++
		}
	}
	if delta.Inserts[0].TargetServiceID == nil {
		t.Fatal("вставка без цели")
	}
	targets[*delta.Inserts[0].TargetServiceID]++
	if targets[billingID] != 1 || targets[notifierID] != 1 {
		t.Fatalf("цели %+v", targets)
	}
	for _, stub := range delta.Stubs {
		if stub.Ambiguous {
			t.Fatalf("ambiguous %+v", stub)
		}
	}
}

func TestPlanBrokerWithoutConsumer(t *testing.T) {
	world := resolver.World{
		Services:     []resolver.ServiceInfo{{ID: inventoryID, TenantID: shopID, Name: "inventory"}},
		Integrations: []resolver.Link{brokerLink(linkOut, inventoryID, "out")},
	}
	delta := resolver.Plan(world, inventoryID)
	if len(delta.Stubs) != 1 || delta.Stubs[0].Key != "topic:stock.reserved" || delta.Stubs[0].Label != "не инициализирован" || delta.Stubs[0].Ambiguous {
		t.Fatalf("заглушка %+v", delta.Stubs)
	}
}

func TestPlanConsumerReplacesProducerStub(t *testing.T) {
	stubID := stubNode
	producer := brokerLink(linkOut, inventoryID, "out")
	producer.TargetNodeID = &stubID
	world := resolver.World{
		Services: []resolver.ServiceInfo{
			{ID: inventoryID, TenantID: shopID, Name: "inventory"},
			{ID: billingID, TenantID: paymentsID, Name: "billing"},
		},
		Integrations: []resolver.Link{producer, brokerLink(linkIn, billingID, "in")},
		Stubs:        []resolver.StubNode{{ID: stubID, Key: "topic:stock.reserved"}},
	}
	delta := resolver.Plan(world, billingID)
	upd := oneUpdate(t, delta, linkOut)
	if upd.TargetServiceID == nil || *upd.TargetServiceID != billingID {
		t.Fatalf("цель %+v", upd.TargetServiceID)
	}
	if len(delta.DropStubs) != 1 || len(delta.Events) != 1 || delta.Events[0].StubKey != "topic:stock.reserved" {
		t.Fatalf("снятие %+v события %+v", delta.DropStubs, delta.Events)
	}
	if _, ok := updateByID(delta, linkIn); ok {
		t.Fatal("consumer получил свою цель")
	}
}

func TestPlanSecondConsumerDoesNotDuplicate(t *testing.T) {
	billing := billingID
	producer := brokerLink(linkOut, inventoryID, "out")
	producer.TargetServiceID = &billing
	world := resolver.World{
		Services: []resolver.ServiceInfo{
			{ID: inventoryID, TenantID: shopID, Name: "inventory"},
			{ID: billingID, TenantID: paymentsID, Name: "billing"},
			{ID: notifierID, TenantID: auditID, Name: "notifier"},
		},
		Integrations: []resolver.Link{
			producer,
			brokerLink(linkIn, billingID, "in"),
			brokerLink(linkIn2, notifierID, "in"),
		},
	}
	delta := resolver.Plan(world, notifierID)
	billingEdges := 0
	notifierEdges := 0
	for _, item := range delta.Updates {
		if !item.Active || item.TargetServiceID == nil {
			continue
		}
		if *item.TargetServiceID == billingID {
			billingEdges++
		}
		if *item.TargetServiceID == notifierID {
			notifierEdges++
		}
	}
	for _, item := range delta.Inserts {
		if item.TargetServiceID != nil && *item.TargetServiceID == billingID {
			billingEdges++
		}
		if item.TargetServiceID != nil && *item.TargetServiceID == notifierID {
			notifierEdges++
		}
	}
	if billingEdges != 1 || notifierEdges != 1 || len(delta.Stubs) != 0 {
		t.Fatalf("billing %d notifier %d заглушки %+v", billingEdges, notifierEdges, delta.Stubs)
	}
}

func TestPlanRepeatedBrokerHasNoSecondInsert(t *testing.T) {
	billing := billingID
	first := brokerLink(linkOut, inventoryID, "out")
	first.TargetServiceID = &billing
	secondID := uuid.MustParse("00000000-0000-4000-8000-000000000038")
	second := brokerLink(secondID, inventoryID, "out")
	notifier := notifierID
	second.TargetServiceID = &notifier
	world := resolver.World{
		Services: []resolver.ServiceInfo{
			{ID: inventoryID, TenantID: shopID, Name: "inventory"},
			{ID: billingID, TenantID: paymentsID, Name: "billing"},
			{ID: notifierID, TenantID: auditID, Name: "notifier"},
		},
		Integrations: []resolver.Link{
			first,
			second,
			brokerLink(linkIn, billingID, "in"),
			brokerLink(linkIn2, notifierID, "in"),
		},
	}
	delta := resolver.Plan(world, inventoryID)
	if len(delta.Inserts) != 0 {
		t.Fatalf("повтор создал %d вставок", len(delta.Inserts))
	}
}

func TestPlanExtraProducerRowIsDeactivated(t *testing.T) {
	extra := uuid.MustParse("00000000-0000-4000-8000-000000000039")
	world := brokerWorld(false)
	world.Integrations = append(world.Integrations, brokerLink(extra, inventoryID, "out"))
	delta := resolver.Plan(world, inventoryID)
	off := false
	on := false
	for _, item := range delta.Updates {
		if item.ID == extra && !item.Active {
			off = true
		}
		if item.ID == linkOut && item.Active && item.TargetServiceID != nil && *item.TargetServiceID == billingID {
			on = true
		}
	}
	if !off || !on || len(delta.Inserts) != 0 {
		t.Fatalf("updates %+v inserts %d", delta.Updates, len(delta.Inserts))
	}
}

func TestPlanContractWithoutMatchStaysHigh(t *testing.T) {
	link := hostLink("low")
	link.ContractKind = "openapi"
	link.ContractRef = "paths./pay.get"
	world := resolver.World{
		Services:     []resolver.ServiceInfo{{ID: inventoryID, TenantID: shopID, Name: "inventory"}},
		Integrations: []resolver.Link{link},
	}
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkHost)
	if upd.Confidence != "high" || upd.StubKey != "http_host:shared:8080" {
		t.Fatalf("интеграция %+v", upd)
	}
}

func TestPlanGrpcAmbiguous(t *testing.T) {
	link := hostLink("high")
	link.Kind = "grpc"
	link.Fingerprint = "billing.Billing"
	world := resolver.World{
		Services: []resolver.ServiceInfo{
			{ID: inventoryID, TenantID: shopID, Name: "inventory"},
			{ID: billingID, TenantID: paymentsID, Name: "billing", Fingerprints: []resolver.Fingerprint{{Kind: "grpc_service", Value: "billing.Billing"}}},
			{ID: reporterID, TenantID: auditID, Name: "reporter", Fingerprints: []resolver.Fingerprint{{Kind: "grpc_service", Value: "billing.Billing"}}},
		},
		Integrations: []resolver.Link{link},
	}
	delta := resolver.Plan(world, inventoryID)
	if len(delta.Stubs) != 1 || delta.Stubs[0].Key != "fingerprint:grpc_service:billing.Billing" || delta.Stubs[0].Label != "неоднозначно" {
		t.Fatalf("заглушка %+v", delta.Stubs)
	}
	upd := oneUpdate(t, delta, linkHost)
	if upd.Confidence != "medium" {
		t.Fatalf("уверенность %s", upd.Confidence)
	}
}

func TestPlanStubKeyPullsIntegration(t *testing.T) {
	stubID := stubNode
	link := hostLink("low")
	link.Fingerprint = "other:9090"
	link.TargetNodeID = &stubID
	world := resolver.World{
		Services: []resolver.ServiceInfo{
			{ID: inventoryID, TenantID: shopID, Name: "inventory"},
			{ID: checkoutID, TenantID: shopID, Name: "checkout", Aliases: []string{"pay-api"}},
		},
		Integrations: []resolver.Link{link},
		Stubs:        []resolver.StubNode{{ID: stubID, Key: "alias:pay-api"}},
	}
	delta := resolver.Plan(world, checkoutID)
	upd := oneUpdate(t, delta, linkHost)
	if upd.StubKey != "http_host:other:9090" {
		t.Fatalf("ключ %s", upd.StubKey)
	}
}

func TestPlanLeavesDatabaseUntouched(t *testing.T) {
	node := stubNode
	link := resolver.Link{
		ID: linkDB, SourceServiceID: inventoryID, TargetNodeID: &node,
		Kind: "db", SyncMode: "sync", Confidence: "high", Fingerprint: "checkout", Direction: "out", Active: true,
	}
	world := resolver.World{
		Services:     []resolver.ServiceInfo{{ID: inventoryID, TenantID: shopID, Name: "inventory"}},
		Integrations: []resolver.Link{link},
	}
	delta := resolver.Plan(world, inventoryID)
	if len(delta.Updates) != 0 || len(delta.Stubs) != 0 {
		t.Fatalf("база изменилась %+v", delta)
	}
}

func TestPlanIgnoresOwnFingerprint(t *testing.T) {
	world := resolver.World{
		Services: []resolver.ServiceInfo{{
			ID: inventoryID, TenantID: shopID, Name: "inventory",
			Fingerprints: []resolver.Fingerprint{{Kind: "http_host", Value: "shared:8080"}},
		}},
		Integrations: []resolver.Link{hostLink("low")},
	}
	delta := resolver.Plan(world, inventoryID)
	upd := oneUpdate(t, delta, linkHost)
	if upd.TargetServiceID != nil || upd.StubKey != "http_host:shared:8080" {
		t.Fatalf("сам себе цель %+v", upd)
	}
}

func aliasWorld() resolver.World {
	return resolver.World{Services: []resolver.ServiceInfo{
		{ID: checkoutID, TenantID: shopID, Name: "checkout", Aliases: []string{"pay-api"}},
		{ID: inventoryID, TenantID: shopID, Name: "inventory", Aliases: []string{"inventory"}},
		{ID: billingID, TenantID: paymentsID, Name: "billing", Aliases: []string{"pay-api", "fraud-api", "ledger"}},
		{ID: reporterID, TenantID: auditID, Name: "reporter", Aliases: []string{"ledger"}},
	}}
}

func aliasLink(id uuid.UUID, alias, confidence string) resolver.Link {
	return resolver.Link{
		ID: id, SourceServiceID: inventoryID, Kind: "http", SyncMode: "sync",
		Confidence: confidence, TargetAlias: alias, Direction: "out", Active: true,
	}
}

func hostWorld(withOwn bool) resolver.World {
	services := []resolver.ServiceInfo{
		{ID: inventoryID, TenantID: shopID, Name: "inventory"},
		{ID: billingID, TenantID: paymentsID, Name: "billing", Fingerprints: []resolver.Fingerprint{{Kind: "http_host", Value: "shared:8080"}}},
		{ID: reporterID, TenantID: auditID, Name: "reporter", Fingerprints: []resolver.Fingerprint{{Kind: "http_host", Value: "shared:8080"}}},
	}
	if withOwn {
		services = append(services, resolver.ServiceInfo{
			ID: checkoutID, TenantID: shopID, Name: "checkout",
			Fingerprints: []resolver.Fingerprint{{Kind: "http_host", Value: "shared:8080"}},
		})
	}
	return resolver.World{Services: services, Integrations: []resolver.Link{hostLink("low")}}
}

func hostLink(confidence string) resolver.Link {
	return resolver.Link{
		ID: linkHost, SourceServiceID: inventoryID, Kind: "http", SyncMode: "sync",
		Confidence: confidence, Fingerprint: "shared:8080", Direction: "out", Active: true,
	}
}

func brokerWorld(extra bool) resolver.World {
	services := []resolver.ServiceInfo{
		{ID: inventoryID, TenantID: shopID, Name: "inventory"},
		{ID: billingID, TenantID: paymentsID, Name: "billing"},
	}
	links := []resolver.Link{brokerLink(linkOut, inventoryID, "out"), brokerLink(linkIn, billingID, "in")}
	if extra {
		services = append(services, resolver.ServiceInfo{ID: notifierID, TenantID: paymentsID, Name: "notifier"})
		links = append(links, brokerLink(linkIn2, notifierID, "in"))
	}
	return resolver.World{Services: services, Integrations: links}
}

func brokerLink(id, source uuid.UUID, direction string) resolver.Link {
	return resolver.Link{
		ID: id, SourceServiceID: source, Kind: "broker", SyncMode: "async", Confidence: "low",
		Fingerprint: "stock.reserved", BrokerProtocol: "rabbitmq", Direction: direction, Active: true,
	}
}

func oneUpdate(t *testing.T, delta resolver.Delta, id uuid.UUID) resolver.LinkUpdate {
	t.Helper()
	item, ok := updateByID(delta, id)
	if !ok {
		t.Fatalf("нет обновления %s", id)
	}
	return item
}

func updateByID(delta resolver.Delta, id uuid.UUID) (resolver.LinkUpdate, bool) {
	for _, item := range delta.Updates {
		if item.ID == id {
			return item, true
		}
	}
	return resolver.LinkUpdate{}, false
}
