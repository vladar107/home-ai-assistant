package oauth_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
)

func TestBearerChallenge(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		headers []string
		want    oauth.Bearer
		found   bool
	}{
		{"none", nil, oauth.Bearer{}, false},
		{"bare scheme", []string{"Bearer"}, oauth.Bearer{}, true},
		{
			"every parameter",
			[]string{`Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp", scope="read write", error="insufficient_scope"`},
			oauth.Bearer{ResourceMetadata: "https://mcp.example.com/.well-known/oauth-protected-resource/mcp", Scopes: []string{"read", "write"}, Error: "insufficient_scope"},
			true,
		},
		{"scheme and names in any case", []string{`bEaReR Scope="read", ERROR=invalid_token`}, oauth.Bearer{Scopes: []string{"read"}, Error: "invalid_token"}, true},
		{"unquoted token values", []string{`Bearer error=invalid_token,scope=read`}, oauth.Bearer{Scopes: []string{"read"}, Error: "invalid_token"}, true},
		{"spaces around the equals sign", []string{`Bearer scope = "read"`}, oauth.Bearer{Scopes: []string{"read"}}, true},
		{
			"escapes and commas in a quoted string",
			[]string{`Bearer realm="a \"quoted\", realm", scope="re\ad"`},
			oauth.Bearer{Scopes: []string{"read"}},
			true,
		},
		{"empty scope", []string{`Bearer scope=""`}, oauth.Bearer{}, true},
		{
			"after another challenge",
			[]string{`Basic realm="example", Bearer resource_metadata="https://mcp.example.com/prm"`},
			oauth.Bearer{ResourceMetadata: "https://mcp.example.com/prm"},
			true,
		},
		{
			"after a token68 challenge",
			[]string{`Negotiate YWJj+/==, Bearer scope="read"`},
			oauth.Bearer{Scopes: []string{"read"}},
			true,
		},
		{
			"in a second header",
			[]string{`Basic realm="example"`, `Bearer scope="read"`},
			oauth.Bearer{Scopes: []string{"read"}},
			true,
		},
		{
			"the first of two",
			[]string{`Bearer scope="read", Bearer scope="write"`},
			oauth.Bearer{Scopes: []string{"read"}},
			true,
		},
		{"the first of a repeated parameter", []string{`Bearer scope="read", scope="write"`}, oauth.Bearer{Scopes: []string{"read"}}, true},
		{"another scheme only", []string{`Basic realm="example"`}, oauth.Bearer{}, false},
		{"a scheme that only starts with Bearer", []string{`BearerToken scope="read"`}, oauth.Bearer{}, false},
		{"an unterminated quoted string", []string{`Bearer scope="read`}, oauth.Bearer{}, false},
		{
			"a malformed header before a good one",
			[]string{`Basic realm="x`, `Bearer scope="read"`},
			oauth.Bearer{Scopes: []string{"read"}},
			true,
		},
		{
			"an unterminated string after a good challenge",
			[]string{`Bearer scope="read", Basic realm="example`},
			oauth.Bearer{Scopes: []string{"read"}},
			true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			header := http.Header{}
			for _, value := range c.headers {
				header.Add("WWW-Authenticate", value)
			}
			got, found := oauth.BearerChallenge(header)
			if found != c.found || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, %v; want %+v, %v", got, found, c.want, c.found)
			}
		})
	}
}
