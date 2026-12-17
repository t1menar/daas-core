package identity_test

import (
	"context"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/identity"
	"github.com/t1menar/daas-core/internal/platform/crypto"
)

type memStore struct {
	rows map[uuid.UUID]*stored
	by   map[string]uuid.UUID
	fail error
}

type stored struct {
	name string
	ct   *string
	ver  *int
}

func newMem() *memStore {
	return &memStore{
		rows: map[uuid.UUID]*stored{},
		by:   map[string]uuid.UUID{},
	}
}

func (m *memStore) Insert(_ context.Context, id uuid.UUID, name string, ciphertext *string, version *int) (identity.Tenant, error) {
	if m.fail != nil {
		return identity.Tenant{}, m.fail
	}
	if _, ok := m.by[name]; ok {
		return identity.Tenant{}, identity.ErrConflict
	}
	m.rows[id] = &stored{name: name, ct: cloneStr(ciphertext), ver: cloneInt(version)}
	m.by[name] = id
	return identity.Tenant{ID: id, Name: name, DeployTokenSet: ciphertext != nil}, nil
}

func (m *memStore) Get(_ context.Context, id uuid.UUID) (identity.Tenant, error) {
	if m.fail != nil {
		return identity.Tenant{}, m.fail
	}
	row, ok := m.rows[id]
	if !ok {
		return identity.Tenant{}, identity.ErrNotFound
	}
	return identity.Tenant{ID: id, Name: row.name, DeployTokenSet: row.ct != nil}, nil
}

func (m *memStore) WithToken(_ context.Context, id uuid.UUID, fn func(*identity.TokenRow) error) error {
	if m.fail != nil {
		return m.fail
	}
	row, ok := m.rows[id]
	if !ok {
		return identity.ErrNotFound
	}
	view := &identity.TokenRow{Ciphertext: cloneStr(row.ct), KeyVersion: cloneInt(row.ver)}
	if err := fn(view); err != nil {
		return err
	}
	if view.Changed {
		row.ct = cloneStr(view.Ciphertext)
		row.ver = cloneInt(view.KeyVersion)
	}
	return nil
}

func (m *memStore) put(id uuid.UUID, name, ciphertext string, version int) {
	ct := ciphertext
	ver := version
	m.rows[id] = &stored{name: name, ct: &ct, ver: &ver}
	m.by[name] = id
}

func (m *memStore) snapshot(id uuid.UUID) (string, int, bool) {
	row, ok := m.rows[id]
	if !ok || row.ct == nil || row.ver == nil {
		return "", 0, false
	}
	return *row.ct, *row.ver, true
}

type spyCipher struct {
	plain         string
	hasPrev       bool
	failCurrent   bool
	failPrevious  bool
	encryptErr    error
	decrypts      []int
	encrypts      int
	lastPlain     string
	lastTenant    uuid.UUID
	rewritten     string
	encryptResult string
}

func (s *spyCipher) Encrypt(id uuid.UUID, plaintext string) (string, int, error) {
	s.encrypts++
	s.lastPlain = plaintext
	s.lastTenant = id
	if s.encryptErr != nil {
		return "", 0, s.encryptErr
	}
	if s.encryptResult != "" {
		s.rewritten = s.encryptResult
	} else {
		s.rewritten = "v1:rewritten-" + plaintext
	}
	return s.rewritten, crypto.VersionCurrent, nil
}

func (s *spyCipher) Decrypt(id uuid.UUID, _ string, version int) (string, error) {
	s.decrypts = append(s.decrypts, version)
	s.lastTenant = id
	switch version {
	case crypto.VersionCurrent:
		if s.failCurrent {
			return "", crypto.ErrDecrypt
		}
		return s.plain, nil
	case crypto.VersionPrevious:
		if !s.hasPrev {
			return "", crypto.ErrKeyMissing
		}
		if s.failPrevious {
			return "", crypto.ErrDecrypt
		}
		return s.plain, nil
	default:
		return "", crypto.ErrKeyMissing
	}
}

func (s *spyCipher) HasPrevious() bool { return s.hasPrev }

func cloneStr(src *string) *string {
	if src == nil {
		return nil
	}
	out := *src
	return &out
}

func cloneInt(src *int) *int {
	if src == nil {
		return nil
	}
	out := *src
	return &out
}
