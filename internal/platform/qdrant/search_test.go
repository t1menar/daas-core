package qdrant_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/t1menar/daas-core/internal/platform/qdrant"
)

func TestCheckCollectionsOK(t *testing.T) {
	var method, path, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		path = r.URL.Path
		key = r.Header.Get("api-key")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"result":{"collections":[]}}`))
	}))
	t.Cleanup(srv.Close)

	err := qdrant.CheckCollections(context.Background(), srv.URL+"/", "qdrant-placeholder")
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodGet || path != "/collections" || key != "qdrant-placeholder" {
		t.Fatalf("method %s path %s key %s", method, path, key)
	}
}

func TestCheckCollectionsWithoutAPIKey(t *testing.T) {
	var present bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, present = r.Header["Api-Key"]
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	if err := qdrant.CheckCollections(context.Background(), srv.URL, ""); err != nil {
		t.Fatal(err)
	}
	if present {
		t.Fatal("пустой ключ ушёл в заголовок")
	}
}

func TestCheckCollectionsNotReady(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)

	err := qdrant.CheckCollections(context.Background(), srv.URL, "qdrant-placeholder")
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if !called {
		t.Fatal("сервер не вызван")
	}
	if strings.Contains(err.Error(), "qdrant-placeholder") {
		t.Fatalf("ключ в ошибке: %s", err.Error())
	}
}
