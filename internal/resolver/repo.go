package resolver

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrStubNotFound значит, что узла нет или это не заглушка.
	ErrStubNotFound = errors.New("заглушка не найдена")
	// ErrServiceNotFound значит, что сервиса нет или он удалён.
	ErrServiceNotFound = errors.New("сервис не найден")
	errStore           = errors.New("postgres")
)

// Repo читает и пишет резолв ролью daas_core.
type Repo struct {
	dsn string
}

// NewRepo сохраняет DSN. Подключение открывается на вызов.
func NewRepo(dsn string) *Repo {
	return &Repo{dsn: dsn}
}

// Load собирает живые сервисы, активные интеграции и заглушки.
func (r *Repo) Load(ctx context.Context) (World, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return World{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return World{}, errStore
	}
	defer func() { _ = tx.Rollback(ctx) }()
	services, err := loadServices(ctx, tx)
	if err != nil {
		return World{}, err
	}
	if err := loadAliases(ctx, tx, services); err != nil {
		return World{}, err
	}
	if err := loadFingerprints(ctx, tx, services); err != nil {
		return World{}, err
	}
	links, err := loadLinks(ctx, tx)
	if err != nil {
		return World{}, err
	}
	stubs, err := loadStubs(ctx, tx)
	if err != nil {
		return World{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return World{}, errStore
	}
	list := make([]ServiceInfo, 0, len(services))
	for _, svc := range services {
		list = append(list, *svc)
	}
	return World{Services: list, Integrations: links, Stubs: stubs}, nil
}

// Claim ставит queued или running job.resolve в running.
func (r *Repo) Claim(ctx context.Context, msg Message) (Decision, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return DecisionSkip, err
	}
	defer func() { _ = conn.Close(ctx) }()
	tag, err := conn.Exec(ctx, `
		UPDATE job
		SET status = 'running',
		    started_at = COALESCE(started_at, now()),
		    heartbeat_at = now()
		WHERE id = $1::uuid
		  AND service_id = $2::uuid
		  AND kind = 'resolve'
		  AND attempt = $3
		  AND status IN ('queued', 'running')
	`, msg.JobID.String(), msg.ServiceID.String(), msg.Attempt)
	if err != nil {
		return DecisionSkip, errStore
	}
	if tag.RowsAffected() == 0 {
		return DecisionSkip, nil
	}
	return DecisionRun, nil
}

// Heartbeat обновляет отметку живого job.
func (r *Repo) Heartbeat(ctx context.Context, jobID uuid.UUID) error {
	conn, err := r.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `
		UPDATE job
		SET heartbeat_at = now()
		WHERE id = $1::uuid
		  AND kind = 'resolve'
		  AND status IN ('running', 'waiting_llm')
	`, jobID.String()); err != nil {
		return errStore
	}
	return nil
}

// Apply записывает проход и либо просит повтор, либо завершает job.
func (r *Repo) Apply(ctx context.Context, jobID uuid.UUID, delta Delta) (bool, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, errStore
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status string
	var rerun bool
	err = tx.QueryRow(ctx, `
		SELECT status::text, rerun_requested
		FROM job
		WHERE id = $1::uuid
		FOR UPDATE
	`, jobID.String()).Scan(&status, &rerun)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errStore
	}
	if status != "queued" && status != "running" {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE job
		SET status = 'running',
		    started_at = COALESCE(started_at, now()),
		    heartbeat_at = now()
		WHERE id = $1::uuid
	`, jobID.String()); err != nil {
		return false, errStore
	}
	if err := applyDelta(ctx, tx, delta); err != nil {
		return false, err
	}
	if rerun {
		if _, err := tx.Exec(ctx, `
			UPDATE job
			SET rerun_requested = false, heartbeat_at = now()
			WHERE id = $1::uuid
		`, jobID.String()); err != nil {
			return false, errStore
		}
		if err := tx.Commit(ctx); err != nil {
			return false, errStore
		}
		return true, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE job
		SET status = 'succeeded', finished_at = now(), rerun_requested = false
		WHERE id = $1::uuid
	`, jobID.String()); err != nil {
		return false, errStore
	}
	if err := tx.Commit(ctx); err != nil {
		return false, errStore
	}
	return false, nil
}

