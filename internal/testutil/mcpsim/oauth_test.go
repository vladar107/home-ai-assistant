package mcpsim_test

import (
	"encoding/json"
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

func TestOAuthChallenges(t *testing.T) {
	cases := []struct {
		name   string
		config mcpsim.OAuth
		want   string
	}{
		{"full", mcpsim.OAuth{Scopes: []string{"read", "write"}}, `Bearer resource_metadata="PRM", scope="read write"`},
		{"no scopes", mcpsim.OAuth{}, `Bearer resource_metadata="PRM"`},
		{"without scope", mcpsim.OAuth{Scopes: []string{"read"}, Challenge: mcpsim.ChallengeNoScope}, `Bearer resource_metadata="PRM"`},
		{"root PRM only", mcpsim.OAuth{PRM: mcpsim.PRMRootOnly}, `Bearer resource_metadata="ROOT"`},
		{"no PRM", mcpsim.OAuth{Scopes: []string{"read"}, PRM: mcpsim.PRMNone}, `Bearer scope="read"`},
		{"absent", mcpsim.OAuth{Scopes: []string{"read"}, Challenge: mcpsim.ChallengeNone}, ``},
		{"elsewhere", mcpsim.OAuth{ResourceMetadataURL: "https://other.example.com/prm"}, `Bearer resource_metadata="https://other.example.com/prm"`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			sim := mcpsim.New(t)
			test.config.Server = oauthsim.New(t)
			sim.EnableOAuth(test.config)
			want := strings.NewReplacer(`"PRM"`, `"`+sim.PRMURL()+`"`, `"ROOT"`, `"`+sim.RootPRMURL()+`"`).Replace(test.want)

			response := postWith(t, sim.Client(), sim.URL(), initializeBody, "")
			if response.StatusCode != http.StatusUnauthorized || response.Header.Get("WWW-Authenticate") != want {
				t.Fatalf("answered %d with %q, want %q", response.StatusCode, response.Header.Get("WWW-Authenticate"), want)
			}
			response = postWith(t, sim.Client(), sim.URL(), initializeBody, oauthsim.Marker+"-access-0")
			if test.config.Challenge != mcpsim.ChallengeNone && !strings.HasPrefix(response.Header.Get("WWW-Authenticate"), `Bearer error="invalid_token"`) {
				t.Fatalf("an unknown token answered %d with %q", response.StatusCode, response.Header.Get("WWW-Authenticate"))
			}
		})
	}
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

func TestProtectedResourceMetadataVariants(t *testing.T) {
	cases := []struct {
		name       string
		config     func(*mcpsim.Simulator, *oauthsim.Simulator) mcpsim.OAuth
		pathStatus int
		rootStatus int
		check      func(*mcpsim.Simulator, *oauthsim.Simulator, map[string]any) bool
	}{
		{"default", func(*mcpsim.Simulator, *oauthsim.Simulator) mcpsim.OAuth { return mcpsim.OAuth{} }, 200, 200,
			func(sim *mcpsim.Simulator, server *oauthsim.Simulator, document map[string]any) bool {
				return document["resource"] == sim.URL() && list(document["authorization_servers"]) == server.Issuer() &&
					document["scopes_supported"] == nil
			}},
		{"path-inserted only", func(*mcpsim.Simulator, *oauthsim.Simulator) mcpsim.OAuth {
			return mcpsim.OAuth{PRM: mcpsim.PRMPathInsertedOnly, ScopesSupported: []string{"read", "write"}}
		}, 200, 404, func(_ *mcpsim.Simulator, _ *oauthsim.Simulator, document map[string]any) bool {
			return list(document["scopes_supported"]) == "read write"
		}},
		{"root only", func(*mcpsim.Simulator, *oauthsim.Simulator) mcpsim.OAuth {
			return mcpsim.OAuth{PRM: mcpsim.PRMRootOnly}
		}, 404, 200, nil},
		{"none", func(*mcpsim.Simulator, *oauthsim.Simulator) mcpsim.OAuth { return mcpsim.OAuth{PRM: mcpsim.PRMNone} }, 404, 404, nil},
		{"mismatched resource", func(*mcpsim.Simulator, *oauthsim.Simulator) mcpsim.OAuth {
			return mcpsim.OAuth{AdvertisedResource: "https://other.example.com/mcp"}
		}, 200, 200, func(_ *mcpsim.Simulator, _ *oauthsim.Simulator, document map[string]any) bool {
			return document["resource"] == "https://other.example.com/mcp"
		}},
		{"another issuer", func(*mcpsim.Simulator, *oauthsim.Simulator) mcpsim.OAuth {
			return mcpsim.OAuth{AuthorizationServers: []string{oauthsim.WrongIssuer}}
		}, 200, 200, func(_ *mcpsim.Simulator, _ *oauthsim.Simulator, document map[string]any) bool {
			return list(document["authorization_servers"]) == oauthsim.WrongIssuer
		}},
		{"another loopback port", func(_ *mcpsim.Simulator, server *oauthsim.Simulator) mcpsim.OAuth {
			return mcpsim.OAuth{AuthorizationServers: []string{server.OnOtherPort(server.Issuer())}}
		}, 200, 200, func(_ *mcpsim.Simulator, server *oauthsim.Simulator, document map[string]any) bool {
			return list(document["authorization_servers"]) == server.OtherPortURL()
		}},
		{"redirecting", func(*mcpsim.Simulator, *oauthsim.Simulator) mcpsim.OAuth {
			return mcpsim.OAuth{RedirectPRM: "https://elsewhere.example.com/prm"}
		}, 302, 302, nil},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			sim := mcpsim.New(t)
			server := oauthsim.New(t)
			config := test.config(sim, server)
			config.Server = server
			sim.EnableOAuth(config)
			client := server.Client()
			for target, want := range map[string]int{sim.PRMURL(): test.pathStatus, sim.RootPRMURL(): test.rootStatus} {
				response, err := client.Get(target)
				if err != nil {
					t.Fatal(err)
				}
				var document map[string]any
				_ = json.NewDecoder(response.Body).Decode(&document)
				response.Body.Close()
				if response.StatusCode != want {
					t.Fatalf("%s answered %d, want %d", target, response.StatusCode, want)
				}
				if want == http.StatusFound && response.Header.Get("Location") != config.RedirectPRM {
					t.Fatalf("redirected to %q", response.Header.Get("Location"))
				}
				if want == http.StatusOK && test.check != nil && !test.check(sim, server, document) {
					t.Fatalf("%s served %v", target, document)
				}
			}
		})
	}
}

func list(value any) string {
	items, _ := value.([]any)
	words := make([]string, 0, len(items))
	for _, item := range items {
		word, _ := item.(string)
		words = append(words, word)
	}
	return strings.Join(words, " ")
}
