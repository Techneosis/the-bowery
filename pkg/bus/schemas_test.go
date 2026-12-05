package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSchema(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSchemas(t *testing.T) {
	dir := t.TempDir()
	writeSchema(t, dir, "shop.order.schema.json", `{
	  "title": "shop.order", "description": "An order.", "type": "object",
	  "required": ["id", "lines"],
	  "properties": {
	    "id": {"type": "string", "description": "its id"},
	    "lines": {"type": "array", "items": {"type": "object"}},
	    "kind": {"type": "string", "enum": ["web", "phone"]},
	    "at": {"type": "string", "format": "date-time"},
	    "total": {"type": "integer", "minimum": 5},
	    "rush": {"type": "boolean"},
	    "ship": {"type": "object", "required": ["city"], "properties": {"city": {"type": "string"}}}
	  }}`)
	writeSchema(t, dir, "shop.paid.schema.json", `{"type": "object", "examples": [{"id": "o-1"}],
	  "properties": {"id": {"type": "string"}}}`)
	writeSchema(t, dir, "notes.md", "not a schema")

	got, err := LoadSchemas(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Topic != "shop.order" || got[1].Topic != "shop.paid" {
		t.Fatalf("topics: %+v", got)
	}
	o := got[0]
	if o.Description != "An order." {
		t.Errorf("description %q", o.Description)
	}
	names := []string{}
	for _, f := range o.Fields {
		names = append(names, f.Name)
	}
	// Required first, in the schema's order, then the rest by name.
	if strings.Join(names, ",") != "id,lines,at,kind,rush,ship,total" {
		t.Errorf("fields %v", names)
	}
	if !o.Fields[0].Required || o.Fields[2].Required {
		t.Errorf("required: %+v", o.Fields)
	}
	if o.Fields[3].Enum[1] != "phone" {
		t.Errorf("enum: %+v", o.Fields[3])
	}
	var ex map[string]any
	if err := json.Unmarshal(o.Example, &ex); err != nil {
		t.Fatal(err)
	}
	if ex["kind"] != "web" || ex["total"] != float64(5) || ex["rush"] != false || ex["at"] != "2026-01-01T00:00:00Z" {
		t.Errorf("example %s", o.Example)
	}
	if ship, _ := ex["ship"].(map[string]any); ship["city"] != "city" {
		t.Errorf("nested example %s", o.Example)
	}
	if string(got[1].Example) != `{"id":"o-1"}` {
		t.Errorf("a schema's own example: %s", got[1].Example)
	}
}

func TestPatternsCover(t *testing.T) {
	for _, c := range []struct {
		grants []string
		want   string
		ok     bool
	}{
		{[]string{"*"}, "job.*", true},
		{[]string{"job.*"}, "job.done", true},
		{[]string{"job.*"}, "job.done.*", true},
		{[]string{"job.*"}, "job.*", true},
		{[]string{"job.done.*"}, "job.*", false},
		{[]string{"job.done"}, "job.*", false},
		{[]string{"job.done"}, "job.done", true},
		{[]string{"jobs.*"}, "job.done", false},
		{[]string{"job.*"}, "*", false},
		{nil, "job.done", false},
	} {
		if got := Patterns(c.grants).Cover(c.want); got != c.ok {
			t.Errorf("%v cover %q: %v", c.grants, c.want, got)
		}
	}
}

func TestLoadSchemasRefusals(t *testing.T) {
	for name, c := range map[string][2]string{
		"bad json":       {"shop.x.schema.json", "{"},
		"title mismatch": {"shop.x.schema.json", `{"title": "shop.y"}`},
		"not a topic":    {"Shop.schema.json", `{}`},
	} {
		dir := t.TempDir()
		writeSchema(t, dir, c[0], c[1])
		if _, err := LoadSchemas(dir); err == nil || !strings.Contains(err.Error(), c[0]) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := LoadSchemas(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a missing directory is an error")
	}
}
