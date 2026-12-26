package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validMCPServer(name string) map[string]any {
	return map[string]any{
		"name":        name,
		"title":       "Listings",
		"description": "Search classified listings.",
		"url":         "https://mcp.example.com/mcp",
		"auth":        "none",
		"tools":       []any{map[string]any{"name": "search"}},
	}
}

func withMCP(server map[string]any, overrides map[string]any) map[string]any {
	for key, value := range overrides {
		if value == nil {
			delete(server, key)
			continue
		}
		server[key] = value
	}
	return server
}

func writeMCPCatalog(t *testing.T, document string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "mcp-servers.json")
	if err := os.WriteFile(file, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func loadMCPServersFrom(t *testing.T, servers ...map[string]any) ([]MCPServer, error) {
	t.Helper()
	document, err := json.Marshal(map[string]any{"servers": servers})
	if err != nil {
		t.Fatal(err)
	}
	return loadMCPServers(writeMCPCatalog(t, string(document)))
}

type mcpCase struct {
	name      string
	overrides map[string]any
	want      string
}

func runMCPCases(t *testing.T, cases []mcpCase) {
	t.Helper()
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadMCPServersFrom(t, withMCP(validMCPServer("listings"), test.overrides))
			if test.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if !strings.HasPrefix(err.Error(), "HOME_AGENT_MCP_SERVERS_FILE: ") {
				t.Fatalf("error %q does not name the variable", err)
			}
		})
	}
}

func TestMCPCatalogUnsetLeavesFeatureOff(t *testing.T) {
	for _, value := range []string{"", "  "} {
		t.Setenv("HOME_AGENT_MCP_SERVERS_FILE", value)
		var cfg MCPConfig
		if err := loadMCPConfig(&cfg); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Enabled() || cfg.Servers != nil {
			t.Fatalf("feature on with %q: %+v", value, cfg)
		}
	}
}

