package schedule

import (
	"encoding/json"
	"flag"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/testutil/schemashape"
)

var updateShapes = flag.Bool("update", false, "rewrite the schema shapes in testdata")

// Plan 0164 shortened these definitions' descriptions; their schemas must keep their shape.
func TestShortenedDefinitionsKeepTheirSchemas(t *testing.T) {
	names := []string{toolPropose, toolUpdate, toolReminderSet}
	schemas := map[string]json.RawMessage{}
	for _, definition := range slices.Concat(writeDefinitions, reminderDefinitions) {
		if slices.Contains(names, definition.Name) {
			schemas[definition.Name] = definition.InputSchema
		}
	}
	if len(schemas) != len(names) {
		t.Fatalf("found %d of %d definitions", len(schemas), len(names))
	}
	schemashape.Check(t, filepath.Join("testdata", "schema-shapes.json"), *updateShapes, schemas)
}
