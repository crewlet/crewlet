package api_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD DECLARES EXACTLY THE HEALTH THE ENGINE REPORTS.
//
// `EngineHealth` (`contract/health.ts`) is the dashboard's type for
// [api.Health], with `HealthAlarms`, `HealthObjects`, `HealthIssuerChecks`, `ConfigAttempt`, `EngineFailed`
// and `EngineStopped` for the nested structs. BOTH WAYS: every JSON tag is a member
// of the interface and every member is a tag. A field the engine OMITS when
// empty is optional in the interface: a required member the wire can leave out
// promises a missing value. Read off the struct by reflection, so a new field
// is covered when it compiles.
func TestTheDashboardDeclaresExactlyTheHealthTheEngineReports(t *testing.T) {
	t.Parallel()
	// The envelope, and the one struct it nests that the contract declares
	// itself. `seeded_from` is eventfan's Coverage, held by that package's
	// own gate against contract/coverage.ts.
	for _, pair := range []struct {
		declaration string
		typ         reflect.Type
		floor       int
	}{
		{"EngineHealth", reflect.TypeFor[api.Health](), 10},
		{"HealthAlarms", reflect.TypeFor[api.HealthAlarms](), 2},
		{"HealthObjects", reflect.TypeFor[api.HealthObjects](), 1},
		{"HealthIssuerChecks", reflect.TypeFor[api.HealthIssuerChecks](), 4},
		{"ConfigAttempt", reflect.TypeFor[api.ConfigAttempt](), 3},
		{"EngineFailed", reflect.TypeFor[api.EngineFailed](), 3},
		{"EngineStopped", reflect.TypeFor[api.EngineStopped](), 1},
	} {
		t.Run(pair.declaration, func(t *testing.T) {
			t.Parallel()
			heldBothWays(t, pair.declaration, pair.typ, pair.floor)
		})
	}
}

// wireFields is typ's fields as encoding/json sends them: an untagged embedded struct is no key, its own fields are.
// Not [reflect.VisibleFields], which goes by Go's names: a type embedded there hides a field of its own of that name.
func wireFields(typ reflect.Type) []reflect.StructField {
	var out []reflect.StructField
	for field := range typ.Fields() {
		if field.Anonymous && field.Tag.Get("json") == "" {
			out = append(out, wireFields(field.Type)...)
			continue
		}
		out = append(out, field)
	}
	return out
}

// heldBothWays compares one Go struct's JSON tags with one declaration's
// members, in both directions, with a floor so a gate that read nothing off
// either side cannot pass as agreement.
func heldBothWays(t *testing.T, declaration string, typ reflect.Type, floor int) {
	t.Helper()
	members, err := clientsource.Interface(clientsource.Tree(t), declaration)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{} // member → optional
	for _, m := range members {
		declared[m.Name] = m.Optional
	}

	sent := map[string]bool{} // tag → omitted when empty
	for _, field := range wireFields(typ) {
		name, opts, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" || !field.IsExported() {
			continue
		}
		if name == "" {
			t.Fatalf("%s.%s has no json name, so the wire key is the Go "+
				"field name and nothing on the client can be held to it", typ, field.Name)
		}
		sent[name] = slices.ContainsFunc(strings.Split(opts, ","), func(opt string) bool {
			return opt == "omitempty" || opt == "omitzero"
		})
	}
	// A FLOOR, not a count: a gate that read nothing off either side must
	// not pass as agreement.
	if len(sent) < floor || len(declared) < floor {
		t.Fatalf("read %d field(s) off %s and %d member(s) off %s, "+
			"so this gate compares less than the envelope carries",
			len(sent), typ, len(declared), declaration)
	}

	for name, omitted := range sent {
		optional, ok := declared[name]
		switch {
		case !ok:
			t.Errorf("%s sends %q and %s does not declare it, so no "+
				"screen can read it — add it to contract/health.ts", typ, name, declaration)
		case omitted && !optional:
			t.Errorf("%s omits %q when it is empty and %s declares "+
				"it REQUIRED — make it optional, or every screen reading it reads "+
				"undefined as a value", typ, name, declaration)
		}
	}
	for name := range declared {
		if _, ok := sent[name]; !ok {
			t.Errorf("%s declares %q and %s never sends it — a "+
				"renamed or removed field leaves exactly this behind", declaration, name, typ)
		}
	}
}
