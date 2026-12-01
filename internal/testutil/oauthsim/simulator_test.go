package oauthsim_test

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

const (
	resource = "https://mcp.example.com/mcp"
	verifier = "a-verifier-of-at-least-forty-three-characters-0123456789"
)

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func authorizeQuery() url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {oauthsim.ClientID},
		"redirect_uri":          {oauthsim.RedirectURL},
		"code_challenge":        {challenge(verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {"state-1"},
		"resource":              {resource},
		"scope":                 {"read"},
	}
}

// authorize plays the browser and returns the query the redirect carries.
func authorize(t *testing.T, sim *oauthsim.Simulator, query url.Values) url.Values {
	t.Helper()
	location, err := sim.Visit(sim.AuthorizationEndpoint() + "?" + query.Encode())
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(location, oauthsim.RedirectURL+"?") && !strings.HasPrefix(location, query.Get("redirect_uri")+"?") {
		t.Fatalf("redirected to another address")
	}
	return redirect.Query()
}

func code(t *testing.T, sim *oauthsim.Simulator) string {
	t.Helper()
	answer := authorize(t, sim, authorizeQuery())
	if answer.Get("code") == "" {
		t.Fatalf("authorize answered error %q", answer.Get("error"))
	}
	return answer.Get("code")
}

func exchangeForm(code string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {oauthsim.RedirectURL},
		"resource":      {resource},
		"client_id":     {oauthsim.ClientID},
	}
}

type tokenAnswer struct {
	status int
	header http.Header
	body   map[string]any
}

func postToken(t *testing.T, sim *oauthsim.Simulator, form url.Values, basic ...string) tokenAnswer {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, sim.TokenEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if len(basic) == 2 {
		request.SetBasicAuth(url.QueryEscape(basic[0]), url.QueryEscape(basic[1]))
	}
	response, err := sim.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer := tokenAnswer{status: response.StatusCode, header: response.Header}
	_ = json.NewDecoder(response.Body).Decode(&answer.body)
	return answer
}

func TestCodeExchangeChecksTheVerifierResourceAndRedirect(t *testing.T) {
	variants := map[string][]oauthsim.Option{
		"plain":            nil,
		"tls":              {oauthsim.WithTLS()},
		"tls, issuer path": {oauthsim.WithTLS(), oauthsim.WithIssuerPath("tenant")},
	}
	cases := []struct {
		name  string
		edit  func(url.Values)
		error string
	}{
		{"correct", func(url.Values) {}, ""},
		{"wrong verifier", func(form url.Values) { form.Set("code_verifier", verifier+"x") }, "invalid_grant"},
		{"no verifier", func(form url.Values) { form.Del("code_verifier") }, "invalid_grant"},
		{"wrong resource", func(form url.Values) { form.Set("resource", "https://other.example.com/mcp") }, "invalid_target"},
		{"no resource", func(form url.Values) { form.Del("resource") }, "invalid_target"},
		{"wrong redirect", func(form url.Values) { form.Set("redirect_uri", "http://127.0.0.1:1/other") }, "invalid_grant"},
		{"unknown code", func(form url.Values) { form.Set("code", oauthsim.Marker+"-code-0") }, "invalid_grant"},
		{"unknown client", func(form url.Values) { form.Set("client_id", "someone-else") }, "invalid_client"},
	}
	for name, opts := range variants {
		for _, test := range cases {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				sim := oauthsim.New(t, opts...)
				sim.AddResource(resource)
				form := exchangeForm(code(t, sim))
				test.edit(form)
				answer := postToken(t, sim, form)
				if test.error != "" {
					if answer.status/100 != 4 || answer.body["error"] != test.error || answer.body["access_token"] != nil {
						t.Fatalf("answered %d %v, want %s", answer.status, answer.body["error"], test.error)
					}
					return
				}
				access, _ := answer.body["access_token"].(string)
				refresh, _ := answer.body["refresh_token"].(string)
				if answer.status != http.StatusOK || answer.body["token_type"] != "Bearer" || answer.body["scope"] != "read" ||
					!strings.Contains(access, oauthsim.Marker) || !strings.Contains(refresh, oauthsim.Marker) ||
					!strings.Contains(form.Get("code"), oauthsim.Marker) {
					t.Fatalf("answered %d with %v", answer.status, answer.body)
				}
				info, live := sim.Introspect(access)
				if !live || info.Resource != resource || info.Issuer != sim.Issuer() || info.ClientID != oauthsim.ClientID || strings.Join(info.Scopes, " ") != "read" {
					t.Fatalf("introspection = %+v, %v", info, live)
				}
				if again := postToken(t, sim, form); again.body["error"] != "invalid_grant" {
					t.Fatalf("a reused code answered %d", again.status)
				}
				requests := sim.TokenRequests()
				if len(requests) != 2 || requests[0].GrantType != "authorization_code" || requests[0].AuthMethod != "none" ||
					requests[0].Form.Get("code_verifier") != verifier || requests[0].Status != http.StatusOK {
					t.Fatalf("token requests = %+v", requests)
				}
			})
		}
	}
}

