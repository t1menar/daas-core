package graph_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/t1menar/daas-core/internal/graph"
	"github.com/t1menar/daas-core/internal/platform/httpx"
	"github.com/t1menar/daas-core/internal/platform/postgres"
)

const (
	testRolePassword = "change-me"
	orgID            = "00000000-0000-4000-8000-000000000001"
)

var coreDSN string

func TestMain(m *testing.M) {
	admin := os.Getenv("DAAS_TEST_DATABASE_URL")
	if admin == "" {
		os.Exit(m.Run())
	}
	dsn, cleanup, err := bootCore(admin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	coreDSN = dsn
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func TestDBACCore014OneLine(t *testing.T) {
	handler := newDBHandler(t)
	resetGraph(t)
	seedPair(t)
	execSQL(t, `
		INSERT INTO integration (
		  id, source_service_id, target_service_id, target_node_id, kind, sync_mode, confidence, active
		) VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'http', 'sync', 'low', false)
	`, "00000000-0000-4000-8000-0000000000f6", svcA, svcB, nodeB)
	rec := request(handler, http.MethodGet, "/api/v1/graph", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d %s", rec.Code, rec.Body.String())
	}
	var body graphBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	edge := findJSONEdge(t, body, nodeA+":"+nodeB)
	if !edge.Bidirectional || edge.UIState != "confirmed" || edge.Badge["http"] != 2 || edge.Badge["grpc"] != 2 {
		t.Fatalf("ребро %+v", edge)
	}
	if len(body.Edges) != 1 {
		t.Fatalf("линий %d", len(body.Edges))
	}
}

func TestDBACCore015Foreign(t *testing.T) {
	handler := newDBHandler(t)
	resetGraph(t)
	seedPair(t)
	filtered := request(handler, http.MethodGet, "/api/v1/graph?tenant_id="+shopID, "")
	var body graphBody
	if err := json.Unmarshal(filtered.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	billing := findJSONNode(t, body, nodeB)
	checkout := findJSONNode(t, body, nodeA)
	if !billing.Foreign || billing.TenantName == nil || *billing.TenantName != "payments" {
		t.Fatalf("billing %+v", billing)
	}
	if checkout.Foreign {
		t.Fatal("свой узел помечен чужим")
	}
	open := request(handler, http.MethodGet, "/api/v1/graph", "")
	var plain graphBody
	if err := json.Unmarshal(open.Body.Bytes(), &plain); err != nil {
		t.Fatal(err)
	}
	if findJSONNode(t, plain, nodeB).Foreign {
		t.Fatal("без query узел чужой")
	}
}

func TestDBACCore049Impact(t *testing.T) {
	handler := newDBHandler(t)
	resetGraph(t)
	insertTenant(t, shopID, "shop")
	insertService(t, svcA, shopID, "a")
	insertService(t, svcB, shopID, "b")
	insertService(t, svcC, shopID, "c")
	insertService(t, svcD, shopID, "d")
	insertServiceNode(t, nodeA, svcA, shopID, "a")
	insertServiceNode(t, nodeB, svcB, shopID, "b")
	insertServiceNode(t, nodeC, svcC, shopID, "c")
	insertServiceNode(t, nodeD, svcD, shopID, "d")
	insertLink(t, httpEdge, svcA, svcB, nodeB, "http", "high", true)
	execSQL(t, `
		INSERT INTO integration (
		  id, source_service_id, target_service_id, kind, sync_mode, confidence, direction
		) VALUES ($1::uuid, $2::uuid, $3::uuid, 'http', 'sync', 'high', 'out')
	`, grpcEdge, svcB, svcC)
	insertLink(t, httpBack, svcC, svcD, nodeD, "http", "high", true)
	rec := request(handler, http.MethodGet, "/api/v1/services/"+svcA+"/impact?depth=3", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d %s", rec.Code, rec.Body.String())
	}
	var body impactBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Truncated || body.Depth != 3 || len(body.Items) != 3 {
		t.Fatalf("impact %+v", body)
	}
	if body.Items[0].ServiceID == nil || *body.Items[0].ServiceID != svcB || body.Items[0].Distance != 1 {
		t.Fatalf("B %+v", body.Items[0])
	}
	if body.Items[1].ServiceID == nil || *body.Items[1].ServiceID != svcC || body.Items[1].Distance != 2 {
		t.Fatalf("C %+v", body.Items[1])
	}
	if body.Items[2].ServiceID == nil || *body.Items[2].ServiceID != svcD || body.Items[2].Distance != 3 {
		t.Fatalf("D %+v", body.Items[2])
	}
}

func TestDBPairFieldsAndDeleted(t *testing.T) {
	handler := newDBHandler(t)
	resetGraph(t)
	seedPair(t)
	execSQL(t, `
		UPDATE integration
		SET description_ru = 'вызов оформления',
		    method = 'POST',
		    endpoint = '/pay',
		    target_alias = 'pay-api',
		    peer_confirmed = true,
		    api_style = 'graphql',
		    contract_kind = 'openapi',
		    contract_ref = 'paths./pay.post',
		    code_path = 'api/pay.go',
		    code_start = 10,
		    code_end = 20
		WHERE id = $1::uuid
	`, httpEdge)
	execSQL(t, `UPDATE graph_node SET stale = true WHERE id = $1::uuid`, nodeA)
	insertTenant(t, "00000000-0000-4000-8000-000000000030", "ops")
	insertService(t, "00000000-0000-4000-8000-0000000000aa", "00000000-0000-4000-8000-000000000030", "old")
	insertServiceNode(t, "00000000-0000-4000-8000-0000000000ab", "00000000-0000-4000-8000-0000000000aa", "00000000-0000-4000-8000-000000000030", "old")
	execSQL(t, `UPDATE service SET deleted_at = now() WHERE id = $1::uuid`, svcB)
	execSQL(t, `UPDATE tenant SET deleted_at = now() WHERE id = $1::uuid`, "00000000-0000-4000-8000-000000000030")
	rec := request(handler, http.MethodGet, "/api/v1/graph?tenant_id="+shopID, "")
	var body graphBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, node := range body.Nodes {
		if node.ID == nodeB || node.ID == "00000000-0000-4000-8000-0000000000ab" {
			t.Fatalf("удалённый узел остался %s", node.ID)
		}
	}
	checkout := findJSONNode(t, body, nodeA)
	if !checkout.Stale {
		t.Fatal("stale не отдан")
	}
	if len(body.Edges) != 0 {
		t.Fatalf("рёбра удалённой цели %+v", body.Edges)
	}
	list := request(handler, http.MethodGet, "/api/v1/services/"+svcB+"/integrations", "")
	assertError(t, list, http.StatusNotFound, "SERVICE_NOT_FOUND")
	resetGraph(t)
	seedPair(t)
	execSQL(t, `
		UPDATE integration
		SET description_ru = 'вызов оформления', method = 'POST', endpoint = '/pay',
		    target_alias = 'pay-api', peer_confirmed = true, api_style = 'graphql',
		    contract_kind = 'openapi', contract_ref = 'paths./pay.post',
		    code_path = 'api/pay.go', code_start = 10, code_end = 20
		WHERE id = $1::uuid
	`, httpEdge)
	pair := request(handler, http.MethodGet, "/api/v1/graph/pairs/"+nodeA+"/"+nodeB+"/integrations", "")
	if pair.Code != http.StatusOK {
		t.Fatalf("пара %d %s", pair.Code, pair.Body.String())
	}
	var pairBody struct {
		UIState string `json:"ui_state"`
		Items   []struct {
			ID            string  `json:"id"`
			Method        string  `json:"method"`
			Endpoint      string  `json:"endpoint"`
			DescriptionRU string  `json:"description_ru"`
			APIStyle      *string `json:"api_style"`
			ContractKind  *string `json:"contract_kind"`
			ContractRef   *string `json:"contract_ref"`
			CodePath      *string `json:"code_path"`
			CodeStart     *int    `json:"code_start"`
			CodeEnd       *int    `json:"code_end"`
			TargetAlias   string  `json:"target_alias"`
			PeerConfirmed bool    `json:"peer_confirmed"`
			UIState       string  `json:"ui_state"`
		} `json:"items"`
	}
	if err := json.Unmarshal(pair.Body.Bytes(), &pairBody); err != nil {
		t.Fatal(err)
	}
	if pairBody.UIState != "confirmed" || len(pairBody.Items) != 4 {
		t.Fatalf("пара %+v", pairBody)
	}
	item := pairBody.Items[0]
	if item.ID != httpEdge || item.Method != "POST" || item.Endpoint != "/pay" || item.DescriptionRU != "вызов оформления" || item.TargetAlias != "pay-api" || !item.PeerConfirmed || item.UIState != "confirmed" {
		t.Fatalf("интеграция %+v", item)
	}
	if item.APIStyle == nil || *item.APIStyle != "graphql" || item.ContractKind == nil || *item.ContractKind != "openapi" || item.ContractRef == nil || *item.ContractRef != "paths./pay.post" {
		t.Fatalf("контракт %+v", item)
	}
	if item.CodePath == nil || *item.CodePath != "api/pay.go" || item.CodeStart == nil || *item.CodeStart != 10 || item.CodeEnd == nil || *item.CodeEnd != 20 {
		t.Fatalf("код %+v", item)
	}
}

func TestDBDatabaseStubBroker(t *testing.T) {
	handler := newDBHandler(t)
	resetGraph(t)
	insertTenant(t, shopID, "shop")
	insertTenant(t, payID, "payments")
	insertService(t, svcA, shopID, "checkout")
	insertService(t, svcC, shopID, "inventory")
	insertService(t, svcD, payID, "reporter")
	insertServiceNode(t, nodeA, svcA, shopID, "checkout")
	execSQL(t, `
		INSERT INTO graph_node (id, kind, tenant_id, owner_service_id, label)
		VALUES ($1::uuid, 'database', $2::uuid, $3::uuid, 'checkout db')
	`, dbNode, shopID, svcA)
	execSQL(t, `
		INSERT INTO graph_node (id, kind, tenant_id, owner_service_id, label)
		VALUES ($1::uuid, 'broker', $2::uuid, $3::uuid, 'bus')
	`, "00000000-0000-4000-8000-0000000000a4", shopID, svcA)
	execSQL(t, `
		INSERT INTO graph_node (id, kind, label, stub_key, ambiguous)
		VALUES ($1::uuid, 'stub', 'неоднозначно', 'alias:ledger', true)
	`, stubNode)
	execSQL(t, `
		INSERT INTO graph_node_candidate (node_id, service_id) VALUES ($1::uuid, $2::uuid), ($1::uuid, $3::uuid)
	`, stubNode, svcD, svcC)
	insertLink(t, deadEdge, svcA, "", dbNode, "db", "high", true)
	execSQL(t, `
		INSERT INTO integration (
		  id, source_service_id, target_node_id, kind, sync_mode, confidence, direction, broker_protocol
		) VALUES ($1::uuid, $2::uuid, $3::uuid, 'broker', 'async', 'medium', 'out', 'kafka')
	`, httpEdge, svcA, stubNode)
	rec := request(handler, http.MethodGet, "/api/v1/graph?tenant_id="+shopID, "")
	var body graphBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	db := findJSONNode(t, body, dbNode)
	if db.ParentID == nil || *db.ParentID != nodeA || db.Foreign {
		t.Fatalf("бд %+v", db)
	}
	stub := findJSONNode(t, body, stubNode)
	if !stub.Foreign || !stub.Ambiguous || len(stub.Candidates) != 2 || stub.Candidates[0].ServiceID != svcC || stub.Candidates[1].ServiceID != svcD {
		t.Fatalf("stub %+v", stub)
	}
	if findJSONEdge(t, body, nodeA+":"+dbNode).Badge["db"] != 1 {
		t.Fatal("бейдж бд")
	}
	brokerEdge := findJSONEdge(t, body, nodeA+":"+stubNode)
	if brokerEdge.Badge["broker"] != 1 || brokerEdge.UIState != "assumed" || brokerEdge.Bidirectional {
		t.Fatalf("брокер %+v", brokerEdge)
	}
	impact := request(handler, http.MethodGet, "/api/v1/services/"+svcA+"/impact?depth=1", "")
	var walked impactBody
	if err := json.Unmarshal(impact.Body.Bytes(), &walked); err != nil {
		t.Fatal(err)
	}
	var sawStub bool
	for _, item := range walked.Items {
		if item.StubKey != nil && *item.StubKey == "alias:ledger" && item.ServiceID == nil && item.Distance == 1 {
			sawStub = true
		}
	}
	if !sawStub || walked.Truncated {
		t.Fatalf("impact %+v", walked)
	}
}

func seedPair(t *testing.T) {
	t.Helper()
	insertTenant(t, shopID, "shop")
	insertTenant(t, payID, "payments")
	insertService(t, svcA, shopID, "checkout")
	insertService(t, svcB, payID, "billing")
	insertServiceNode(t, nodeA, svcA, shopID, "checkout")
	insertServiceNode(t, nodeB, svcB, payID, "billing")
	insertLink(t, httpEdge, svcA, svcB, nodeB, "http", "high", true)
	insertLink(t, grpcEdge, svcA, svcB, nodeB, "grpc", "high", true)
	insertLink(t, httpBack, svcB, svcA, nodeA, "http", "high", true)
	insertLink(t, grpcBack, svcB, svcA, nodeA, "grpc", "high", true)
}

func insertTenant(t *testing.T, id, name string) {
	t.Helper()
	execSQL(t, `INSERT INTO tenant (id, org_id, name) VALUES ($1::uuid, $2::uuid, $3)`, id, orgID, name)
}

func insertService(t *testing.T, id, tenant, name string) {
	t.Helper()
	execSQL(t, `
		INSERT INTO service (id, tenant_id, name, repo_url)
		VALUES ($1::uuid, $2::uuid, $3, $4)
	`, id, tenant, name, "https://github.com/example/"+name)
}

func insertServiceNode(t *testing.T, id, service, tenant, label string) {
	t.Helper()
	execSQL(t, `
		INSERT INTO graph_node (id, kind, service_id, tenant_id, label)
		VALUES ($1::uuid, 'service', $2::uuid, $3::uuid, $4)
	`, id, service, tenant, label)
}

func insertLink(t *testing.T, id, source, targetService, targetNode, kind, confidence string, active bool) {
	t.Helper()
	var serviceArg, nodeArg any
	if targetService != "" {
		serviceArg = targetService
	}
	if targetNode != "" {
		nodeArg = targetNode
	}
	execSQL(t, `
		INSERT INTO integration (
		  id, source_service_id, target_service_id, target_node_id, kind, sync_mode, confidence, direction, active
		) VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::integration_kind, 'sync', $6::confidence_level, 'out', $7)
	`, id, source, serviceArg, nodeArg, kind, confidence, active)
}

func newDBHandler(t *testing.T) http.Handler {
	t.Helper()
	requireGraph(t)
	svc := graph.NewService(graph.NewRepo(coreDSN), 3)
	return httpx.New(httpx.Deps{
		Mount: func(mux *http.ServeMux) {
			graph.Mount(mux, svc)
		},
	})
}

func requireGraph(t *testing.T) {
	t.Helper()
	if os.Getenv("DAAS_TEST_DATABASE_URL") == "" {
		t.Fatal("DAAS_TEST_DATABASE_URL не задан: нужен PostgreSQL 16")
	}
	if coreDSN == "" {
		t.Fatal("база для тестов не поднята")
	}
}

func resetGraph(t *testing.T) {
	t.Helper()
	execSQL(t, `DELETE FROM integration`)
	execSQL(t, `DELETE FROM graph_node_candidate`)
	execSQL(t, `DELETE FROM graph_node`)
	execSQL(t, `DELETE FROM service`)
	execSQL(t, `DELETE FROM tenant`)
}

func execSQL(t *testing.T, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, coreDSN)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, query, args...); err != nil {
		t.Fatal(redactTest(err))
	}
}

func bootCore(adminDSN string) (string, func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	defer func() { _ = admin.Close(ctx) }()
	var serverVersion string
	if err := admin.QueryRow(ctx, "SHOW server_version").Scan(&serverVersion); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if !strings.HasPrefix(serverVersion, "16.") {
		return "", nil, fmt.Errorf("нужен PostgreSQL 16, сейчас %s", serverVersion)
	}
	if err := ensureRole(ctx, admin, "daas_core", true); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if err := ensureRole(ctx, admin, "daas_analyzer", false); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if err := ensureRole(ctx, admin, "daas_migrator", true); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	dbName := fmt.Sprintf("daas_graph_%d", time.Now().UnixNano())
	ident := pgx.Identifier{dbName}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident+" OWNER daas_migrator"); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	cleanup := func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer dropCancel()
		dropAdmin, err := pgx.Connect(dropCtx, adminDSN)
		if err != nil {
			return
		}
		defer func() { _ = dropAdmin.Close(dropCtx) }()
		_, _ = dropAdmin.Exec(dropCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		_, _ = dropAdmin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident)
	}
	migDSN := roleDSN(adminDSN, "daas_migrator", dbName)
	if _, err := postgres.Migrate(ctx, migDSN); err != nil {
		cleanup()
		return "", nil, err
	}
	return roleDSN(adminDSN, "daas_core", dbName), cleanup, nil
}

