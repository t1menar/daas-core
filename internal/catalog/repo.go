package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var errStore = errors.New("postgres")

// Repo работает с PostgreSQL ролью daas_core.
type Repo struct {
	dsn string
}

// NewRepo сохраняет DSN. Подключение открывается на вызов.
func NewRepo(dsn string) *Repo {
	return &Repo{dsn: dsn}
}

// Create в одной транзакции пишет сервис, ручные строки, job init, брокер job.init и SSE job.queued.
func (r *Repo) Create(ctx context.Context, rec Record) error {
	conn, err := r.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return errStore
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Блокировка тенанта сериализует проверку алиаса и вставку в этом тенанте.
	var marker int
	err = tx.QueryRow(ctx, `
		SELECT 1 FROM tenant WHERE id = $1::uuid AND deleted_at IS NULL FOR UPDATE
	`, rec.TenantID.String()).Scan(&marker)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTenantNotFound
	}
	if err != nil {
		return errStore
	}
	if err := nameTaken(ctx, tx, rec.TenantID, rec.Name); err != nil {
		return err
	}
	if err := aliasTaken(ctx, tx, rec.TenantID, rec.Aliases); err != nil {
		return err
	}
	if err := insertService(ctx, tx, rec); err != nil {
		return err
	}
	if err := insertManual(ctx, tx, rec); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, $3::job_kind, $4::job_status, $5)
	`, rec.Job.ID.String(), rec.ID.String(), rec.Job.Kind, rec.Job.Status, rec.Job.Attempt); err != nil {
		return errStore
	}
	if err := insertOutbox(ctx, tx, rec.Job.ID, rec.TenantID, rec.ID, rec.Broker); err != nil {
		return err
	}
	if err := insertOutbox(ctx, tx, rec.Job.ID, rec.TenantID, rec.ID, rec.SSE); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return errStore
	}
	return nil
}

// List читает живые сервисы тенанта по id по возрастанию.
func (r *Repo) List(ctx context.Context, tenantID uuid.UUID, limit int, cursor *uuid.UUID) (Page, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return Page{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var marker int
	err = conn.QueryRow(ctx, `
		SELECT 1 FROM tenant WHERE id = $1::uuid AND deleted_at IS NULL
	`, tenantID.String()).Scan(&marker)
	if errors.Is(err, pgx.ErrNoRows) {
		return Page{}, ErrTenantNotFound
	}
	if err != nil {
		return Page{}, errStore
	}
	var cursorArg any
	if cursor != nil {
		cursorArg = cursor.String()
	}
	rows, err := conn.Query(ctx, `
		SELECT s.id::text, s.tenant_id::text, s.name, s.repo_url, s.repo_path,
		       s.target_branch, s.target_branch_source::text, s.staleness::text,
		       s.last_documented_sha,
		       (
		         SELECT j.status::text FROM job j
		         WHERE j.service_id = s.id
		         ORDER BY j.created_at DESC, j.id DESC
		         LIMIT 1
		       )
		FROM service s
		WHERE s.tenant_id = $1::uuid
		  AND s.deleted_at IS NULL
		  AND ($2::uuid IS NULL OR s.id > $2::uuid)
		ORDER BY s.id ASC
		LIMIT $3
	`, tenantID.String(), cursorArg, limit+1)
	if err != nil {
		return Page{}, errStore
	}
	defer rows.Close()
	items := make([]Service, 0)
	for rows.Next() {
		item, err := scanService(rows)
		if err != nil {
			return Page{}, errStore
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return Page{}, errStore
	}
	page := Page{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[len(page.Items)-1].ID
		page.NextCursor = &last
	}
	return page, nil
}

// Delete помечает сервис удалённым, снимает алиас и узел и ставит job.resolve источникам.
// Строки doc_section остаются до удаления тенанта.
func (r *Repo) Delete(ctx context.Context, id uuid.UUID, traceID string) error {
	if strings.TrimSpace(traceID) == "" {
		traceID = uuid.NewString()
	}
	conn, err := r.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return errStore
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tenantText string
	err = tx.QueryRow(ctx, `
		SELECT tenant_id::text FROM service
		WHERE id = $1::uuid AND deleted_at IS NULL
		FOR UPDATE
	`, id.String()).Scan(&tenantText)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrServiceNotFound
	}
	if err != nil {
		return errStore
	}
	sources, err := scanPairs(ctx, tx, `
		SELECT s.id::text, s.tenant_id::text
		FROM integration i
		JOIN service s ON s.id = i.source_service_id
		WHERE i.target_service_id = $1::uuid
		  AND s.deleted_at IS NULL
		  AND s.id <> $1::uuid
	`, id.String())
	if err != nil {
		return err
	}
	steps := []string{
		`DELETE FROM service_alias WHERE service_id = $1::uuid`,
		`UPDATE integration SET target_service_id = NULL WHERE target_service_id = $1::uuid`,
		`DELETE FROM graph_node WHERE kind = 'service' AND service_id = $1::uuid`,
		`UPDATE service SET deleted_at = now() WHERE id = $1::uuid AND deleted_at IS NULL`,
	}
	for _, query := range steps {
		if _, err := tx.Exec(ctx, query, id.String()); err != nil {
			return errStore
		}
	}
	for sourceID, sourceTenant := range sources {
		if err := enqueueResolve(ctx, tx, sourceID, sourceTenant, traceID); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return errStore
	}
	return nil
}

func nameTaken(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, name string) error {
	var marker int
	err := tx.QueryRow(ctx, `
		SELECT 1 FROM service
		WHERE tenant_id = $1::uuid AND deleted_at IS NULL AND name = $2
	`, tenantID.String(), name).Scan(&marker)
	if err == nil {
		return ErrNameConflict
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return errStore
	}
	err = tx.QueryRow(ctx, `
		SELECT 1 FROM service_alias WHERE tenant_id = $1::uuid AND alias = $2
	`, tenantID.String(), name).Scan(&marker)
	if err == nil {
		return ErrNameConflict
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return errStore
	}
	return nil
}

func aliasTaken(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, aliases []string) error {
	for _, alias := range aliases {
		var marker int
		err := tx.QueryRow(ctx, `
			SELECT 1 FROM service
			WHERE tenant_id = $1::uuid AND deleted_at IS NULL AND name = $2
		`, tenantID.String(), alias).Scan(&marker)
		if err == nil {
			return ErrAliasConflict
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return errStore
		}
		err = tx.QueryRow(ctx, `
			SELECT 1 FROM service_alias WHERE tenant_id = $1::uuid AND alias = $2
		`, tenantID.String(), alias).Scan(&marker)
		if err == nil {
			return ErrAliasConflict
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return errStore
		}
	}
	return nil
}

func insertService(ctx context.Context, tx pgx.Tx, rec Record) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO service (
			id, tenant_id, name, team, description, repo_url, repo_path,
			target_branch, target_branch_source
		) VALUES (
			$1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9::branch_source
		)
	`, rec.ID.String(), rec.TenantID.String(), rec.Name, rec.Team, rec.Description,
		rec.RepoURL, rec.RepoPath, rec.TargetBranch, rec.TargetBranchSource)
	if err != nil {
		return mapWrite(err)
	}
	for _, alias := range rec.Aliases {
		if _, err := tx.Exec(ctx, `
			INSERT INTO service_alias (service_id, tenant_id, alias)
			VALUES ($1::uuid, $2::uuid, $3)
		`, rec.ID.String(), rec.TenantID.String(), alias); err != nil {
			return mapWrite(err)
		}
	}
	return nil
}