func TestRefreshRotatesAndRefusesTheOldToken(t *testing.T) {
	sim := oauthsim.New(t)
	first := postToken(t, sim, exchangeForm(code(t, sim))).body["refresh_token"].(string)
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {first}, "resource": {resource}, "client_id": {oauthsim.ClientID}}

	withoutResource := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {first}, "client_id": {oauthsim.ClientID}}
	if answer := postToken(t, sim, withoutResource); answer.body["error"] != "invalid_target" {
		t.Fatalf("a refresh without resource answered %d %v", answer.status, answer.body)
	}
	rotated := postToken(t, sim, refresh)
	second, _ := rotated.body["refresh_token"].(string)
	if rotated.status != http.StatusOK || second == "" || second == first || !strings.Contains(second, oauthsim.Marker) {
		t.Fatalf("refresh answered %d %v", rotated.status, rotated.body)
	}
	if answer := postToken(t, sim, refresh); answer.status != http.StatusBadRequest || answer.body["error"] != "invalid_grant" {
		t.Fatalf("the rotated-out token answered %d %v", answer.status, answer.body)
	}
	if sim.RefreshTokenLive(first) || !sim.RefreshTokenLive(second) || sim.Refreshes() != 1 {
		t.Fatalf("live: first %v, second %v; refreshes %d", sim.RefreshTokenLive(first), sim.RefreshTokenLive(second), sim.Refreshes())
	}
	if _, live := sim.Introspect(rotated.body["access_token"].(string)); !live {
		t.Fatal("the refreshed access token is not live")
	}

	sim.SetRefreshTokens(false)
	refresh.Set("refresh_token", second)
	kept := postToken(t, sim, refresh)
	if kept.status != http.StatusOK || kept.body["refresh_token"] != nil || !sim.RefreshTokenLive(second) {
		t.Fatalf("a refresh without rotation answered %d %v", kept.status, kept.body)
	}
}