// Link перенаправляет активные интеграции заглушки и удаляет её, если ссылок не осталось.
func (r *Repo) Link(ctx context.Context, nodeID, serviceID uuid.UUID) (int, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, errStore
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var stubKey string
	err = tx.QueryRow(ctx, `
		SELECT stub_key
		FROM graph_node
		WHERE id = $1::uuid AND kind = 'stub'
	`, nodeID.String()).Scan(&stubKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrStubNotFound
	}
	if err != nil {
		return 0, errStore
	}
	var tenantID string
	err = tx.QueryRow(ctx, `
		SELECT s.tenant_id::text
		FROM service s
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.id = $1::uuid AND s.deleted_at IS NULL AND t.deleted_at IS NULL
	`, serviceID.String()).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrServiceNotFound
	}
	if err != nil {
		return 0, errStore
	}
	serviceNode, err := ensureServiceNode(ctx, tx, serviceID)
	if err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE integration
		SET target_service_id = $1::uuid,
		    target_node_id = $2::uuid
		WHERE target_node_id = $3::uuid AND active
	`, serviceID.String(), serviceNode.String(), nodeID.String())
	if err != nil {
		return 0, errStore
	}
	linked := int(tag.RowsAffected())
	var removed string
	err = tx.QueryRow(ctx, `
		DELETE FROM graph_node g
		WHERE g.id = $1::uuid
		  AND g.kind = 'stub'
		  AND NOT EXISTS (
		    SELECT 1 FROM integration i
		    WHERE i.target_node_id = g.id AND i.active
		  )
		RETURNING stub_key
	`, nodeID.String()).Scan(&removed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, errStore
	}
	if err == nil && linked > 0 {
		if err := insertReplaced(ctx, tx, removed, serviceID, tenantID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, errStore
	}
	return linked, nil
}

// List читает заглушки и кандидатов живых сервисов.
func (r *Repo) List(ctx context.Context) ([]StubView, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `
		SELECT id::text, label, COALESCE(stub_key, ''), ambiguous, stale
		FROM graph_node
		WHERE kind = 'stub'
		ORDER BY stub_key, id
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	items := make([]StubView, 0)
	index := map[uuid.UUID]int{}
	for rows.Next() {
		var idRaw, label, key string
		var ambiguous, stale bool
		if err := rows.Scan(&idRaw, &label, &key, &ambiguous, &stale); err != nil {
			return nil, errStore
		}
		id, err := uuid.Parse(idRaw)
		if err != nil {
			return nil, errStore
		}
		index[id] = len(items)
		items = append(items, StubView{
			ID: id, Label: label, StubKey: key, Ambiguous: ambiguous, Stale: stale,
			Candidates: []CandidateView{},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	rows.Close()
	candidates, err := conn.Query(ctx, `
		SELECT c.node_id::text, c.service_id::text, s.name, s.tenant_id::text, t.name
		FROM graph_node_candidate c
		JOIN graph_node n ON n.id = c.node_id
		JOIN service s ON s.id = c.service_id
		JOIN tenant t ON t.id = s.tenant_id
		WHERE n.kind = 'stub' AND s.deleted_at IS NULL AND t.deleted_at IS NULL
		ORDER BY c.service_id
	`)
	if err != nil {
		return nil, errStore
	}
	defer candidates.Close()
	for candidates.Next() {
		var nodeRaw, serviceRaw, name, tenantRaw, tenantName string
		if err := candidates.Scan(&nodeRaw, &serviceRaw, &name, &tenantRaw, &tenantName); err != nil {
			return nil, errStore
		}
		nodeID, err := uuid.Parse(nodeRaw)
		if err != nil {
			return nil, errStore
		}
		serviceID, err := uuid.Parse(serviceRaw)
		if err != nil {
			return nil, errStore
		}
		tenantID, err := uuid.Parse(tenantRaw)
		if err != nil {
			return nil, errStore
		}
		pos, ok := index[nodeID]
		if !ok {
			continue
		}
		items[pos].Candidates = append(items[pos].Candidates, CandidateView{
			ServiceID: serviceID, ServiceName: name, TenantID: tenantID, TenantName: tenantName,
		})
	}
	if err := candidates.Err(); err != nil {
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

func loadServices(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]*ServiceInfo, error) {
	rows, err := tx.Query(ctx, `
		SELECT s.id::text, s.tenant_id::text, s.name
		FROM service s
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.deleted_at IS NULL AND t.deleted_at IS NULL
		ORDER BY s.id
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := map[uuid.UUID]*ServiceInfo{}
	for rows.Next() {
		var idRaw, tenantRaw, name string
		if err := rows.Scan(&idRaw, &tenantRaw, &name); err != nil {
			return nil, errStore
		}
		id, err := uuid.Parse(idRaw)
		if err != nil {
			return nil, errStore
		}
		tenantID, err := uuid.Parse(tenantRaw)
		if err != nil {
			return nil, errStore
		}
		out[id] = &ServiceInfo{ID: id, TenantID: tenantID, Name: name}
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func loadAliases(ctx context.Context, tx pgx.Tx, services map[uuid.UUID]*ServiceInfo) error {
	rows, err := tx.Query(ctx, `
		SELECT a.service_id::text, a.alias
		FROM service_alias a
		JOIN service s ON s.id = a.service_id
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.deleted_at IS NULL AND t.deleted_at IS NULL
		ORDER BY a.alias
	`)
	if err != nil {
		return errStore
	}
	defer rows.Close()
	for rows.Next() {
		var idRaw, alias string
		if err := rows.Scan(&idRaw, &alias); err != nil {
			return errStore
		}
		id, err := uuid.Parse(idRaw)
		if err != nil {
			return errStore
		}
		if svc, ok := services[id]; ok {
			svc.Aliases = append(svc.Aliases, alias)
		}
	}
	if err := rows.Err(); err != nil {
		return errStore
	}
	return nil
}

func loadFingerprints(ctx context.Context, tx pgx.Tx, services map[uuid.UUID]*ServiceInfo) error {
	rows, err := tx.Query(ctx, `
		SELECT f.service_id::text, f.kind::text, f.value
		FROM fingerprint f
		JOIN service s ON s.id = f.service_id
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.deleted_at IS NULL AND t.deleted_at IS NULL
		ORDER BY f.kind, f.value
	`)
	if err != nil {
		return errStore
	}
	defer rows.Close()
	for rows.Next() {
		var idRaw, kind, value string
		if err := rows.Scan(&idRaw, &kind, &value); err != nil {
			return errStore
		}
		id, err := uuid.Parse(idRaw)
		if err != nil {
			return errStore
		}
		if svc, ok := services[id]; ok {
			svc.Fingerprints = append(svc.Fingerprints, Fingerprint{Kind: kind, Value: value})
		}
	}
	if err := rows.Err(); err != nil {
		return errStore
	}
	return nil
}

func loadLinks(ctx context.Context, tx pgx.Tx) ([]Link, error) {
	rows, err := tx.Query(ctx, `
		SELECT i.id::text,
		       i.source_service_id::text,
		       i.target_service_id::text,
		       i.target_node_id::text,
		       i.kind::text,
		       i.sync_mode::text,
		       i.method,
		       i.endpoint,
		       i.description_ru,
		       i.contract_kind::text,
		       i.contract_ref,
		       i.code_path,
		       i.code_start,
		       i.code_end,
		       i.confidence::text,
		       i.confidence_reason,
		       i.fingerprint,
		       i.target_alias,
		       i.broker_protocol,
		       i.direction,
		       i.api_style,
		       i.peer_confirmed,
		       i.commit_sha
		FROM integration i
		JOIN service src ON src.id = i.source_service_id
		JOIN tenant st ON st.id = src.tenant_id
		WHERE i.active AND src.deleted_at IS NULL AND st.deleted_at IS NULL
		ORDER BY i.id
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := make([]Link, 0)
	for rows.Next() {
		item, err := scanLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func loadStubs(ctx context.Context, tx pgx.Tx) ([]StubNode, error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text, COALESCE(stub_key, '')
		FROM graph_node
		WHERE kind = 'stub'
		ORDER BY stub_key
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := make([]StubNode, 0)
	for rows.Next() {
		var idRaw, key string
		if err := rows.Scan(&idRaw, &key); err != nil {
			return nil, errStore
		}
		id, err := uuid.Parse(idRaw)
		if err != nil {
			return nil, errStore
		}
		out = append(out, StubNode{ID: id, Key: key})
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanLink(row rowScanner) (Link, error) {
	var idRaw, sourceRaw, kind, syncMode, method, endpoint, description, confidence, reason, fingerprint, alias, direction string
	var targetServiceRaw, targetNodeRaw, contractKind, contractRef, codePath, broker, apiStyle, commitSHA *string
	var codeStart, codeEnd *int32
	var peer bool
	if err := row.Scan(
		&idRaw, &sourceRaw, &targetServiceRaw, &targetNodeRaw, &kind, &syncMode, &method, &endpoint, &description,
		&contractKind, &contractRef, &codePath, &codeStart, &codeEnd, &confidence, &reason, &fingerprint, &alias,
		&broker, &direction, &apiStyle, &peer, &commitSHA,
	); err != nil {
		return Link{}, errStore
	}
	id, err := uuid.Parse(idRaw)
	if err != nil {
		return Link{}, errStore
	}
	source, err := uuid.Parse(sourceRaw)
	if err != nil {
		return Link{}, errStore
	}
	targetService, err := optionalUUID(targetServiceRaw)
	if err != nil {
		return Link{}, err
	}
	targetNode, err := optionalUUID(targetNodeRaw)
	if err != nil {
		return Link{}, err
	}
	return Link{
		ID: id, SourceServiceID: source, TargetServiceID: targetService, TargetNodeID: targetNode,
		Kind: kind, SyncMode: syncMode, Method: method, Endpoint: endpoint, DescriptionRU: description,
		ContractKind: textOf(contractKind), ContractRef: textOf(contractRef), CodePath: textOf(codePath),
		CodeStart: optionalInt(codeStart), CodeEnd: optionalInt(codeEnd), Confidence: confidence,
		ConfidenceReason: reason, Fingerprint: fingerprint, TargetAlias: alias, BrokerProtocol: textOf(broker),
		Direction: direction, APIStyle: textOf(apiStyle), PeerConfirmed: peer, CommitSHA: textOf(commitSHA),
		Active: true,
	}, nil
}

func optionalUUID(raw *string) (*uuid.UUID, error) {
	if raw == nil || *raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(*raw)
	if err != nil {
		return nil, errStore
	}
	return &id, nil
}

func optionalInt(value *int32) *int {
	if value == nil {
		return nil
	}
	out := int(*value)
	return &out
}

func textOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func applyDelta(ctx context.Context, tx pgx.Tx, delta Delta) error {
	serviceNodes := map[uuid.UUID]uuid.UUID{}
	for _, id := range delta.EnsureServices {
		nodeID, err := ensureServiceNode(ctx, tx, id)
		if err != nil {
			return err
		}
		serviceNodes[id] = nodeID
	}
	stubNodes := map[string]uuid.UUID{}
	for _, spec := range delta.Stubs {
		nodeID, err := upsertStub(ctx, tx, spec)
		if err != nil {
			return err
		}
		stubNodes[spec.Key] = nodeID
	}
	for _, item := range delta.Updates {
		if err := updateLink(ctx, tx, item, serviceNodes, stubNodes); err != nil {
			return err
		}
	}
	for _, item := range delta.Inserts {
		if err := insertLink(ctx, tx, item, serviceNodes, stubNodes); err != nil {
			return err
		}
	}
	deleted := map[string]bool{}
	for _, key := range delta.DropStubs {
		ok, err := deleteStub(ctx, tx, key)
		if err != nil {
			return err
		}
		deleted[key] = ok
	}
	for _, event := range delta.Events {
		if !deleted[event.StubKey] {
			continue
		}
		tenantID, err := serviceTenant(ctx, tx, event.ServiceID)
		if err != nil {
			return err
		}
		if tenantID == "" {
			continue
		}
		if err := insertReplaced(ctx, tx, event.StubKey, event.ServiceID, tenantID); err != nil {
			return err
		}
	}
	return nil
}

func ensureServiceNode(ctx context.Context, tx pgx.Tx, serviceID uuid.UUID) (uuid.UUID, error) {
	id, ok, err := findServiceNode(ctx, tx, serviceID)
	if err != nil || ok {
		return id, err
	}
	fresh := uuid.New()
	tag, err := tx.Exec(ctx, `
		INSERT INTO graph_node (id, kind, service_id, tenant_id, label)
		SELECT $1::uuid, 'service', s.id, s.tenant_id, s.name
		FROM service s
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.id = $2::uuid AND s.deleted_at IS NULL AND t.deleted_at IS NULL
		  AND NOT EXISTS (
		    SELECT 1 FROM graph_node g WHERE g.kind = 'service' AND g.service_id = s.id
		  )
	`, fresh.String(), serviceID.String())
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			id, ok, err = findServiceNode(ctx, tx, serviceID)
			if err != nil || ok {
				return id, err
			}
		}
		return uuid.Nil, errStore
	}
	if tag.RowsAffected() == 0 {
		id, ok, err = findServiceNode(ctx, tx, serviceID)
		if err != nil {
			return uuid.Nil, err
		}
		if !ok {
			return uuid.Nil, errStore
		}
		return id, nil
	}
	return fresh, nil
}

func findServiceNode(ctx context.Context, tx pgx.Tx, serviceID uuid.UUID) (uuid.UUID, bool, error) {
	var raw string
	err := tx.QueryRow(ctx, `
		SELECT id::text
		FROM graph_node
		WHERE kind = 'service' AND service_id = $1::uuid
	`, serviceID.String()).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, errStore
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, false, errStore
	}
	return id, true, nil
}

func upsertStub(ctx context.Context, tx pgx.Tx, spec StubSpec) (uuid.UUID, error) {
	var raw string
	err := tx.QueryRow(ctx, `
		INSERT INTO graph_node (id, kind, label, stub_key, ambiguous)
		VALUES ($1::uuid, 'stub', $2, $3, $4)
		ON CONFLICT (stub_key) WHERE kind = 'stub'
		DO UPDATE SET label = EXCLUDED.label, ambiguous = EXCLUDED.ambiguous
		RETURNING id::text
	`, uuid.New().String(), spec.Label, spec.Key, spec.Ambiguous).Scan(&raw)
	if err != nil {
		return uuid.Nil, errStore
	}
	if _, err := tx.Exec(ctx, `DELETE FROM graph_node_candidate WHERE node_id = $1::uuid`, raw); err != nil {
		return uuid.Nil, errStore
	}
	for _, candidate := range spec.Candidates {
		if _, err := tx.Exec(ctx, `
			INSERT INTO graph_node_candidate (node_id, service_id)
			VALUES ($1::uuid, $2::uuid)
		`, raw, candidate.String()); err != nil {
			return uuid.Nil, errStore
		}
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, errStore
	}
	return id, nil
}

func updateLink(ctx context.Context, tx pgx.Tx, item LinkUpdate, serviceNodes map[uuid.UUID]uuid.UUID, stubNodes map[string]uuid.UUID) error {
	if !item.Active {
		if _, err := tx.Exec(ctx, `
			UPDATE integration
			SET active = false, target_service_id = NULL, target_node_id = NULL
			WHERE id = $1::uuid
		`, item.ID.String()); err != nil {
			return errStore
		}
		return nil
	}
	targetService, targetNode, err := targetsOf(item.TargetServiceID, item.StubKey, serviceNodes, stubNodes)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE integration
		SET active = true,
		    target_service_id = $2::uuid,
		    target_node_id = $3::uuid,
		    confidence = $4::confidence_level
		WHERE id = $1::uuid
	`, item.ID.String(), targetService, targetNode, confidenceArg(item.Confidence)); err != nil {
		return errStore
	}
	return nil
}

func insertLink(ctx context.Context, tx pgx.Tx, item LinkInsert, serviceNodes map[uuid.UUID]uuid.UUID, stubNodes map[string]uuid.UUID) error {
	targetService, targetNode, err := targetsOf(item.TargetServiceID, item.StubKey, serviceNodes, stubNodes)
	if err != nil {
		return err
	}
	src := item.Template
	var codeStart, codeEnd any
	if src.CodeStart != nil && src.CodeEnd != nil {
		codeStart = *src.CodeStart
		codeEnd = *src.CodeEnd
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO integration (
			id, source_service_id, target_service_id, target_node_id,
			kind, sync_mode, method, endpoint, description_ru,
			contract_kind, contract_ref, code_path, code_start, code_end,
			confidence, confidence_reason, fingerprint, target_alias,
			broker_protocol, direction, api_style, peer_confirmed, commit_sha, active
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid,
			$5::integration_kind, $6::sync_mode, $7, $8, $9,
			$10::contract_kind, $11, $12, $13, $14,
			$15::confidence_level, $16, $17, $18,
			$19, $20, $21, $22, $23, true
		)
	`, item.ID.String(), src.SourceServiceID.String(), targetService, targetNode,
		src.Kind, syncArg(src), src.Method, src.Endpoint, src.DescriptionRU,
		contractKindArg(src), contractRefArg(src), nullString(src.CodePath), codeStart, codeEnd,
		confidenceArg(item.Confidence), src.ConfidenceReason, src.Fingerprint, src.TargetAlias,
		brokerArg(src), directionArg(src), apiStyleArg(src), src.PeerConfirmed, shaArg(src.CommitSHA),
	); err != nil {
		return errStore
	}
	return nil
}

func targetsOf(serviceID *uuid.UUID, stubKey string, serviceNodes map[uuid.UUID]uuid.UUID, stubNodes map[string]uuid.UUID) (any, any, error) {
	if serviceID != nil {
		nodeID, ok := serviceNodes[*serviceID]
		if !ok {
			return nil, nil, errStore
		}
		return serviceID.String(), nodeID.String(), nil
	}
	if stubKey != "" {
		nodeID, ok := stubNodes[stubKey]
		if !ok {
			return nil, nil, errStore
		}
		return nil, nodeID.String(), nil
	}
	return nil, nil, nil
}

func deleteStub(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	var raw string
	err := tx.QueryRow(ctx, `
		DELETE FROM graph_node g
		WHERE g.kind = 'stub' AND g.stub_key = $1
		  AND NOT EXISTS (
		    SELECT 1 FROM integration i
		    WHERE i.target_node_id = g.id AND i.active
		  )
		RETURNING id::text
	`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errStore
	}
	return true, nil
}

func serviceTenant(ctx context.Context, tx pgx.Tx, serviceID uuid.UUID) (string, error) {
	var tenantID string
	err := tx.QueryRow(ctx, `
		SELECT tenant_id::text
		FROM service
		WHERE id = $1::uuid AND deleted_at IS NULL
	`, serviceID.String()).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", errStore
	}
	return tenantID, nil
}

func insertReplaced(ctx context.Context, tx pgx.Tx, stubKey string, serviceID uuid.UUID, tenantID string) error {
	payload, err := json.Marshal(struct {
		StubKey   string `json:"stub_key"`
		ServiceID string `json:"service_id"`
	}{StubKey: stubKey, ServiceID: serviceID.String()})
	if err != nil {
		return errStore
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO outbox (
			sse_event, aggregate_type, aggregate_id, payload, tenant_id, service_id, state
		) VALUES (
			'resolver.stub.replaced', 'service', $1::uuid, $2::jsonb, $3::uuid, $1::uuid, 'published'
		)
	`, serviceID.String(), payload, tenantID); err != nil {
		return errStore
	}
	return nil
}

func confidenceArg(level string) string {
	switch level {
	case "high", "medium", "low":
		return level
	default:
		return "low"
	}
}

func syncArg(link Link) string {
	if link.SyncMode == "sync" || link.SyncMode == "async" {
		return link.SyncMode
	}
	if link.Kind == "broker" {
		return "async"
	}
	return "sync"
}

func directionArg(link Link) string {
	if link.Kind == "broker" && (link.Direction == "in" || link.Direction == "out") {
		return link.Direction
	}
	return "out"
}

func brokerArg(link Link) any {
	if link.Kind != "broker" || link.BrokerProtocol == "" {
		return nil
	}
	return link.BrokerProtocol
}

func apiStyleArg(link Link) any {
	if link.Kind != "http" || (link.APIStyle != "graphql" && link.APIStyle != "websocket") {
		return nil
	}
	return link.APIStyle
}

func contractKindArg(link Link) any {
	if link.ContractKind == "" || link.ContractRef == "" {
		return nil
	}
	return link.ContractKind
}

func contractRefArg(link Link) any {
	if link.ContractKind == "" || link.ContractRef == "" {
		return nil
	}
	return link.ContractRef
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func shaArg(value string) any {
	if len(value) != 40 {
		return nil
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return nil
		}
	}
	return value
}
