package identity

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const defaultOrgID = "00000000-0000-4000-8000-000000000001"

var errStore = errors.New("postgres")

// Repo работает с PostgreSQL ролью daas_core.
type Repo struct {
	dsn string
}

// NewRepo сохраняет DSN. Подключение открывается на вызов.
func NewRepo(dsn string) *Repo {
	return &Repo{dsn: dsn}
}

// Insert создаёт тенанта в организации default.
func (r *Repo) Insert(ctx context.Context, id uuid.UUID, name string, ciphertext *string, version *int) (Tenant, error) {
	if (ciphertext == nil) != (version == nil) {
		return Tenant{}, errStore
	}
	conn, err := r.connect(ctx)
	if err != nil {
		return Tenant{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var idText, storedName string
	var set bool
	err = conn.QueryRow(ctx, `
		INSERT INTO tenant (id, org_id, name, deploy_token_ciphertext, deploy_token_key_version)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)
		RETURNING id::text, name, deploy_token_ciphertext IS NOT NULL
	`, id.String(), defaultOrgID, name, ciphertext, version).Scan(&idText, &storedName, &set)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Tenant{}, ErrConflict
		}
		return Tenant{}, errStore
	}
	parsed, err := uuid.Parse(idText)
	if err != nil {
		return Tenant{}, errStore
	}
	return Tenant{ID: parsed, Name: storedName, DeployTokenSet: set}, nil
}