func TestClientAuthenticationMethods(t *testing.T) {
	sim := oauthsim.New(t)
	sim.AddClient(oauthsim.Client{ID: "basic-client", Secret: oauthsim.ClientSecret, RedirectURIs: []string{oauthsim.RedirectURL}})
	sim.AddClient(oauthsim.Client{ID: "post-client", Secret: oauthsim.ClientSecret, AuthMethod: "client_secret_post", RedirectURIs: []string{oauthsim.RedirectURL}})

	exchange := func(client string, auth func(url.Values) []string) tokenAnswer {
		query := authorizeQuery()
		query.Set("client_id", client)
		form := exchangeForm(authorize(t, sim, query).Get("code"))
		form.Set("client_id", client)
		return postToken(t, sim, form, auth(form)...)
	}
	basic := func(id, secret string) func(url.Values) []string {
		return func(form url.Values) []string { form.Del("client_id"); return []string{id, secret} }
	}
	post := func(secret string) func(url.Values) []string {
		return func(form url.Values) []string { form.Set("client_secret", secret); return nil }
	}
	none := func(url.Values) []string { return nil }
	cases := []struct {
		name   string
		client string
		auth   func(url.Values) []string
		status int
		method string
	}{
		{"basic", "basic-client", basic("basic-client", oauthsim.ClientSecret), http.StatusOK, "client_secret_basic"},
		{"basic, wrong secret", "basic-client", basic("basic-client", "wrong"), http.StatusUnauthorized, "client_secret_basic"},
		{"basic client posting", "basic-client", post(oauthsim.ClientSecret), http.StatusUnauthorized, "client_secret_post"},
		{"basic client without a secret", "basic-client", none, http.StatusUnauthorized, "none"},
		{"post", "post-client", post(oauthsim.ClientSecret), http.StatusOK, "client_secret_post"},
		{"post client using basic", "post-client", basic("post-client", oauthsim.ClientSecret), http.StatusUnauthorized, "client_secret_basic"},
		{"public", oauthsim.ClientID, none, http.StatusOK, "none"},
		{"public client with a secret", oauthsim.ClientID, post("anything"), http.StatusUnauthorized, "client_secret_post"},
	}
	for _, test := range cases {
		answer := exchange(test.client, test.auth)
		requests := sim.TokenRequests()
		if answer.status != test.status || requests[len(requests)-1].AuthMethod != test.method {
			t.Fatalf("%s: answered %d %v as %s", test.name, answer.status, answer.body, requests[len(requests)-1].AuthMethod)
		}
		if test.status == http.StatusUnauthorized && answer.body["error"] != "invalid_client" {
			t.Fatalf("%s: answered %v", test.name, answer.body)
		}
	}
}

func TestAuthorizeRedirects(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*oauthsim.Simulator)
		edit  func(url.Values)
		want  url.Values
	}{
		{"approved", nil, nil, url.Values{"state": {"state-1"}, "iss": {"ISSUER"}}},
		{"iss not advertised", func(sim *oauthsim.Simulator) {
			sim.EditMetadata(func(m *oauthsim.Metadata) { m.AuthorizationResponseIssParameterSupported = false })
		}, nil, url.Values{"state": {"state-1"}}},
		{"iss correct though not advertised", func(sim *oauthsim.Simulator) {
			sim.EditMetadata(func(m *oauthsim.Metadata) { m.AuthorizationResponseIssParameterSupported = false })
			sim.SetIss(oauthsim.IssCorrect)
		}, nil, url.Values{"state": {"state-1"}, "iss": {"ISSUER"}}},
		{"iss wrong", func(sim *oauthsim.Simulator) { sim.SetIss(oauthsim.IssWrong) }, nil,
			url.Values{"state": {"state-1"}, "iss": {oauthsim.WrongIssuer}}},
		{"iss absent", func(sim *oauthsim.Simulator) { sim.SetIss(oauthsim.IssAbsent) }, nil, url.Values{"state": {"state-1"}}},
		{"denied", func(sim *oauthsim.Simulator) { sim.SetDenied(true) }, nil,
			url.Values{"state": {"state-1"}, "iss": {"ISSUER"}, "error": {"access_denied"}}},
		{"plain PKCE", nil, func(query url.Values) { query.Set("code_challenge_method", "plain") },
			url.Values{"state": {"state-1"}, "iss": {"ISSUER"}, "error": {"invalid_request"}}},
		{"no PKCE", nil, func(query url.Values) { query.Del("code_challenge"); query.Del("code_challenge_method") },
			url.Values{"state": {"state-1"}, "iss": {"ISSUER"}, "error": {"invalid_request"}}},
		{"no state", nil, func(query url.Values) { query.Del("state") },
			url.Values{"iss": {"ISSUER"}, "error": {"invalid_request"}}},
		{"no resource", nil, func(query url.Values) { query.Del("resource") },
			url.Values{"state": {"state-1"}, "iss": {"ISSUER"}, "error": {"invalid_target"}}},
		{"another resource", nil, func(query url.Values) { query.Set("resource", "https://other.example.com/mcp") },
			url.Values{"state": {"state-1"}, "iss": {"ISSUER"}, "error": {"invalid_target"}}},
		{"CIMD client", nil, func(query url.Values) { query.Set("client_id", "CIMD") }, url.Values{"state": {"state-1"}, "iss": {"ISSUER"}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			sim := oauthsim.New(t, oauthsim.WithIssuerPath("/tenant"))
			sim.AddResource(resource)
			if test.setup != nil {
				test.setup(sim)
			}
			query := authorizeQuery()
			if test.edit != nil {
				test.edit(query)
			}
			if query.Get("client_id") == "CIMD" {
				query.Set("client_id", sim.ClientMetadataURL())
			}
			got := authorize(t, sim, query)
			if test.want.Get("error") == "" && !strings.Contains(got.Get("code"), oauthsim.Marker) {
				t.Fatalf("no code in %v", got)
			}
			got.Del("code")
			for name, values := range test.want {
				if values[0] == "ISSUER" {
					test.want[name] = []string{sim.Issuer()}
				}
			}
			if got.Encode() != test.want.Encode() {
				t.Fatalf("redirect carried %v, want %v", got, test.want)
			}
		})
	}
}

