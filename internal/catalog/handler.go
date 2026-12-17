package catalog

import (
	"encoding/json"
	"errors"
	"io"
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

type patchBody struct {
	Team         *string     `json:"team"`
	Description  *string     `json:"description"`
	Aliases      *[]string   `json:"aliases"`
	TargetBranch *string     `json:"target_branch"`
	LogGroups    *[]logBody  `json:"log_groups"`
	Links        *[]linkBody `json:"links"`
	KeyEnv       *[]envBody  `json:"key_env"`
}

type stackDTO struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type databaseDTO struct {
	Engine      string `json:"engine"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type brokerDTO struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type logOut struct {
	System      string `json:"system"`
	Selector    string `json:"selector"`
	Description string `json:"description"`
	Source      string `json:"source"`
}

type envOut struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
}

type linkOut struct {
	Title  string `json:"title"`
	URL    string `json:"url"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

type passportDTO struct {
	ServiceID          string        `json:"service_id"`
	Name               string        `json:"name"`
	Aliases            []string      `json:"aliases"`
	TenantID           string        `json:"tenant_id"`
	TenantName         string        `json:"tenant_name"`
	Team               string        `json:"team"`
	Description        string        `json:"description"`
	Stack              []stackDTO    `json:"stack"`
	RepoURL            string        `json:"repo_url"`
	TargetBranch       string        `json:"target_branch"`
	TargetBranchSource string        `json:"target_branch_source"`
	RepoPath           string        `json:"repo_path"`
	Databases          []databaseDTO `json:"databases"`
	Brokers            []brokerDTO   `json:"brokers"`
	LogGroups          []logOut      `json:"log_groups"`
	KeyEnv             []envOut      `json:"key_env"`
	Links              []linkOut     `json:"links"`
	Staleness          string        `json:"staleness"`
	StalenessReason    *string       `json:"staleness_reason"`
	LastDocumentedSHA  *string       `json:"last_documented_sha"`
}

// Mount регистрирует список сервисов, создание, паспорт, правку и удаление.
func Mount(mux *http.ServeMux, svc UseCase) {
	h := &handler{svc: svc}
	mux.HandleFunc("GET /api/v1/tenants/{tenantId}/services", h.list)
	mux.HandleFunc("POST /api/v1/tenants/{tenantId}/services", h.create)
	mux.HandleFunc("GET /api/v1/services/{serviceId}/passport", h.passport)
	mux.HandleFunc("PATCH /api/v1/ops/services/{serviceId}", h.patch)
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

func (h *handler) passport(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	item, err := h.svc.Passport(r.Context(), id)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toPassportDTO(item))
}

func (h *handler) patch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	body, ok := decodePatch(w, r)
	if !ok {
		return
	}
	item, err := h.svc.PatchService(r.Context(), id, toPatchInput(body))
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toPassportDTO(item))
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

func decodePatch(w http.ResponseWriter, r *http.Request) (patchBody, bool) {
	var body patchBody
	if r.Body == nil {
		return body, true
	}
	err := json.NewDecoder(r.Body).Decode(&body)
	if err != nil && !errors.Is(err, io.EOF) {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Некорректный запрос", nil)
		return patchBody{}, false
	}
	return body, true
}

func toPatchInput(body patchBody) PatchInput {
	in := PatchInput{
		Team:         body.Team,
		Description:  body.Description,
		Aliases:      body.Aliases,
		TargetBranch: body.TargetBranch,
	}
	if body.LogGroups != nil {
		groups := make([]LogGroup, 0, len(*body.LogGroups))
		for _, item := range *body.LogGroups {
			groups = append(groups, LogGroup{System: item.System, Selector: item.Selector, Description: item.Description})
		}
		in.LogGroups = &groups
	}
	if body.Links != nil {
		links := make([]Link, 0, len(*body.Links))
		for _, item := range *body.Links {
			links = append(links, Link{Title: item.Title, URL: item.URL, Kind: item.Kind})
		}
		in.Links = &links
	}
	if body.KeyEnv != nil {
		envs := make([]KeyEnv, 0, len(*body.KeyEnv))
		for _, item := range *body.KeyEnv {
			envs = append(envs, KeyEnv{Name: item.Name, Description: item.Description})
		}
		in.KeyEnv = &envs
	}
	return in
}

func toPassportDTO(item Passport) passportDTO {
	return passportDTO{
		ServiceID:          item.ServiceID.String(),
		Name:               item.Name,
		Aliases:            nonNil(item.Aliases),
		TenantID:           item.TenantID.String(),
		TenantName:         item.TenantName,
		Team:               item.Team,
		Description:        item.Description,
		Stack:              stackOut(item.Stack),
		RepoURL:            item.RepoURL,
		TargetBranch:       item.TargetBranch,
		TargetBranchSource: item.TargetBranchSource,
		RepoPath:           item.RepoPath,
		Databases:          databaseOut(item.Databases),
		Brokers:            brokerOut(item.Brokers),
		LogGroups:          logOutOf(item.LogGroups),
		KeyEnv:             envOutOf(item.KeyEnv),
		Links:              linkOutOf(item.Links),
		Staleness:          item.Staleness,
		StalenessReason:    item.StalenessReason,
		LastDocumentedSHA:  item.LastDocumentedSHA,
	}
}

func nonNil(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

func stackOut(items []StackItem) []stackDTO {
	out := make([]stackDTO, 0, len(items))
	for _, item := range items {
		out = append(out, stackDTO{Name: item.Name, Version: item.Version})
	}
	return out
}

func databaseOut(items []Database) []databaseDTO {
	out := make([]databaseDTO, 0, len(items))
	for _, item := range items {
		out = append(out, databaseDTO{Engine: item.Engine, Name: item.Name, Description: item.Description})
	}
	return out
}

func brokerOut(items []Broker) []brokerDTO {
	out := make([]brokerDTO, 0, len(items))
	for _, item := range items {
		out = append(out, brokerDTO{Kind: item.Kind, Name: item.Name, Description: item.Description})
	}
	return out
}

func logOutOf(items []LogGroup) []logOut {
	out := make([]logOut, 0, len(items))
	for _, item := range items {
		out = append(out, logOut{System: item.System, Selector: item.Selector, Description: item.Description, Source: item.Source})
	}
	return out
}

func envOutOf(items []KeyEnv) []envOut {
	out := make([]envOut, 0, len(items))
	for _, item := range items {
		out = append(out, envOut{Name: item.Name, Description: item.Description, Source: item.Source})
	}
	return out
}

func linkOutOf(items []Link) []linkOut {
	out := make([]linkOut, 0, len(items))
	for _, item := range items {
		out = append(out, linkOut{Title: item.Title, URL: item.URL, Kind: item.Kind, Source: item.Source})
	}
	return out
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
