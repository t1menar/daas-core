package graph

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

type handler struct {
	svc UseCase
}

type viewDTO struct {
	Nodes []nodeDTO `json:"nodes"`
	Edges []edgeDTO `json:"edges"`
}

type nodeDTO struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Label      string         `json:"label"`
	ServiceID  *string        `json:"service_id"`
	TenantID   *string        `json:"tenant_id"`
	TenantName *string        `json:"tenant_name"`
	ParentID   *string        `json:"parent_id"`
	StubKey    *string        `json:"stub_key"`
	Foreign    bool           `json:"foreign"`
	Stale      bool           `json:"stale"`
	Ambiguous  bool           `json:"ambiguous"`
	Candidates []candidateDTO `json:"candidates"`
}

type candidateDTO struct {
	ServiceID   string `json:"service_id"`
	ServiceName string `json:"service_name"`
	TenantID    string `json:"tenant_id"`
	TenantName  string `json:"tenant_name"`
}

type edgeDTO struct {
	ID            string   `json:"id"`
	Source        string   `json:"source"`
	Target        string   `json:"target"`
	UIState       string   `json:"ui_state"`
	Bidirectional bool     `json:"bidirectional"`
	Badge         badgeDTO `json:"badge"`
}

type badgeDTO struct {
	HTTP   int `json:"http"`
	GRPC   int `json:"grpc"`
	Broker int `json:"broker"`
	DB     int `json:"db"`
}

type integrationDTO struct {
	ID             string  `json:"id"`
	Kind           string  `json:"kind"`
	BrokerProtocol *string `json:"broker_protocol"`
	APIStyle       *string `json:"api_style"`
	SyncMode       string  `json:"sync_mode"`
	Direction      string  `json:"direction"`
	Method         string  `json:"method"`
	Endpoint       string  `json:"endpoint"`
	DescriptionRU  string  `json:"description_ru"`
	ContractKind   *string `json:"contract_kind"`
	ContractRef    *string `json:"contract_ref"`
	CodePath       *string `json:"code_path"`
	CodeStart      *int    `json:"code_start"`
	CodeEnd        *int    `json:"code_end"`
	Confidence     string  `json:"confidence"`
	TargetAlias    string  `json:"target_alias"`
	UIState        string  `json:"ui_state"`
	PeerConfirmed  bool    `json:"peer_confirmed"`
}

type pairDTO struct {
	UIState string           `json:"ui_state"`
	Items   []integrationDTO `json:"items"`
}

type listDTO struct {
	Items []integrationDTO `json:"items"`
}

type impactDTO struct {
	OriginServiceID string          `json:"origin_service_id"`
	Depth           int             `json:"depth"`
	Truncated       bool            `json:"truncated"`
	Items           []impactItemDTO `json:"items"`
}

type impactItemDTO struct {
	ServiceID  *string `json:"service_id"`
	StubKey    *string `json:"stub_key"`
	Direction  string  `json:"direction"`
	Kind       string  `json:"kind"`
	Confidence string  `json:"confidence"`
	UIState    string  `json:"ui_state"`
	Distance   int     `json:"distance"`
}

// Mount регистрирует граф, интеграции пары и сервиса и impact.
func Mount(mux *http.ServeMux, svc UseCase) {
	h := &handler{svc: svc}
	mux.HandleFunc("GET /api/v1/graph", h.graph)
	mux.HandleFunc("GET /api/v1/graph/pairs/{sourceServiceId}/{targetNodeId}/integrations", h.pair)
	mux.HandleFunc("GET /api/v1/services/{serviceId}/integrations", h.integrations)
	mux.HandleFunc("GET /api/v1/services/{serviceId}/impact", h.impact)
}

func (h *handler) graph(w http.ResponseWriter, r *http.Request) {
	tenant, ok := tenantQuery(w, r)
	if !ok {
		return
	}
	view, err := h.svc.Graph(r.Context(), tenant)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toViewDTO(view))
}

func (h *handler) pair(w http.ResponseWriter, r *http.Request) {
	source, ok := pathUUID(w, r, "sourceServiceId")
	if !ok {
		return
	}
	target, ok := pathUUID(w, r, "targetNodeId")
	if !ok {
		return
	}
	pair, err := h.svc.Pair(r.Context(), source, target)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pairDTO{UIState: pair.UIState, Items: toIntegrationDTOs(pair.Items)})
}

func (h *handler) integrations(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	items, err := h.svc.Integrations(r.Context(), id)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listDTO{Items: toIntegrationDTOs(items)})
}