func TestMCPCatalogFailureFailsConfigLoad(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     string
	}{
		{"invalid JSON", `{"servers":[`, "invalid JSON"},
		{"unknown field", `{"servers":[],"extra":true}`, "invalid JSON"},
		{"unknown server field", `{"servers":[{"name":"a","command":"run"}]}`, "invalid JSON"},
		{"trailing content", `{"servers":[]} {}`, "invalid trailing content"},
		{"no servers", `{"servers":[]}`, "at least one server"},
		{"invalid entry", `{"servers":[{"name":"A"}]}`, "not a server name"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("HOME_AGENT_MCP_SERVERS_FILE", writeMCPCatalog(t, test.document))
			var cfg MCPConfig
			err := loadMCPConfig(&cfg)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
	t.Run("missing file", func(t *testing.T) {
		t.Setenv("HOME_AGENT_MCP_SERVERS_FILE", filepath.Join(t.TempDir(), "absent.json"))
		var cfg MCPConfig
		if err := loadMCPConfig(&cfg); err == nil || !strings.Contains(err.Error(), "cannot open") {
			t.Fatalf("error = %v, want cannot open", err)
		}
	})
}

func TestMCPExampleCatalogLoads(t *testing.T) {
	t.Setenv("HOME_AGENT_MCP_SERVERS_FILE", filepath.Join("..", "..", "deploy", "mcp-servers.example.json"))
	var cfg MCPConfig
	if err := loadMCPConfig(&cfg); err != nil {
		t.Fatalf("example catalog: %v", err)
	}
	if !cfg.Enabled() || len(cfg.Servers) != 4 {
		t.Fatalf("servers = %+v", cfg.Servers)
	}
	shared, keyed := cfg.Servers[0], cfg.Servers[1]
	if shared.Auth != MCPAuthNone || shared.Origin() != "http://example-sidecar:8000" || shared.Principals != nil || shared.KeyHeader != "" {
		t.Fatalf("shared server = %+v", shared)
	}
	if shared.Tools[1].Description == "" || shared.Tools[0].Description != "" {
		t.Fatalf("shared tools = %+v", shared.Tools)
	}
	if keyed.Auth != MCPAuthKey || keyed.Origin() != "https://mcp.example.com" || keyed.KeyHeader != "Authorization" || keyed.KeyPrefix != "Bearer " {
		t.Fatalf("keyed server = %+v", keyed)
	}
	oauth := cfg.Servers[2]
	if oauth.Auth != MCPAuthOAuth || oauth.OAuth == nil || oauth.OAuth.Client != MCPOAuthClientMetadataDocument || len(oauth.OAuth.Scopes) != 1 {
		t.Fatalf("oauth server = %+v", oauth)
	}
	board := cfg.Servers[3]
	if board.Auth != MCPAuthOAuth || !board.Tools[1].Write || board.Tools[0].Write || board.Suggestions == nil || board.Suggestions.Tool != "create_task" || string(board.Suggestions.Constants["priority"]) != `"low"` {
		t.Fatalf("board server = %+v", board)
	}
	if !keyed.Allows("person-one") || keyed.Allows("person-three") || !shared.Allows("person-three") {
		t.Fatal("principal list not applied")
	}
}

func TestMCPServerName(t *testing.T) {
	runMCPCases(t, []mcpCase{
		{"lower case letters and digits", map[string]any{"name": "shop2"}, ""},
		{"sixteen characters", map[string]any{"name": "abcdefghijklmnop"}, ""},
		{"seventeen characters", map[string]any{"name": "abcdefghijklmnopq"}, "not a server name"},
		{"upper case", map[string]any{"name": "Shop"}, "not a server name"},
		{"leading digit", map[string]any{"name": "2shop"}, "not a server name"},
		{"underscore", map[string]any{"name": "my_shop"}, "not a server name"},
		{"empty", map[string]any{"name": ""}, "not a server name"},
	})
	t.Run("unique", func(t *testing.T) {
		_, err := loadMCPServersFrom(t, validMCPServer("shop"), validMCPServer("shop"))
		if err == nil || !strings.Contains(err.Error(), "appears twice") {
			t.Fatalf("error = %v, want appears twice", err)
		}
	})
}

func TestMCPServerCount(t *testing.T) {
	servers := func(count int) []map[string]any {
		list := make([]map[string]any, 0, count)
		for index := range count {
			list = append(list, validMCPServer(fmt.Sprintf("s%d", index)))
		}
		return list
	}
	if _, err := loadMCPServersFrom(t, servers(12)...); err != nil {
		t.Fatalf("twelve servers: %v", err)
	}
	if _, err := loadMCPServersFrom(t, servers(13)...); err == nil || !strings.Contains(err.Error(), "more than 12 servers") {
		t.Fatalf("error = %v, want more than 12 servers", err)
	}
}

func TestMCPServerTools(t *testing.T) {
	tools := func(count int) []any {
		list := make([]any, 0, count)
		for index := range count {
			list = append(list, map[string]any{"name": fmt.Sprintf("tool_%d", index)})
		}
		return list
	}
	runMCPCases(t, []mcpCase{
		{"sixteen tools", map[string]any{"tools": tools(16)}, ""},
		{"seventeen tools", map[string]any{"tools": tools(17)}, "more than 16 tools"},
		{"no tools", map[string]any{"tools": []any{}}, ""},
		{"tools absent", map[string]any{"tools": nil}, ""},
		{"empty tool name", map[string]any{"tools": []any{map[string]any{"name": ""}}}, "tool name"},
		{"tool name with space", map[string]any{"tools": []any{map[string]any{"name": "find items"}}}, "tool name"},
		{"duplicate tool", map[string]any{"tools": []any{map[string]any{"name": "search"}, map[string]any{"name": "search"}}}, `"search" twice`},
		{"pinned description", map[string]any{"tools": []any{map[string]any{"name": "search", "description": "Find listings."}}}, ""},
		{"blank pinned description", map[string]any{"tools": []any{map[string]any{"name": "search", "description": "  "}}}, "blank description"},
		{"long pinned description", map[string]any{"tools": []any{map[string]any{"name": "search", "description": strings.Repeat("a", 1025)}}}, "longer than 1024"},
	})
}

func TestMCPWriteTools(t *testing.T) {
	writes := func(count int) []any {
		list := []any{map[string]any{"name": "search"}}
		for index := range count {
			list = append(list, map[string]any{"name": fmt.Sprintf("create_%d", index), "write": true})
		}
		return list
	}
	runMCPCases(t, []mcpCase{
		{"write tool", map[string]any{"tools": []any{map[string]any{"name": "create_task", "write": true}}}, ""},
		{"fifteen writes and a read", map[string]any{"tools": writes(15)}, ""},
		{"sixteen writes and a read", map[string]any{"tools": writes(16)}, "more than 16 tools"},
		{"write on delete", map[string]any{"tools": []any{map[string]any{"name": "delete_task", "write": true}}}, ""},
		{"write on remove", map[string]any{"tools": []any{map[string]any{"name": "RemoveLabel", "write": true}}}, ""},
		{"write that only contains delete", map[string]any{"tools": []any{map[string]any{"name": "undelete_task", "write": true}}}, ""},
		{"read named delete", map[string]any{"tools": []any{map[string]any{"name": "delete_preview"}}}, ""},
	})
	servers, err := loadMCPServersFrom(t, withMCP(validMCPServer("board"), map[string]any{"tools": []any{
		map[string]any{"name": "search"}, map[string]any{"name": "create_task", "write": true},
	}}))
	if err != nil {
		t.Fatal(err)
	}
	if got := servers[0].Tools; len(got) != 2 || got[0].Write || !got[1].Write {
		t.Fatalf("tools = %+v, want only create_task marked write", got)
	}
}

func TestMCPHiddenAndOnlyListedTools(t *testing.T) {
	hidden := func(count int, more ...any) []any {
		list := more
		for index := range count {
			list = append(list, map[string]any{"name": fmt.Sprintf("hidden_%d", index), "hidden": true})
		}
		return list
	}
	listed := make([]any, 0, 16)
	for index := range 16 {
		listed = append(listed, map[string]any{"name": fmt.Sprintf("tool_%d", index)})
	}
	search := map[string]any{"name": "search"}
	runMCPCases(t, []mcpCase{
		{"hidden beside a full list", map[string]any{"tools": hidden(64, listed...)}, ""},
		{"sixty-five hidden", map[string]any{"tools": hidden(65)}, "hides more than 64 tools"},
		{"hidden write", map[string]any{"tools": []any{map[string]any{"name": "fetch", "hidden": true, "write": true}}}, `"fetch" is hidden`},
		{"hidden with a description", map[string]any{"tools": []any{map[string]any{"name": "fetch", "hidden": true, "description": "Fetches."}}}, `"fetch" is hidden`},
		{"listed and hidden", map[string]any{"tools": []any{search, map[string]any{"name": "search", "hidden": true}}}, `"search" twice`},
		{"only listed", map[string]any{"only_listed": true}, ""},
		{"only listed without tools", map[string]any{"only_listed": true, "tools": nil}, "lists no tools"},
		{"only listed with hidden tools alone", map[string]any{"only_listed": true, "tools": hidden(1)}, "lists no tools"},
		{"suggestions of a hidden tool", map[string]any{"tools": hidden(1, search), "suggestions": map[string]any{
			"tool": "hidden_0", "title": "title", "details": "description", "project": "projectId",
		}}, "suggestions names a tool it does not list"},
	})
	servers, err := loadMCPServersFrom(t,
		withMCP(validMCPServer("board"), map[string]any{"tools": hidden(1, search)}),
		withMCP(validMCPServer("strict"), map[string]any{"only_listed": true}),
	)
	if err != nil {
		t.Fatal(err)
	}
	board, strict := servers[0], servers[1]
	if len(board.Tools) != 1 || board.Tools[0].Name != "search" || len(board.Hidden) != 1 || board.Hidden[0] != "hidden_0" || board.OnlyListed {
		t.Fatalf("board = %+v", board)
	}
	if !strict.OnlyListed || len(strict.Hidden) != 0 {
		t.Fatalf("strict = %+v", strict)
	}
}

func TestMCPSuggestions(t *testing.T) {
	boardTools := []any{map[string]any{"name": "search"}, map[string]any{"name": "create_task", "write": true}}
	mapping := func(overrides map[string]any) map[string]any {
		suggestions := map[string]any{
			"tool": "create_task", "title": "title", "details": "description", "project": "projectId",
			"constants": map[string]any{"priority": "low", "status": "to-do"},
		}
		for key, value := range overrides {
			suggestions[key] = value
		}
		return map[string]any{"tools": boardTools, "suggestions": suggestions}
	}
	constants := func(count, length int) map[string]any {
		values := map[string]any{}
		for index := range count {
			values[fmt.Sprintf("c%02d", index)] = strings.Repeat("v", length)
		}
		return values
	}
	runMCPCases(t, []mcpCase{
		{"valid mapping", mapping(nil), ""},
		{"no constants", mapping(map[string]any{"constants": nil}), ""},
		{"unknown tool", mapping(map[string]any{"tool": "create_page"}), "suggestions names a tool it does not list"},
		{"deleting tool", map[string]any{
			"tools":       append(boardTools, map[string]any{"name": "delete_task", "write": true}),
			"suggestions": mapping(map[string]any{"tool": "delete_task"})["suggestions"],
		}, `suggestions tool "delete_task" deletes or removes`},
		{"read tool", mapping(map[string]any{"tool": "search"}), `suggestions tool "search" is not a write tool`},
		{"empty argument", mapping(map[string]any{"details": ""}), "needs title, details, and project argument names"},
		{"argument with space", mapping(map[string]any{"project": "project id"}), "needs title, details, and project argument names"},
		{"repeated argument", mapping(map[string]any{"details": "title"}), `names argument "title" twice`},
		{"constant overlaps", mapping(map[string]any{"constants": map[string]any{"projectId": "home"}}), `constant "projectId" is also a named argument`},
		{"null constant", mapping(map[string]any{"constants": map[string]any{"status": nil}}), `constant "status" must be a string, a number, or a boolean`},
		{"object constant", mapping(map[string]any{"constants": map[string]any{"status": map[string]any{"id": 1}}}), `constant "status" must be a string`},
		{"array constant", mapping(map[string]any{"constants": map[string]any{"labels": []any{"a"}}}), `constant "labels" must be a string`},
		{"number and boolean constants", mapping(map[string]any{"constants": map[string]any{"points": 3, "weight": 1.5, "urgent": false}}), ""},
		{"sixteen constants", mapping(map[string]any{"constants": constants(16, 1)}), ""},
		{"seventeen constants", mapping(map[string]any{"constants": constants(17, 1)}), "more than 16 constants"},
		{"constants at the size limit", mapping(map[string]any{"constants": constants(1, 4096-len("c00")-2)}), ""},
		{"constants over the size limit", mapping(map[string]any{"constants": constants(1, 4096-len("c00")-1)}), "larger than 4096 bytes"},
		{"unknown field", mapping(map[string]any{"labels": "x"}), "invalid JSON"},
		{"project tool collision", map[string]any{
			"tools":       append(boardTools, map[string]any{"name": "Set-Suggestion-Project"}),
			"suggestions": mapping(nil)["suggestions"],
		}, `"Set-Suggestion-Project", whose name is taken by the suggestion project tool`},
		{"collision without suggestions", map[string]any{"tools": append(boardTools, map[string]any{"name": "set_suggestion_project"})}, ""},
	})
	servers, err := loadMCPServersFrom(t, withMCP(validMCPServer("board"), mapping(nil)))
	if err != nil {
		t.Fatal(err)
	}
	got := servers[0].Suggestions
	if got == nil || got.Tool != "create_task" || got.Title != "title" || got.Details != "description" || got.Project != "projectId" ||
		string(got.Constants["priority"]) != `"low"` || string(got.Constants["status"]) != `"to-do"` || len(got.Constants) != 2 {
		t.Fatalf("suggestions = %+v", got)
	}
	servers, err = loadMCPServersFrom(t, validMCPServer("board"))
	if err != nil || servers[0].Suggestions != nil {
		t.Fatalf("an entry without suggestions = %+v, %v", servers, err)
	}
}

func TestMCPTitleAndDescription(t *testing.T) {
	runMCPCases(t, []mcpCase{
		{"title at bound", map[string]any{"title": strings.Repeat("t", 48)}, ""},
		{"title too long", map[string]any{"title": strings.Repeat("t", 49)}, "title is longer than 48"},
		{"title missing", map[string]any{"title": nil}, "needs a title"},
		{"title blank", map[string]any{"title": "   "}, "needs a title"},
		{"title two lines", map[string]any{"title": "Listings\nSearch"}, "title must be a single line"},
		{"description at bound", map[string]any{"description": strings.Repeat("d", 160)}, ""},
		{"description too long", map[string]any{"description": strings.Repeat("d", 161)}, "description is longer than 160"},
		{"description missing", map[string]any{"description": nil}, "needs a description"},
		{"description two lines", map[string]any{"description": "Search.\r\nThen read."}, "description must be a single line"},
		{"description line separator", map[string]any{"description": "Search.\u2028Then read."}, "description must be a single line"},
	})
}

func TestMCPGuidance(t *testing.T) {
	runMCPCases(t, []mcpCase{
		{"absent", map[string]any{"guidance": nil}, ""},
		{"one line", map[string]any{"guidance": "Use for second-hand items."}, ""},
		{"too long", map[string]any{"guidance": strings.Repeat("g", 301)}, "guidance is longer than 300"},
		{"two lines", map[string]any{"guidance": "Use it.\nAlways."}, "guidance must be a single line"},
	})
}

func TestMCPURL(t *testing.T) {
	runMCPCases(t, []mcpCase{
		{"https with path", map[string]any{"url": "https://mcp.example.com/v1/mcp"}, ""},
		{"http container host and port", map[string]any{"url": "http://example-sidecar:8000/mcp"}, ""},
		{"relative", map[string]any{"url": "/mcp"}, "absolute http or https"},
		{"other scheme", map[string]any{"url": "ftp://mcp.example.com/mcp"}, "absolute http or https"},
		{"opaque", map[string]any{"url": "https:mcp.example.com"}, "absolute http or https"},
		{"no host", map[string]any{"url": "https:///mcp"}, "has no host"},
		{"missing", map[string]any{"url": nil}, "absolute http or https"},
		{"user info", map[string]any{"url": "https://user:secret@mcp.example.com/mcp"}, "user info"},
		{"query", map[string]any{"url": "https://mcp.example.com/mcp?key=secret"}, "query"},
		{"empty query", map[string]any{"url": "https://mcp.example.com/mcp?"}, "query"},
		{"fragment", map[string]any{"url": "https://mcp.example.com/mcp#top"}, "fragment"},
		{"empty fragment", map[string]any{"url": "https://mcp.example.com/mcp#"}, "fragment"},
	})
	t.Run("error never echoes the URL", func(t *testing.T) {
		_, err := loadMCPServersFrom(t, withMCP(validMCPServer("listings"), map[string]any{"url": "https://user:secret@mcp.example.com/mcp"}))
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestMCPOriginLength(t *testing.T) {
	host := func(originLength int) string {
		return strings.Repeat("a", originLength-len("https://")-len(".example"))
	}
	runMCPCases(t, []mcpCase{
		{"origin of 128 characters", map[string]any{"url": "https://" + host(128) + ".example/mcp"}, ""},
		{"origin of 129 characters", map[string]any{"url": "https://" + host(129) + ".example/mcp"}, "origin is longer than 128"},
	})
	server := MCPServer{URL: "HTTPS://MCP.Example.com:8443/path/mcp"}
	if got := server.Origin(); got != "https://mcp.example.com:8443" {
		t.Fatalf("origin = %q", got)
	}
}

func TestMCPAuthKind(t *testing.T) {
	runMCPCases(t, []mcpCase{
		{"none", map[string]any{"auth": "none"}, ""},
		{"key", map[string]any{"auth": "key"}, ""},
		{"missing", map[string]any{"auth": nil}, "auth must be none, key, or oauth"},
		{"upper case", map[string]any{"auth": "Key"}, "auth must be none, key, or oauth"},
		{"oauth without object", map[string]any{"auth": "oauth"}, "needs an oauth object"},
		{"unknown", map[string]any{"auth": "basic"}, "auth must be none, key, or oauth"},
		{"oauth object on none", map[string]any{"oauth": map[string]any{}}, "oauth without auth oauth"},
		{"oauth object on key", map[string]any{"auth": "key", "oauth": map[string]any{}}, "oauth without auth oauth"},
		{"key_header on none", map[string]any{"key_header": "X-Api-Key"}, "without auth key"},
		{"key_prefix on none", map[string]any{"key_prefix": ""}, "without auth key"},
		{"key_pattern on none", map[string]any{"key_pattern": "[a-z]+"}, "without auth key"},
	})
}

func TestMCPKeyServerNeedsHTTPSOrLoopback(t *testing.T) {
	keyed := func(url string) map[string]any { return map[string]any{"auth": "key", "url": url} }
	runMCPCases(t, []mcpCase{
		{"https", keyed("https://mcp.example.com/mcp"), ""},
		{"http container host", keyed("http://example-sidecar:8000/mcp"), "must use https"},
		{"http private address", keyed("http://192.0.2.10:8000/mcp"), "must use https"},
		{"http localhost", keyed("http://localhost:8000/mcp"), ""},
		{"http LOCALHOST", keyed("http://LOCALHOST:8000/mcp"), ""},
		{"http 127.0.0.1", keyed("http://127.0.0.1:8000/mcp"), ""},
		{"http elsewhere in 127/8", keyed("http://127.1.2.3:8000/mcp"), ""},
		{"http ::1", keyed("http://[::1]:8000/mcp"), ""},
		{"http none server", map[string]any{"auth": "none", "url": "http://example-sidecar:8000/mcp"}, ""},
	})
}

func TestMCPKeyHeaderAndPrefix(t *testing.T) {
	keyed := func(overrides map[string]any) map[string]any {
		overrides["auth"] = "key"
		return overrides
	}
	cases := []mcpCase{
		{"custom header", keyed(map[string]any{"key_header": "X-Api-Key", "key_prefix": ""}), ""},
		{"header with line break", keyed(map[string]any{"key_header": "X-Api-Key\r\nX-Other"}), "not a valid header name"},
		{"header with space", keyed(map[string]any{"key_header": "Api Key"}), "not a valid header name"},
		{"empty header", keyed(map[string]any{"key_header": ""}), "not a valid header name"},
		{"prefix with line break", keyed(map[string]any{"key_prefix": "Bearer\r\n"}), "no line breaks"},
		{"prefix with newline", keyed(map[string]any{"key_prefix": "Token\n"}), "no line breaks"},
		{"prefix too long", keyed(map[string]any{"key_prefix": strings.Repeat("p", 33)}), "at most 32"},
		{"Host", keyed(map[string]any{"key_header": "Host"}), "hop-by-hop, Host, Content-*, or MCP transport"},
		{"Content-Type", keyed(map[string]any{"key_header": "Content-Type"}), "hop-by-hop, Host, Content-*, or MCP transport"},
		{"Accept", keyed(map[string]any{"key_header": "Accept"}), "hop-by-hop, Host, Content-*, or MCP transport"},
		{"session header", keyed(map[string]any{"key_header": "MCP-Session-Id"}), "hop-by-hop, Host, Content-*, or MCP transport"},
		{"version header", keyed(map[string]any{"key_header": "Mcp-Protocol-Version"}), "hop-by-hop, Host, Content-*, or MCP transport"},
		{"content-length in lower case", keyed(map[string]any{"key_header": "content-length"}), "hop-by-hop, Host, Content-*, or MCP transport"},
	}
	for _, header := range []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "proxy-authorization", "TE", "Trailer", "Transfer-Encoding", "UPGRADE"} {
		cases = append(cases, mcpCase{"hop-by-hop " + header, keyed(map[string]any{"key_header": header}), "hop-by-hop, Host, Content-*, or MCP transport"})
	}
	runMCPCases(t, cases)

	servers, err := loadMCPServersFrom(t,
		withMCP(validMCPServer("defaults"), map[string]any{"auth": "key"}),
		withMCP(validMCPServer("bare"), map[string]any{"auth": "key", "key_header": "X-Api-Key", "key_prefix": ""}))
	if err != nil {
		t.Fatal(err)
	}
	if servers[0].KeyHeader != "Authorization" || servers[0].KeyPrefix != "Bearer " {
		t.Fatalf("defaults = %q %q", servers[0].KeyHeader, servers[0].KeyPrefix)
	}
	if servers[1].KeyHeader != "X-Api-Key" || servers[1].KeyPrefix != "" {
		t.Fatalf("explicit = %q %q", servers[1].KeyHeader, servers[1].KeyPrefix)
	}
}

func TestMCPKeyPattern(t *testing.T) {
	runMCPCases(t, []mcpCase{
		{"compiles", map[string]any{"auth": "key", "key_pattern": "[a-f0-9]{32}"}, ""},
		{"does not compile", map[string]any{"auth": "key", "key_pattern": "([a-f"}, "key_pattern does not compile"},
		{"empty", map[string]any{"auth": "key", "key_pattern": ""}, "key_pattern must be 1 to 256"},
	})
	servers, err := loadMCPServersFrom(t, withMCP(validMCPServer("prices"), map[string]any{"auth": "key", "key_pattern": "[a-f0-9]{4}|key-[0-9]+"}))
	if err != nil {
		t.Fatal(err)
	}
	pattern := servers[0].KeyPattern
	for key, want := range map[string]bool{"ab12": true, "key-7": true, "ab12x": false, "xkey-7": false, "": false} {
		if got := pattern.MatchString(key); got != want {
			t.Fatalf("pattern matches %q = %v, want %v", key, got, want)
		}
	}
}

func TestMCPPrincipals(t *testing.T) {
	runMCPCases(t, []mcpCase{
		{"listed", map[string]any{"principals": []string{"person-one", "person.two"}}, ""},
		{"not a principal ID", map[string]any{"principals": []string{"person one"}}, "not a principal ID"},
		{"empty ID", map[string]any{"principals": []string{""}}, "not a principal ID"},
		{"duplicate", map[string]any{"principals": []string{"person-one", "person-one"}}, `principal "person-one" twice`},
		{"empty list", map[string]any{"principals": []string{}}, "omit principals to allow everyone"},
	})
	servers, err := loadMCPServersFrom(t,
		validMCPServer("everyone"),
		withMCP(validMCPServer("some"), map[string]any{"principals": []string{"person-one"}}))
	if err != nil {
		t.Fatal(err)
	}
	if servers[0].Principals != nil || !servers[0].Allows("anyone") {
		t.Fatalf("absent list = %+v", servers[0].Principals)
	}
	if !servers[1].Allows("person-one") || servers[1].Allows("person-two") {
		t.Fatalf("listed = %+v", servers[1].Principals)
	}
}

func TestMCPCatalogRequiresConversation(t *testing.T) {
	servers, err := loadMCPServersFrom(t, validMCPServer("listings"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		ListenAddress:   defaultListenAddress,
		ShutdownTimeout: defaultShutdownTimeout,
		DataDir:         t.TempDir(),
		Timezone:        defaultTimezone,
		Telegram:        defaultTelegramConfig(),
		Conversation:    defaultConversationConfig(),
		Observability:   defaultObservabilityConfig(),
		MCP:             MCPConfig{ServersFile: "mcp-servers.json", Servers: servers},
	}
	if err := cfg.Validate(); err == nil || err.Error() != "HOME_AGENT_MCP_SERVERS_FILE: requires HOME_AGENT_CONVERSATION_ENABLED=true" {
		t.Fatalf("catalog without conversation: %v", err)
	}

	cfg.Telegram.Enabled, cfg.Telegram.BotToken = true, "123:token"
	cfg.Telegram.Users = TelegramUsers{{TelegramUserID: 101, PrincipalID: "person-one", DisplayName: "Person One"}}
	cfg.Conversation.Enabled = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("catalog with conversation: %v", err)
	}
}

func oauthMCPServer(oauth map[string]any) map[string]any {
	base := map[string]any{"issuer": "https://auth.example.org", "scopes": []any{"notes.read"}}
	for key, value := range oauth {
		if value == nil {
			delete(base, key)
			continue
		}
		base[key] = value
	}
	return map[string]any{"auth": "oauth", "oauth": base}
}

func writeMCPFile(t *testing.T, name string, contents []byte) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func certificatePEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Example CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestMCPOAuthEntry(t *testing.T) {
	secretFile := writeMCPFile(t, "secret", []byte("secret-value\n"))
	caFile := writeMCPFile(t, "ca.pem", certificatePEM(t))
	notPEM := writeMCPFile(t, "ca.txt", []byte("not a certificate"))
	emptySecret := writeMCPFile(t, "empty", []byte(" \n"))
	largeSecret := writeMCPFile(t, "large", []byte(strings.Repeat("s", maxMCPOAuthSecretFileSize+1)))
	registered := func(extra map[string]any) map[string]any {
		extra["client"] = "registered"
		return oauthMCPServer(extra)
	}
	runMCPCases(t, []mcpCase{
		{"default client", oauthMCPServer(nil), ""},
		{"empty scopes", oauthMCPServer(map[string]any{"scopes": []any{}}), ""},
		{"resource", oauthMCPServer(map[string]any{"resource": "https://mcp.example.com/mcp"}), ""},
		{"dynamic", oauthMCPServer(map[string]any{"client": "dynamic"}), ""},
		{"loopback issuer", oauthMCPServer(map[string]any{"issuer": "http://localhost:9000"}), "issuer must use https"},
		{"registered", registered(map[string]any{"client_id": "client-one"}), ""},
		{"registered with secret", registered(map[string]any{"client_id": "client-one", "client_secret_file": secretFile}), ""},
		{"private network with ca", oauthMCPServer(map[string]any{"private_network": true, "ca_file": caFile}), ""},
		{"private network alone", oauthMCPServer(map[string]any{"private_network": true}), ""},
		{"registered without client_id", registered(map[string]any{}), "needs a client_id"},
		{"client_id on default client", oauthMCPServer(map[string]any{"client_id": "client-one"}), "without client registered"},
		{"secret on dynamic", oauthMCPServer(map[string]any{"client": "dynamic", "client_secret_file": secretFile}), "without client registered"},
		{"unknown client kind", oauthMCPServer(map[string]any{"client": "static"}), "client must be"},
		{"missing secret file", registered(map[string]any{"client_id": "c", "client_secret_file": filepath.Join(t.TempDir(), "absent")}), "small regular file"},
		{"empty secret file", registered(map[string]any{"client_id": "c", "client_secret_file": emptySecret}), "does not contain a secret"},
		{"missing issuer", oauthMCPServer(map[string]any{"issuer": nil}), "needs an issuer"},
		{"http issuer", oauthMCPServer(map[string]any{"issuer": "http://auth.example.org"}), "issuer must use https"},
		{"issuer with query", oauthMCPServer(map[string]any{"issuer": "https://auth.example.org/?token=abc"}), "oauth issuer must not carry a query"},
		{"http resource", oauthMCPServer(map[string]any{"resource": "http://mcp.example.com/mcp"}), "resource must use https"},
		{"loopback resource", oauthMCPServer(map[string]any{"resource": "http://localhost:8000/mcp"}), "resource must use https"},
		{"resource naming the origin", oauthMCPServer(map[string]any{"resource": "https://MCP.example.com:443"}), ""},
		{"resource on another host", oauthMCPServer(map[string]any{"resource": "https://moved.example.com/mcp"}), "resource must have the url's scheme, host, and port"},
		{"resource on another port", oauthMCPServer(map[string]any{"resource": "https://mcp.example.com:8443/mcp"}), "resource must have the url's scheme, host, and port"},
		{"missing scopes", oauthMCPServer(map[string]any{"scopes": nil}), "needs scopes"},
		{"empty scope", oauthMCPServer(map[string]any{"scopes": []any{""}}), "scope that is empty"},
		{"scope with space", oauthMCPServer(map[string]any{"scopes": []any{"a b"}}), "scope that is empty"},
		{"scope with quote", oauthMCPServer(map[string]any{"scopes": []any{`notes"read`}}), "not a valid scope token"},
		{"scope with backslash", oauthMCPServer(map[string]any{"scopes": []any{`notes\read`}}), "not a valid scope token"},
		{"scope beyond ASCII", oauthMCPServer(map[string]any{"scopes": []any{"notes.réad"}}), "not a valid scope token"},
		{"scope with punctuation", oauthMCPServer(map[string]any{"scopes": []any{"https://example.org/notes:read!~"}}), ""},
		{"long issuer", oauthMCPServer(map[string]any{"issuer": "https://auth.example.org/" + strings.Repeat("a", 2024)}), "issuer is longer than 2048"},
		{"long resource", oauthMCPServer(map[string]any{"resource": "https://mcp.example.com/" + strings.Repeat("a", 2025)}), "resource, or the url it defaults to, is longer than 2048"},
		{"long url as resource", withMCP(oauthMCPServer(nil), map[string]any{"url": "https://mcp.example.com/" + strings.Repeat("a", 2025)}), "resource, or the url it defaults to, is longer than 2048"},
		{"longest issuer", oauthMCPServer(map[string]any{"issuer": "https://auth.example.org/" + strings.Repeat("a", 2023)}), ""},
		{"ca_file without private_network", oauthMCPServer(map[string]any{"ca_file": caFile}), "ca_file without private_network"},
		{"ca_file not PEM", oauthMCPServer(map[string]any{"private_network": true, "ca_file": notPEM}), "at least one PEM certificate"},
		{"key_header on oauth", withMCP(oauthMCPServer(nil), map[string]any{"key_header": "X-Api-Key"}), "with auth oauth"},
		{"key_prefix on oauth", withMCP(oauthMCPServer(nil), map[string]any{"key_prefix": ""}), "with auth oauth"},
		{"key_pattern on oauth", withMCP(oauthMCPServer(nil), map[string]any{"key_pattern": "[a-z]+"}), "with auth oauth"},
		{"http server", withMCP(oauthMCPServer(nil), map[string]any{"url": "http://example-sidecar:8000/mcp"}), "must use https"},
		{"loopback server", withMCP(oauthMCPServer(nil), map[string]any{"url": "http://127.0.0.1:8000/mcp"}), "must use https"},
		{"large secret file", registered(map[string]any{"client_id": "c", "client_secret_file": largeSecret}), "small regular file"},
	})
}

func TestMCPOAuthErrorsEchoNoURL(t *testing.T) {
	_, err := loadMCPServersFrom(t, withMCP(validMCPServer("notes"), oauthMCPServer(map[string]any{"issuer": "http://secret.example.net/path"})))
	if err == nil || strings.Contains(err.Error(), "secret.example.net") {
		t.Fatalf("error = %v", err)
	}
}

func TestMCPOAuthSettings(t *testing.T) {
	oauthServer := func(client MCPOAuthClientKind) MCPServer {
		return MCPServer{Name: "notes", Auth: MCPAuthOAuth, OAuth: &MCPOAuth{Client: client}}
	}
	const clientID = "https://assistant.example.com/mcp-oauth-client.json"
	dynamic := []MCPServer{oauthServer(MCPOAuthClientDynamic)}
	tests := []struct {
		name   string
		config MCPConfig
		want   string
	}{
		{"no oauth entry needs nothing", MCPConfig{Servers: []MCPServer{{Name: "a", Auth: MCPAuthNone}}}, ""},
		{"valid", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: clientID, OAuthRedirectURL: "http://localhost:8081/mcp-oauth/callback"}, ""},
		{"dynamic needs no client ID", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://127.0.0.1:8081/mcp-oauth/callback"}, ""},
		{"metadata_document needs client ID", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthRedirectURL: "http://localhost:8081/cb"}, "HOME_AGENT_MCP_OAUTH_CLIENT_ID"},
		{"client ID must be https", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: "http://assistant.example.com/c.json", OAuthRedirectURL: "http://localhost:8081/cb"}, "HOME_AGENT_MCP_OAUTH_CLIENT_ID"},
		{"client ID with empty fragment", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: clientID + "#", OAuthRedirectURL: "http://localhost:8081/cb"}, "HOME_AGENT_MCP_OAUTH_CLIENT_ID"},
		{"client ID with dot segment", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: "https://assistant.example.com/./c.json", OAuthRedirectURL: "http://localhost:8081/cb"}, "HOME_AGENT_MCP_OAUTH_CLIENT_ID"},
		{"client ID with dot-dot segment", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: "https://assistant.example.com/a/../c.json", OAuthRedirectURL: "http://localhost:8081/cb"}, "HOME_AGENT_MCP_OAUTH_CLIENT_ID"},
		{"client ID with encoded dot-dot segment", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: "https://assistant.example.com/a/%2e%2e/c.json", OAuthRedirectURL: "http://localhost:8081/cb"}, "HOME_AGENT_MCP_OAUTH_CLIENT_ID"},
		{"client ID with dots in a name", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: "https://assistant.example.com/.well-known/c..json", OAuthRedirectURL: "http://localhost:8081/cb"}, ""},
		{"long client ID", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: clientID + strings.Repeat("a", 2049-len(clientID)), OAuthRedirectURL: "http://localhost:8081/cb"}, "longer than 2048"},
		{"longest client ID", MCPConfig{Servers: []MCPServer{oauthServer(MCPOAuthClientMetadataDocument)}, OAuthClientID: clientID + strings.Repeat("a", 2048-len(clientID)), OAuthRedirectURL: "http://localhost:8081/cb"}, ""},
		{"long redirect", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://localhost:8081/" + strings.Repeat("a", 2027)}, "longer than 2048"},
		{"redirect required", MCPConfig{Servers: dynamic}, "HOME_AGENT_MCP_OAUTH_REDIRECT_URL"},
		{"redirect must be http", MCPConfig{Servers: dynamic, OAuthRedirectURL: "https://localhost:8081/cb"}, "HOME_AGENT_MCP_OAUTH_REDIRECT_URL"},
		{"redirect must be loopback", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://192.0.2.10:8081/cb"}, "HOME_AGENT_MCP_OAUTH_REDIRECT_URL"},
		{"redirect with query", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://localhost:8081/cb?x=1"}, "HOME_AGENT_MCP_OAUTH_REDIRECT_URL"},
		{"redirect with fragment", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://localhost:8081/cb#x"}, "HOME_AGENT_MCP_OAUTH_REDIRECT_URL"},
		{"redirect without path", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://localhost:8081"}, "HOME_AGENT_MCP_OAUTH_REDIRECT_URL"},
		{"redirect without port", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://localhost/cb"}, "HOME_AGENT_MCP_OAUTH_REDIRECT_URL"},
		{"redirect equals Google", MCPConfig{Servers: dynamic, OAuthRedirectURL: defaultGoogleRedirectURL}, "must differ"},
		{"redirect prefixes Google", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://localhost:8080/call"}, "must differ"},
		{"Google prefixes redirect", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://localhost:8080/callback/mcp"}, "must differ"},
		{"same path on another port", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://localhost:8081/callback"}, ""},
		{"same path on another host", MCPConfig{Servers: dynamic, OAuthRedirectURL: "http://127.0.0.1:8080/callback"}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.config.validate(defaultGoogleRedirectURL)
			if test.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if strings.Contains(err.Error(), "example.com") || strings.Contains(err.Error(), "8081") {
				t.Fatalf("error echoes a URL: %v", err)
			}
		})
	}
}

func TestMCPOAuthSettingsReachConfigValidation(t *testing.T) {
	servers, err := loadMCPServersFrom(t, withMCP(validMCPServer("notes"), oauthMCPServer(map[string]any{"client": "dynamic"})))
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		ListenAddress:   defaultListenAddress,
		ShutdownTimeout: defaultShutdownTimeout,
		DataDir:         t.TempDir(),
		Timezone:        defaultTimezone,
		Telegram:        defaultTelegramConfig(),
		Conversation:    defaultConversationConfig(),
		Observability:   defaultObservabilityConfig(),
		Google:          defaultGoogleConfig(),
		MCP:             MCPConfig{ServersFile: "mcp-servers.json", Servers: servers, OAuthRedirectURL: defaultGoogleRedirectURL},
	}
	cfg.Telegram.Enabled, cfg.Telegram.BotToken = true, "123:token"
	cfg.Telegram.Users = TelegramUsers{{TelegramUserID: 101, PrincipalID: "person-one", DisplayName: "Person One"}}
	cfg.Conversation.Enabled = true
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "HOME_AGENT_MCP_OAUTH_REDIRECT_URL") {
		t.Fatalf("redirect equal to Google's: %v", err)
	}
	cfg.MCP.OAuthRedirectURL = "http://localhost:8081/mcp-oauth/callback"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("distinct redirect: %v", err)
	}
}
