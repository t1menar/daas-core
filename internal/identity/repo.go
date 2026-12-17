package identity

import (
	"context"
	"errors"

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
