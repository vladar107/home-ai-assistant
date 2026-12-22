package language

import (
	"encoding/json"
	"flag"
	"path/filepath"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/testutil/schemashape"
)

var updateShapes = flag.Bool("update", false, "rewrite the schema shapes in testdata")

func TestConversationLanguageIsAlwaysLoadedWithItsSchema(t *testing.T) {
	if definition.DeferGroup != "" {
		t.Fatalf("%s is deferred in %q", definition.Name, definition.DeferGroup)
	}
	schemashape.Check(t, filepath.Join("testdata", "schema-shapes.json"), *updateShapes, map[string]json.RawMessage{definition.Name: definition.InputSchema})
}
