// Package catalog хранит сервис, паспорт и связанные справочники.
package catalog

import "github.com/google/uuid"

const (
	// KindInit это первая задача сервиса.
	KindInit = "init"
	// StatusQueued значит, что job ждёт воркер.
	StatusQueued = "queued"
	// BranchDefault значит, что ветку ещё выберет анализатор.
	BranchDefault = "default"
	// BranchExplicit значит, что ветку задал запрос.
	BranchExplicit = "explicit"
	// OriginManual это строка паспорта, которую ввёл человек.
	OriginManual = "manual"
	// OriginAuto это строка паспорта, которую записал анализатор.
	OriginAuto = "auto"
)

// Service это карточка в списке. Секретов и значений env здесь нет.
type Service struct {
	ID                 uuid.UUID
	TenantID           uuid.UUID
	Name               string
	RepoURL            string
	RepoPath           string
	TargetBranch       string
	TargetBranchSource string
	Staleness          string
	LastDocumentedSHA  *string
	LatestJobStatus    *string
}

// Page это страница списка. NextCursor пуст, если страница последняя.
type Page struct {
	Items      []Service
	NextCursor *uuid.UUID
}

// LogGroup это группа логов паспорта.
type LogGroup struct {
	Source      string
	System      string
	Selector    string
	Description string
}

// Link это ссылка паспорта.
type Link struct {
	Source string
	Title  string
	URL    string
	Kind   string
}

// KeyEnv это имя переменной без значения.
type KeyEnv struct {
	Source      string
	Name        string
	Description string
}

// Job это задача, которую каталог ставит вместе с сервисом.
type Job struct {
	ID      uuid.UUID
	Kind    string
	Status  string
	Attempt int
}

// Outbox это одна строка outbox. Брокер и SSE не смешиваются в одной строке.
type Outbox struct {
	Exchange   string
	RoutingKey string
	SSEEvent   string
	State      string
	Payload    []byte
}

// Record это набор строк одной транзакции создания.
type Record struct {
	ID                 uuid.UUID
	TenantID           uuid.UUID
	Name               string
	Team               string
	Description        string
	RepoURL            string
	RepoPath           string
	TargetBranch       string
	TargetBranchSource string
	Aliases            []string
	LogGroups          []LogGroup
	Links              []Link
	KeyEnv             []KeyEnv
	Job                Job
	Broker             Outbox
	SSE                Outbox
}

// CreateInput это поля создания. TraceID приходит из HTTP, не из тела.
type CreateInput struct {
	TenantID     uuid.UUID
	Name         string
	RepoURL      string
	RepoPath     string
	TargetBranch string
	Team         string
	Description  string
	Aliases      []string
	LogGroups    []LogGroup
	Links        []Link
	KeyEnv       []KeyEnv
	TraceID      string
}

// Accepted это ответ о поставленной инициализации.
type Accepted struct {
	ServiceID          uuid.UUID
	JobID              uuid.UUID
	TargetBranch       string
	TargetBranchSource string
	Status             string
}

// StackItem это технология сервиса. Версия может быть пустой.
type StackItem struct {
	Name    string
	Version string
}

// Database это база паспорта. Строки подключения здесь нет.
type Database struct {
	Engine      string
	Name        string
	Description string
}

// Broker это очередь или топик паспорта.
type Broker struct {
	Kind        string
	Name        string
	Description string
}

// Passport это собранный паспорт. У key_env нет значения переменной.
type Passport struct {
	ServiceID          uuid.UUID
	Name               string
	Aliases            []string
	TenantID           uuid.UUID
	TenantName         string
	Team               string
	Description        string
	Stack              []StackItem
	RepoURL            string
	RepoPath           string
	TargetBranch       string
	TargetBranchSource string
	Databases          []Database
	Brokers            []Broker
	LogGroups          []LogGroup
	KeyEnv             []KeyEnv
	Links              []Link
	Staleness          string
	StalenessReason    *string
	LastDocumentedSHA  *string
}

// PatchInput это правка из JSON. Nil значит, что поля в теле не было.
type PatchInput struct {
	Team         *string
	Description  *string
	Aliases      *[]string
	TargetBranch *string
	LogGroups    *[]LogGroup
	Links        *[]Link
	KeyEnv       *[]KeyEnv
}

// Patch это проверенная правка. Пустой срез заменяет набор, nil его не трогает.
type Patch struct {
	Team         *string
	Description  *string
	Aliases      *[]string
	TargetBranch *string
	LogGroups    *[]LogGroup
	Links        *[]Link
	KeyEnv       *[]KeyEnv
}
