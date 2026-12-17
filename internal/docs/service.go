package docs

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"sort"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

// ErrServiceNotFound значит, что сервиса нет, он удалён или его тенант удалён.
var ErrServiceNotFound = errors.New("сервис не найден")

// ErrSectionNotFound значит, что slug в этом сервисе нет.
var ErrSectionNotFound = errors.New("раздел не найден")

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)

// Store читает строки. Порядок и коды HTTP сюда не входят.
type Store interface {
	List(ctx context.Context, serviceID uuid.UUID) (uuid.UUID, []Head, error)
	Get(ctx context.Context, serviceID uuid.UUID, slug string) (uuid.UUID, Section, error)
	Versions(ctx context.Context, serviceID uuid.UUID, slug string) (uuid.UUID, []Version, error)
}

// UseCase это чтение разделов, которое вызывает HTTP.
type UseCase interface {
	ListSections(ctx context.Context, serviceID uuid.UUID) ([]Head, error)
	GetSection(ctx context.Context, serviceID uuid.UUID, slug string) (Section, error)
	ListVersions(ctx context.Context, serviceID uuid.UUID, slug string) ([]Version, error)
}

// Docs читает оглавление, текущее тело и историю версий.
type Docs struct {
	store Store
}

// NewService собирает use case. store обязателен.
func NewService(store Store) *Docs {
	return &Docs{store: store}
}

// ListSections отдаёт оглавление живого сервиса по position, затем по slug.
func (s *Docs) ListSections(ctx context.Context, serviceID uuid.UUID) ([]Head, error) {
	tenantID, items, err := s.store.List(ctx, serviceID)
	if err != nil {
		return nil, fail(ctx, serviceID, "", err)
	}
	items = orderHeads(items)
	logRead(ctx, "sections", tenantID, serviceID, "", len(items))
	return items, nil
}

// GetSection отдаёт текущее тело раздела. История версий его не подменяет.
func (s *Docs) GetSection(ctx context.Context, serviceID uuid.UUID, slug string) (Section, error) {
	if err := validSlug(slug); err != nil {
		return Section{}, err
	}
	tenantID, section, err := s.store.Get(ctx, serviceID, slug)
	if err != nil {
		return Section{}, fail(ctx, serviceID, slug, err)
	}
	section.SourceRefs = orderRefs(section.SourceRefs)
	logRead(ctx, "section", tenantID, serviceID, slug, -1)
	return section, nil
}

// ListVersions отдаёт снимки раздела от новых к старым.
// При равном created_at выше id, который больше как UUID.
func (s *Docs) ListVersions(ctx context.Context, serviceID uuid.UUID, slug string) ([]Version, error) {
	if err := validSlug(slug); err != nil {
		return nil, err
	}
	tenantID, items, err := s.store.Versions(ctx, serviceID, slug)
	if err != nil {
		return nil, fail(ctx, serviceID, slug, err)
	}
	items = orderVersions(items)
	logRead(ctx, "section_versions", tenantID, serviceID, slug, len(items))
	return items, nil
}

func validSlug(slug string) error {
	if !slugRE.MatchString(slug) {
		return httpx.NewError("VALIDATION_ERROR", "Поле slug заполнено неверно", map[string]any{"field": "slug"})
	}
	return nil
}

func orderHeads(items []Head) []Head {
	if items == nil {
		return []Head{}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Position != items[j].Position {
			return items[i].Position < items[j].Position
		}
		return items[i].Slug < items[j].Slug
	})
	return items
}

func orderRefs(items []SourceRef) []SourceRef {
	if items == nil {
		return []SourceRef{}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Path != items[j].Path {
			return items[i].Path < items[j].Path
		}
		if items[i].StartLine != items[j].StartLine {
			return items[i].StartLine < items[j].StartLine
		}
		return items[i].EndLine < items[j].EndLine
	})
	return items
}

func orderVersions(items []Version) []Version {
	if items == nil {
		return []Version{}
	}
	for i := range items {
		items[i].CreatedAt = items[i].CreatedAt.UTC()
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return bytes.Compare(items[i].ID[:], items[j].ID[:]) > 0
	})
	return items
}

func logRead(ctx context.Context, msg string, tenantID, serviceID uuid.UUID, slug string, count int) {
	attrs := []any{
		"trace_id", httpx.TraceID(ctx),
		"tenant_id", tenantID.String(),
		"service_id", serviceID.String(),
	}
	if slug != "" {
		attrs = append(attrs, "slug", slug)
	}
	if count >= 0 {
		attrs = append(attrs, "count", count)
	}
	slog.Info(msg, attrs...)
}

func fail(ctx context.Context, serviceID uuid.UUID, slug string, err error) error {
	mapped := mapErr(err)
	attrs := []any{
		"trace_id", httpx.TraceID(ctx),
		"service_id", serviceID.String(),
		"code", codeOf(mapped),
	}
	if slug != "" {
		attrs = append(attrs, "slug", slug)
	}
	slog.Warn("section", attrs...)
	return mapped
}

func codeOf(err error) string {
	var domain *httpx.Error
	if errors.As(err, &domain) && domain != nil && domain.Code != "" {
		return domain.Code
	}
	return "INTERNAL"
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrServiceNotFound):
		return httpx.NewError("SERVICE_NOT_FOUND", "Сервис не найден", nil)
	case errors.Is(err, ErrSectionNotFound):
		return httpx.NewError("SECTION_NOT_FOUND", "Раздел не найден", nil)
	default:
		var domain *httpx.Error
		if errors.As(err, &domain) && domain != nil {
			return domain
		}
		return httpx.NewError("INTERNAL", "", nil)
	}
}
