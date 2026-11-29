package language

import (
	"encoding/json"
	"flag"
	"path/filepath"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/testutil/schemashape"
)

var updateShapes = flag.Bool("update", false, "rewrite the schema shapes in testdata")

// The tool is always declared, never in a deferred group, and its schema keeps its shape, with the
// tag pattern the tool itself checks.
func TestConversationLanguageIsAlwaysLoadedWithItsSchema(t *testing.T) {
	if definition.DeferGroup != "" {
		t.Fatalf("%s is deferred in %q", definition.Name, definition.DeferGroup)
	}
	schemashape.Check(t, filepath.Join("testdata", "schema-shapes.json"), *updateShapes, map[string]json.RawMessage{definition.Name: definition.InputSchema})
}