func TestAuthorizeRefusesUnknownClientsWithoutRedirecting(t *testing.T) {
	sim := oauthsim.New(t)
	sim.EditMetadata(func(m *oauthsim.Metadata) { m.ClientIDMetadataDocumentSupported = false })
	for name, edit := range map[string]func(url.Values){
		"unknown client":       func(query url.Values) { query.Set("client_id", "someone-else") },
		"unregistered address": func(query url.Values) { query.Set("redirect_uri", "http://127.0.0.1:1/elsewhere") },
		"CIMD unsupported":     func(query url.Values) { query.Set("client_id", sim.ClientMetadataURL()) },
	} {
		query := authorizeQuery()
		edit(query)
		if _, err := sim.Visit(sim.AuthorizationEndpoint() + "?" + query.Encode()); err == nil {
			t.Fatalf("%s: authorize redirected", name)
		}
	}
}

func get(t *testing.T, sim *oauthsim.Simulator, target string) (*http.Response, map[string]any) {
	t.Helper()
	response, err := sim.Client().Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var document map[string]any
	_ = json.NewDecoder(response.Body).Decode(&document)
	return response, document
}

func TestDiscoveryVariants(t *testing.T) {
	discoveries := map[string]oauthsim.Discovery{
		"none":     0,
		"RFC 8414": oauthsim.DiscoveryRFC8414,
		"OIDC":     oauthsim.DiscoveryOIDC,
		"appended": oauthsim.DiscoveryOIDCAppended,
		"all":      oauthsim.DiscoveryRFC8414 | oauthsim.DiscoveryOIDC | oauthsim.DiscoveryOIDCAppended,
	}
	for _, issuerPath := range []string{"", "/tenant"} {
		for name, discovery := range discoveries {
			t.Run(name+issuerPath, func(t *testing.T) {
				sim := oauthsim.New(t, oauthsim.WithIssuerPath(issuerPath))
				sim.SetDiscovery(discovery)
				published := map[string]bool{
					sim.RFC8414URL():      discovery&oauthsim.DiscoveryRFC8414 != 0,
					sim.OIDCURL():         discovery&oauthsim.DiscoveryOIDC != 0,
					sim.OIDCAppendedURL(): discovery&oauthsim.DiscoveryOIDCAppended != 0,
				}
				if issuerPath == "" {
					published[sim.OIDCURL()] = discovery&(oauthsim.DiscoveryOIDC|oauthsim.DiscoveryOIDCAppended) != 0
				} else {
					published[sim.URL()+"/.well-known/oauth-authorization-server"] = false
				}
				for target, want := range published {
					response, document := get(t, sim, target)
					if want != (response.StatusCode == http.StatusOK) {
						t.Fatalf("%s answered %d", strings.TrimPrefix(target, sim.URL()), response.StatusCode)
					}
					if want && (document["issuer"] != sim.Issuer() || document["token_endpoint"] != sim.TokenEndpoint() ||
						document["authorization_endpoint"] != sim.AuthorizationEndpoint()) {
						t.Fatalf("%s served %v", strings.TrimPrefix(target, sim.URL()), document)
					}
				}
			})
		}
	}
}

