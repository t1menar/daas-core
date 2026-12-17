package catalog

import "testing"

func TestNormalizePassportOrder(t *testing.T) {
	empty := normalizePassport(Passport{})
	if empty.Aliases == nil || empty.Stack == nil || empty.Databases == nil || empty.Brokers == nil || empty.LogGroups == nil || empty.KeyEnv == nil || empty.Links == nil {
		t.Fatal("пустой паспорт отдал null")
	}
	in := Passport{
		Aliases: []string{"pay-api", "checkout-svc"},
		Stack: []StackItem{
			{Name: "java", Version: "21"},
			{Name: "go", Version: "1.23"},
		},
		Databases: []Database{
			{Engine: "postgresql", Name: "z", Description: "позже"},
			{Engine: "mysql", Name: "b", Description: "вторая"},
			{Engine: "mysql", Name: "a", Description: "первая"},
		},
		Brokers: []Broker{
			{Kind: "topic", Name: "b", Description: "топик б"},
			{Kind: "queue", Name: "a", Description: "очередь"},
			{Kind: "topic", Name: "a", Description: "топик а"},
			{Kind: "unknown", Name: "z", Description: "неизвестный вид"},
		},
		LogGroups: []LogGroup{
			{Source: OriginAuto, System: "loki", Selector: "b", Description: "авто б"},
			{Source: OriginManual, System: "elk", Selector: "b", Description: "ручная б"},
			{Source: OriginManual, System: "elk", Selector: "a", Description: "ручная а"},
			{Source: OriginAuto, System: "elk", Selector: "a", Description: "авто а"},
		},
		Links: []Link{
			{Source: OriginAuto, Kind: "other", URL: "https://auto.example/b", Title: "б"},
			{Source: OriginManual, Kind: "repo", URL: "https://manual.example/repo", Title: "репо"},
			{Source: OriginManual, Kind: "grafana", URL: "https://manual.example/graf", Title: "график"},
			{Source: OriginManual, Kind: "swagger", URL: "https://manual.example/sw", Title: "сваггер"},
			{Source: OriginManual, Kind: "kibana", URL: "https://manual.example/kib", Title: "кибана"},
			{Source: OriginManual, Kind: "readme", URL: "https://manual.example/read", Title: "б"},
			{Source: OriginManual, Kind: "readme", URL: "https://manual.example/read", Title: "а"},
			{Source: OriginManual, Kind: "readme", URL: "https://manual.example/late", Title: "а"},
			{Source: OriginAuto, Kind: "repo", URL: "https://auto.example/a", Title: "а"},
		},
		KeyEnv: []KeyEnv{
			{Source: OriginAuto, Name: "BETA", Description: "бета"},
			{Source: OriginManual, Name: "ALPHA", Description: "альфа"},
			{Source: OriginAuto, Name: "ALPHA_AUTO", Description: "авто"},
		},
	}
	out := normalizePassport(in)
	if out.Aliases[0] != "checkout-svc" || out.Aliases[1] != "pay-api" {
		t.Fatalf("алиасы %+v", out.Aliases)
	}
	if out.Stack[0].Name != "go" || out.Stack[1].Name != "java" {
		t.Fatalf("стек %+v", out.Stack)
	}
	if out.Databases[0].Engine != "mysql" || out.Databases[0].Name != "a" || out.Databases[1].Name != "b" || out.Databases[2].Engine != "postgresql" {
		t.Fatalf("базы %+v", out.Databases)
	}
	if out.Brokers[0].Kind != "queue" || out.Brokers[1].Kind != "topic" || out.Brokers[1].Name != "a" || out.Brokers[2].Name != "b" || out.Brokers[3].Kind != "unknown" {
		t.Fatalf("брокеры %+v", out.Brokers)
	}
	if out.LogGroups[0].Source != OriginManual || out.LogGroups[0].Selector != "a" || out.LogGroups[1].Selector != "b" || out.LogGroups[2].Source != OriginAuto || out.LogGroups[2].System != "elk" || out.LogGroups[3].System != "loki" {
		t.Fatalf("логи %+v", out.LogGroups)
	}
	wantLinks := []string{"swagger", "grafana", "kibana", "readme", "readme", "readme", "repo", "repo", "other"}
	if len(out.Links) != len(wantLinks) {
		t.Fatalf("ссылки %+v", out.Links)
	}
	for i, kind := range wantLinks {
		if out.Links[i].Kind != kind {
			t.Fatalf("ссылка %d: %+v", i, out.Links)
		}
	}
	if out.Links[3].URL != "https://manual.example/late" || out.Links[4].Title != "а" || out.Links[5].Title != "б" {
		t.Fatalf("порядок readme %+v", out.Links[3:6])
	}
	if out.Links[6].Source != OriginManual || out.Links[7].Source != OriginAuto || out.Links[8].Source != OriginAuto {
		t.Fatalf("хвост ссылок %+v", out.Links[6:])
	}
	if out.KeyEnv[0].Name != "ALPHA" || out.KeyEnv[1].Name != "ALPHA_AUTO" || out.KeyEnv[2].Name != "BETA" {
		t.Fatalf("env %+v", out.KeyEnv)
	}
	if kindRank("nope") != 8 {
		t.Fatal("неизвестный вид")
	}
}
