package selfprofile

import (
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/panics"
)

const own = panics.ModulePrefix + "internal/"

// A PLACE IN THE CODE IS CREWLET'S wherever it had a part: its functions, from the outermost to what did it, and the first
// of somebody else's that this called. Without one it is the library's that ran by itself, and Go's own where none did.
//
// Mutations: name the innermost function of all as what was called; name what called Crewlet's; keep a step for each time
// that a function calls itself; cut the outermost; take the innermost library for whose it is; read a type's own dots as
// the end of its package.
func TestAPlaceIsNamedByWhoCanChangeIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		functions []string // From the outermost, as a person reads them.
		want      Path
	}{
		"Crewlet's, in a library": {
			[]string{"golang.org/x/sync/errgroup.(*Group).Go.func1", own + "tracker.(*Applier).run", own + "store.(*Tx).Exec", "database/sql.(*Tx).ExecContext",
				"turso.tech/database/tursogo.(*conn).ExecContext"},
			Path{Functions: []string{"tracker.(*Applier).run", "store.(*Tx).Exec"}, In: "database/sql.(*Tx).ExecContext"},
		},
		"Crewlet's, by itself": {[]string{"main.main", own + "words.And"}, Path{Functions: []string{"main.main", "words.And"}}},
		"called back": {
			[]string{own + "api.(*App).ServeHTTP", "net/http.(*ServeMux).ServeHTTP", own + "api/queries.answer", "encoding/json.Marshal", "runtime.mallocgc"},
			Path{Functions: []string{"api.(*App).ServeHTTP", "api/queries.answer"}, In: "encoding/json.Marshal"},
		},
		"one that calls itself": {[]string{own + "a.walk", own + "a.walk", own + "a.walk"}, Path{Functions: []string{"a.walk"}}},
		"a long one": {
			[]string{"main.main", own + "a.b", own + "a.c", own + "a.d", own + "a.e", own + "a.f", own + "a.g", own + "a.h"},
			Path{Functions: []string{"main.main", "…", "a.d", "a.e", "a.f", "a.g", "a.h"}},
		},
		"a library's": {
			[]string{"net/http.serve", "github.com/nats-io/nats-server/v2/server.(*client).readLoop", "github.com/nats-io/nats-server/v2/server.(*client).parse",
				"golang.org/x/crypto/chacha20.xor"},
			Path{Of: "github.com/nats-io/nats-server/v2/server", Functions: []string{"(*client).readLoop", "(*client).parse"},
				In: "golang.org/x/crypto/chacha20.xor"},
		},
		"a dot in its name": {[]string{"gopkg.in/yaml%2ev3.(*Decoder).Decode"}, Path{Of: "gopkg.in/yaml.v3", Functions: []string{"(*Decoder).Decode"}}},
		"Go's":              {[]string{"net/http.(*persistConn).writeLoop", "runtime.selectgo"}, Path{Of: "net/http", Functions: []string{"(*persistConn).writeLoop"}, In: "runtime.selectgo"}},
		"the runtime's": {
			[]string{"runtime.mcall", "runtime.schedule", "internal/runtime/syscall/linux.EpollWait"},
			Path{Of: "runtime", Functions: []string{"mcall", "schedule"}, In: "internal/runtime/syscall/linux.EpollWait"},
		},
		"nobody's": {nil, Path{Of: "runtime", Functions: []string{}}},
	} {
		functions := slices.Clone(c.functions)
		slices.Reverse(functions)
		if got := pathOf(functions); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// THE PLACES THAT MATTER ARE LISTED, the most first, and what the rest took is said beside them, once for every way that
// led to one.
//
// Mutations: list them as they come; count the listed among the rest; leave out what two stacks share; list one that took
// nothing.
func TestTheMostIsListedAndTheRestIsCounted(t *testing.T) {
	t.Parallel()
	at := func(f string, value int64) sample { return sample{functions: []string{own + f}, value: value} }
	most, others := byPath([]sample{at("a.g", 3), at("a.f", 5), at("a.g", 4), at("a.h", 2), at("a.i", 1), at("a.idle", 0)}).most(2)
	if len(most) != 2 || most[0].path.Functions[0] != "a.g" || most[0].value != 7 || most[1].path.Functions[0] != "a.f" || others != 3 {
		t.Errorf("the most are %+v, and the others %d", most, others)
	}
	if most, others = byPath([]sample{at("a.f", 3), at("a.idle", 0)}).most(9); len(most) != 1 || others != 0 {
		t.Errorf("of two places of which one took something the most are %+v, and the others %d", most, others)
	}
}
