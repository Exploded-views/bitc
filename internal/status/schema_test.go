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

// uncoveredStructs returns one problem per struct type reachable from root (through struct fields,
// slices, arrays, pointers and maps; interface fields are not followed) that targets does not list.
func uncoveredStructs(root reflect.Type, targets []schemaTarget) []string {
	covered := map[reflect.Type]bool{}
	for _, tg := range targets {
		covered[tg.typ] = true
	}
	seen := map[reflect.Type]bool{}
	var problems []string
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(t.Elem())
		case reflect.Map:
			walk(t.Key())
			walk(t.Elem())
		case reflect.Struct:
			if seen[t] {
				return
			}
			seen[t] = true
			if !covered[t] {
				problems = append(problems, t.String()+": reachable from "+root.String()+" but not listed in the schema targets")
			}
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				if f.PkgPath != "" && !f.Anonymous {
					continue
				}
				if f.Tag.Get("json") == "-" {
					continue
				}
				walk(f.Type)
			}
		}
	}
	walk(root)
	return problems
}

type jsonKey struct {
	name string
	omit bool
}

// jsonKeys is the object keys encoding/json writes for typ: unexported fields are skipped and the
// fields of an embedded struct with no json name are flattened into the outer object.
func jsonKeys(typ reflect.Type) []jsonKey {
	var out []jsonKey
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			out = append(out, jsonKeys(f.Type)...)
			continue
		}
		if f.PkgPath != "" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		omit := false
		for _, o := range strings.Split(opts, ",") {
			if o == "omitempty" {
				omit = true
			}
		}
		out = append(out, jsonKey{name, omit})
	}
	return out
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
		for _, k := range jsonKeys(tg.typ) {
			name, omit := k.name, k.omit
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
		var reqNames []string
		for r := range required {
			reqNames = append(reqNames, r)
		}
		sort.Strings(reqNames)
		for _, r := range reqNames {
			if _, inProps := props[r]; !inProps && !keys[r] {
				problems = append(problems, tg.name+"."+r+": required in the schema but neither a schema property nor a struct key")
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

// schemaCopy is a deep copy of the real schema that a test may change.
func schemaCopy(t *testing.T) map[string]any {
	t.Helper()
	b, _ := json.Marshal(loadSchema(t))
	var cp map[string]any
	if err := json.Unmarshal(b, &cp); err != nil {
		t.Fatal(err)
	}
	return cp
}

var waiterObjPath = []string{"properties", "pools", "items", "properties", "waiters", "items"}

type flatInner struct {
	Extra string `json:"extra"`
}

type flatFixture struct {
	Job    string `json:"job"`
	hidden string
	flatInner
}

func TestSchemaCheckSkipsUnexportedFieldsAndFlattensEmbeddedStructs(t *testing.T) {
	_ = flatFixture{hidden: "x"}
	schema := map[string]any{
		"properties": map[string]any{"job": map[string]any{}, "extra": map[string]any{}},
		"required":   []any{"job", "extra"},
	}
	problems := checkSchema(schema, []schemaTarget{{"Flat", reflect.TypeOf(flatFixture{}), nil}})
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

func TestSchemaCheckCatchesARequiredNameThatIsNotAKey(t *testing.T) {
	cp := schemaCopy(t)
	obj := schemaNode(cp, waiterObjPath)
	obj["required"] = append(obj["required"].([]any), "nope")
	if problems := checkSchema(cp, statusTargets()); !hasProblem(problems, "Waiter.nope") {
		t.Fatalf("no problem names Waiter.nope: %v", problems)
	}
}

func TestSchemaCheckCatchesAnOmitemptyKeyListedAsRequired(t *testing.T) {
	cp := schemaCopy(t)
	obj := schemaNode(cp, waiterObjPath)
	obj["required"] = append(obj["required"].([]any), "aged")
	if problems := checkSchema(cp, statusTargets()); !hasProblem(problems, "Waiter.aged") {
		t.Fatalf("no problem names Waiter.aged: %v", problems)
	}
}

func TestSchemaCheckCatchesASchemaPropertyNoFieldHas(t *testing.T) {
	cp := schemaCopy(t)
	props := schemaNode(cp, append(append([]string{}, waiterObjPath...), "properties"))
	props["ghost"] = map[string]any{"description": "Optional: nothing emits this"}
	if problems := checkSchema(cp, statusTargets()); !hasProblem(problems, "Waiter.ghost") {
		t.Fatalf("no problem names Waiter.ghost: %v", problems)
	}
}

type reachLeaf struct{ N int }
type reachMid struct{ Leaves []reachLeaf }
type reachRoot struct {
	Mid  *reachMid
	Any  any
	Name string
}

func TestUncoveredStructsFindsAReachableTypeMissingFromTheTargets(t *testing.T) {
	targets := []schemaTarget{{"Root", reflect.TypeOf(reachRoot{}), nil}, {"Mid", reflect.TypeOf(reachMid{}), nil}}
	if problems := uncoveredStructs(reflect.TypeOf(reachRoot{}), targets); !hasProblem(problems, "reachLeaf") {
		t.Fatalf("no problem names reachLeaf: %v", problems)
	}
	targets = append(targets, schemaTarget{"Leaf", reflect.TypeOf(reachLeaf{}), nil})
	if problems := uncoveredStructs(reflect.TypeOf(reachRoot{}), targets); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

func TestStatusTargetsCoverEveryStructReachableFromReport(t *testing.T) {
	for _, p := range uncoveredStructs(reflect.TypeOf(Report{}), statusTargets()) {
		t.Error(p)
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
