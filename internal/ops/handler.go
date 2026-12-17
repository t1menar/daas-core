package ops

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

type handler struct {
	svc *Jobs
}

type jobDTO struct {
	ID                  string          `json:"id"`
	ServiceID           string          `json:"service_id"`
	Kind                string          `json:"kind"`
	Status              string          `json:"status"`
	BaseSHA             *string         `json:"base_sha"`
	HeadSHA             *string         `json:"head_sha"`
	Attempt             int             `json:"attempt"`
	ForceFullReanalysis bool            `json:"force_full_reanalysis"`
	ErrorCode           *string         `json:"error_code"`
	ErrorMessage        *string         `json:"error_message"`
	TokenUsage          int             `json:"token_usage"`
	DiagnoseReport      json.RawMessage `json:"diagnose_report"`
	Steps               []stepDTO       `json:"steps"`
}

type stepDTO struct {
	Code      string  `json:"step_code"`
	Status    string  `json:"status"`
	ErrorCode *string `json:"error_code"`
}

type jobListDTO struct {
	Items []jobDTO `json:"items"`
}

type acceptedDTO struct {
	ServiceID          string `json:"service_id"`
	JobID              string `json:"job_id"`
	TargetBranch       string `json:"target_branch"`
	TargetBranchSource string `json:"target_branch_source"`
	Status             string `json:"status"`
}

// Mount регистрирует список, карточку, retry, reanalyze, diagnose и cancel.
func Mount(mux *http.ServeMux, jobs *Jobs) {
	h := &handler{svc: jobs}
	mux.HandleFunc("GET /api/v1/ops/jobs", h.list)
	mux.HandleFunc("GET /api/v1/ops/jobs/{jobId}", h.get)
	mux.HandleFunc("POST /api/v1/ops/jobs/{jobId}/retry", h.retry)
	mux.HandleFunc("POST /api/v1/ops/jobs/{jobId}/reanalyze", h.reanalyzeJob)
	mux.HandleFunc("POST /api/v1/ops/services/{serviceId}/reanalyze", h.reanalyzeService)
	mux.HandleFunc("POST /api/v1/ops/jobs/{jobId}/diagnose", h.diagnose)
	mux.HandleFunc("POST /api/v1/ops/jobs/{jobId}/cancel", h.cancel)
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	filter, ok := listFilter(w, r)
	if !ok {
		return
	}
	items, err := h.svc.List(r.Context(), filter)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, jobListDTO{Items: toJobList(items)})
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "jobId")
	if !ok {
		return
	}
	job, err := h.svc.Get(r.Context(), id)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toJobDTO(job))
}

func (h *handler) retry(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "jobId")
	if !ok {
		return
	}
	job, err := h.svc.Retry(r.Context(), id, httpx.TraceID(r.Context()))
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toJobDTO(job))
}

func (h *handler) reanalyzeJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "jobId")
	if !ok {
		return
	}
	accepted, err := h.svc.ReanalyzeJob(r.Context(), id, httpx.TraceID(r.Context()))
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toAcceptedDTO(accepted))
}

func (h *handler) reanalyzeService(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	accepted, err := h.svc.ReanalyzeService(r.Context(), id, httpx.TraceID(r.Context()))
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toAcceptedDTO(accepted))
}

func (h *handler) diagnose(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "jobId")
	if !ok {
		return
	}
	accepted, err := h.svc.Diagnose(r.Context(), id, httpx.TraceID(r.Context()))
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toAcceptedDTO(accepted))
}

func (h *handler) cancel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "jobId")
	if !ok {
		return
	}
	job, err := h.svc.Cancel(r.Context(), id)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toJobDTO(job))
}

func listFilter(w http.ResponseWriter, r *http.Request) (Filter, bool) {
	var filter Filter
	if raw := r.URL.Query().Get("service_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Поле service_id заполнено неверно", map[string]any{"field": "service_id"})
			return Filter{}, false
		}
		filter.ServiceID = &id
	}
	filter.Status = r.URL.Query().Get("status")
	return filter, true
}

func toJobList(items []Job) []jobDTO {
	out := make([]jobDTO, 0, len(items))
	for _, item := range items {
		out = append(out, toJobDTO(item))
	}
	return out
}

func toJobDTO(job Job) jobDTO {
	steps := make([]stepDTO, 0, len(job.Steps))
	for _, step := range job.Steps {
		steps = append(steps, stepDTO{Code: step.Code, Status: step.Status, ErrorCode: step.ErrorCode})
	}
	return jobDTO{
		ID:                  job.ID.String(),
		ServiceID:           job.ServiceID.String(),
		Kind:                job.Kind,
		Status:              job.Status,
		BaseSHA:             job.BaseSHA,
		HeadSHA:             job.HeadSHA,
		Attempt:             job.Attempt,
		ForceFullReanalysis: job.ForceFullReanalysis,
		ErrorCode:           job.ErrorCode,
		ErrorMessage:        job.ErrorMessage,
		TokenUsage:          job.TokenUsage,
		DiagnoseReport:      reportOrNull(job.DiagnoseReport),
		Steps:               steps,
	}
}

func toAcceptedDTO(item Accepted) acceptedDTO {
	return acceptedDTO{
		ServiceID:          item.ServiceID.String(),
		JobID:              item.JobID.String(),
		TargetBranch:       item.TargetBranch,
		TargetBranchSource: item.TargetBranchSource,
		Status:             item.Status,
	}
}

func reportOrNull(raw []byte) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || raw[0] != '{' || !json.Valid(raw) {
		return json.RawMessage("null")
	}
	return json.RawMessage(append([]byte(nil), raw...))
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
