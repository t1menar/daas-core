package resolver

import "github.com/google/uuid"

// Decision это решение воркера по сообщению job.resolve.
type Decision int

const (
	// DecisionRun значит, что job взят в работу.
	DecisionRun Decision = iota
	// DecisionSkip значит, что сообщение можно подтвердить без расчёта.
	DecisionSkip
)

// Message это тело ResolveJob из AsyncAPI.
type Message struct {
	JobID     uuid.UUID
	ServiceID uuid.UUID
	Attempt   int
	TraceID   string
}

// ServiceInfo это живой сервис и его ключи сопоставления.
type ServiceInfo struct {
	ID           uuid.UUID
	TenantID     uuid.UUID
	Name         string
	Aliases      []string
	Fingerprints []Fingerprint
}

// Fingerprint это пара kind и value из таблицы fingerprint.
type Fingerprint struct {
	Kind  string
	Value string
}

// Link это активная интеграция, которую резолвер может переставить.
type Link struct {
	ID               uuid.UUID
	SourceServiceID  uuid.UUID
	TargetServiceID  *uuid.UUID
	TargetNodeID     *uuid.UUID
	Kind             string
	SyncMode         string
	Method           string
	Endpoint         string
	DescriptionRU    string
	ContractKind     string
	ContractRef      string
	CodePath         string
	CodeStart        *int
	CodeEnd          *int
	Confidence       string
	ConfidenceReason string
	Fingerprint      string
	TargetAlias      string
	BrokerProtocol   string
	Direction        string
	APIStyle         string
	PeerConfirmed    bool
	CommitSHA        string
	Active           bool
}

// StubNode это заглушка, на которую ещё смотрит интеграция.
type StubNode struct {
	ID  uuid.UUID
	Key string
}

// World это снимок, по которому считается один проход резолва.
type World struct {
	Services     []ServiceInfo
	Integrations []Link
	Stubs        []StubNode
}

// LinkUpdate меняет уже существующую интеграцию.
type LinkUpdate struct {
	ID              uuid.UUID
	Active          bool
	Confidence      string
	TargetServiceID *uuid.UUID
	StubKey         string
}

// LinkInsert добавляет ребро fan-out, которого ещё нет.
type LinkInsert struct {
	ID              uuid.UUID
	Template        Link
	Confidence      string
	TargetServiceID *uuid.UUID
	StubKey         string
}

// StubSpec это заглушка, которую проход хочет создать или обновить.
type StubSpec struct {
	Key        string
	Label      string
	Ambiguous  bool
	Candidates []uuid.UUID
}

// Replacement это замена заглушки сервисом для SSE.
type Replacement struct {
	StubKey   string
	ServiceID uuid.UUID
}

// Delta это изменения одного прохода. Repo записывает их в одной транзакции.
type Delta struct {
	Updates        []LinkUpdate
	Inserts        []LinkInsert
	Stubs          []StubSpec
	DropStubs      []string
	Events         []Replacement
	EnsureServices []uuid.UUID
}

// CandidateView это кандидат неоднозначной заглушки в ответе API.
type CandidateView struct {
	ServiceID   uuid.UUID
	ServiceName string
	TenantID    uuid.UUID
	TenantName  string
}

// StubView это узел kind=stub для списка админки.
type StubView struct {
	ID         uuid.UUID
	Label      string
	StubKey    string
	Ambiguous  bool
	Stale      bool
	Candidates []CandidateView
}
