package graph

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var errStore = errors.New("postgres")

// Repo читает граф из PostgreSQL ролью daas_core.
type Repo struct {
	dsn string
}

// NewRepo сохраняет DSN. Подключение открывается на вызов.
func NewRepo(dsn string) *Repo {
	return &Repo{dsn: dsn}
}

// Load читает живые сервисы, узлы, кандидатов и активные интеграции.
func (r *Repo) Load(ctx context.Context) (Facts, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return Facts{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	live, err := loadLive(ctx, conn)
	if err != nil {
		return Facts{}, err
	}
	nodes, err := loadNodes(ctx, conn)
	if err != nil {
		return Facts{}, err
	}
	candidates, err := loadCandidates(ctx, conn)
	if err != nil {
		return Facts{}, err
	}
	integrations, err := loadIntegrations(ctx, conn)
	if err != nil {
		return Facts{}, err
	}
	return Facts{Live: live, Nodes: nodes, Candidates: candidates, Integrations: integrations}, nil
}

func loadLive(ctx context.Context, conn *pgx.Conn) ([]uuid.UUID, error) {
	rows, err := conn.Query(ctx, `
		SELECT s.id::text
		FROM service s
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.deleted_at IS NULL AND t.deleted_at IS NULL
		ORDER BY s.id
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := make([]uuid.UUID, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, errStore
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, errStore
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func loadNodes(ctx context.Context, conn *pgx.Conn) ([]RecordedNode, error) {
	rows, err := conn.Query(ctx, `
		SELECT n.id::text,
		       n.kind::text,
		       n.service_id::text,
		       n.tenant_id::text,
		       COALESCE(t.name, ''),
		       n.owner_service_id::text,
		       n.label,
		       COALESCE(n.stub_key, ''),
		       n.ambiguous,
		       n.stale
		FROM graph_node n
		LEFT JOIN service s ON s.id = n.service_id
		LEFT JOIN tenant ts ON ts.id = s.tenant_id
		LEFT JOIN service o ON o.id = n.owner_service_id
		LEFT JOIN tenant ot ON ot.id = o.tenant_id
		LEFT JOIN tenant t ON t.id = n.tenant_id
		WHERE n.kind = 'stub'
		   OR (
		        n.kind = 'service'
		        AND s.id IS NOT NULL
		        AND s.deleted_at IS NULL
		        AND ts.id IS NOT NULL
		        AND ts.deleted_at IS NULL
		      )
		   OR (
		        n.kind IN ('database', 'broker')
		        AND o.id IS NOT NULL
		        AND o.deleted_at IS NULL
		        AND ot.id IS NOT NULL
		        AND ot.deleted_at IS NULL
		      )
		ORDER BY n.id
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := make([]RecordedNode, 0)
	for rows.Next() {
		node, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, node)
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func loadCandidates(ctx context.Context, conn *pgx.Conn) ([]Candidate, error) {
	rows, err := conn.Query(ctx, `
		SELECT c.node_id::text, c.service_id::text, s.name, s.tenant_id::text, t.name
		FROM graph_node_candidate c
		JOIN service s ON s.id = c.service_id
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.deleted_at IS NULL AND t.deleted_at IS NULL
		ORDER BY c.service_id
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := make([]Candidate, 0)
	for rows.Next() {
		var nodeRaw, serviceRaw, name, tenantRaw, tenantName string
		if err := rows.Scan(&nodeRaw, &serviceRaw, &name, &tenantRaw, &tenantName); err != nil {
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
		out = append(out, Candidate{
			NodeID: nodeID, ServiceID: serviceID, ServiceName: name, TenantID: tenantID, TenantName: tenantName,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, errStore
	}
	return out, nil
}

func loadIntegrations(ctx context.Context, conn *pgx.Conn) ([]RecordedIntegration, error) {
	rows, err := conn.Query(ctx, `
		SELECT i.id::text,
		       i.source_service_id::text,
		       i.target_service_id::text,
		       i.target_node_id::text,
		       i.kind::text,
		       i.broker_protocol,
		       i.api_style,
		       i.sync_mode::text,
		       i.direction,
		       i.method,
		       i.endpoint,
		       i.description_ru,
		       i.contract_kind::text,
		       i.contract_ref,
		       i.code_path,
		       i.code_start,
		       i.code_end,
		       i.confidence::text,
		       i.target_alias,
		       i.peer_confirmed
		FROM integration i
		JOIN service src ON src.id = i.source_service_id
		JOIN tenant st ON st.id = src.tenant_id
		WHERE i.active
		  AND src.deleted_at IS NULL
		  AND st.deleted_at IS NULL
		ORDER BY i.id
	`)
	if err != nil {
		return nil, errStore
	}
	defer rows.Close()
	out := make([]RecordedIntegration, 0)
	for rows.Next() {
		item, err := scanIntegration(rows)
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

type rowScanner interface {
	Scan(dest ...any) error
}

func scanNode(row rowScanner) (RecordedNode, error) {
	var idRaw, kind, label, stubKey, tenantName string
	var serviceRaw, tenantRaw, ownerRaw *string
	var ambiguous, stale bool
	if err := row.Scan(&idRaw, &kind, &serviceRaw, &tenantRaw, &tenantName, &ownerRaw, &label, &stubKey, &ambiguous, &stale); err != nil {
		return RecordedNode{}, errStore
	}
	id, err := uuid.Parse(idRaw)
	if err != nil {
		return RecordedNode{}, errStore
	}
	serviceID, err := optionalUUID(serviceRaw)
	if err != nil {
		return RecordedNode{}, err
	}
	tenantID, err := optionalUUID(tenantRaw)
	if err != nil {
		return RecordedNode{}, err
	}
	ownerID, err := optionalUUID(ownerRaw)
	if err != nil {
		return RecordedNode{}, err
	}
	return RecordedNode{
		ID: id, Kind: kind, Label: label, ServiceID: serviceID, TenantID: tenantID, TenantName: tenantName,
		OwnerServiceID: ownerID, StubKey: stubKey, Ambiguous: ambiguous, Stale: stale,
	}, nil
}

func scanIntegration(row rowScanner) (RecordedIntegration, error) {
	var idRaw, sourceRaw, kind, syncMode, direction, method, endpoint, description, confidence, alias string
	var targetServiceRaw, targetNodeRaw, broker, apiStyle, contractKind, contractRef, codePath *string
	var codeStart, codeEnd *int32
	var peer bool
	if err := row.Scan(
		&idRaw, &sourceRaw, &targetServiceRaw, &targetNodeRaw, &kind, &broker, &apiStyle, &syncMode, &direction,
		&method, &endpoint, &description, &contractKind, &contractRef, &codePath, &codeStart, &codeEnd,
		&confidence, &alias, &peer,
	); err != nil {
		return RecordedIntegration{}, errStore
	}
	id, err := uuid.Parse(idRaw)
	if err != nil {
		return RecordedIntegration{}, errStore
	}
	source, err := uuid.Parse(sourceRaw)
	if err != nil {
		return RecordedIntegration{}, errStore
	}
	targetService, err := optionalUUID(targetServiceRaw)
	if err != nil {
		return RecordedIntegration{}, err
	}
	targetNode, err := optionalUUID(targetNodeRaw)
	if err != nil {
		return RecordedIntegration{}, err
	}
	return RecordedIntegration{
		ID: id, SourceServiceID: source, TargetServiceID: targetService, TargetNodeID: targetNode,
		Kind: kind, BrokerProtocol: broker, APIStyle: apiStyle, SyncMode: syncMode, Direction: direction,
		Method: method, Endpoint: endpoint, DescriptionRU: description, ContractKind: contractKind,
		ContractRef: contractRef, CodePath: codePath, CodeStart: optionalInt(codeStart), CodeEnd: optionalInt(codeEnd),
		Confidence: confidence, TargetAlias: alias, PeerConfirmed: peer, Active: true,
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

func (r *Repo) connect(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, r.dsn)
	if err != nil {
		return nil, errStore
	}
	return conn, nil
}
