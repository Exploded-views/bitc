package status

import (
	"encoding"
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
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
	checked := map[reflect.Type]bool{}
	var problems []string
	// flat is whether t is reached as a flattened embedded struct: its keys are checked inside the
	// outer object, so it is walked but not reported.
	var walk func(t reflect.Type, flat bool)
	walk = func(t reflect.Type, flat bool) {
		if isMarshaler(t) {
			return
		}
		if t.Kind() == reflect.Struct && !flat && !checked[t] {
			checked[t] = true
			if !covered[t] {
				problems = append(problems, t.String()+": reachable from "+root.String()+" but not listed in the schema targets")
			}
		}
		if seen[t] {
			return
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(t.Elem(), flat)
		case reflect.Map:
			walk(t.Key(), false)
			walk(t.Elem(), false)
		case reflect.Struct:
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				if f.PkgPath != "" && !f.Anonymous {
					continue
				}
				tag := f.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				walk(f.Type, f.Anonymous && name == "")
			}
		}
	}
	walk(root, false)
	return problems
}

// isMarshaler is whether t, or a pointer to it, implements json.Marshaler or encoding.TextMarshaler:
// encoding/json writes such a type as a scalar, not as an object.
func isMarshaler(t reflect.Type) bool {
	jm := reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	tm := reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
	p := reflect.PointerTo(t)
	return t.Implements(jm) || t.Implements(tm) || p.Implements(jm) || p.Implements(tm)
}

type jsonKey struct {
	name string
	omit bool
}

// keyEntry is a candidate key with the depth it was found at and whether its name came from a tag.
type keyEntry struct {
	jsonKey
	depth  int
	tagged bool
}

// jsonKeys is the object keys encoding/json writes for typ: unexported fields are skipped, the
// fields of an embedded struct (or pointer to struct, exported or not) with no json name are
// flattened into the outer object, and name conflicts are settled as encoding/json settles them:
// the shallower field wins; at equal depth a tagged field beats an untagged one; otherwise every
// field with that name is dropped. A type that marshals itself (a Marshaler) is a scalar and is
// not flattened.
func jsonKeys(typ reflect.Type) []jsonKey {
	var all []keyEntry
	var collect func(t reflect.Type, depth int, path map[reflect.Type]bool)
	collect = func(t reflect.Type, depth int, path map[reflect.Type]bool) {
		if path[t] {
			return
		}
		path[t] = true
		defer delete(path, t)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			if f.Anonymous && name == "" {
				ft := f.Type
				if ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct && !isMarshaler(ft) {
					collect(ft, depth+1, path)
					continue
				}
			}
			if f.PkgPath != "" {
				continue
			}
			tagged := name != ""
			if name == "" {
				name = f.Name
			}
			omit := false
			for _, o := range strings.Split(opts, ",") {
				if o == "omitempty" || o == "omitzero" {
					omit = true
				}
			}
			all = append(all, keyEntry{jsonKey{name, omit}, depth, tagged})
		}
	}
	collect(typ, 0, map[reflect.Type]bool{})

	byName := map[string][]int{}
	for i, e := range all {
		byName[e.name] = append(byName[e.name], i)
	}
	winner := map[int]bool{}
	for _, idx := range byName {
		min := all[idx[0]].depth
		for _, i := range idx {
			if all[i].depth < min {
				min = all[i].depth
			}
		}
		var shallow, tagged []int
		for _, i := range idx {
			if all[i].depth == min {
				shallow = append(shallow, i)
				if all[i].tagged {
					tagged = append(tagged, i)
				}
			}
		}
		switch {
		case len(tagged) == 1:
			winner[tagged[0]] = true
		case len(tagged) == 0 && len(shallow) == 1:
			winner[shallow[0]] = true
		}
	}
	var out []jsonKey
	for i, e := range all {
		if winner[i] {
			out = append(out, e.jsonKey)
		}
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
// always (no omitempty or omitzero) that is neither required nor described as optional, a required
// key that may be omitted, and a required name that is neither a schema property nor a struct key.
// It also reports a target with no schema object at its path.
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
				problems = append(problems, tg.name+"."+name+": required in the schema but may be omitted (omitempty or omitzero)")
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
	cp := schemaCopy(t)
	delete(schemaNode(cp, append(append([]string{}, waiterObjPath...), "properties")), "aged")
	if problems := checkSchema(cp, statusTargets()); !hasProblem(problems, "Waiter.aged") {
		t.Fatalf("no problem names Waiter.aged: %v", problems)
	}
}

func TestSchemaCheckRejectsAnAbsentOtherwiseDescriptionOnAnAlwaysEmittedKey(t *testing.T) {
	cp := schemaCopy(t)
	props := schemaNode(cp, append(append([]string{}, waiterObjPath...), "properties"))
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
	problems := checkSchema(loadSchema(t), []schemaTarget{{"Waiter", reflect.TypeOf(fixture{}), waiterObjPath}})
	if !hasProblem(problems, "Waiter.extra_key") {
		t.Fatalf("no problem names Waiter.extra_key: %v", problems)
	}
}

