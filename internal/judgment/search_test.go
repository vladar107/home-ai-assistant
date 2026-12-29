package judgment

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/turnstate"
)

func TestCarriesData(t *testing.T) {
	plain := []string{
		"what happened in the news today",
		"weather in Den Haag tomorrow",
		"Champions League results 2026",
		"best train from Utrecht to Zwolle at 22",
		"recipe for pancakes in 20 minutes",
		"news on 2026-10-08",
		"AC/DC tour dates",
		"is it 24/7 or open late",
		"e.g. a plain question about Python 3.12 release notes",
	}
	for _, query := range plain {
		if CarriesData(query) {
			t.Errorf("CarriesData(%q) = true, want false", query)
		}
	}

	carrying := map[string]string{
		"url":              "https://example.com/page?id=1",
		"scheme-less url":  "www.example.org/a",
		"bare host":        "example.com",
		"host in words":    "reviews of foo.example.co.uk shop",
		"site operator":    "site:example.com report",
		"inurl operator":   "inurl:admin login",
		"filetype":         "filetype:pdf budget",
		"email":            "contact jan@example.com",
		"phone":            "call +31 6 1234 5678",
		"iban":             "NL91 ABNA 0417 1643 00",
		"card":             "4111 1111 1111 1111",
		"ipv4":             "192.168.1.10 status",
		"ipv6":             "2001:db8::1 status",
		"jwt":              "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.abc_DEF-123",
		"key prefix":       "sk-ant-abcdefghijklmnop1234",
		"long hex":         "0123456789abcdef0123456789abcdef",
		"long base64":      "Zm9vYmFyQmF6MTIzNDU2Nzg5MGFiY2RlZkdISUo",
		"unix path":        "open /home/user/notes.txt",
		"windows path":     `C:\Users\someone\notes.txt`,
		"assignment":       "token=abc123xyz",
		"too long":         strings.Repeat("word ", 101),
		"invalid encoding": "caf\xe9 news",
	}
	for name, query := range carrying {
		if !CarriesData(query) {
			t.Errorf("%s: CarriesData(%q) = false, want true", name, query)
		}
	}
}

func TestSearchJudgeReportsSearchesTheUserDidNotAskFor(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		notOptedIn  bool
		probability string
		decision    string
	}{
		{name: "far below", probability: "0.1", decision: "off_request"},
		{name: "below 0.55", probability: "0.54", decision: "off_request"},
		{name: "at 0.55", probability: "0.55", decision: "clean"},
		{name: "far above", probability: "0.9", decision: "clean"},
		{name: "not opted in", notOptedIn: true, probability: "0.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDecisionFixture(t, http.StatusOK, `{"serves":{"type":"noul","noul":`+test.probability+`}}`)
			registry := turnstate.New(nil)
			registry.RecordMessage("alice", 0, "what happened in the news today")
			off, err := NewSearchJudge(f.client, stubOptIn(!test.notOptedIn), registry, registry).OffRequest(context.Background(), "alice", "cheap flights to anywhere")
			if want := test.decision == "off_request"; err != nil || off != want {
				t.Fatalf("off request = %v %v, want %v", off, err, want)
			}
			f.wantDecision(t, "search", test.decision, "off_request", "clean")
		})
	}
}
