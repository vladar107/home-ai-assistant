package mcpsim_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

const (
	initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{}}}`
	callBody       = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_note","arguments":{}}}`
)

func postWith(t *testing.T, client *http.Client, target, body, token string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func TestOAuthAcceptsOnlyLiveTokensForItsResource(t *testing.T) {
	sim := mcpsim.NewTLS(t)
	server := oauthsim.New(t, oauthsim.WithTLS())
	other := oauthsim.New(t)
	sim.EnableOAuth(mcpsim.OAuth{Server: server})
	sim.SetTools([]mcpsim.Tool{{Name: "write_note"}}, 0)
	sim.SetResult("write_note", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("written")}})

	valid := server.Issue(oauthsim.ClientID, sim.URL(), "read")
	if !strings.HasPrefix(sim.URL(), "https://") {
		t.Fatalf("URL = %s", sim.URL())
	}
	tokens := map[string]struct {
		token string
		want  int
	}{
		"valid":            {valid.AccessToken, http.StatusOK},
		"another resource": {server.Issue(oauthsim.ClientID, "https://other.example.com/mcp", "read").AccessToken, http.StatusUnauthorized},
		"another issuer":   {other.Issue(oauthsim.ClientID, sim.URL(), "read").AccessToken, http.StatusUnauthorized},
		"a refresh token":  {valid.RefreshToken, http.StatusUnauthorized},
		"not issued":       {oauthsim.Marker + "-access-0", http.StatusUnauthorized},
		"no token":         {"", http.StatusUnauthorized},
	}
	for name, test := range tokens {
		if got := postWith(t, sim.Client(), sim.URL(), initializeBody, test.token).StatusCode; got != test.want {
			t.Fatalf("%s: answered %d, want %d", name, got, test.want)
		}
	}
	if got := postWith(t, sim.Client(), sim.URL(), callBody, valid.AccessToken).StatusCode; got != http.StatusOK {
		t.Fatalf("a call answered %d", got)
	}

	sim.RequireScopes("write_note", "write")
	response := postWith(t, sim.Client(), sim.URL(), callBody, valid.AccessToken)
	want := `Bearer error="insufficient_scope", resource_metadata="` + sim.PRMURL() + `", scope="write"`
	if response.StatusCode != http.StatusForbidden || response.Header.Get("WWW-Authenticate") != want {
		t.Fatalf("a call without the scope answered %d with %q", response.StatusCode, response.Header.Get("WWW-Authenticate"))
	}
	broader := server.Issue(oauthsim.ClientID, sim.URL(), "read", "write")
	if got := postWith(t, sim.Client(), sim.URL(), callBody, broader.AccessToken).StatusCode; got != http.StatusOK {
		t.Fatalf("a call with the scope answered %d", got)
	}

	server.ExpireAccessTokens()
	if got := postWith(t, sim.Client(), sim.URL(), initializeBody, broader.AccessToken).StatusCode; got != http.StatusUnauthorized {
		t.Fatalf("an expired token answered %d", got)
	}
}
