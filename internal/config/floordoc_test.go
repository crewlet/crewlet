package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE FLOOR'S DEFAULT IS STATED IN THREE PLACES AND EACH IS HELD TO IT: the
// schema's description of the field, the configuration reference, and the
// sandbox concept page, where the default is sized. Every other page names
// the key and links the sizing, so a move of the floor (ADR-0066) rewrites
// these and nothing else, and none of them can go stale.
//
// Mutation, red: move defaultExecutorMinBudgetTokens alone; or state the
// figure on another page of docs/, examples/ or skills/.
func TestTheFloorsDefaultIsStatedOnlyWhereItIsHeld(t *testing.T) {
	t.Parallel()
	floor := defaultExecutorMinBudgetTokens
	plain := strconv.Itoa(floor)

	field, ok := reflect.TypeFor[TurnEngine]().FieldByName("ExecutorMinBudgetTokens")
	if !ok {
		t.Fatal("TurnEngine has no ExecutorMinBudgetTokens field")
	}
	if desc := field.Tag.Get("desc"); !strings.Contains(desc, "(default "+plain+";") {
		t.Errorf("the schema's description of executor_min_budget_tokens does not say (default %s;): %q", plain,
			desc)
	}

	root := sourcetree.Root(t)
	held := map[string]string{
		filepath.Join("docs", "getting-started", "configuration.md"): "executor_min_budget_tokens: " + plain + " ",
		filepath.Join("docs", "concepts", "code-sandbox.md"):         "**Unset, the floor is " + plain + " tokens**",
	}
	for rel, says := range held {
		body, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), says) {
			t.Errorf("%s does not say %q: state the floor's default there", rel, says)
		}
	}

	// Every way a page writes the figure: 55000, 55 000, 55,000, 55_000.
	high, low := plain[:len(plain)-3], plain[len(plain)-3:]
	spellings := []string{plain, high + " " + low, high + "," + low, high + "_" + low}
	for _, dir := range []string{"docs", "examples", "skills"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(body)
			if says, ok := held[rel]; ok {
				text = strings.Replace(text, says, "", 1)
			}
			for _, s := range spellings {
				if strings.Contains(text, s) {
					t.Errorf("%s states the floor's default, %s: name turn_engine.executor_min_budget_tokens "+
						"and link docs/concepts/code-sandbox.md#budgets instead", rel, s)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