func ensureRole(ctx context.Context, admin *pgx.Conn, name string, login bool) error {
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, name).Scan(&exists); err != nil {
		return err
	}
	ident := pgx.Identifier{name}.Sanitize()
	var query string
	switch {
	case exists && login:
		query = fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	case exists:
		return nil
	case login:
		query = fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	default:
		query = "CREATE ROLE " + ident
	}
	return execRole(ctx, admin, query, login, ident)
}

func execRole(ctx context.Context, admin *pgx.Conn, query string, login bool, ident string) error {
	alter := fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		_, err = admin.Exec(ctx, query)
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42710" {
			if !login {
				return nil
			}
			_, err = admin.Exec(ctx, alter)
			if err == nil {
				return nil
			}
		}
		if errors.As(err, &pgErr) && (pgErr.Code == "XX000" || pgErr.Code == "40001" || pgErr.Code == "40P01") {
			time.Sleep(time.Duration(25*(attempt+1)) * time.Millisecond)
			continue
		}
		return err
	}
	return err
}

func roleDSN(adminDSN, role, dbName string) string {
	parsed, err := url.Parse(adminDSN)
	if err != nil {
		return ""
	}
	parsed.User = url.UserPassword(role, testRolePassword)
	parsed.Path = "/" + dbName
	q := parsed.Query()
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "disable")
	}
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func redactTest(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	msg = strings.ReplaceAll(msg, coreDSN, "redacted-dsn")
	msg = strings.ReplaceAll(msg, testRolePassword, "redacted")
	return msg
}

func redactDSN(dsn string, err error) error {
	msg := err.Error()
	parsed, parseErr := url.Parse(dsn)
	if parseErr == nil && parsed.User != nil {
		if password, ok := parsed.User.Password(); ok && password != "" {
			msg = strings.ReplaceAll(msg, password, "redacted")
		}
	}
	msg = strings.ReplaceAll(msg, testRolePassword, "redacted")
	return errors.New(msg)
}
