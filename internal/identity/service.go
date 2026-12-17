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

// TokenWrite задаёт колонки токена. Оба указателя nil стирают токен.
type TokenWrite struct {
	Ciphertext *string
	Version    *int
}

// TenantPatch это поля PATCH. Nil значит, что ключа в JSON не было.
type TenantPatch struct {
	Name        *string
	DeployToken *string
	ClearToken  bool
}

// Store читает и пишет тенанта. Сценарий ротации сюда не входит.
type Store interface {
	Insert(ctx context.Context, id uuid.UUID, name string, ciphertext *string, version *int) (Tenant, error)
	Get(ctx context.Context, id uuid.UUID) (Tenant, error)
	List(ctx context.Context) ([]Tenant, error)
	Update(ctx context.Context, id uuid.UUID, name *string, write *TokenWrite) (Tenant, error)
	Delete(ctx context.Context, id uuid.UUID, traceID string) error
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
	ListTenants(ctx context.Context) ([]Tenant, error)
	GetTenant(ctx context.Context, id uuid.UUID) (Tenant, error)
	PatchTenant(ctx context.Context, id uuid.UUID, patch TenantPatch) (Tenant, error)
	DeleteTenant(ctx context.Context, id uuid.UUID) error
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

// ListTenants возвращает живых тенантов по имени, затем по id. Секрета в элементах нет.
func (s *Service) ListTenants(ctx context.Context) ([]Tenant, error) {
	items, err := s.store.List(ctx)
	if err != nil {
		return nil, httpx.NewError("INTERNAL", "", nil)
	}
	if items == nil {
		items = []Tenant{}
	}
	return items, nil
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

// PatchTenant меняет только переданные поля. Пустой токен не стирает секрет: для этого ClearToken.
func (s *Service) PatchTenant(ctx context.Context, id uuid.UUID, patch TenantPatch) (Tenant, error) {
	name, err := patchName(patch.Name)
	if err != nil {
		return Tenant{}, err
	}
	write, err := s.patchToken(id, patch)
	if err != nil {
		return Tenant{}, err
	}
	tenant, err := s.store.Update(ctx, id, name, write)
	if errors.Is(err, ErrNotFound) {
		return Tenant{}, httpx.NewError("TENANT_NOT_FOUND", "Тенант не найден", nil)
	}
	if errors.Is(err, ErrConflict) {
		return Tenant{}, httpx.NewError("CONFLICT", "Имя уже занято", nil)
	}
	if err != nil {
		return Tenant{}, httpx.NewError("INTERNAL", "", nil)
	}
	return tenant, nil
}

// DeleteTenant помечает тенант удалённым и тем же правилом снимает его сервисы.
func (s *Service) DeleteTenant(ctx context.Context, id uuid.UUID) error {
	err := s.store.Delete(ctx, id, httpx.TraceID(ctx))
	if errors.Is(err, ErrNotFound) {
		return httpx.NewError("TENANT_NOT_FOUND", "Тенант не найден", nil)
	}
	if err != nil {
		return httpx.NewError("INTERNAL", "", nil)
	}
	return nil
}

func patchName(name *string) (*string, error) {
	if name == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*name)
	if trimmed == "" {
		return nil, httpx.NewError("VALIDATION_ERROR", "Поле name обязательно", map[string]any{"field": "name"})
	}
	if utf8.RuneCountInString(trimmed) > maxTenantName {
		return nil, httpx.NewError("VALIDATION_ERROR", "Поле name заполнено неверно", map[string]any{"field": "name"})
	}
	return &trimmed, nil
}

func (s *Service) patchToken(id uuid.UUID, patch TenantPatch) (*TokenWrite, error) {
	token := ""
	if patch.DeployToken != nil {
		token = strings.TrimSpace(*patch.DeployToken)
	}
	if patch.ClearToken && token != "" {
		return nil, httpx.NewError("VALIDATION_ERROR", "Нельзя одновременно записать и стереть токен", nil)
	}
	if patch.ClearToken {
		return &TokenWrite{}, nil
	}
	if token == "" {
		return nil, nil
	}
	enc, ver, err := s.cipher.Encrypt(id, token)
	if err != nil {
		return nil, httpx.NewError("INTERNAL", "", nil)
	}
	return &TokenWrite{Ciphertext: &enc, Version: &ver}, nil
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
