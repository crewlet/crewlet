package statelogtest

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// KeyRoster is where a domain lists the keys its records may hold that need no
// row of its field table, one per line, sorted.
const KeyRoster = "testdata/record_keys.txt"

// recordKey is one key a record may hold: where it stands, and what declares it.
type recordKey struct {
	// name is what the roster lists: "tracker.TaskPatch.title", the type that
	// declares the key and the key, so a type reached by twenty paths is
	// listed once; or "op begin" and "kind task", a value of the envelope's.
	name string
	op   string
	path []string

	// equals is the value of an op or a kind, empty for a key.
	equals string
}

// Keys holds every key the candidate's records may hold to a row of its field
// table or a line of roster, the domain's own list of those that need none.
//
// [Stamping] walks the table, so it cannot see the field that has no row: an
// older build applies that record without it, and its rows differ from then on,
// with every other case green. A key is judged at each PATH it is reached by,
// since a field added to a type that stands in three places needs three rows;
// it is listed by its TYPE, since what the base format held it held in all.
//
// ops and kinds are every op and kind the domain declares. A new one is held to
// the same choice: an older build with no applier for it stops at the record
// where the row's name would have had it retained.
func Keys(c Candidate, ops, kinds, roster []string) []error {
	name := c.Domain.Name()
	if c.Record == nil {
		return []error{fmt.Errorf("%s states no Record, so nothing says which keys its records hold", name)}
	}
	keys, out := recordKeys(c, ops, kinds)
	fields := c.Domain.RecordFields()
	places := map[string][]recordKey{}
	for _, key := range keys {
		places[key.name] = append(places[key.name], key)
	}
	for _, listed := range slices.Sorted(maps.Keys(places)) {
		bare := slices.DeleteFunc(slices.Clone(places[listed]), func(k recordKey) bool {
			return slices.ContainsFunc(fields, k.rowOf)
		})
		switch inRoster := slices.Contains(roster, listed); {
		case len(bare) > 0 && !inRoster:
			out = append(out, fmt.Errorf("%s: a record may hold %q (%s) and nothing says whether an older build "+
				"may apply it without: give it a row in the domain's RecordFields. List it in %s only "+
				"where no record holds it but beside a field that has a row, as a new object's own keys",
				name, listed, bare[0], KeyRoster))
		case len(bare) == 0 && inRoster:
			out = append(out, fmt.Errorf("%s: %s lists %q as needing no row and the field table has one "+
				"wherever it stands: take the line out", name, KeyRoster, listed))
		}
	}
	for _, listed := range roster {
		if places[listed] == nil {
			out = append(out, fmt.Errorf("%s: %s lists %q, which no record of this build holds: take the "+
				"line out", name, KeyRoster, listed))
		}
	}
	if !slices.IsSorted(roster) || len(slices.Compact(slices.Clone(roster))) != len(roster) {
		out = append(out, fmt.Errorf("%s: %s is not sorted, each line once", name, KeyRoster))
	}
	return out
}

// rowOf reports whether a row of the table names the key where it stands. A
// retired row states no path, so it names none.
func (k recordKey) rowOf(row statelog.VersionedField) bool {
	return row.Equals == k.equals && (row.Op == "" || row.Op == k.op || k.equals != "") &&
		slices.Equal(row.Path, k.path)
}

func (k recordKey) String() string {
	at := "at " + strings.Join(k.path, ".")
	if k.op != "" && k.equals == "" {
		at += " of " + strconv.Quote(k.op)
	}
	return at
}

// recordKeys is every key the candidate's records may hold, with an error for
// each op it has no payload for on any kind.
func recordKeys(c Candidate, ops, kinds []string) ([]recordKey, []error) {
	var keys []recordKey
	record := reflect.TypeOf(c.Record)
	walkKeys(record, "", nil, nil, &keys)
	opPath, _ := opOf(record)
	for _, op := range ops {
		keys = append(keys, recordKey{name: "op " + op, op: op, path: opPath, equals: op})
	}
	kindPath, _ := kindOf(record)
	for _, kind := range kinds {
		keys = append(keys, recordKey{name: "kind " + kind, path: kindPath, equals: kind})
	}
	if c.Payload == nil {
		return keys, nil
	}
	var out []error
	for _, op := range ops {
		var found bool
		for _, kind := range kinds {
			payload, err := c.Payload(kind, op)
			if err != nil {
				continue
			}
			found = true
			if payload != nil {
				walkKeys(reflect.TypeOf(payload), op, []string{"mutation"}, nil, &keys)
			}
		}
		if !found {
			out = append(out, fmt.Errorf("%s declares the op %q and the candidate's Payload has none for it "+
				"on any kind, so nothing holds what its records carry", c.Domain.Name(), op))
		}
	}
	return keys, out
}

// module is the import path every type of this repository's starts with. A type
// from elsewhere (an instant, an id) is one value, whatever it is made of.
const module = "github.com/crewlet/crewlet/"