func TestHostileMetadataIsServedAsConfigured(t *testing.T) {
	sim := oauthsim.New(t, oauthsim.WithTLS(), oauthsim.WithIssuerPath("/tenant"))
	plainHTTP := strings.Replace(sim.AuthorizationEndpoint(), "https://", "http://", 1)
	cases := []struct {
		name  string
		edit  func(*oauthsim.Metadata)
		field string
		want  any
	}{
		{"default advertises everything", func(*oauthsim.Metadata) {}, "", nil},
		{"another issuer", func(m *oauthsim.Metadata) { m.Issuer = oauthsim.WrongIssuer }, "issuer", oauthsim.WrongIssuer},
		{"issuer with a trailing slash", func(m *oauthsim.Metadata) { m.Issuer += "/" }, "issuer", sim.Issuer() + "/"},
		{"no PKCE", func(m *oauthsim.Metadata) { m.CodeChallengeMethodsSupported = nil }, "code_challenge_methods_supported", nil},
		{"plain PKCE only", func(m *oauthsim.Metadata) { m.CodeChallengeMethodsSupported = []string{"plain"} },
			"code_challenge_methods_supported", []any{"plain"}},
		{"javascript authorization endpoint", func(m *oauthsim.Metadata) { m.AuthorizationEndpoint = oauthsim.JavaScriptURL },
			"authorization_endpoint", oauthsim.JavaScriptURL},
		{"plain-HTTP authorization endpoint", func(m *oauthsim.Metadata) { m.AuthorizationEndpoint = plainHTTP },
			"authorization_endpoint", plainHTTP},
		{"token endpoint on another port", func(m *oauthsim.Metadata) { m.TokenEndpoint = sim.OnOtherPort(m.TokenEndpoint) },
			"token_endpoint", sim.OtherPortURL() + "/tenant/token"},
		{"no CIMD", func(m *oauthsim.Metadata) { m.ClientIDMetadataDocumentSupported = false },
			"client_id_metadata_document_supported", nil},
		{"no registration", func(m *oauthsim.Metadata) { m.RegistrationEndpoint = "" }, "registration_endpoint", nil},
		{"no revocation", func(m *oauthsim.Metadata) { m.RevocationEndpoint = "" }, "revocation_endpoint", nil},
		{"scopes", func(m *oauthsim.Metadata) { m.ScopesSupported = []string{"read", "offline_access"} },
			"scopes_supported", []any{"read", "offline_access"}},
		{"extra field", func(m *oauthsim.Metadata) { m.Extra = map[string]any{"issuer": "https://extra.example.com"} },
			"issuer", "https://extra.example.com"},
	}
	defaults := sim.Metadata()
	for _, test := range cases {
		sim.EditMetadata(test.edit)
		_, document := get(t, sim, sim.RFC8414URL())
		if test.field == "" {
			for _, field := range []string{"code_challenge_methods_supported", "client_id_metadata_document_supported",
				"registration_endpoint", "revocation_endpoint", "authorization_response_iss_parameter_supported",
				"token_endpoint_auth_methods_supported"} {
				if document[field] == nil {
					t.Fatalf("%s: %s is missing", test.name, field)
				}
			}
		} else if got, _ := json.Marshal(document[test.field]); string(got) != mustJSON(test.want) {
			t.Fatalf("%s: %s = %s", test.name, test.field, got)
		}
		sim.EditMetadata(func(m *oauthsim.Metadata) { *m = defaults })
	}

	sim.EditMetadata(func(m *oauthsim.Metadata) { m.TokenEndpoint = sim.OnOtherPort(m.TokenEndpoint) })
	_, document := get(t, sim, sim.RFC8414URL())
	if _, err := sim.Client().PostForm(document["token_endpoint"].(string), url.Values{}); err != nil {
		t.Fatal(err)
	}
	requests := sim.RequestsTo("/tenant/token")
	if len(requests) != 1 || !requests[0].OtherPort {
		t.Fatalf("token requests = %+v", requests)
	}

	sim.RedirectMetadata("https://elsewhere.example.com/metadata")
	response, _ := get(t, sim, sim.RFC8414URL())
	if response.StatusCode != http.StatusFound || response.Header.Get("Location") != "https://elsewhere.example.com/metadata" {
		t.Fatalf("redirecting metadata answered %d to %q", response.StatusCode, response.Header.Get("Location"))
	}
}

