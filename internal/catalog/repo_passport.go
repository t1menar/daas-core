package catalog

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Passport читает живой сервис живого тенанта и связанные строки паспорта.
func (r *Repo) Passport(ctx context.Context, id uuid.UUID) (Passport, error) {
	return r.withPassport(ctx, func(tx pgx.Tx) (Passport, error) {
		if err := lockService(ctx, tx, id, false); err != nil {
			return Passport{}, err
		}
		return readPassport(ctx, tx, id)
	})
}

// Patch в одной транзакции меняет ручные поля и возвращает собранный паспорт.
// Job и outbox не создаются. Auto-строки не удаляются.
func (r *Repo) Patch(ctx context.Context, id uuid.UUID, patch Patch) (Passport, error) {
	return r.withPassport(ctx, func(tx pgx.Tx) (Passport, error) {
		var tenantText string
		err := tx.QueryRow(ctx, `
			SELECT tenant_id::text FROM service
			WHERE id = $1::uuid AND deleted_at IS NULL
		`, id.String()).Scan(&tenantText)
		if errors.Is(err, pgx.ErrNoRows) {
			return Passport{}, ErrServiceNotFound
		}
		if err != nil {
			return Passport{}, errStore
		}
		var marker int
		err = tx.QueryRow(ctx, `
			SELECT 1 FROM tenant
			WHERE id = $1::uuid AND deleted_at IS NULL
			FOR UPDATE
		`, tenantText).Scan(&marker)
		if errors.Is(err, pgx.ErrNoRows) {
			return Passport{}, ErrServiceNotFound
		}
		if err != nil {
			return Passport{}, errStore
		}
		if err := lockService(ctx, tx, id, true); err != nil {
			return Passport{}, err
		}
		current, err := readPassport(ctx, tx, id)
		if err != nil {
			return Passport{}, err
		}
		next, err := MergePatch(current, patch)
		if err != nil {
			return Passport{}, err
		}
		if err := writePassport(ctx, tx, next); err != nil {
			return Passport{}, err
		}
		return readPassport(ctx, tx, id)
	})
}

