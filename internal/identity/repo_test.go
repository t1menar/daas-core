package identity_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/identity"
)

func TestRepoRejectsUnpairedToken(t *testing.T) {
	repo := identity.NewRepo("postgres://daas_core:super-secret-password@127.0.0.1:1/daas?sslmode=disable")
	ciphertext := "v1:orphan"
	_, err := repo.Insert(context.Background(), uuid.New(), "shop", &ciphertext, nil)
	if err == nil {
		t.Fatal("пара без версии принята")
	}
	if strings.Contains(err.Error(), "super-secret-password") || strings.Contains(err.Error(), ciphertext) {
		t.Fatalf("секрет в ошибке %v", err)
	}
	_, err = repo.Update(context.Background(), uuid.New(), nil, &identity.TokenWrite{Ciphertext: &ciphertext})
	if err == nil || strings.Contains(err.Error(), ciphertext) {
		t.Fatalf("пара update %v", err)
	}
}

func TestRepoConnectHidesPassword(t *testing.T) {
	const password = "super-secret-password"
	repo := identity.NewRepo("postgres://daas_core:" + password + "@127.0.0.1:1/daas?sslmode=disable&connect_timeout=1")
	ctx := context.Background()
	_, err := repo.Insert(ctx, uuid.New(), "shop", nil, nil)
	assertHidden(t, err, password)
	_, err = repo.Get(ctx, uuid.New())
	assertHidden(t, err, password)
	_, err = repo.List(ctx)
	assertHidden(t, err, password)
	_, err = repo.Update(ctx, uuid.New(), nil, nil)
	assertHidden(t, err, password)
	err = repo.Delete(ctx, uuid.New(), "")
	assertHidden(t, err, password)
	err = repo.WithToken(ctx, uuid.New(), func(*identity.TokenRow) error { return nil })
	assertHidden(t, err, password)
}

func assertHidden(t *testing.T, err error, secret string) {
	t.Helper()
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("ошибка %v", err)
	}
}