// loopSlice and loopMap are recursive types with no struct in the cycle.
type loopSlice []loopSlice
type loopMap map[string]loopMap
type loopRoot struct {
	S loopSlice
	M loopMap
}

func TestUncoveredStructsEndsOnARecursiveNonStructType(t *testing.T) {
	root := reflect.TypeOf(loopRoot{})
	if problems := uncoveredStructs(root, []schemaTarget{{"Root", root, nil}}); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

type ptrInner struct {
	A string `json:"a"`
}
type hiddenInner struct {
	B string `json:"b"`
}
type ptrFixture struct {
	*ptrInner
	hiddenInner
	Job string `json:"job"`
}

func TestSchemaCheckFlattensEmbeddedPointersAndUnexportedStructs(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"a": map[string]any{}, "b": map[string]any{}, "job": map[string]any{}},
		"required":   []any{"a", "b", "job"},
	}
	if problems := checkSchema(schema, []schemaTarget{{"Ptr", reflect.TypeOf(ptrFixture{}), nil}}); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

type zeroFixture struct {
	X string `json:"x,omitzero"`
}

func TestSchemaCheckCatchesAnOmitzeroKeyListedAsRequired(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"x": map[string]any{}},
		"required":   []any{"x"},
	}
	problems := checkSchema(schema, []schemaTarget{{"Zero", reflect.TypeOf(zeroFixture{}), nil}})
	if !hasProblem(problems, "Zero.x") {
		t.Fatalf("no problem names Zero.x: %v", problems)
	}
}

type shallowIn struct {
	Name  string `json:"name,omitempty"`
	Other string `json:"other"`
}
type shallowOuter struct {
	Name string `json:"name"`
	shallowIn
}

func TestSchemaCheckShallowerFieldWinsANameConflict(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"name": map[string]any{}, "other": map[string]any{}},
		"required":   []any{"name", "other"},
	}
	if problems := checkSchema(schema, []schemaTarget{{"Shallow", reflect.TypeOf(shallowOuter{}), nil}}); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

type dropA struct {
	V string
}
type dropB struct {
	V string
}
type dropFixture struct {
	dropA
	dropB
	Keep string `json:"keep"`
}

func TestSchemaCheckDropsAnEqualDepthNameConflict(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"keep": map[string]any{}},
		"required":   []any{"keep"},
	}
	if problems := checkSchema(schema, []schemaTarget{{"Drop", reflect.TypeOf(dropFixture{}), nil}}); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

type tagA struct {
	V string `json:"V,omitempty"`
}
type tagB struct {
	V string
}
type tagFixture struct {
	tagA
	tagB
}

func TestSchemaCheckTaggedFieldWinsAnEqualDepthNameConflict(t *testing.T) {
	schema := map[string]any{"properties": map[string]any{"V": map[string]any{}}}
	if problems := checkSchema(schema, []schemaTarget{{"Tag", reflect.TypeOf(tagFixture{}), nil}}); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

type marshalerVal struct{ A int }

func (marshalerVal) MarshalJSON() ([]byte, error) { return []byte(`"x"`), nil }

type marshalerPtr struct{ B int }

func (*marshalerPtr) MarshalText() ([]byte, error) { return []byte("x"), nil }

type marshalerRoot struct {
	T time.Time
	M marshalerVal
	P *marshalerPtr
	Q marshalerPtr
}

func TestUncoveredStructsTreatsMarshalersAsScalars(t *testing.T) {
	targets := []schemaTarget{{"Root", reflect.TypeOf(marshalerRoot{}), nil}}
	if problems := uncoveredStructs(reflect.TypeOf(marshalerRoot{}), targets); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

type embTime struct {
	time.Time
	Job string `json:"job"`
}

func TestSchemaCheckDoesNotFlattenAnEmbeddedMarshaler(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"Time": map[string]any{}, "job": map[string]any{}},
		"required":   []any{"Time", "job"},
	}
	if problems := checkSchema(schema, []schemaTarget{{"Emb", reflect.TypeOf(embTime{}), nil}}); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

type flatIn struct {
	Extra string `json:"extra"`
}
type flatRoot struct {
	Job string `json:"job"`
	flatIn
}
type namedEmbRoot struct {
	flatIn `json:"in"`
}

func TestUncoveredStructsSkipsAFlattenedEmbeddedStruct(t *testing.T) {
	targets := []schemaTarget{{"Root", reflect.TypeOf(flatRoot{}), nil}}
	if problems := uncoveredStructs(reflect.TypeOf(flatRoot{}), targets); len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
}

func TestUncoveredStructsStillReportsANamedEmbeddedStruct(t *testing.T) {
	targets := []schemaTarget{{"Root", reflect.TypeOf(namedEmbRoot{}), nil}}
	if problems := uncoveredStructs(reflect.TypeOf(namedEmbRoot{}), targets); !hasProblem(problems, "flatIn") {
		t.Fatalf("no problem names flatIn: %v", problems)
	}
}