func mustJSON(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestTokenFaults(t *testing.T) {
	cases := []struct {
		fault  oauthsim.Fault
		status int
		check  func(tokenAnswer) bool
	}{
		{oauthsim.FaultInvalidGrant, http.StatusBadRequest, func(a tokenAnswer) bool { return a.body["error"] == "invalid_grant" }},
		{oauthsim.FaultInvalidClient, http.StatusUnauthorized, func(a tokenAnswer) bool { return a.body["error"] == "invalid_client" }},
		{oauthsim.FaultInvalidRequest, http.StatusBadRequest, func(a tokenAnswer) bool { return a.body["error"] == "invalid_request" }},
		{oauthsim.FaultRateLimited, http.StatusTooManyRequests, func(a tokenAnswer) bool { return a.header.Get("Retry-After") == "30" }},
		{oauthsim.FaultServerError, http.StatusInternalServerError, func(a tokenAnswer) bool { return a.body["error"] == "server_error" }},
		{oauthsim.FaultMalformed, http.StatusOK, func(a tokenAnswer) bool { return a.body == nil }},
		{oauthsim.FaultTokenType, http.StatusOK, func(a tokenAnswer) bool { return a.body["token_type"] == "mac" && a.body["access_token"] != nil }},
		{oauthsim.FaultLowercaseTokenType, http.StatusOK, func(a tokenAnswer) bool {
			return a.body["token_type"] == "bearer" && a.body["access_token"] != nil
		}},
		{oauthsim.FaultNoAccessToken, http.StatusOK, func(a tokenAnswer) bool {
			_, present := a.body["access_token"]
			return !present && a.body["token_type"] == "Bearer"
		}},
	}
	for _, test := range cases {
		sim := oauthsim.New(t)
		sim.SetTokenFault(test.fault)
		answer := postToken(t, sim, exchangeForm(code(t, sim)))
		if answer.status != test.status || !test.check(answer) {
			t.Fatalf("fault %d answered %d %v", test.fault, answer.status, answer.body)
		}
		sim.SetTokenFault(oauthsim.FaultNone)
		if answer := postToken(t, sim, exchangeForm(code(t, sim))); answer.status != http.StatusOK {
			t.Fatalf("after fault %d, answered %d", test.fault, answer.status)
		}
	}
}

func TestTokenEndpointHangsAndHangsUp(t *testing.T) {
	sim := oauthsim.New(t)
	tokens := postToken(t, sim, exchangeForm(code(t, sim)))
	refresh := tokens.body["refresh_token"].(string)
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "resource": {resource}, "client_id": {oauthsim.ClientID}}

	sim.FailNextTokens(oauthsim.FaultHang, oauthsim.FaultClose, oauthsim.FaultLoseResponse)
	client := sim.Client()
	client.Timeout = 200 * time.Millisecond
	for _, fault := range []string{"hang", "close"} {
		if _, err := client.PostForm(sim.TokenEndpoint(), form); err == nil {
			t.Fatalf("%s: the request succeeded", fault)
		}
		if !sim.RefreshTokenLive(refresh) {
			t.Fatalf("%s: the refresh token was used up", fault)
		}
	}
	if _, err := client.PostForm(sim.TokenEndpoint(), form); err == nil {
		t.Fatal("a lost response arrived")
	}
	if sim.RefreshTokenLive(refresh) || sim.Refreshes() != 1 {
		t.Fatal("a lost response did not rotate the refresh token")
	}
	if answer := postToken(t, sim, form); answer.body["error"] != "invalid_grant" {
		t.Fatalf("retrying after a lost rotation answered %d %v", answer.status, answer.body)
	}
	for _, request := range sim.TokenRequests()[1:4] {
		if request.Status != 0 || request.GrantType != "refresh_token" {
			t.Fatalf("recorded %+v", request)
		}
	}
}

