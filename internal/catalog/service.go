package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

const maxBranchLen = 250

var (
	// ErrTenantNotFound значит, что тенанта нет или он удалён.
	ErrTenantNotFound = errors.New("тенант не найден")
	// ErrServiceNotFound значит, что сервиса нет или он удалён.
	ErrServiceNotFound = errors.New("сервис не найден")
	// ErrNameConflict значит, что имя уже занято в этом тенанте.
	ErrNameConflict = errors.New("имя занято")
	// ErrAliasConflict значит, что алиас уже занят в этом тенанте.
	ErrAliasConflict = errors.New("алиас занят")
	// ErrEnvTaken значит, что имя env уже записано строкой auto.
	ErrEnvTaken = errors.New("имя env занято auto")
)

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	aliasRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	repoRE   = regexp.MustCompile(`^(https://[^\s]+|file:///demo/[A-Za-z0-9._/-]+)$`)
	branchRE = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	linkRE   = regexp.MustCompile(`^https?://`)
	keyRE    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

var logSystems = map[string]struct{}{
	"logback": {},
	"loki":    {},
	"elk":     {},
	"manual":  {},
}

var linkKinds = map[string]struct{}{
	"swagger": {},
	"grafana": {},
	"kibana":  {},
	"readme":  {},
	"repo":    {},
	"other":   {},
}

// Store пишет каталог. Сценарий проверки URL сюда не входит.
type Store interface {
	Create(ctx context.Context, rec Record) error
	List(ctx context.Context, tenantID uuid.UUID, limit int, cursor *uuid.UUID) (Page, error)
	Delete(ctx context.Context, id uuid.UUID, traceID string) error
	Passport(ctx context.Context, id uuid.UUID) (Passport, error)
	Patch(ctx context.Context, id uuid.UUID, patch Patch) (Passport, error)
}

// UseCase это операции каталога, которые вызывает HTTP.
type UseCase interface {
	CreateService(ctx context.Context, in CreateInput) (Accepted, error)
	ListServices(ctx context.Context, tenantID uuid.UUID, limit int, cursor *uuid.UUID) (Page, error)
	DeleteService(ctx context.Context, id uuid.UUID) error
	Passport(ctx context.Context, id uuid.UUID) (Passport, error)
	PatchService(ctx context.Context, id uuid.UUID, in PatchInput) (Passport, error)
}

// Catalog создаёт сервис, ставит init и отдаёт страницу списка.
type Catalog struct {
	store Store
}

// NewService собирает use case. store обязателен.
func NewService(store Store) *Catalog {
	return &Catalog{store: store}
}

// CreateService проверяет URL, алиасы и ветку, затем пишет сервис, ручные поля, job и outbox.
func (s *Catalog) CreateService(ctx context.Context, in CreateInput) (Accepted, error) {
	rec, err := buildRecord(in)
	if err != nil {
		return Accepted{}, err
	}
	if err := s.store.Create(ctx, rec); err != nil {
		return Accepted{}, mapErr(err)
	}
	return Accepted{
		ServiceID:          rec.ID,
		JobID:              rec.Job.ID,
		TargetBranch:       rec.TargetBranch,
		TargetBranchSource: rec.TargetBranchSource,
		Status:             rec.Job.Status,
	}, nil
}

// ListServices отдаёт живые сервисы тенанта по id по возрастанию, не больше 100 за раз.
func (s *Catalog) ListServices(ctx context.Context, tenantID uuid.UUID, limit int, cursor *uuid.UUID) (Page, error) {
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 100 {
		return Page{}, invalid("limit")
	}
	page, err := s.store.List(ctx, tenantID, limit, cursor)
	if err != nil {
		return Page{}, mapErr(err)
	}
	if page.Items == nil {
		page.Items = []Service{}
	}
	return page, nil
}

// DeleteService помечает сервис удалённым. Повторный вызов возвращает SERVICE_NOT_FOUND.
func (s *Catalog) DeleteService(ctx context.Context, id uuid.UUID) error {
	trace := strings.TrimSpace(httpx.TraceID(ctx))
	if trace == "" {
		trace = uuid.NewString()
	}
	return mapErr(s.store.Delete(ctx, id, trace))
}

// Passport собирает сервис, стек, базы, брокеры и обе source ссылок, логов и env.
func (s *Catalog) Passport(ctx context.Context, id uuid.UUID) (Passport, error) {
	item, err := s.store.Passport(ctx, id)
	if err != nil {
		return Passport{}, mapErr(err)
	}
	return normalizePassport(item), nil
}

// PatchService меняет только переданные ручные поля и не ставит job.
func (s *Catalog) PatchService(ctx context.Context, id uuid.UUID, in PatchInput) (Passport, error) {
	patch, err := buildPatch(in)
	if err != nil {
		return Passport{}, err
	}
	item, err := s.store.Patch(ctx, id, patch)
	if err != nil {
		return Passport{}, mapErr(err)
	}
	return normalizePassport(item), nil
}

