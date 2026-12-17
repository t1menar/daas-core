package postgres

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactRemovesPassword(t *testing.T) {
	dsn := "postgres://daas_migrator:pwmigrator@127.0.0.1:5432/daas?sslmode=disable"
	err := redact(dsn, errors.New("fail "+withConnectTimeout(dsn)+" pwmigrator"))
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if strings.Contains(err.Error(), "pwmigrator") || strings.Contains(err.Error(), "5432/daas") {
		t.Fatalf("секрет в ошибке: %s", err.Error())
	}
}

func TestRedactTruncatesAfterRemovingPassword(t *testing.T) {
	dsn := "postgres://daas_migrator:pwmigrator@127.0.0.1:5432/daas?sslmode=disable"
	err := redact(dsn, errors.New(strings.Repeat("а", 600)+"pwmigrator"))
	if strings.Contains(err.Error(), "pwmigrator") {
		t.Fatalf("пароль остался: %s", err.Error())
	}
	if n := utf8.RuneCountInString(err.Error()); n > redactedErrLimit+len("...") {
		t.Fatalf("длина %d", n)
	}
}
