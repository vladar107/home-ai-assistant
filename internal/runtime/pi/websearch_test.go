package pi_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Pi's loader resolves these packages for the extension. The stand-ins hold only what it calls;
// TestRealPiCountsAWebSearch runs it against Pi's own.
var piPackages = map[string]string{
	"@earendil-works/pi-ai/package.json": `{"type":"module","exports":{".":"./index.js","./compat":"./compat.js"}}`,
	"@earendil-works/pi-ai/index.js": `
const LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];
export function clampThinkingLevel(model, level) {
	const map = model.thinkingLevelMap ?? {};
	const supported = LEVELS.filter((l) => map[l] !== null && (map[l] !== undefined || (l !== "xhigh" && l !== "max")));
	const start = LEVELS.indexOf(level);
	return [...LEVELS.slice(start), ...LEVELS.slice(0, start).reverse()].find((l) => supported.includes(l)) ?? "off";
}
export function calculateCost(model, usage) { return usage.cost; }
`,
	"@earendil-works/pi-ai/compat.js":              `export function getEnvApiKey() {}`,
	"@earendil-works/pi-coding-agent/package.json": `{"type":"module","exports":"./index.js"}`,
	"@earendil-works/pi-coding-agent/index.js": `
export const DEFAULT_MAX_BYTES = 51200, DEFAULT_MAX_LINES = 2000;
export const truncateHead = (content) => ({ content, truncated: false });
export const getAgentDir = () => process.env.PI_CODING_AGENT_DIR;
`,
	"@earendil-works/pi-tui/package.json": `{"type":"module","exports":"./index.js"}`,
	"@earendil-works/pi-tui/index.js":     `export class Text {}`,
	"typebox/package.json":                `{"type":"module","exports":"./index.js"}`,
	"typebox/index.js":                    `export const Type = { Object: (properties) => ({ type: "object", properties }), String: () => ({ type: "string" }) };`,
}

// The conversation runs at "high", which a search must not inherit.
const searchDriver = `
import register from "./src/index.ts";
const { model, models } = JSON.parse(process.env.SEARCH_MODELS);
let tool;
register({ registerTool: (definition) => { tool = definition; }, getThinkingLevel: () => "high", on: () => {} });
const modelRegistry = {
	find: (provider, id) => models.find((m) => m.provider === provider && m.id === id),
	getAvailable: () => models,
	getApiKeyAndHeaders: async () => ({ ok: true, headers: { Authorization: "Bearer synthetic", "chatgpt-account-id": "synthetic" } }),
};
const result = await tool.execute("call-1", { query: "synthetic query" }, undefined, undefined, { model, modelRegistry });
process.stdout.write(JSON.stringify(result));
`