// Get читает тенанта без ciphertext.
func (r *Repo) Get(ctx context.Context, id uuid.UUID) (Tenant, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return Tenant{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var idText, name string
	var set bool
	err = conn.QueryRow(ctx, `
		SELECT id::text, name, deploy_token_ciphertext IS NOT NULL
		FROM tenant
		WHERE id = $1::uuid AND deleted_at IS NULL
	`, id.String()).Scan(&idText, &name, &set)
	if errors.Is(err, pgx.ErrNoRows) {
		return Tenant{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, errStore
	}
	parsed, err := uuid.Parse(idText)
	if err != nil {
		return Tenant{}, errStore
	}
	return Tenant{ID: parsed, Name: name, DeployTokenSet: set}, nil
}

// List читает живых тенантов по имени, затем по id. Ciphertext в выборку не входит.
func (r *Repo) List(ctx context.Context) ([]Tenant, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `
		SELECT id::text, name, deploy_token_ciphertext IS NOT NULL
		FROM tenant
		WHERE deleted_at IS NULL
		ORDER BY name ASC, id ASC
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	items := make([]Tenant, 0)
	for rows.Next() {
		tenant, err := scanTenant(rows)
		if err != nil {
			return nil, errStore
		}
		items = append(items, tenant)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return items, nil
}

// Update меняет имя и, если write задан, колонки токена. Оба nil в write стирают секрет.
func (r *Repo) Update(ctx context.Context, id uuid.UUID, name *string, write *TokenWrite) (Tenant, error) {
	var ciphertext *string
	var version *int
	if write != nil {
		ciphertext = write.Ciphertext
		version = write.Version
		if (ciphertext == nil) != (version == nil) {
			return Tenant{}, errStore
		}
	}
	conn, err := r.connect(ctx)
	if err != nil {
		return Tenant{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var nameArg any
	if name != nil {
		nameArg = *name
	}
	var ctArg any
	var verArg any
	if ciphertext != nil {
		ctArg = *ciphertext
	}
	if version != nil {
		verArg = *version
	}
	tenant, err := scanTenant(conn.QueryRow(ctx, `
		UPDATE tenant
		SET name = COALESCE($2::text, name),
		    deploy_token_ciphertext = CASE WHEN $3 THEN $4::text ELSE deploy_token_ciphertext END,
		    deploy_token_key_version = CASE WHEN $3 THEN $5::integer ELSE deploy_token_key_version END
		WHERE id = $1::uuid AND deleted_at IS NULL
		RETURNING id::text, name, deploy_token_ciphertext IS NOT NULL
	`, id.String(), nameArg, write != nil, ctArg, verArg))
	if errors.Is(err, pgx.ErrNoRows) {
		return Tenant{}, ErrNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Tenant{}, ErrConflict
		}
		return Tenant{}, errStore
	}
	return tenant, nil
}

// Delete помечает тенант и его сервисы удалёнными в одной транзакции.
// Для каждого внешнего источника, у которого сервис был целью, ставится job.resolve.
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
	var marker int
	err = tx.QueryRow(ctx, `
		SELECT 1 FROM tenant WHERE id = $1::uuid AND deleted_at IS NULL FOR UPDATE
	`, id.String()).Scan(&marker)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return errStore
	}
	serviceIDs, err := scanTexts(ctx, tx, `
		SELECT id::text FROM service
		WHERE tenant_id = $1::uuid AND deleted_at IS NULL
		FOR UPDATE
	`, id.String())
	if err != nil {
		return err
	}
	sources := map[string]string{}
	for _, serviceID := range serviceIDs {
		pairs, err := scanPairs(ctx, tx, `
			SELECT s.id::text, s.tenant_id::text
			FROM integration i
			JOIN service s ON s.id = i.source_service_id
			WHERE i.target_service_id = $1::uuid
			  AND s.deleted_at IS NULL
			  AND s.tenant_id <> $2::uuid
		`, serviceID, id.String())
		if err != nil {
			return err
		}
		for sourceID, tenantID := range pairs {
			sources[sourceID] = tenantID
		}
	}
	for _, serviceID := range serviceIDs {
		if err := deleteService(ctx, tx, serviceID); err != nil {
			return err
		}
	}
	for sourceID, tenantID := range sources {
		if err := enqueueResolve(ctx, tx, sourceID, tenantID, traceID); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tenant SET deleted_at = now()
		WHERE id = $1::uuid AND deleted_at IS NULL
	`, id.String())
	if err != nil || tag.RowsAffected() != 1 {
		return errStore
	}
	if err := tx.Commit(ctx); err != nil {
		return errStore
	}
	return nil
}

func deleteService(ctx context.Context, tx pgx.Tx, serviceID string) error {
	steps := []struct {
		query string
		args  []any
	}{
		{`DELETE FROM service_alias WHERE service_id = $1::uuid`, []any{serviceID}},
		{`DELETE FROM graph_node WHERE kind = 'service' AND service_id = $1::uuid`, []any{serviceID}},
		{`UPDATE integration SET target_service_id = NULL WHERE target_service_id = $1::uuid`, []any{serviceID}},
		{`DELETE FROM doc_section WHERE service_id = $1::uuid`, []any{serviceID}},
		{`UPDATE service SET deleted_at = now() WHERE id = $1::uuid AND deleted_at IS NULL`, []any{serviceID}},
	}
	for _, step := range steps {
		if _, err := tx.Exec(ctx, step.query, step.args...); err != nil {
			return errStore
		}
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
		return errStore
	}
	payload, err := json.Marshal(map[string]any{
		"job_id":     jobID.String(),
		"service_id": sourceID,
		"attempt":    1,
		"trace_id":   traceID,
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

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTenant(row rowScanner) (Tenant, error) {
	var idText, name string
	var set bool
	if err := row.Scan(&idText, &name, &set); err != nil {
		return Tenant{}, err
	}
	parsed, err := uuid.Parse(idText)
	if err != nil {
		return Tenant{}, errStore
	}
	return Tenant{ID: parsed, Name: name, DeployTokenSet: set}, nil
}

func scanTexts(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, errStore
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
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

// WithToken блокирует строку. Если fn вернул ошибку, ciphertext не меняется.
func (r *Repo) WithToken(ctx context.Context, id uuid.UUID, fn func(*TokenRow) error) error {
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
	var ciphertext *string
	var version *int32
	err = tx.QueryRow(ctx, `
		SELECT deploy_token_ciphertext, deploy_token_key_version
		FROM tenant
		WHERE id = $1::uuid AND deleted_at IS NULL
		FOR UPDATE
	`, id.String()).Scan(&ciphertext, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return errStore
	}
	row := &TokenRow{Ciphertext: ciphertext, KeyVersion: versionFromDB(version)}
	if err := fn(row); err != nil {
		return err
	}
	if !row.Changed {
		return tx.Commit(ctx)
	}
	if row.Ciphertext == nil || row.KeyVersion == nil {
		return errStore
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tenant
		SET deploy_token_ciphertext = $2, deploy_token_key_version = $3
		WHERE id = $1::uuid AND deleted_at IS NULL
	`, id.String(), *row.Ciphertext, *row.KeyVersion)
	if err != nil || tag.RowsAffected() != 1 {
		return errStore
	}
	return tx.Commit(ctx)
}

func (r *Repo) connect(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, r.dsn)
	if err != nil {
		return nil, errStore
	}
	return conn, nil
}

func versionFromDB(version *int32) *int {
	if version == nil {
		return nil
	}
	out := int(*version)
	return &out
}
