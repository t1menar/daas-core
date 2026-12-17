package postgres_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/t1menar/daas-core/internal/platform/postgres"
	"github.com/t1menar/daas-core/migrations"
)

func TestEmbeddedMigrationMatchesFiles(t *testing.T) {
	root := moduleRoot(t)
	for _, name := range []string{"000001_init.up.sql", "000001_init.down.sql"} {
		embedded, err := migrations.FS.ReadFile(name)
		if err != nil {
			t.Fatalf("embed %s: %v", name, err)
		}
		disk, err := os.ReadFile(filepath.Join(root, "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if string(embedded) != string(disk) {
			t.Fatalf("embed %s разошёлся с файлом на диске", name)
		}
	}
}

func TestMigrateErrorOmitsPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := postgres.Migrate(ctx, "postgres://daas_migrator:pwmigrator@127.0.0.1:1/daas?sslmode=disable")
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if strings.Contains(err.Error(), "pwmigrator") {
		t.Fatalf("пароль в ошибке: %s", err.Error())
	}
}

func TestMigrateHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, err := postgres.Migrate(ctx, "postgres://daas_migrator:pwmigrator@192.0.2.1:5432/daas?sslmode=disable")
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if time.Since(start) > time.Second {
		t.Fatal("отменённый контекст не остановил миграцию")
	}
	if strings.Contains(err.Error(), "pwmigrator") {
		t.Fatalf("пароль в ошибке: %s", err.Error())
	}
}
