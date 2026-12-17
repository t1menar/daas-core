package resolver

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

type handler struct {
	svc *Service
}

type linkBody struct {
	ServiceID string `json:"service_id"`
}

type linkDTO struct {
	Linked int `json:"linked"`
}

type stubListDTO struct {
	Items []stubDTO `json:"items"`
}

type stubDTO struct {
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

// Mount регистрирует список заглушек и ручную связку.
func Mount(mux *http.ServeMux, svc *Service) {
	h := &handler{svc: svc}
	mux.HandleFunc("GET /api/v1/ops/stubs", h.list)
	mux.HandleFunc("POST /api/v1/ops/stubs/{nodeId}/link", h.link)
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.List(r.Context())
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stubListDTO{Items: toStubDTOs(items)})
}

func (h *handler) link(w http.ResponseWriter, r *http.Request) {
	nodeID, err := uuid.Parse(r.PathValue("nodeId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле nodeId заполнено неверно", map[string]any{"field": "nodeId"})
		return
	}
	var body linkBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Некорректный запрос", nil)
		return
	}
	serviceID, err := uuid.Parse(body.ServiceID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле service_id заполнено неверно", map[string]any{"field": "service_id"})
		return
	}
	linked, err := h.svc.Link(r.Context(), nodeID, serviceID)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, linkDTO{Linked: linked})
}

func toStubDTOs(items []StubView) []stubDTO {
	out := make([]stubDTO, 0, len(items))
	for _, item := range items {
		candidates := make([]candidateDTO, 0, len(item.Candidates))
		for _, candidate := range item.Candidates {
			candidates = append(candidates, candidateDTO{
				ServiceID:   candidate.ServiceID.String(),
				ServiceName: candidate.ServiceName,
				TenantID:    candidate.TenantID.String(),
				TenantName:  candidate.TenantName,
			})
		}
		key := item.StubKey
		out = append(out, stubDTO{
			ID: item.ID.String(), Kind: "stub", Label: item.Label, StubKey: &key,
			Foreign: false, Stale: item.Stale, Ambiguous: item.Ambiguous, Candidates: candidates,
		})
	}
	return out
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
