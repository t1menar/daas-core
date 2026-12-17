package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackageTree(t *testing.T) {
	root := moduleRoot(t)
	required := []string{
		"cmd/core/main.go",
		"internal/platform/config/config.go",
		"internal/platform/log/log.go",
		"internal/platform/httpx/router.go",
		"internal/platform/httpx/error.go",
		"internal/platform/postgres/db.go",
		"internal/platform/rabbit/client.go",
		"internal/platform/qdrant/search.go",
		"internal/platform/crypto/token.go",
		"internal/platform/outbox/dispatcher.go",
		"internal/identity/model.go",
		"internal/identity/service.go",
		"internal/identity/repo.go",
		"internal/identity/handler.go",
		"internal/catalog/model.go",
		"internal/catalog/service.go",
		"internal/catalog/repo.go",
		"internal/catalog/handler.go",
		"internal/docs/model.go",
		"internal/docs/service.go",
		"internal/docs/repo.go",
		"internal/docs/handler.go",
		"internal/graph/model.go",
		"internal/graph/service.go",
		"internal/graph/repo.go",
		"internal/graph/handler.go",
		"internal/resolver/service.go",
		"internal/resolver/repo.go",
		"internal/resolver/worker.go",
		"internal/search/service.go",
		"internal/search/handler.go",
		"internal/ci/service.go",
		"internal/ci/handler.go",
		"internal/ci/batcher.go",
		"internal/ops/service.go",
		"internal/ops/handler.go",
		"internal/ops/dlq_worker.go",
		"internal/ops/reaper.go",
		"internal/sse/handler.go",
		"migrations/000001_init.up.sql",
		"migrations/000001_init.down.sql",
		"contracts/routes.txt",
		".golangci.yml",
		"Dockerfile",
		"README.md",
	}
	for _, rel := range required {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("нет файла %s", rel)
		}
	}
}

func TestLayerImports(t *testing.T) {
	root := moduleRoot(t)
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		base := filepath.Base(path)
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("чтение %s: %v", path, err)
		}
		if base == "model.go" && strings.Contains(string(src), "json:") {
			t.Errorf("%s: у модели домена не должно быть json-тегов", rel(root, path))
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("разбор %s: %v", path, err)
		}
		for _, imp := range file.Imports {
			imported := strings.Trim(imp.Path.Value, `"`)
			switch base {
			case "handler.go":
				if strings.Contains(imported, "pgx") {
					t.Errorf("%s импортирует %s", rel(root, path), imported)
				}
			case "repo.go":
				if imported == "net/http" || strings.HasPrefix(imported, "net/http/") {
					t.Errorf("%s импортирует %s", rel(root, path), imported)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGolangciSet(t *testing.T) {
	root := moduleRoot(t)
	body, err := os.ReadFile(filepath.Join(root, ".golangci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "timeout: 5m") {
		t.Fatal("таймаут линтера не 5m")
	}
	for _, name := range []string{
		"errcheck", "govet", "staticcheck", "revive", "ineffassign", "unused", "gofmt", "goimports",
	} {
		if !strings.Contains(text, "- "+name) {
			t.Errorf("в .golangci.yml нет %s", name)
		}
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod не найден")
		}
		dir = parent
	}
}

func rel(root, path string) string {
	out, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return out
}
