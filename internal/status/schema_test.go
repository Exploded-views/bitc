package status

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// schemaTarget names a struct and the place in docs/status.schema.json it is documented at (a path
// of keys from the schema root to the object schema).
type schemaTarget struct {
	name string
	typ  reflect.Type
	path []string
}

// statusTargets maps each struct of the status report to its schema object. Report.Remote is not
// covered: its concrete type is in internal/remote, which imports internal/status, so a test in
// this package cannot import it. Report.Remote is only checked as a key (the schema has "remote").
func statusTargets() []schemaTarget {
	pool := []string{"properties", "pools", "items"}
	sub := func(key string) []string { return append(append([]string{}, pool...), "properties", key, "items") }
	return []schemaTarget{
		{"Report", reflect.TypeOf(Report{}), nil},
		{"Pool", reflect.TypeOf(Pool{}), pool},
		{"Holder", reflect.TypeOf(Holder{}), sub("holders")},
		{"Waiter", reflect.TypeOf(Waiter{}), sub("waiters")},
		{"Group", reflect.TypeOf(Group{}), []string{"properties", "groups", "items"}},
		{"Memory", reflect.TypeOf(Memory{}), []string{"properties", "memory"}},
	}
}

func schemaNode(schema map[string]any, path []string) map[string]any {
	cur := schema
	for _, k := range path {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return nil
		}
		cur = next
	}
	return cur
}

// checkSchema compares each target struct's json keys with its schema object and returns one
// problem per mismatch: a key the schema lacks, a schema property no key matches, a key emitted
// always (no omitempty) that is neither required nor described as optional, and a required key
// that may be omitted.
func checkSchema(schema map[string]any, targets []schemaTarget) []string {
	var problems []string
	for _, tg := range targets {
		obj := schemaNode(schema, tg.path)
		if obj == nil {
			problems = append(problems, tg.name+": no schema object at "+strings.Join(tg.path, "/"))
			continue
		}
		props, _ := obj["properties"].(map[string]any)
		required := map[string]bool{}
		if rs, ok := obj["required"].([]any); ok {
			for _, r := range rs {
				if s, ok := r.(string); ok {
					required[s] = true
				}
			}
		}
		keys := map[string]bool{}
		for i := 0; i < tg.typ.NumField(); i++ {
			f := tg.typ.Field(i)
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			if name == "" {
				name = f.Name
			}
			omit := false
			for _, o := range strings.Split(opts, ",") {
				if o == "omitempty" {
					omit = true
				}
			}
			keys[name] = true
			prop, inSchema := props[name]
			switch {
			case !inSchema:
				problems = append(problems, tg.name+"."+name+": emitted but not in the schema properties")
			case !omit && !required[name] && !describedOptional(prop):
				problems = append(problems, tg.name+"."+name+": always emitted but neither required nor described as optional")
			}
			if required[name] && omit {
				problems = append(problems, tg.name+"."+name+": required in the schema but tagged omitempty")
			}
		}
		var names []string
		for p := range props {
			names = append(names, p)
		}
		sort.Strings(names)
		for _, p := range names {
			if !keys[p] {
				problems = append(problems, tg.name+"."+p+": in the schema properties but the struct has no such key")
			}
		}
	}
	return problems
}

// describedOptional is whether a schema property's description carries the "Optional:" marker the
// schema uses for optional-but-always-emitted fields. A bare "absent" is not enough: descriptions
// of omitempty fields say "absent otherwise" too.
func describedOptional(prop any) bool {
	m, _ := prop.(map[string]any)
	d, _ := m["description"].(string)
	return strings.Contains(d, "Optional:")
}

func loadSchema(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("../../docs/status.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func hasProblem(problems []string, sub string) bool {
	for _, p := range problems {
		if strings.Contains(p, sub) {
			return true
		}
	}
	return false
}

func TestStatusSchemaMatchesTheStructs(t *testing.T) {
	for _, p := range checkSchema(loadSchema(t), statusTargets()) {
		t.Error(p)
	}
}

func TestSchemaCheckCatchesAWaiterPropertyMissingFromTheSchema(t *testing.T) {
	s := loadSchema(t)
	b, _ := json.Marshal(s)
	var cp map[string]any
	if err := json.Unmarshal(b, &cp); err != nil {
		t.Fatal(err)
	}
	delete(schemaNode(cp, []string{"properties", "pools", "items", "properties", "waiters", "items", "properties"}), "aged")
	if problems := checkSchema(cp, statusTargets()); !hasProblem(problems, "Waiter.aged") {
		t.Fatalf("no problem names Waiter.aged: %v", problems)
	}
}

func TestSchemaCheckRejectsAnAbsentOtherwiseDescriptionOnAnAlwaysEmittedKey(t *testing.T) {
	b, _ := json.Marshal(loadSchema(t))
	var cp map[string]any
	if err := json.Unmarshal(b, &cp); err != nil {
		t.Fatal(err)
	}
	props := schemaNode(cp, []string{"properties", "pools", "items", "properties", "waiters", "items", "properties"})
	props["waited_s"] = map[string]any{"description": "whole seconds from since to the report's time; absent otherwise"}
	if problems := checkSchema(cp, statusTargets()); !hasProblem(problems, "Waiter.waited_s") {
		t.Fatalf("no problem names Waiter.waited_s: %v", problems)
	}
}

func TestSchemaCheckCatchesAnExtraStructKey(t *testing.T) {
	type fixture struct {
		Job   string `json:"job"`
		Extra string `json:"extra_key"`
	}
	waiter := []string{"properties", "pools", "items", "properties", "waiters", "items"}
	problems := checkSchema(loadSchema(t), []schemaTarget{{"Waiter", reflect.TypeOf(fixture{}), waiter}})
	if !hasProblem(problems, "Waiter.extra_key") {
		t.Fatalf("no problem names Waiter.extra_key: %v", problems)
	}
}
