// Package graph собирает узлы и рёбра графа из живых сервисов и активных интеграций.
package graph

import "github.com/google/uuid"

// RecordedNode это строка graph_node до сборки ответа.
type RecordedNode struct {
	ID             uuid.UUID
	Kind           string
	Label          string
	ServiceID      *uuid.UUID
	TenantID       *uuid.UUID
	TenantName     string
	OwnerServiceID *uuid.UUID
	StubKey        string
	Ambiguous      bool
	Stale          bool
	Dropped        bool
}

// RecordedIntegration это активная или снятая интеграция до сборки ребра.
type RecordedIntegration struct {
	ID              uuid.UUID
	SourceServiceID uuid.UUID
	TargetServiceID *uuid.UUID
	TargetNodeID    *uuid.UUID
	Kind            string
	BrokerProtocol  *string
	APIStyle        *string
	SyncMode        string
	Direction       string
	Method          string
	Endpoint        string
	DescriptionRU   string
	ContractKind    *string
	ContractRef     *string
	CodePath        *string
	CodeStart       *int
	CodeEnd         *int
	Confidence      string
	TargetAlias     string
	PeerConfirmed   bool
	Active          bool
	SourceDropped   bool
}

// Candidate это сервис-кандидат неоднозначной заглушки.
type Candidate struct {
	NodeID      uuid.UUID
	ServiceID   uuid.UUID
	ServiceName string
	TenantID    uuid.UUID
	TenantName  string
}

// Facts это снимок, из которого use case собирает граф.
type Facts struct {
	Live         []uuid.UUID
	Nodes        []RecordedNode
	Integrations []RecordedIntegration
	Candidates   []Candidate
}

// Node это узел ответа. Координат здесь нет.
type Node struct {
	ID         uuid.UUID
	Kind       string
	Label      string
	ServiceID  *uuid.UUID
	TenantID   *uuid.UUID
	TenantName string
	ParentID   *uuid.UUID
	StubKey    string
	Foreign    bool
	Stale      bool
	Ambiguous  bool
	Candidates []Candidate
}

// Badge считает активные интеграции пары по kind.
type Badge struct {
	HTTP   int
	GRPC   int
	Broker int
	DB     int
}

// Edge это одна линия на пару узлов.
type Edge struct {
	ID            string
	Source        uuid.UUID
	Target        uuid.UUID
	UIState       string
	Bidirectional bool
	Badge         Badge
}

// View это узлы и рёбра одного ответа.
type View struct {
	Nodes []Node
	Edges []Edge
}

// Integration это интеграция в списке пары или сервиса.
type Integration struct {
	ID             uuid.UUID
	Kind           string
	BrokerProtocol *string
	APIStyle       *string
	SyncMode       string
	Direction      string
	Method         string
	Endpoint       string
	DescriptionRU  string
	ContractKind   *string
	ContractRef    *string
	CodePath       *string
	CodeStart      *int
	CodeEnd        *int
	Confidence     string
	TargetAlias    string
	UIState        string
	PeerConfirmed  bool
}

// Pair это интеграции одной линии и её ui_state.
type Pair struct {
	UIState string
	Items   []Integration
}

// ImpactItem это один шаг обхода соседей.
type ImpactItem struct {
	ServiceID  *uuid.UUID
	StubKey    string
	Direction  string
	Kind       string
	Confidence string
	UIState    string
	Distance   int
}

// Impact это ответ обхода от сервиса.
type Impact struct {
	OriginServiceID uuid.UUID
	Depth           int
	Truncated       bool
	Items           []ImpactItem
}
