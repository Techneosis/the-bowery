package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// A topic's catalogue entry comes from a JSON Schema for its data, one file
// per topic named <topic>.schema.json, in a directory a producer publishes
// (read by path: the bus carries no schemas). Only what a reader needs is
// read from it: the description, the top-level fields and an example.

// SchemaSuffix names a topic's schema file.
const SchemaSuffix = ".schema.json"

// TopicSchema is one topic's catalogue entry.
type TopicSchema struct {
	Topic       string          `json:"topic"`
	Description string          `json:"description,omitempty"`
	Fields      []SchemaField   `json:"fields"`
	Example     json.RawMessage `json:"example"`
	File        string          `json:"file"`
}

// SchemaField is one top-level property of a topic's data.
type SchemaField struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Required    bool     `json:"required"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}

type schemaNode struct {
	Title       string                 `json:"title"`
	Description string                 `json:"description"`
	Type        json.RawMessage        `json:"type"`
	Format      string                 `json:"format"`
	Enum        []json.RawMessage      `json:"enum"`
	Const       json.RawMessage        `json:"const"`
	Minimum     *json.Number           `json:"minimum"`
	Required    []string               `json:"required"`
	Properties  map[string]*schemaNode `json:"properties"`
	Examples    []json.RawMessage      `json:"examples"`
}

func (s *schemaNode) types() []string {
	var one string
	if json.Unmarshal(s.Type, &one) == nil && one != "" {
		return []string{one}
	}
	var many []string
	json.Unmarshal(s.Type, &many)
	return many
}

// LoadSchemas reads every <topic>.schema.json in dir, in topic order.
func LoadSchemas(dir string) ([]TopicSchema, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("the schemas: %w", err)
	}
	var out []TopicSchema
	for _, e := range ents {
		name := e.Name()
		topic, ok := strings.CutSuffix(name, SchemaSuffix)
		if !ok || e.IsDir() {
			continue
		}
		path := filepath.Join(dir, name)
		if !ValidKind(topic) {
			return nil, fmt.Errorf("%s: %q isn't a topic like job.started", path, topic)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var s schemaNode
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%s: %v", path, err)
		}
		if s.Title != "" && s.Title != topic {
			return nil, fmt.Errorf("%s: its title says %q, and its name %q", path, s.Title, topic)
		}
		ts := TopicSchema{Topic: topic, Description: s.Description, Fields: fields(&s), File: path}
		if len(s.Examples) > 0 {
			ts.Example, err = compact(s.Examples[0])
		} else {
			ts.Example, err = json.Marshal(example("", &s))
		}
		if err != nil {
			return nil, fmt.Errorf("%s: the example: %v", path, err)
		}
		out = append(out, ts)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Topic < out[j].Topic })
	return out, nil
}

func compact(raw json.RawMessage) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// fields are the required properties in the schema's order, then the rest
// by name.
func fields(s *schemaNode) []SchemaField {
	var out []SchemaField
	seen := map[string]bool{}
	add := func(name string, req bool) {
		p := s.Properties[name]
		if p == nil || seen[name] {
			return
		}
		seen[name] = true
		f := SchemaField{Name: name, Type: strings.Join(p.types(), "|"), Required: req, Description: p.Description}
		if p.Format != "" {
			f.Type += " (" + p.Format + ")"
		}
		for _, e := range p.Enum {
			var v any
			json.Unmarshal(e, &v)
			f.Enum = append(f.Enum, fmt.Sprint(v))
		}
		out = append(out, f)
	}
	for _, name := range s.Required {
		add(name, true)
	}
	rest := make([]string, 0, len(s.Properties))
	for name := range s.Properties {
		rest = append(rest, name)
	}
	sort.Strings(rest)
	for _, name := range rest {
		add(name, false)
	}
	return out
}

// example makes a value the schema accepts, for a reader to see its shape:
// a property's own example, its const or first enum value, its minimum, and
// otherwise a placeholder (a string is its own name).
func example(name string, s *schemaNode) any {
	pick := func(raw json.RawMessage) any {
		var v any
		json.Unmarshal(raw, &v)
		return v
	}
	switch {
	case len(s.Examples) > 0:
		return pick(s.Examples[0])
	case len(s.Const) > 0:
		return pick(s.Const)
	case len(s.Enum) > 0:
		return pick(s.Enum[0])
	}
	t := ""
	if ts := s.types(); len(ts) > 0 {
		t = ts[0]
	} else if s.Properties != nil {
		t = "object"
	}
	switch t {
	case "object":
		o := map[string]any{}
		for k, p := range s.Properties {
			o[k] = example(k, p)
		}
		return o
	case "array":
		return []any{}
	case "integer", "number":
		if s.Minimum != nil {
			if t == "integer" {
				if i, err := s.Minimum.Int64(); err == nil {
					return i
				}
			}
			if f, err := s.Minimum.Float64(); err == nil {
				return f
			}
		}
		return 0
	case "boolean":
		return false
	case "string":
		switch s.Format {
		case "date-time":
			return "2026-01-01T00:00:00Z"
		case "date":
			return "2026-01-01"
		}
		if name == "" {
			return "string"
		}
		return name
	}
	return nil
}
