package identity_test

import (
	"bytes"
	"context"
	"sort"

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
	name    string
	ct      *string
	ver     *int
	deleted bool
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
	if !ok || row.deleted {
		return identity.Tenant{}, identity.ErrNotFound
	}
	return identity.Tenant{ID: id, Name: row.name, DeployTokenSet: row.ct != nil}, nil
}

func (m *memStore) List(_ context.Context) ([]identity.Tenant, error) {
	if m.fail != nil {
		return nil, m.fail
	}
	items := make([]identity.Tenant, 0)
	for id, row := range m.rows {
		if row.deleted {
			continue
		}
		items = append(items, identity.Tenant{ID: id, Name: row.name, DeployTokenSet: row.ct != nil})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Name == items[j].Name {
			return bytes.Compare(items[i].ID[:], items[j].ID[:]) < 0
		}
		return items[i].Name < items[j].Name
	})
	return items, nil
}

func (m *memStore) Update(_ context.Context, id uuid.UUID, name *string, write *identity.TokenWrite) (identity.Tenant, error) {
	if m.fail != nil {
		return identity.Tenant{}, m.fail
	}
	row, ok := m.rows[id]
	if !ok || row.deleted {
		return identity.Tenant{}, identity.ErrNotFound
	}
	if name != nil && *name != row.name {
		if other, exists := m.by[*name]; exists && other != id {
			return identity.Tenant{}, identity.ErrConflict
		}
		delete(m.by, row.name)
		row.name = *name
		m.by[row.name] = id
	}
	if write != nil {
		row.ct = cloneStr(write.Ciphertext)
		row.ver = cloneInt(write.Version)
	}
	return identity.Tenant{ID: id, Name: row.name, DeployTokenSet: row.ct != nil}, nil
}

func (m *memStore) Delete(_ context.Context, id uuid.UUID, _ string) error {
	if m.fail != nil {
		return m.fail
	}
	row, ok := m.rows[id]
	if !ok || row.deleted {
		return identity.ErrNotFound
	}
	row.deleted = true
	delete(m.by, row.name)
	return nil
}

func (m *memStore) WithToken(_ context.Context, id uuid.UUID, fn func(*identity.TokenRow) error) error {
	if m.fail != nil {
		return m.fail
	}
	row, ok := m.rows[id]
	if !ok || row.deleted {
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
	if !ok || row.deleted || row.ct == nil || row.ver == nil {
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