func (r *Repo) withPassport(ctx context.Context, fn func(pgx.Tx) (Passport, error)) (Passport, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return Passport{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return Passport{}, errStore
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out, err := fn(tx)
	if err != nil {
		return Passport{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Passport{}, errStore
	}
	return out, nil
}

func lockService(ctx context.Context, tx pgx.Tx, id uuid.UUID, update bool) error {
	query := `
		SELECT 1
		FROM service s
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.id = $1::uuid
		  AND s.deleted_at IS NULL
		  AND t.deleted_at IS NULL
		FOR SHARE OF s
	`
	if update {
		query = `
			SELECT 1
			FROM service s
			JOIN tenant t ON t.id = s.tenant_id
			WHERE s.id = $1::uuid
			  AND s.deleted_at IS NULL
			  AND t.deleted_at IS NULL
			FOR UPDATE OF s
		`
	}
	var marker int
	err := tx.QueryRow(ctx, query, id.String()).Scan(&marker)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrServiceNotFound
	}
	if err != nil {
		return errStore
	}
	return nil
}

func readPassport(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Passport, error) {
	var item Passport
	var idText, tenantText string
	err := tx.QueryRow(ctx, `
		SELECT s.id::text, s.tenant_id::text, t.name, s.name, s.team, s.description,
		       s.repo_url, s.repo_path, s.target_branch, s.target_branch_source::text,
		       s.staleness::text, s.staleness_reason, s.last_documented_sha
		FROM service s
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.id = $1::uuid
		  AND s.deleted_at IS NULL
		  AND t.deleted_at IS NULL
	`, id.String()).Scan(
		&idText, &tenantText, &item.TenantName, &item.Name, &item.Team, &item.Description,
		&item.RepoURL, &item.RepoPath, &item.TargetBranch, &item.TargetBranchSource,
		&item.Staleness, &item.StalenessReason, &item.LastDocumentedSHA,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Passport{}, ErrServiceNotFound
	}
	if err != nil {
		return Passport{}, errStore
	}
	item.ServiceID, err = uuid.Parse(idText)
	if err != nil {
		return Passport{}, errStore
	}
	item.TenantID, err = uuid.Parse(tenantText)
	if err != nil {
		return Passport{}, errStore
	}
	item.Aliases, err = queryStrings(ctx, tx, `
		SELECT alias FROM service_alias WHERE service_id = $1::uuid ORDER BY alias
	`, id)
	if err != nil {
		return Passport{}, err
	}
	item.Stack, err = queryStack(ctx, tx, id)
	if err != nil {
		return Passport{}, err
	}
	item.Databases, err = queryDatabases(ctx, tx, id)
	if err != nil {
		return Passport{}, err
	}
	item.Brokers, err = queryBrokers(ctx, tx, id)
	if err != nil {
		return Passport{}, err
	}
	item.LogGroups, err = queryLogs(ctx, tx, id)
	if err != nil {
		return Passport{}, err
	}
	item.Links, err = queryLinks(ctx, tx, id)
	if err != nil {
		return Passport{}, err
	}
	item.KeyEnv, err = queryEnv(ctx, tx, id)
	if err != nil {
		return Passport{}, err
	}
	return item, nil
}

func writePassport(ctx context.Context, tx pgx.Tx, next Passport) error {
	tag, err := tx.Exec(ctx, `
		UPDATE service SET
			team = $2,
			description = $3,
			target_branch = $4,
			target_branch_source = $5::branch_source
		WHERE id = $1::uuid AND deleted_at IS NULL
	`, next.ServiceID.String(), next.Team, next.Description, next.TargetBranch, next.TargetBranchSource)
	if err != nil {
		return errStore
	}
	if tag.RowsAffected() == 0 {
		return ErrServiceNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM service_alias WHERE service_id = $1::uuid`, next.ServiceID.String()); err != nil {
		return errStore
	}
	if err := aliasTaken(ctx, tx, next.TenantID, next.Aliases); err != nil {
		return err
	}
	for _, alias := range next.Aliases {
		if _, err := tx.Exec(ctx, `
			INSERT INTO service_alias (service_id, tenant_id, alias)
			VALUES ($1::uuid, $2::uuid, $3)
		`, next.ServiceID.String(), next.TenantID.String(), alias); err != nil {
			return mapWrite(err)
		}
	}
	if err := replaceLogs(ctx, tx, next); err != nil {
		return err
	}
	if err := replaceLinks(ctx, tx, next); err != nil {
		return err
	}
	return replaceEnv(ctx, tx, next)
}

func replaceLogs(ctx context.Context, tx pgx.Tx, next Passport) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM service_log_group
		WHERE service_id = $1::uuid AND source = 'manual'
	`, next.ServiceID.String()); err != nil {
		return errStore
	}
	for _, item := range next.LogGroups {
		if item.Source != OriginManual {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO service_log_group (service_id, source, system, selector, description)
			VALUES ($1::uuid, 'manual', $2::log_system, $3, $4)
		`, next.ServiceID.String(), item.System, item.Selector, item.Description); err != nil {
			return errStore
		}
	}
	return nil
}

func replaceLinks(ctx context.Context, tx pgx.Tx, next Passport) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM service_link
		WHERE service_id = $1::uuid AND source = 'manual'
	`, next.ServiceID.String()); err != nil {
		return errStore
	}
	for _, item := range next.Links {
		if item.Source != OriginManual {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO service_link (service_id, source, kind, title, url)
			VALUES ($1::uuid, 'manual', $2::link_kind, $3, $4)
		`, next.ServiceID.String(), item.Kind, item.Title, item.URL); err != nil {
			return errStore
		}
	}
	return nil
}

func replaceEnv(ctx context.Context, tx pgx.Tx, next Passport) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM service_key_env
		WHERE service_id = $1::uuid AND source = 'manual'
	`, next.ServiceID.String()); err != nil {
		return errStore
	}
	for _, item := range next.KeyEnv {
		if item.Source != OriginManual {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO service_key_env (service_id, source, name, description)
			VALUES ($1::uuid, 'manual', $2, $3)
		`, next.ServiceID.String(), item.Name, item.Description); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return ErrEnvTaken
			}
			return errStore
		}
	}
	return nil
}

func queryStrings(ctx context.Context, tx pgx.Tx, query string, id uuid.UUID) ([]string, error) {
	rows, err := tx.Query(ctx, query, id.String())
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := []string{}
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

func queryStack(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]StackItem, error) {
	rows, err := tx.Query(ctx, `
		SELECT name, version FROM service_stack WHERE service_id = $1::uuid ORDER BY name
	`, id.String())
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := []StackItem{}
	for rows.Next() {
		var item StackItem
		if err := rows.Scan(&item.Name, &item.Version); err != nil {
			return nil, errStore
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func queryDatabases(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]Database, error) {
	rows, err := tx.Query(ctx, `
		SELECT engine, name, description
		FROM service_database
		WHERE service_id = $1::uuid
		ORDER BY engine, name
	`, id.String())
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := []Database{}
	for rows.Next() {
		var item Database
		if err := rows.Scan(&item.Engine, &item.Name, &item.Description); err != nil {
			return nil, errStore
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func queryBrokers(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]Broker, error) {
	rows, err := tx.Query(ctx, `
		SELECT kind::text, name, description
		FROM service_broker_resource
		WHERE service_id = $1::uuid
		ORDER BY kind, name
	`, id.String())
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := []Broker{}
	for rows.Next() {
		var item Broker
		if err := rows.Scan(&item.Kind, &item.Name, &item.Description); err != nil {
			return nil, errStore
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func queryLogs(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]LogGroup, error) {
	rows, err := tx.Query(ctx, `
		SELECT source::text, system::text, selector, description
		FROM service_log_group
		WHERE service_id = $1::uuid
		ORDER BY source, system, selector
	`, id.String())
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := []LogGroup{}
	for rows.Next() {
		var item LogGroup
		if err := rows.Scan(&item.Source, &item.System, &item.Selector, &item.Description); err != nil {
			return nil, errStore
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func queryLinks(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]Link, error) {
	rows, err := tx.Query(ctx, `
		SELECT source::text, title, url, kind::text
		FROM service_link
		WHERE service_id = $1::uuid
		ORDER BY source, kind, url, title
	`, id.String())
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		var item Link
		if err := rows.Scan(&item.Source, &item.Title, &item.URL, &item.Kind); err != nil {
			return nil, errStore
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func queryEnv(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]KeyEnv, error) {
	rows, err := tx.Query(ctx, `
		SELECT source::text, name, description
		FROM service_key_env
		WHERE service_id = $1::uuid
		ORDER BY source, name
	`, id.String())
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := []KeyEnv{}
	for rows.Next() {
		var item KeyEnv
		if err := rows.Scan(&item.Source, &item.Name, &item.Description); err != nil {
			return nil, errStore
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}