func (h *handler) impact(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	depth, ok := depthQuery(w, r)
	if !ok {
		return
	}
	result, err := h.svc.Impact(r.Context(), id, depth)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toImpactDTO(result))
}

func tenantQuery(w http.ResponseWriter, r *http.Request) (*uuid.UUID, bool) {
	raw := r.URL.Query().Get("tenant_id")
	if raw == "" {
		return nil, true
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле tenant_id заполнено неверно", map[string]any{"field": "tenant_id"})
		return nil, false
	}
	return &id, true
}

func depthQuery(w http.ResponseWriter, r *http.Request) (int, bool) {
	raw := r.URL.Query().Get("depth")
	if raw == "" {
		return 0, true
	}
	number, err := strconv.Atoi(raw)
	if err != nil || number < 1 || number > 5 {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле depth заполнено неверно", map[string]any{"field": "depth"})
		return 0, false
	}
	return number, true
}

func pathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле "+name+" заполнено неверно", map[string]any{"field": name})
		return uuid.UUID{}, false
	}
	return id, true
}

func toViewDTO(view View) viewDTO {
	nodes := make([]nodeDTO, 0, len(view.Nodes))
	for _, node := range view.Nodes {
		nodes = append(nodes, toNodeDTO(node))
	}
	edges := make([]edgeDTO, 0, len(view.Edges))
	for _, edge := range view.Edges {
		edges = append(edges, edgeDTO{
			ID: edge.ID, Source: edge.Source.String(), Target: edge.Target.String(),
			UIState: edge.UIState, Bidirectional: edge.Bidirectional,
			Badge: badgeDTO{HTTP: edge.Badge.HTTP, GRPC: edge.Badge.GRPC, Broker: edge.Badge.Broker, DB: edge.Badge.DB},
		})
	}
	return viewDTO{Nodes: nodes, Edges: edges}
}

func toNodeDTO(node Node) nodeDTO {
	candidates := make([]candidateDTO, 0, len(node.Candidates))
	for _, item := range node.Candidates {
		candidates = append(candidates, candidateDTO{
			ServiceID: item.ServiceID.String(), ServiceName: item.ServiceName,
			TenantID: item.TenantID.String(), TenantName: item.TenantName,
		})
	}
	return nodeDTO{
		ID: node.ID.String(), Kind: node.Kind, Label: node.Label,
		ServiceID: uuidText(node.ServiceID), TenantID: uuidText(node.TenantID),
		TenantName: nameText(node.TenantID, node.TenantName), ParentID: uuidText(node.ParentID),
		StubKey: textPtr(node.StubKey), Foreign: node.Foreign, Stale: node.Stale,
		Ambiguous: node.Ambiguous, Candidates: candidates,
	}
}

func toIntegrationDTOs(items []Integration) []integrationDTO {
	out := make([]integrationDTO, 0, len(items))
	for _, item := range items {
		out = append(out, integrationDTO{
			ID: item.ID.String(), Kind: item.Kind, BrokerProtocol: item.BrokerProtocol, APIStyle: item.APIStyle,
			SyncMode: item.SyncMode, Direction: item.Direction, Method: item.Method, Endpoint: item.Endpoint,
			DescriptionRU: item.DescriptionRU, ContractKind: item.ContractKind, ContractRef: item.ContractRef,
			CodePath: item.CodePath, CodeStart: item.CodeStart, CodeEnd: item.CodeEnd, Confidence: item.Confidence,
			TargetAlias: item.TargetAlias, UIState: item.UIState, PeerConfirmed: item.PeerConfirmed,
		})
	}
	return out
}

func toImpactDTO(result Impact) impactDTO {
	items := make([]impactItemDTO, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, impactItemDTO{
			ServiceID: uuidText(item.ServiceID), StubKey: textPtr(item.StubKey), Direction: item.Direction,
			Kind: item.Kind, Confidence: item.Confidence, UIState: item.UIState, Distance: item.Distance,
		})
	}
	return impactDTO{OriginServiceID: result.OriginServiceID.String(), Depth: result.Depth, Truncated: result.Truncated, Items: items}
}

func uuidText(id *uuid.UUID) *string {
	if id == nil {
		return nil
	}
	value := id.String()
	return &value
}

func nameText(tenantID *uuid.UUID, name string) *string {
	if tenantID == nil {
		return nil
	}
	return &name
}

func textPtr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(append(raw, '\n')); err != nil {
		slog.Error("json", "err", err.Error())
	}
}
