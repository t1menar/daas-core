// Package docs хранит разделы документации и их версии.
package docs

import (
	"time"

	"github.com/google/uuid"
)

// Head это строка оглавления. Тела раздела здесь нет.
type Head struct {
	Slug       string
	Title      string
	ParentSlug *string
	Position   int
}

// SourceRef это файл и строки, на которые опирается раздел.
type SourceRef struct {
	Path      string
	StartLine int
	EndLine   int
}

// Section это текущий раздел сервиса.
type Section struct {
	Slug       string
	Title      string
	ParentSlug *string
	Position   int
	BodyMD     string
	BodyHash   string
	CommitSHA  *string
	SourceRefs []SourceRef
}

// Version это снимок раздела. Порядок задаёт use case: от новой к старой.
type Version struct {
	ID        uuid.UUID
	Slug      string
	Title     string
	BodyMD    string
	CommitSHA *string
	Source    string
	CreatedAt time.Time
}
