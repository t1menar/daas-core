package docs

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var errStore = errors.New("postgres")

// Repo читает разделы из PostgreSQL ролью daas_core.
type Repo struct {
	dsn string
}

// NewRepo сохраняет DSN. Подключение открывается на вызов.
func NewRepo(dsn string) *Repo {
	return &Repo{dsn: dsn}
}

// List читает оглавление живого сервиса. Пустой список не ошибка.
func (r *Repo) List(ctx context.Context, serviceID uuid.UUID) (uuid.UUID, []Head, error) {
	conn, tenantID, err := r.open(ctx, serviceID)
	if err != nil {
		return uuid.Nil, nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `
		SELECT slug, title, parent_slug, position
		FROM doc_section
		WHERE service_id = $1::uuid
		ORDER BY position ASC, slug ASC
	`, serviceID.String())
	if err != nil {
		return uuid.Nil, nil, errStore
	}
	defer rows.Close()
	items := make([]Head, 0)
	for rows.Next() {
		var item Head
		if err := rows.Scan(&item.Slug, &item.Title, &item.ParentSlug, &item.Position); err != nil {
			return uuid.Nil, nil, errStore
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return uuid.Nil, nil, errStore
	}
	return tenantID, items, nil
}

// Get читает текущее тело и source_ref. Нет slug - ErrSectionNotFound.
func (r *Repo) Get(ctx context.Context, serviceID uuid.UUID, slug string) (uuid.UUID, Section, error) {
	conn, tenantID, err := r.open(ctx, serviceID)
	if err != nil {
		return uuid.Nil, Section{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var section Section
	var sectionID string
	err = conn.QueryRow(ctx, `
		SELECT id::text, slug, title, parent_slug, position, body_md, body_hash, commit_sha
		FROM doc_section
		WHERE service_id = $1::uuid AND slug = $2
	`, serviceID.String(), slug).Scan(
		&sectionID, &section.Slug, &section.Title, &section.ParentSlug, &section.Position,
		&section.BodyMD, &section.BodyHash, &section.CommitSHA,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, Section{}, ErrSectionNotFound
	}
	if err != nil {
		return uuid.Nil, Section{}, errStore
	}
	refs, err := readRefs(ctx, conn, sectionID)
	if err != nil {
		return uuid.Nil, Section{}, err
	}
	section.SourceRefs = refs
	return tenantID, section, nil
}

// Versions читает снимки раздела. Нет самого раздела - ErrSectionNotFound.
func (r *Repo) Versions(ctx context.Context, serviceID uuid.UUID, slug string) (uuid.UUID, []Version, error) {
	conn, tenantID, err := r.open(ctx, serviceID)
	if err != nil {
		return uuid.Nil, nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var marker int
	err = conn.QueryRow(ctx, `
		SELECT 1 FROM doc_section WHERE service_id = $1::uuid AND slug = $2
	`, serviceID.String(), slug).Scan(&marker)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil, ErrSectionNotFound
	}
	if err != nil {
		return uuid.Nil, nil, errStore
	}
	rows, err := conn.Query(ctx, `
		SELECT v.id::text, v.slug, v.title, v.body_md, v.commit_sha, v.source::text, v.created_at
		FROM doc_section_version v
		JOIN doc_section d ON d.id = v.section_id
		WHERE d.service_id = $1::uuid AND d.slug = $2
		ORDER BY v.created_at DESC, v.id DESC
	`, serviceID.String(), slug)
	if err != nil {
		return uuid.Nil, nil, errStore
	}
	defer rows.Close()
	items := make([]Version, 0)
	for rows.Next() {
		var item Version
		var idText string
		if err := rows.Scan(&idText, &item.Slug, &item.Title, &item.BodyMD, &item.CommitSHA, &item.Source, &item.CreatedAt); err != nil {
			return uuid.Nil, nil, errStore
		}
		parsed, err := uuid.Parse(idText)
		if err != nil {
			return uuid.Nil, nil, errStore
		}
		item.ID = parsed
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return uuid.Nil, nil, errStore
	}
	return tenantID, items, nil
}

func (r *Repo) open(ctx context.Context, serviceID uuid.UUID) (*pgx.Conn, uuid.UUID, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return nil, uuid.Nil, err
	}
	tenantID, err := lookupService(ctx, conn, serviceID)
	if err != nil {
		_ = conn.Close(ctx)
		return nil, uuid.Nil, err
	}
	return conn, tenantID, nil
}

func lookupService(ctx context.Context, conn *pgx.Conn, serviceID uuid.UUID) (uuid.UUID, error) {
	var tenantText string
	err := conn.QueryRow(ctx, `
		SELECT t.id::text
		FROM service s
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.id = $1::uuid
		  AND s.deleted_at IS NULL
		  AND t.deleted_at IS NULL
	`, serviceID.String()).Scan(&tenantText)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrServiceNotFound
	}
	if err != nil {
		return uuid.Nil, errStore
	}
	tenantID, err := uuid.Parse(tenantText)
	if err != nil {
		return uuid.Nil, errStore
	}
	return tenantID, nil
}

func readRefs(ctx context.Context, conn *pgx.Conn, sectionID string) ([]SourceRef, error) {
	rows, err := conn.Query(ctx, `
		SELECT path, start_line, end_line
		FROM source_ref
		WHERE section_id = $1::uuid
		ORDER BY path ASC, start_line ASC, end_line ASC, id ASC
	`, sectionID)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	items := make([]SourceRef, 0)
	for rows.Next() {
		var item SourceRef
		if err := rows.Scan(&item.Path, &item.StartLine, &item.EndLine); err != nil {
			return nil, errStore
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return items, nil
}

func (r *Repo) connect(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, r.dsn)
	if err != nil {
		return nil, errStore
	}
	return conn, nil
}
