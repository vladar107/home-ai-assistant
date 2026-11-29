// Package schemashape pins the shape of tool input schemas, their descriptions left out, so a
// definition's wording can change without hiding a change to the schema itself. It imports no
// application package, so a package's own tests can use it on its unexported definitions.
package schemashape

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Check compares each named schema, without its string descriptions, against the golden file at
// path. With update set it rewrites the file instead.
func Check(t testing.TB, path string, update bool, schemas map[string]json.RawMessage) {
	t.Helper()
	shapes := make(map[string]any, len(schemas))
	for name, schema := range schemas {
		var value any
		if err := json.Unmarshal(schema, &value); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		shapes[name] = withoutDescriptions(value)
	}
	got, err := json.MarshalIndent(shapes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v; run with -update to create it", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s changed; only descriptions may change without -update\ngot:\n%s", path, got)
	}
}

// withoutDescriptions drops every string member named description. A property named description
// is an object, so it stays.
func withoutDescriptions(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, member := range value {
			if _, text := member.(string); key == "description" && text {
				delete(value, key)
				continue
			}
			value[key] = withoutDescriptions(member)
		}
	case []any:
		for i, member := range value {
			value[i] = withoutDescriptions(member)
		}
	}
	return value
}
