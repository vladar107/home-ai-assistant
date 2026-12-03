package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/observability"
)

type readyChecker struct{}

func (readyChecker) Ready(context.Context) error { return nil }

func call(t *testing.T, method, url string, body any) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%s %s content type = %q", method, url, response.Header.Get("Content-Type"))
	}
	if err := json.NewDecoder(response.Body).Decode(body); err != nil {
		t.Fatalf("%s %s: decode: %v", method, url, err)
	}
	return response.StatusCode
}

// Without the event service the listener serves health alone, and the removed backlog API is gone.
func TestHTTPHandlerWithoutEventsServesOnlyHealth(t *testing.T) {
	server := httptest.NewServer(httpHandler(readyChecker{}, observability.Noop(), nil))
	t.Cleanup(server.Close)

	var health struct {
		Status string `json:"status"`
	}
	if status := call(t, http.MethodGet, server.URL+"/healthz", &health); status != http.StatusOK || health.Status != "ok" {
		t.Fatalf("healthz = %d %+v", status, health)
	}
	for _, path := range []string{"/api/events", "/api/backlog"} {
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s = %d", path, response.StatusCode)
		}
	}
}