func buildRecord(in CreateInput) (Record, error) {
	if !nameRE.MatchString(in.Name) {
		return Record{}, invalid("name")
	}
	if !repoRE.MatchString(in.RepoURL) || strings.Contains(in.RepoURL, "..") {
		return Record{}, invalid("repo_url")
	}
	if strings.Contains(in.RepoPath, "..") || strings.HasPrefix(in.RepoPath, "./") {
		return Record{}, invalid("repo_path")
	}
	branch, source, err := branchOf(in.TargetBranch)
	if err != nil {
		return Record{}, err
	}
	aliases, err := cleanAliases(in.Name, in.Aliases)
	if err != nil {
		return Record{}, err
	}
	groups, err := manualLogs(in.LogGroups)
	if err != nil {
		return Record{}, err
	}
	links, err := manualLinks(in.Links)
	if err != nil {
		return Record{}, err
	}
	envs, err := manualEnv(in.KeyEnv)
	if err != nil {
		return Record{}, err
	}
	trace := strings.TrimSpace(in.TraceID)
	if trace == "" {
		trace = uuid.NewString()
	}
	serviceID := uuid.New()
	jobID := uuid.New()
	broker, err := json.Marshal(struct {
		JobID     string `json:"job_id"`
		ServiceID string `json:"service_id"`
		TenantID  string `json:"tenant_id"`
		Kind      string `json:"kind"`
		Attempt   int    `json:"attempt"`
		TraceID   string `json:"trace_id"`
	}{
		JobID:     jobID.String(),
		ServiceID: serviceID.String(),
		TenantID:  in.TenantID.String(),
		Kind:      KindInit,
		Attempt:   1,
		TraceID:   trace,
	})
	if err != nil {
		return Record{}, httpx.NewError("INTERNAL", "", nil)
	}
	sse, err := json.Marshal(struct {
		JobID string `json:"job_id"`
		Kind  string `json:"kind"`
	}{
		JobID: jobID.String(),
		Kind:  KindInit,
	})
	if err != nil {
		return Record{}, httpx.NewError("INTERNAL", "", nil)
	}
	return Record{
		ID:                 serviceID,
		TenantID:           in.TenantID,
		Name:               in.Name,
		Team:               in.Team,
		Description:        in.Description,
		RepoURL:            in.RepoURL,
		RepoPath:           in.RepoPath,
		TargetBranch:       branch,
		TargetBranchSource: source,
		Aliases:            aliases,
		LogGroups:          groups,
		Links:              links,
		KeyEnv:             envs,
		Job: Job{
			ID:      jobID,
			Kind:    KindInit,
			Status:  StatusQueued,
			Attempt: 1,
		},
		Broker: Outbox{
			Exchange:   "daas.jobs",
			RoutingKey: "job.init",
			State:      "pending",
			Payload:    broker,
		},
		SSE: Outbox{
			SSEEvent: "job.queued",
			State:    "published",
			Payload:  sse,
		},
	}, nil
}

func branchOf(raw string) (string, string, error) {
	if raw == "" {
		return "", BranchDefault, nil
	}
	if utf8.RuneCountInString(raw) > maxBranchLen || strings.Contains(raw, "..") || !branchRE.MatchString(raw) {
		return "", "", invalid("target_branch")
	}
	return raw, BranchExplicit, nil
}

func cleanAliases(name string, in []string) ([]string, error) {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, alias := range in {
		if !aliasRE.MatchString(alias) {
			return nil, invalid("aliases")
		}
		if alias == name {
			continue
		}
		if _, ok := seen[alias]; ok {
			continue
		}
		seen[alias] = struct{}{}
		out = append(out, alias)
	}
	return out, nil
}

func manualLogs(in []LogGroup) ([]LogGroup, error) {
	seen := map[string]struct{}{}
	out := make([]LogGroup, 0, len(in))
	for _, item := range in {
		if _, ok := logSystems[item.System]; !ok || strings.TrimSpace(item.Selector) == "" {
			return nil, invalid("log_groups")
		}
		key := item.System + "\x00" + item.Selector
		if _, ok := seen[key]; ok {
			return nil, invalid("log_groups")
		}
		seen[key] = struct{}{}
		item.Source = OriginManual
		out = append(out, item)
	}
	return out, nil
}

func manualLinks(in []Link) ([]Link, error) {
	seen := map[string]struct{}{}
	out := make([]Link, 0, len(in))
	for _, item := range in {
		if _, ok := linkKinds[item.Kind]; !ok || !linkRE.MatchString(item.URL) {
			return nil, invalid("links")
		}
		if _, ok := seen[item.URL]; ok {
			return nil, invalid("links")
		}
		seen[item.URL] = struct{}{}
		item.Source = OriginManual
		out = append(out, item)
	}
	return out, nil
}

func manualEnv(in []KeyEnv) ([]KeyEnv, error) {
	seen := map[string]struct{}{}
	out := make([]KeyEnv, 0, len(in))
	for _, item := range in {
		if !keyRE.MatchString(item.Name) {
			return nil, invalid("key_env")
		}
		if _, ok := seen[item.Name]; ok {
			return nil, invalid("key_env")
		}
		seen[item.Name] = struct{}{}
		item.Source = OriginManual
		out = append(out, item)
	}
	return out, nil
}

func invalid(field string) error {
	return httpx.NewError("VALIDATION_ERROR", "Поле "+field+" заполнено неверно", map[string]any{"field": field})
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrTenantNotFound):
		return httpx.NewError("TENANT_NOT_FOUND", "Тенант не найден", nil)
	case errors.Is(err, ErrServiceNotFound):
		return httpx.NewError("SERVICE_NOT_FOUND", "Сервис не найден", nil)
	case errors.Is(err, ErrNameConflict):
		return httpx.NewError("CONFLICT", "Имя уже занято", nil)
	case errors.Is(err, ErrAliasConflict):
		return httpx.NewError("CONFLICT", "Алиас уже занят", map[string]any{"field": "aliases"})
	case errors.Is(err, ErrEnvTaken):
		return invalid("key_env")
	default:
		return httpx.NewError("INTERNAL", "", nil)
	}
}
