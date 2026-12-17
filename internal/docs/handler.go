package docs

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

type handler struct {
	svc UseCase
}

type headDTO struct {
	Slug       string  `json:"slug"`
	Title      string  `json:"title"`
	ParentSlug *string `json:"parent_slug"`
	Position   int     `json:"position"`
}

type refDTO struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

type sectionDTO struct {
	Slug       string   `json:"slug"`
	Title      string   `json:"title"`
	ParentSlug *string  `json:"parent_slug"`
	Position   int      `json:"position"`
	BodyMD     string   `json:"body_md"`
	BodyHash   string   `json:"body_hash"`
	CommitSHA  *string  `json:"commit_sha"`
	SourceRefs []refDTO `json:"source_refs"`
}

type versionDTO struct {
	ID        string  `json:"id"`
	Slug      string  `json:"slug"`
	Title     string  `json:"title"`
	BodyMD    string  `json:"body_md"`
	CommitSHA *string `json:"commit_sha"`
	Source    string  `json:"source"`
	CreatedAt string  `json:"created_at"`
}

type headPage struct {
	Items []headDTO `json:"items"`
}

type versionPage struct {
	Items []versionDTO `json:"items"`
}

// Mount регистрирует оглавление, тело раздела и список версий.
func Mount(mux *http.ServeMux, svc UseCase) {
	h := &handler{svc: svc}
	mux.HandleFunc("GET /api/v1/services/{serviceId}/sections", h.list)
	mux.HandleFunc("GET /api/v1/services/{serviceId}/sections/{slug}", h.get)
	mux.HandleFunc("GET /api/v1/services/{serviceId}/sections/{slug}/versions", h.versions)
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	serviceID, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	items, err := h.svc.ListSections(r.Context(), serviceID)
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	out := make([]headDTO, 0, len(items))
	for _, item := range items {
		out = append(out, headDTO{
			Slug:       item.Slug,
			Title:      item.Title,
			ParentSlug: item.ParentSlug,
			Position:   item.Position,
		})
	}
	writeJSON(w, http.StatusOK, headPage{Items: out})
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	serviceID, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	section, err := h.svc.GetSection(r.Context(), serviceID, r.PathValue("slug"))
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	refs := make([]refDTO, 0, len(section.SourceRefs))
	for _, ref := range section.SourceRefs {
		refs = append(refs, refDTO{Path: ref.Path, StartLine: ref.StartLine, EndLine: ref.EndLine})
	}
	writeJSON(w, http.StatusOK, sectionDTO{
		Slug:       section.Slug,
		Title:      section.Title,
		ParentSlug: section.ParentSlug,
		Position:   section.Position,
		BodyMD:     section.BodyMD,
		BodyHash:   section.BodyHash,
		CommitSHA:  section.CommitSHA,
		SourceRefs: refs,
	})
}

func (h *handler) versions(w http.ResponseWriter, r *http.Request) {
	serviceID, ok := pathUUID(w, r, "serviceId")
	if !ok {
		return
	}
	items, err := h.svc.ListVersions(r.Context(), serviceID, r.PathValue("slug"))
	if err != nil {
		httpx.WriteDomain(w, err)
		return
	}
	out := make([]versionDTO, 0, len(items))
	for _, item := range items {
		out = append(out, versionDTO{
			ID:        item.ID.String(),
			Slug:      item.Slug,
			Title:     item.Title,
			BodyMD:    item.BodyMD,
			CommitSHA: item.CommitSHA,
			Source:    item.Source,
			CreatedAt: item.CreatedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	writeJSON(w, http.StatusOK, versionPage{Items: out})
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