func insertManual(ctx context.Context, tx pgx.Tx, rec Record) error {
	for _, item := range rec.LogGroups {
		if _, err := tx.Exec(ctx, `
			INSERT INTO service_log_group (service_id, source, system, selector, description)
			VALUES ($1::uuid, $2::link_source, $3::log_system, $4, $5)
		`, rec.ID.String(), item.Source, item.System, item.Selector, item.Description); err != nil {
			return errStore
		}
	}
	for _, item := range rec.Links {
		if _, err := tx.Exec(ctx, `
			INSERT INTO service_link (service_id, source, kind, title, url)
			VALUES ($1::uuid, $2::link_source, $3::link_kind, $4, $5)
		`, rec.ID.String(), item.Source, item.Kind, item.Title, item.URL); err != nil {
			return errStore
		}
	}
	for _, item := range rec.KeyEnv {
		if _, err := tx.Exec(ctx, `
			INSERT INTO service_key_env (service_id, source, name, description)
			VALUES ($1::uuid, $2::link_source, $3, $4)
		`, rec.ID.String(), item.Source, item.Name, item.Description); err != nil {
			return errStore
		}
	}
	return nil
}

func insertOutbox(ctx context.Context, tx pgx.Tx, jobID, tenantID, serviceID uuid.UUID, row Outbox) error {
	var exchange any
	var routing any
	var event any
	if row.Exchange != "" {
		exchange = row.Exchange
	}
	if row.RoutingKey != "" {
		routing = row.RoutingKey
	}
	if row.SSEEvent != "" {
		event = row.SSEEvent
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO outbox (
			exchange, routing_key, sse_event, aggregate_type, aggregate_id,
			payload, tenant_id, service_id, state
		) VALUES (
			$1, $2, $3, 'job', $4::uuid, $5::jsonb, $6::uuid, $7::uuid, $8::outbox_state
		)
	`, exchange, routing, event, jobID.String(), string(row.Payload), tenantID.String(), serviceID.String(), row.State); err != nil {
		return errStore
	}
	return nil
}

func enqueueResolve(ctx context.Context, tx pgx.Tx, sourceID, tenantID, traceID string) error {
	tag, err := tx.Exec(ctx, `
		UPDATE job
		SET rerun_requested = true
		WHERE service_id = $1::uuid
		  AND kind = 'resolve'
		  AND status IN ('queued', 'running', 'waiting_llm')
	`, sourceID)
	if err != nil {
		return errStore
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	jobID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'queued', 1)
	`, jobID.String(), sourceID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "job_one_active_kind" {
			_, err = tx.Exec(ctx, `
				UPDATE job
				SET rerun_requested = true
				WHERE service_id = $1::uuid
				  AND kind = 'resolve'
				  AND status IN ('queued', 'running', 'waiting_llm')
			`, sourceID)
			if err != nil {
				return errStore
			}
			return nil
		}
		return errStore
	}
	payload, err := json.Marshal(struct {
		JobID     string `json:"job_id"`
		ServiceID string `json:"service_id"`
		Attempt   int    `json:"attempt"`
		TraceID   string `json:"trace_id"`
	}{
		JobID:     jobID.String(),
		ServiceID: sourceID,
		Attempt:   1,
		TraceID:   traceID,
	})
	if err != nil {
		return errStore
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO outbox (
			exchange, routing_key, aggregate_type, aggregate_id, payload, tenant_id, service_id
		) VALUES (
			'daas.jobs', 'job.resolve', 'job', $1::uuid, $2::jsonb, $3::uuid, $4::uuid
		)
	`, jobID.String(), payload, tenantID, sourceID); err != nil {
		return errStore
	}
	return nil
}

func mapWrite(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "service_name_active_uidx":
			return ErrNameConflict
		case "service_alias_tenant_unique", "service_alias_pkey":
			return ErrAliasConflict
		}
	}
	return errStore
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanService(row rowScanner) (Service, error) {
	var idText, tenantText, name, repoURL, repoPath, branch, source, stale string
	var sha, status *string
	if err := row.Scan(
		&idText, &tenantText, &name, &repoURL, &repoPath, &branch, &source, &stale, &sha, &status,
	); err != nil {
		return Service{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return Service{}, err
	}
	tenant, err := uuid.Parse(tenantText)
	if err != nil {
		return Service{}, err
	}
	return Service{
		ID:                 id,
		TenantID:           tenant,
		Name:               name,
		RepoURL:            repoURL,
		RepoPath:           repoPath,
		TargetBranch:       branch,
		TargetBranchSource: source,
		Staleness:          stale,
		LastDocumentedSHA:  sha,
		LatestJobStatus:    status,
	}, nil
}

func scanPairs(ctx context.Context, tx pgx.Tx, query string, args ...any) (map[string]string, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var left, right string
		if err := rows.Scan(&left, &right); err != nil {
			return nil, errStore
		}
		out[left] = right
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func (r *Repo) connect(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, r.dsn)
	if err != nil {
		return nil, errStore
	}
	return conn, nil
}
