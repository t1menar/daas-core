package catalog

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

type createBody struct {
	Name         string     `json:"name"`
	RepoURL      string     `json:"repo_url"`
	RepoPath     string     `json:"repo_path"`
	TargetBranch string     `json:"target_branch"`
	Team         string     `json:"team"`
	Description  string     `json:"description"`
	Aliases      []string   `json:"aliases"`
	LogGroups    []logBody  `json:"log_groups"`
	Links        []linkBody `json:"links"`
	KeyEnv       []envBody  `json:"key_env"`
}

type logBody struct {
	System      string `json:"system"`
	Selector    string `json:"selector"`
	Description string `json:"description"`
}

type linkBody struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Kind  string `json:"kind"`
}

type envBody struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type acceptedDTO struct {
	ServiceID          string `json:"service_id"`
	JobID              string `json:"job_id"`
	TargetBranch       string `json:"target_branch"`
	TargetBranchSource string `json:"target_branch_source"`
	Status             string `json:"status"`
}

type serviceDTO struct {
	ID                 string  `json:"id"`
	TenantID           string  `json:"tenant_id"`
	Name               string  `json:"name"`
	RepoURL            string  `json:"repo_url"`
	RepoPath           string  `json:"repo_path"`
	TargetBranch       string  `json:"target_branch"`
	TargetBranchSource string  `json:"target_branch_source"`
	Staleness          string  `json:"staleness"`
	LastDocumentedSHA  *string `json:"last_documented_sha"`
	LatestJobStatus    *string `json:"latest_job_status"`
}

type pageDTO struct {
	Items []serviceDTO `json:"items"`
	Next  *string      `json:"next_cursor"`
}

// Mount регистрирует список сервисов, создание и удаление.
func Mount(mux *http.ServeMux, svc UseCase) {
	h := &handler{svc: svc}
	mux.HandleFunc("GET /api/v1/tenants/{tenantId}/services", h.list)
	mux.HandleFunc("POST /api/v1/tenants/{tenantId}/services", h.create)
	mux.HandleFunc("DELETE /api/v1/ops/services/{serviceId}", h.remove)
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := pathUUID(w, r, "tenantId")
	if !ok {
		return
	}
	limit, cursor, ok := listQuery(w, r)
	if !ok {
		return
	}
	page, err := h.svc.ListServices(r.Context(), tenantID, limit, cursor)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	items := make([]serviceDTO, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, toServiceDTO(item))
	}
	var next *string
	if page.NextCursor != nil {
		value := page.NextCursor.String()
		next = &value
	}
	writeJSON(w, http.StatusOK, pageDTO{Items: items, Next: next})
}

func (h *handler) create(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := pathUUID(w, r, "tenantId")
	if !ok {
		return
	}
	var body createBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Некорректный запрос", nil)
		return
	}
	accepted, err := h.svc.CreateService(r.Context(), toInput(tenantID, body, httpx.TraceID(r.Context())))
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, acceptedDTO{
		ServiceID:          accepted.ServiceID.String(),
		JobID:              accepted.JobID.String(),
		TargetBranch:       accepted.TargetBranch,
		TargetBranchSource: accepted.TargetBranchSource,
		Status:             accepted.Status,
	})
}

func (h *handler) remove(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	if err := h.svc.DeleteService(r.Context(), id); err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func listQuery(w http.ResponseWriter, r *http.Request) (int, *uuid.UUID, bool) {
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		number, err := strconv.Atoi(raw)
		if err != nil || number < 1 || number > 100 {
			httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле limit заполнено неверно", map[string]any{"field": "limit"})
			return 0, nil, false
		}
		limit = number
	}
	rawCursor := r.URL.Query().Get("cursor")
	if rawCursor == "" {
		return limit, nil, true
	}
	cursor, err := uuid.Parse(rawCursor)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле cursor заполнено неверно", map[string]any{"field": "cursor"})
		return 0, nil, false
	}
	return limit, &cursor, true
}

func toInput(tenantID uuid.UUID, body createBody, traceID string) CreateInput {
	groups := make([]LogGroup, 0, len(body.LogGroups))
	for _, item := range body.LogGroups {
		groups = append(groups, LogGroup{System: item.System, Selector: item.Selector, Description: item.Description})
	}
	links := make([]Link, 0, len(body.Links))
	for _, item := range body.Links {
		links = append(links, Link{Title: item.Title, URL: item.URL, Kind: item.Kind})
	}
	envs := make([]KeyEnv, 0, len(body.KeyEnv))
	for _, item := range body.KeyEnv {
		envs = append(envs, KeyEnv{Name: item.Name, Description: item.Description})
	}
	return CreateInput{
		TenantID:     tenantID,
		Name:         body.Name,
		RepoURL:      body.RepoURL,
		RepoPath:     body.RepoPath,
		TargetBranch: body.TargetBranch,
		Team:         body.Team,
		Description:  body.Description,
		Aliases:      body.Aliases,
		LogGroups:    groups,
		Links:        links,
		KeyEnv:       envs,
		TraceID:      traceID,
	}
}

func toServiceDTO(item Service) serviceDTO {
	return serviceDTO{
		ID:                 item.ID.String(),
		TenantID:           item.TenantID.String(),
		Name:               item.Name,
		RepoURL:            item.RepoURL,
		RepoPath:           item.RepoPath,
		TargetBranch:       item.TargetBranch,
		TargetBranchSource: item.TargetBranchSource,
		Staleness:          item.Staleness,
		LastDocumentedSHA:  item.LastDocumentedSHA,
		LatestJobStatus:    item.LatestJobStatus,
	}
}

func pathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле "+name+" заполнено неверно", map[string]any{"field": name})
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