// walkKeys adds every key a value of type rt declares, op's records holding it
// at path. Read off the type, so an omitted key counts; a type that encodes
// itself is walked by its fields all the same, since one added to it is new on
// the wire however it is spelled. within is the types being walked, so one that
// holds itself is walked once.
func walkKeys(rt reflect.Type, op string, path []string, within []reflect.Type, keys *[]recordKey) {
	for {
		switch rt.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			rt = rt.Elem()
			continue
		case reflect.Map:
			rt, path = rt.Elem(), append(slices.Clone(path), "*")
			continue
		}
		break
	}
	if rt.Kind() != reflect.Struct || rt.Name() != "" && !strings.HasPrefix(rt.PkgPath(), module) ||
		slices.Contains(within, rt) {

		return
	}
	within = append(slices.Clone(within), rt)
	for field := range fieldsOf(rt) {
		at := append(slices.Clone(path), field.key)
		*keys = append(*keys, recordKey{name: field.in + "." + field.key, op: op, path: at})
		walkKeys(field.of, op, at, within, keys)
	}
}

// declaredField is one key of a struct: the type that declares it and its own.
type declaredField struct {
	in, key string
	of      reflect.Type
}

// fieldsOf is every key rt's encoding holds of its own, an embedded struct's
// inlined where the encoder inlines it.
func fieldsOf(rt reflect.Type) func(yield func(declaredField) bool) {
	return func(yield func(declaredField) bool) {
		for i := range rt.NumField() {
			field := rt.Field(i)
			tagged, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			of := field.Type
			if of.Kind() == reflect.Pointer {
				of = of.Elem()
			}
			switch {
			case tagged == "-":
			case field.Anonymous && tagged == "" && of.Kind() == reflect.Struct:
				for inner := range fieldsOf(of) {
					if !yield(inner) {
						return
					}
				}
			case field.IsExported():
				in := "struct"
				if rt.Name() != "" {
					in = rt.String()
				}
				if !yield(declaredField{in: in, key: cmp.Or(tagged, field.Name), of: field.Type}) {
					return
				}
			}
		}
	}
}

// opOf is where the record states its op, and the type it does so with, nil for
// a record that has none.
func opOf(record reflect.Type) ([]string, reflect.Type) {
	for field := range fieldsOf(record) {
		if field.key == "op" {
			return []string{"op"}, field.of
		}
	}
	return nil, nil
}

// kindOf is where the record states its subject's kind, by the names the domains
// spell it with, and the type it does so with.
func kindOf(record reflect.Type) ([]string, reflect.Type) {
	for field := range fieldsOf(record) {
		if field.key != "subject" || field.of.Kind() != reflect.Struct {
			continue
		}
		for inner := range fieldsOf(field.of) {
			if inner.key == "k" || inner.key == "kind" || inner.key == "source" {
				return []string{"subject", inner.key}, inner.of
			}
		}
	}
	return nil, nil
}

// runKeys holds the domain in the package under test to [Keys].
func runKeys(t *testing.T, new Factory) {
	t.Helper()
	t.Run("every key a record may hold has a row or needs none", func(t *testing.T) {
		c := new(t)
		if c.Record == nil {
			t.Fatalf("%s states no Record, so nothing says which keys its records hold", c.Domain.Name())
		}
		_, op := opOf(reflect.TypeOf(c.Record))
		_, kind := kindOf(reflect.TypeOf(c.Record))
		for _, err := range Keys(c, declaredValues(t, op), declaredValues(t, kind), readRoster(t)) {
			t.Error(err)
		}
	})
}

// readRoster is the domain's [KeyRoster], a line that starts with # aside.
func readRoster(t *testing.T) []string {
	t.Helper()
	body, err := os.ReadFile(KeyRoster)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.Lines(string(body)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// declaredValues is every constant of type rt the package under test declares,
// read from its source, so one nobody registered is among them. A type of
// another package's, or no named one, declares none.
func declaredValues(t *testing.T, rt reflect.Type) []string {
	t.Helper()
	if rt == nil || rt.Kind() != reflect.String || !strings.HasPrefix(rt.PkgPath(), module) {
		return nil
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			block, ok := decl.(*ast.GenDecl)
			if !ok || block.Tok != token.CONST {
				continue
			}
			for _, spec := range block.Specs {
				out = append(out, valuesOf(t, spec.(*ast.ValueSpec), rt.Name())...)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// valuesOf is what a constant declaration of type named gives its names: a
// literal, or the framework's own [statelog.TrimmedKind].
func valuesOf(t *testing.T, spec *ast.ValueSpec, named string) []string {
	t.Helper()
	if typed, ok := spec.Type.(*ast.Ident); !ok || typed.Name != named {
		return nil
	}
	var out []string
	for i, value := range spec.Values {
		switch value := value.(type) {
		case *ast.BasicLit:
			text, err := strconv.Unquote(value.Value)
			if err != nil {
				t.Fatalf("%s: %v", spec.Names[i].Name, err)
			}
			out = append(out, text)
			continue
		case *ast.SelectorExpr:
			if value.Sel.Name == "TrimmedKind" {
				out = append(out, statelog.TrimmedKind)
				continue
			}
		}
		t.Fatalf("the suite cannot read the value of %s: declare it as a literal", spec.Names[i].Name)
	}
	return out
}
