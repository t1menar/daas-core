package graph_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/t1menar/daas-core/internal/graph"
	"github.com/t1menar/daas-core/internal/platform/httpx"
)

func TestHandlerGraphJSON(t *testing.T) {
	logs := captureLog(t)
	handler := mountGraph(bothWays(), 3)
	rec := request(handler, http.MethodGet, "/api/v1/graph?tenant_id="+shopID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d %s", rec.Code, rec.Body.String())
	}
	trace := rec.Header().Get("X-Trace-Id")
	if trace == "" || !strings.Contains(logs.String(), trace) {
		t.Fatalf("trace %s лог %s", trace, logs.String())
	}
	if strings.Contains(logs.String(), "вызов оформления") {
		t.Fatalf("описание в логе %s", logs.String())
	}
	var body graphBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	edge := findJSONEdge(t, body, nodeA+":"+nodeB)
	if !edge.Bidirectional || edge.UIState != "confirmed" || edge.Badge["http"] != 2 || edge.Badge["grpc"] != 2 || edge.Badge["broker"] != 0 || edge.Badge["db"] != 0 {
		t.Fatalf("ребро %+v", edge)
	}
	if _, ok := edge.Badge["db"]; !ok {
		t.Fatal("нет ключа db")
	}
	billing := findJSONNode(t, body, nodeB)
	checkout := findJSONNode(t, body, nodeA)
	if billing.Foreign != true || billing.TenantName == nil || *billing.TenantName != "payments" || billing.ServiceID == nil {
		t.Fatalf("billing %+v", billing)
	}
	if checkout.Foreign || checkout.TenantName == nil || *checkout.TenantName != "shop" {
		t.Fatalf("checkout %+v", checkout)
	}
	db := findJSONNode(t, body, dbNode)
	if db.ParentID == nil || *db.ParentID != nodeA || db.ServiceID != nil || db.Kind != "database" {
		t.Fatalf("бд %+v", db)
	}
	stub := findJSONNode(t, body, stubNode)
	if stub.TenantID != nil || stub.StubKey == nil || *stub.StubKey != "alias:ledger" || !stub.Ambiguous || len(stub.Candidates) != 2 {
		t.Fatalf("stub %+v", stub)
	}
	if stub.Candidates[0].ServiceID != svcC || stub.Candidates[1].ServiceID != svcD {
		t.Fatalf("кандидаты %+v", stub.Candidates)
	}
	plain := request(handler, http.MethodGet, "/api/v1/graph", "")
	var open graphBody
	if err := json.Unmarshal(plain.Body.Bytes(), &open); err != nil {
		t.Fatal(err)
	}
	if findJSONNode(t, open, nodeB).Foreign {
		t.Fatal("без query узел чужой")
	}
}

