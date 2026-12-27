package homesettings

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
)

// Whatever the agent changes, the file reads as the values meant, and one that
// is given back twice is as it was the first time.
func TestAnyChangeReadsBackAsMeant(t *testing.T) {
	keys := []string{"a", "b", "c d", "", "e.f", "é", "g\"h"}
	for seed := range uint64(4000) {
		r := rand.New(rand.NewPCG(seed, 1))
		var tree func(depth int) map[string]any
		tree = func(depth int) map[string]any {
			t := map[string]any{}
			for range r.IntN(4) {
				key := keys[r.IntN(len(keys))]
				switch n := r.IntN(6); {
				case n < 2 && depth < 3:
					t[key] = tree(depth + 1)
				case n == 2:
					t[key] = []any{fmt.Sprint(r.IntN(3)), "#"}
				case n == 3:
					t[key] = "line\n\"" + fmt.Sprint(r.IntN(3))
				default:
					t[key] = r.IntN(2) == 0
				}
			}
			return t
		}
		for _, form := range []Form{TOML, JSON, JSONC} {
			encode := encodeTOML
			if form != TOML {
				encode = encodeJSON
			}
			home, now := tree(0), tree(0)
			h, err := encode(home)
			if err != nil {
				t.Fatal(err)
			}
			n, err := encode(now)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Back(one(string(h), string(h), string(n)), Run{Form: form})
			if len(n) < len(h) && bytes.HasPrefix(h, n) {
				if !errors.Is(err, ErrCut) && !errors.Is(err, ErrEmpty) {
					t.Fatalf("seed %d, %s: a beginning of the text says %v, want that it was cut", seed, form, err)
				}
				continue // as a save cut short leaves it
			}
			if err != nil {
				t.Fatalf("seed %d, %s: %v", seed, form, err)
			}
			if values := must(t, form, string(got.Bytes)); !same(values, now) {
				t.Fatalf("seed %d, %s: home\n%s\nnow\n%s\nBack\n%s", seed, form, h, n, got.Bytes)
			}
			if edited, ok := map[Form]func([]byte, map[string]any) ([]byte, bool){TOML: editTOML, JSON: editJSON, JSONC: editJSON}[form](h, now); !ok {
				t.Fatalf("seed %d, %s: no edit placed: home\n%s\nnow\n%s", seed, form, h, n)
			} else if values, verr := form.values(edited); verr != nil || !same(values, now) {
				t.Fatalf("seed %d, %s: the edit reads otherwise (%v): home\n%s\nnow\n%s\nedited\n%s", seed, form, verr, h, n, edited)
			}
		}
	}
}
