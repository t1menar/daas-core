package identity

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

type handler struct {
	svc UseCase
}

type tenantDTO struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	DeployTokenSet bool   `json:"deploy_token_set"`
}

type createDTO struct {
	Name        string `json:"name"`
	DeployToken string `json:"deploy_token"`
}

type tenantListDTO struct {
	Items []tenantDTO `json:"items"`
}

type patchDTO struct {
	Name             *string `json:"name"`
	DeployToken      *string `json:"deploy_token"`
	ClearDeployToken *bool   `json:"clear_deploy_token"`
}

type credentialDTO struct {
	Token *string `json:"token"`
}

// Mount регистрирует список, создание, чтение, правку, удаление и внутренний git-credential.
func Mount(mux *http.ServeMux, svc UseCase) {
	h := &handler{svc: svc}
	mux.HandleFunc("GET /api/v1/tenants", h.list)
	mux.HandleFunc("POST /api/v1/tenants", h.create)
	mux.HandleFunc("GET /api/v1/tenants/{tenantId}", h.get)
	mux.HandleFunc("PATCH /api/v1/ops/tenants/{tenantId}", h.patch)
	mux.HandleFunc("DELETE /api/v1/ops/tenants/{tenantId}", h.remove)
	mux.HandleFunc("GET /internal/tenants/{tenantId}/git-credential", h.credential)
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListTenants(r.Context())
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	out := make([]tenantDTO, 0, len(items))
	for _, item := range items {
		out = append(out, toDTO(item))
	}
	writeJSON(w, http.StatusOK, tenantListDTO{Items: out})
}

func (h *handler) create(w http.ResponseWriter, r *http.Request) {
	var body createDTO
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Некорректный запрос", nil)
		return
	}
	tenant, err := h.svc.CreateTenant(r.Context(), body.Name, body.DeployToken)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toDTO(tenant))
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	tenant, err := h.svc.GetTenant(r.Context(), id)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(tenant))
}

func (h *handler) patch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body patchDTO
	if r.Body != nil {
		err := json.NewDecoder(r.Body).Decode(&body)
		if err != nil && !errors.Is(err, io.EOF) {
			httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Некорректный запрос", nil)
			return
		}
	}
	patch := TenantPatch{Name: body.Name, DeployToken: body.DeployToken}
	if body.ClearDeployToken != nil {
		patch.ClearToken = *body.ClearDeployToken
	}
	tenant, err := h.svc.PatchTenant(r.Context(), id, patch)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(tenant))
}

func (h *handler) remove(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := h.svc.DeleteTenant(r.Context(), id); err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) credential(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	token, err := h.svc.GitCredential(r.Context(), id)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, credentialDTO{Token: token})
}

func toDTO(tenant Tenant) tenantDTO {
	return tenantDTO{ID: tenant.ID.String(), Name: tenant.Name, DeployTokenSet: tenant.DeployTokenSet}
}

func pathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("tenantId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле tenantId заполнено неверно", map[string]any{"field": "tenantId"})
		return uuid.UUID{}, false
	}
	return id, true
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