func TestHandlerPairImpactAndErrors(t *testing.T) {
	handler := mountGraph(bothWays(), 3)
	pair := request(handler, http.MethodGet, "/api/v1/graph/pairs/"+svcA+"/"+nodeB+"/integrations", "")
	if pair.Code != http.StatusOK {
		t.Fatalf("пара %d %s", pair.Code, pair.Body.String())
	}
	var pairBody struct {
		UIState string        `json:"ui_state"`
		Items   []integration `json:"items"`
	}
	if err := json.Unmarshal(pair.Body.Bytes(), &pairBody); err != nil {
		t.Fatal(err)
	}
	if pairBody.UIState != "confirmed" || len(pairBody.Items) != 4 || pairBody.Items[0].ID != httpEdge || pairBody.Items[0].UIState != "confirmed" {
		t.Fatalf("пара %+v", pairBody)
	}
	if pairBody.Items[0].DescriptionRU != "вызов оформления" || pairBody.Items[0].BrokerProtocol != nil || pairBody.Items[0].APIStyle != nil {
		t.Fatalf("поля %+v", pairBody.Items[0])
	}
	list := request(handler, http.MethodGet, "/api/v1/services/"+svcA+"/integrations", "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"items":[`) {
		t.Fatalf("список %d %s", list.Code, list.Body.String())
	}
	impactHandler := mountGraph(chain(), 3)
	impact := request(impactHandler, http.MethodGet, "/api/v1/services/"+svcA+"/impact?depth=3", "")
	var impactBody impactBody
	if err := json.Unmarshal(impact.Body.Bytes(), &impactBody); err != nil {
		t.Fatal(err)
	}
	if impact.Code != http.StatusOK || impactBody.Depth != 3 || impactBody.Truncated || len(impactBody.Items) != 3 {
		t.Fatalf("impact %d %+v", impact.Code, impactBody)
	}
	if impactBody.Items[0].Distance != 1 || impactBody.Items[1].Distance != 2 || impactBody.Items[2].Distance != 3 {
		t.Fatalf("дистанции %+v", impactBody.Items)
	}
	if impactBody.Items[0].ServiceID == nil || *impactBody.Items[0].ServiceID != svcB || impactBody.Items[2].StubKey != nil {
		t.Fatalf("шаг %+v", impactBody.Items[0])
	}
	missing := request(impactHandler, http.MethodGet, "/api/v1/services/"+payID+"/impact", "")
	assertError(t, missing, http.StatusNotFound, "SERVICE_NOT_FOUND")
	unknown := request(handler, http.MethodGet, "/api/v1/graph/pairs/"+svcC+"/"+nodeA+"/integrations", "")
	assertError(t, unknown, http.StatusNotFound, "SERVICE_NOT_FOUND")
	badTenant := request(handler, http.MethodGet, "/api/v1/graph?tenant_id=shop", "")
	assertError(t, badTenant, http.StatusBadRequest, "VALIDATION_ERROR")
	badDepth := request(impactHandler, http.MethodGet, "/api/v1/services/"+svcA+"/impact?depth=9", "")
	assertError(t, badDepth, http.StatusBadRequest, "VALIDATION_ERROR")
	empty := request(mountGraph(graph.Facts{}, 3), http.MethodGet, "/api/v1/graph", "")
	if !strings.Contains(empty.Body.String(), `"nodes":[]`) || !strings.Contains(empty.Body.String(), `"edges":[]`) {
		t.Fatalf("пустой граф %s", empty.Body.String())
	}
}

func mountGraph(facts graph.Facts, depth int) http.Handler {
	return httpx.New(httpx.Deps{
		Mount: func(mux *http.ServeMux) {
			graph.Mount(mux, graph.NewService(mem{facts: facts}, depth))
		},
	})
}

func request(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("код %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != code || rec.Header().Get("X-Trace-Id") == "" {
		t.Fatalf("ответ %+v trace %s", body.Error, rec.Header().Get("X-Trace-Id"))
	}
}

type graphBody struct {
	Nodes []jsonNode `json:"nodes"`
	Edges []jsonEdge `json:"edges"`
}

type jsonNode struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	ServiceID  *string         `json:"service_id"`
	TenantID   *string         `json:"tenant_id"`
	TenantName *string         `json:"tenant_name"`
	ParentID   *string         `json:"parent_id"`
	StubKey    *string         `json:"stub_key"`
	Foreign    bool            `json:"foreign"`
	Stale      bool            `json:"stale"`
	Ambiguous  bool            `json:"ambiguous"`
	Candidates []jsonCandidate `json:"candidates"`
}

type jsonCandidate struct {
	ServiceID string `json:"service_id"`
}

type jsonEdge struct {
	ID            string         `json:"id"`
	UIState       string         `json:"ui_state"`
	Bidirectional bool           `json:"bidirectional"`
	Badge         map[string]int `json:"badge"`
}

type integration struct {
	ID             string  `json:"id"`
	UIState        string  `json:"ui_state"`
	DescriptionRU  string  `json:"description_ru"`
	BrokerProtocol *string `json:"broker_protocol"`
	APIStyle       *string `json:"api_style"`
}

type impactBody struct {
	Depth     int  `json:"depth"`
	Truncated bool `json:"truncated"`
	Items     []struct {
		ServiceID *string `json:"service_id"`
		StubKey   *string `json:"stub_key"`
		Distance  int     `json:"distance"`
	} `json:"items"`
}

func findJSONNode(t *testing.T, body graphBody, id string) jsonNode {
	t.Helper()
	for _, node := range body.Nodes {
		if node.ID == id {
			return node
		}
	}
	t.Fatalf("нет узла %s", id)
	return jsonNode{}
}

func findJSONEdge(t *testing.T, body graphBody, id string) jsonEdge {
	t.Helper()
	for _, edge := range body.Edges {
		if edge.ID == id {
			return edge
		}
	}
	t.Fatalf("нет ребра %s", id)
	return jsonEdge{}
}
