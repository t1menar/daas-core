package qdrant

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

var errUnavailable = errors.New("qdrant: недоступен")

// CheckCollections выполняет GET {base}/collections. Текст ошибки не содержит ключ.
func CheckCollections(ctx context.Context, baseURL, apiKey string) error {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return errUnavailable
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/collections"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return errUnavailable
	}
	if apiKey != "" {
		req.Header.Set("api-key", apiKey)
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return errUnavailable
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return errUnavailable
	}
	return nil
}