func TestTokenResponseOptions(t *testing.T) {
	sim := oauthsim.New(t)
	sim.SetExtraScopes("admin")
	sim.SetRefreshTokens(false)
	sim.SetAccessTokenLifetime(90 * time.Second)
	answer := postToken(t, sim, exchangeForm(code(t, sim)))
	if answer.body["scope"] != "read admin" || answer.body["refresh_token"] != nil || answer.body["expires_in"] != float64(90) {
		t.Fatalf("answered %v", answer.body)
	}
	sim.SetOmitScope(true)
	if answer := postToken(t, sim, exchangeForm(code(t, sim))); answer.body["scope"] != nil {
		t.Fatalf("answered %v", answer.body)
	}
	sim.ExpireAccessTokens()
	if _, live := sim.Introspect(answer.body["access_token"].(string)); live {
		t.Fatal("an expired token is live")
	}
}

func TestRevocation(t *testing.T) {
	sim := oauthsim.New(t)
	tokens := sim.Issue(oauthsim.ClientID, resource, "read")
	revoke := func(token string) int {
		response, err := sim.Client().PostForm(sim.RevocationEndpoint(), url.Values{
			"token": {token}, "token_type_hint": {"refresh_token"}, "client_id": {oauthsim.ClientID},
		})
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	if status := revoke(tokens.RefreshToken); status != http.StatusOK {
		t.Fatalf("revocation answered %d", status)
	}
	if _, live := sim.Introspect(tokens.AccessToken); live || sim.RefreshTokenLive(tokens.RefreshToken) {
		t.Fatal("a revoked grant is live")
	}
	if status := revoke("unknown"); status != http.StatusOK {
		t.Fatalf("revoking an unknown token answered %d", status)
	}
	sim.SetRevocationStatus(http.StatusServiceUnavailable)
	if status := revoke("unknown"); status != http.StatusServiceUnavailable {
		t.Fatalf("a failing revocation answered %d", status)
	}
	revocations := sim.Revocations()
	if len(revocations) != 3 || revocations[0].Token != tokens.RefreshToken || !revocations[0].Known ||
		revocations[0].TokenTypeHint != "refresh_token" || revocations[1].Known {
		t.Fatalf("revocations = %+v", revocations)
	}
}

func register(t *testing.T, sim *oauthsim.Simulator, body string) (int, map[string]any) {
	t.Helper()
	response, err := sim.Client().Post(sim.RegistrationEndpoint(), "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var answer map[string]any
	_ = json.NewDecoder(response.Body).Decode(&answer)
	return response.StatusCode, answer
}

func TestRegistration(t *testing.T) {
	native := `{"client_name":"Example assistant","application_type":"native","redirect_uris":["` + oauthsim.RedirectURL + `"],` +
		`"grant_types":["authorization_code","refresh_token"],"token_endpoint_auth_method":"none"}`
	cases := []struct {
		reply  oauthsim.RegistrationReply
		body   string
		status int
		method any
		secret bool
	}{
		{oauthsim.RegistrationPublic, native, http.StatusCreated, "none", false},
		{oauthsim.RegistrationWithSecret, native, http.StatusCreated, "none", true},
		{oauthsim.RegistrationOtherMethod, native, http.StatusCreated, "private_key_jwt", false},
		{oauthsim.RegistrationRefused, native, http.StatusBadRequest, nil, false},
		{oauthsim.RegistrationPublic, `{"redirect_uris":["` + oauthsim.RedirectURL + `"]}`, http.StatusBadRequest, nil, false},
		{oauthsim.RegistrationPublic, `{"token_endpoint_auth_method":"none"}`, http.StatusBadRequest, nil, false},
	}
	for index, test := range cases {
		sim := oauthsim.New(t)
		sim.SetRegistration(test.reply)
		status, answer := register(t, sim, test.body)
		secret, _ := answer["client_secret"].(string)
		if status != test.status || answer["token_endpoint_auth_method"] != test.method || (secret != "") != test.secret ||
			(test.secret && !strings.Contains(secret, oauthsim.Marker)) {
			t.Fatalf("case %d answered %d %v", index, status, answer)
		}
		registrations := sim.Registrations()
		if len(registrations) != 1 || registrations[0].Status != status || (status == http.StatusCreated) != (registrations[0].ClientID != "") {
			t.Fatalf("case %d recorded %+v", index, registrations)
		}
		if test.reply != oauthsim.RegistrationPublic || status != http.StatusCreated {
			continue
		}
		if !strings.Contains(answer["registration_access_token"].(string), oauthsim.Marker) || answer["client_name"] != "Example assistant" {
			t.Fatalf("registration answered %v", answer)
		}
		query := authorizeQuery()
		query.Set("client_id", answer["client_id"].(string))
		form := exchangeForm(authorize(t, sim, query).Get("code"))
		form.Set("client_id", answer["client_id"].(string))
		if tokens := postToken(t, sim, form); tokens.status != http.StatusOK {
			t.Fatalf("the registered client could not exchange: %d", tokens.status)
		}
		sim.ForgetClient(answer["client_id"].(string))
		form.Set("code", "anything")
		if tokens := postToken(t, sim, form); tokens.body["error"] != "invalid_client" {
			t.Fatalf("a forgotten client answered %v", tokens.body)
		}
	}
}

func TestClientMetadataDocument(t *testing.T) {
	sim := oauthsim.New(t, oauthsim.WithTLS())
	_, document := get(t, sim, sim.ClientMetadataURL())
	if document["client_id"] != sim.ClientMetadataURL() || mustJSON(document["redirect_uris"]) != `["`+oauthsim.RedirectURL+`"]` ||
		document["token_endpoint_auth_method"] != "none" || !strings.HasPrefix(sim.ClientMetadataURL(), "https://") {
		t.Fatalf("document = %v", document)
	}

	sim.SetClientMetadata(oauthsim.ClientMetadata{ClientID: "https://client.example.org/oauth.json", RedirectURIs: []string{"http://127.0.0.1:1/other"}})
	_, document = get(t, sim, sim.ClientMetadataURL())
	if document["client_id"] != "https://client.example.org/oauth.json" || mustJSON(document["redirect_uris"]) != `["http://127.0.0.1:1/other"]` {
		t.Fatalf("document = %v", document)
	}
	query := authorizeQuery()
	query.Set("client_id", sim.ClientMetadataURL())
	if _, err := sim.Visit(sim.AuthorizationEndpoint() + "?" + query.Encode()); err == nil {
		t.Fatal("a client whose document names another client ID was accepted")
	}
}

func TestCertificateAuthorityVerifiesTheServer(t *testing.T) {
	sim := oauthsim.New(t, oauthsim.WithTLS())
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(oauthsim.CertificateAuthorityPEM()) {
		t.Fatal("the PEM holds no certificate")
	}
	for name, roots := range map[string]*x509.CertPool{"PEM": pool, "pool": oauthsim.RootCAs()} {
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
		response, err := client.Get(sim.RFC8414URL())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: oauthsim.RootCAs(), ServerName: "auth.example.org"}}}
	response, err := client.Get(sim.RFC8414URL())
	if err != nil {
		t.Fatalf("a name in TLSHosts: %v", err)
	}
	response.Body.Close()
	if _, err := http.Get(sim.RFC8414URL()); err == nil {
		t.Fatal("the system roots trusted the test root")
	}
}