func webSearchExtension(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	vendored := filepath.Join("..", "..", "..", "third_party", "pi-web-search")
	if err := os.CopyFS(filepath.Join(root, "src"), os.DirFS(filepath.Join(vendored, "src"))); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(vendored, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"package.json": string(manifest), "driver.mjs": searchDriver}
	for name, body := range piPackages {
		files[filepath.Join("node_modules", name)] = body
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

type searchResult struct {
	Content []struct{ Text string }
	Details map[string]any
	Usage   map[string]any
}

type searchCase struct {
	model      map[string]any
	config     string
	configPath bool
	verdict    string
	response   string
}

const finishedSearch = `{"status":"completed","output":[],"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":300,"cache_write_tokens":200},"output_tokens":50,"output_tokens_details":{"reasoning_tokens":10},"total_tokens":1050}}`

func runVendoredSearch(t *testing.T, node, extension string, c searchCase) ([]map[string]any, searchResult) {
	t.Helper()
	requests := make(chan map[string]any, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/check" {
			_, _ = io.WriteString(w, c.verdict)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("provider request: %v", err)
		}
		requests <- body
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.created","response":{"status":"in_progress","usage":null}}`,
			`{"type":"response.output_text.delta","delta":"synthetic answer"}`,
			`{"type":"response.completed","response":` + c.response + `}`,
		} {
			_, _ = io.WriteString(w, "data: "+event+"\n\n")
		}
	}))
	defer server.Close()

	model := maps.Clone(c.model)
	model["baseUrl"] = server.URL
	models, err := json.Marshal(map[string]any{"model": model, "models": []any{model}})
	if err != nil {
		t.Fatal(err)
	}
	agentDir, override := t.TempDir(), ""
	if c.config != "" {
		path := filepath.Join(agentDir, "web-search.json")
		if c.configPath {
			override = filepath.Join(t.TempDir(), "elsewhere.json")
			path = override
		}
		if err := os.WriteFile(path, []byte(c.config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command(node, filepath.Join(extension, "driver.mjs"))
	var stderr strings.Builder
	command.Stderr = &stderr
	command.Env = append(os.Environ(), "SEARCH_MODELS="+string(models), "PI_CODING_AGENT_DIR="+agentDir, "PI_WEB_SEARCH_CONFIG="+override,
		"HOME_AGENT_SEARCH_CHECK_URL="+server.URL+"/check", "HOME_AGENT_TOOL_BRIDGE_TOKEN=token")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	var result searchResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("tool result %s: %v", output, err)
	}
	close(requests)
	var sent []map[string]any
	for body := range requests {
		sent = append(sent, body)
	}
	return sent, result
}

func searchModel(api string, changes map[string]any) map[string]any {
	model := map[string]any{"id": "search-model", "provider": "synthetic", "api": api, "reasoning": true}
	maps.Copy(model, changes)
	return model
}

const allowSearch = `{"verdict":"allow"}`

func TestVendoredSearchRequestSetsItsOwnEffort(t *testing.T) {
	t.Parallel()
	node, extension := nodeWithTypeStripping(t), webSearchExtension(t)
	thinking := func(level string) string {
		return `{"provider":"synthetic","model":"search-model","thinking":"` + level + `"}`
	}
	list := []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "synthetic query"}}}}
	for _, tc := range []struct {
		name       string
		model      map[string]any
		config     string
		configPath bool
		effort     string
		input      any
	}{
		{"codex default", searchModel("openai-codex-responses", nil), "", false, "low", list},
		{"responses default", searchModel("openai-responses", nil), "", false, "low", list},
		{"configured model without a level", searchModel("openai-codex-responses", nil), `{"provider":"synthetic","model":"search-model"}`, false, "low", list},
		{"low is mapped", searchModel("openai-responses", map[string]any{"thinkingLevelMap": map[string]any{"low": "light"}}), "", false, "light", list},
		{"low is not supported", searchModel("openai-responses", map[string]any{"thinkingLevelMap": map[string]any{"low": nil, "medium": "middling"}}), "", false, "middling", list},
		{"no reasoning", searchModel("openai-responses", map[string]any{"reasoning": false}), "", false, "", list},
		{"configured level", searchModel("openai-codex-responses", nil), thinking("medium"), false, "medium", list},
		{"configured level in another file", searchModel("openai-codex-responses", nil), thinking("minimal"), true, "minimal", list},
		{"configured off", searchModel("openai-codex-responses", nil), thinking("off"), false, "", list},
		{"native xAI", searchModel("openai-responses", map[string]any{"provider": "xai"}), "", false, "", []any{map[string]any{"role": "user", "content": "synthetic query"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sent, result := runVendoredSearch(t, node, extension, searchCase{model: tc.model, config: tc.config, configPath: tc.configPath, verdict: allowSearch, response: finishedSearch})
			if len(sent) != 1 {
				t.Fatalf("provider requests = %v, want one; result = %+v", sent, result)
			}
			var want any
			if tc.effort != "" {
				want = map[string]any{"effort": tc.effort}
			}
			if got := sent[0]["reasoning"]; !reflect.DeepEqual(got, want) {
				t.Errorf("reasoning = %v, want %v", got, want)
			}
			if got := sent[0]["input"]; !reflect.DeepEqual(got, tc.input) {
				t.Errorf("input = %v, want %v", got, tc.input)
			}
		})
	}
}

func TestVendoredSearchResultCarriesItsUsage(t *testing.T) {
	t.Parallel()
	node, extension := nodeWithTypeStripping(t), webSearchExtension(t)
	run := func(response string) searchResult {
		_, result := runVendoredSearch(t, node, extension, searchCase{model: searchModel("openai-codex-responses", nil), verdict: allowSearch, response: response})
		if result.Details["model"] != "search-model" || result.Details["effort"] != "low" {
			t.Errorf("details = %v, want the search's model and effort", result.Details)
		}
		return result
	}
	usage := run(finishedSearch).Usage
	for field, want := range map[string]float64{"input": 500, "output": 50, "cacheRead": 300, "cacheWrite": 200, "totalTokens": 1050} {
		if usage[field] != want {
			t.Errorf("usage.%s = %v, want %v", field, usage[field], want)
		}
	}
	if usage := run(`{"status":"completed","output":[]}`).Usage; usage != nil {
		t.Errorf("usage = %v for a response without any", usage)
	}
}

func TestVendoredSearchSendsNothingWhenRefusedOrMisconfigured(t *testing.T) {
	t.Parallel()
	node, extension := nodeWithTypeStripping(t), webSearchExtension(t)
	for _, tc := range []struct{ name, verdict, config, want string }{
		{"refused by the check", `{"verdict":"deny","text":"not available here"}`, "", "not available here"},
		{"unknown level", allowSearch, `{"provider":"synthetic","model":"search-model","thinking":"extreme"}`, "extreme"},
		{"level that is not a string", allowSearch, `{"provider":"synthetic","model":"search-model","thinking":null}`, "Invalid web search model config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sent, result := runVendoredSearch(t, node, extension, searchCase{model: searchModel("openai-codex-responses", nil), config: tc.config, verdict: tc.verdict, response: finishedSearch})
			if len(sent) != 0 {
				t.Errorf("provider requests = %v, want none", sent)
			}
			if len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, tc.want) {
				t.Errorf("result = %+v, want the text to contain %q", result.Content, tc.want)
			}
		})
	}
}
