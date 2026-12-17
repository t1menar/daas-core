package identity

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/crypto"
	"github.com/t1menar/daas-core/internal/platform/httpx"
)

const maxTenantName = 120

// ErrNotFound значит, что тенанта нет или он удалён.
var ErrNotFound = errors.New("тенант не найден")

// ErrConflict значит, что имя уже занято в организации.
var ErrConflict = errors.New("имя занято")

var errOpen = errors.New("не удалось расшифровать")

// TokenRow это ciphertext и версия ключа одной строки. Changed просит записать строку обратно.
type TokenRow struct {
	Ciphertext *string
	KeyVersion *int
	Changed    bool
}

// Store читает и пишет тенанта. Сценарий ротации сюда не входит.
type Store interface {
	Insert(ctx context.Context, id uuid.UUID, name string, ciphertext *string, version *int) (Tenant, error)
	Get(ctx context.Context, id uuid.UUID) (Tenant, error)
	WithToken(ctx context.Context, id uuid.UUID, fn func(*TokenRow) error) error
}

// Cipher шифрует deploy-токен. Версия 1 - текущий ключ, 0 - предыдущий.
type Cipher interface {
	Encrypt(tenantID uuid.UUID, plaintext string) (string, int, error)
	Decrypt(tenantID uuid.UUID, ciphertext string, version int) (string, error)
	HasPrevious() bool
}

// UseCase это операции тенанта, которые вызывает HTTP.
type UseCase interface {
	CreateTenant(ctx context.Context, name, token string) (Tenant, error)
	GetTenant(ctx context.Context, id uuid.UUID) (Tenant, error)
	GitCredential(ctx context.Context, id uuid.UUID) (*string, error)
}

// Service шифрует токен при создании и отдаёт его внутреннему endpoint.
type Service struct {
	store  Store
	cipher Cipher
}

// NewService собирает use case. store и cipher обязательны.
func NewService(store Store, cipher Cipher) *Service {
	return &Service{store: store, cipher: cipher}
}

// CreateTenant обрезает имя и токен. Пустой токен оставляет колонки пустыми.
func (s *Service) CreateTenant(ctx context.Context, name, token string) (Tenant, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Tenant{}, httpx.NewError("VALIDATION_ERROR", "Поле name обязательно", map[string]any{"field": "name"})
	}
	if utf8.RuneCountInString(name) > maxTenantName {
		return Tenant{}, httpx.NewError("VALIDATION_ERROR", "Поле name заполнено неверно", map[string]any{"field": "name"})
	}
	token = strings.TrimSpace(token)
	id := uuid.New()
	var ciphertext *string
	var version *int
	if token != "" {
		enc, ver, err := s.cipher.Encrypt(id, token)
		if err != nil {
			return Tenant{}, httpx.NewError("INTERNAL", "", nil)
		}
		ciphertext = &enc
		version = &ver
	}
	tenant, err := s.store.Insert(ctx, id, name, ciphertext, version)
	if errors.Is(err, ErrConflict) {
		return Tenant{}, httpx.NewError("CONFLICT", "Имя уже занято", nil)
	}
	if err != nil {
		return Tenant{}, httpx.NewError("INTERNAL", "", nil)
	}
	return tenant, nil
}

// GetTenant возвращает тенанта без секрета.
func (s *Service) GetTenant(ctx context.Context, id uuid.UUID) (Tenant, error) {
	tenant, err := s.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return Tenant{}, httpx.NewError("TENANT_NOT_FOUND", "Тенант не найден", nil)
	}
	if err != nil {
		return Tenant{}, httpx.NewError("INTERNAL", "", nil)
	}
	return tenant, nil
}

// GitCredential расшифровывает токен. Успех предыдущим ключом переписывает ciphertext текущим.
func (s *Service) GitCredential(ctx context.Context, id uuid.UUID) (*string, error) {
	var token *string
	err := s.store.WithToken(ctx, id, func(row *TokenRow) error {
		if row.Ciphertext == nil && row.KeyVersion == nil {
			return nil
		}
		plain, rewrite, err := s.unlock(id, row)
		if err != nil {
			return errOpen
		}
		if rewrite {
			next, version, err := s.cipher.Encrypt(id, plain)
			if err != nil {
				return errStore
			}
			row.Ciphertext = &next
			row.KeyVersion = &version
			row.Changed = true
		}
		value := plain
		token = &value
		return nil
	})
	if err == nil {
		return token, nil
	}
	if errors.Is(err, ErrNotFound) {
		return nil, httpx.NewError("TENANT_NOT_FOUND", "Тенант не найден", nil)
	}
	if errors.Is(err, errOpen) {
		slog.Error("git-credential", "code", "TOKEN_DECRYPT_FAILED", "tenant_id", id.String(), "trace_id", httpx.TraceID(ctx))
		return nil, httpx.NewError("TOKEN_DECRYPT_FAILED", "Токен не расшифрован", nil)
	}
	return nil, httpx.NewError("INTERNAL", "", nil)
}

func (s *Service) unlock(id uuid.UUID, row *TokenRow) (string, bool, error) {
	if row.Ciphertext == nil || row.KeyVersion == nil {
		return "", false, errOpen
	}
	switch *row.KeyVersion {
	case crypto.VersionCurrent:
		plain, err := s.cipher.Decrypt(id, *row.Ciphertext, crypto.VersionCurrent)
		if err == nil {
			return plain, false, nil
		}
		if !s.cipher.HasPrevious() {
			return "", false, errOpen
		}
		plain, err = s.cipher.Decrypt(id, *row.Ciphertext, crypto.VersionPrevious)
		if err != nil {
			return "", false, errOpen
		}
		return plain, true, nil
	case crypto.VersionPrevious:
		plain, err := s.cipher.Decrypt(id, *row.Ciphertext, crypto.VersionPrevious)
		if err != nil {
			return "", false, errOpen
		}
		return plain, true, nil
	default:
		return "", false, errOpen
	}
}
