package tomltext_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/tomltext"
)

// A REFUSAL SAYS WHERE THE FAULT IS AND NOTHING THAT THE TEXT HOLDS: what a parser trips on is a credential whose quotes were
// forgotten as often as not.
//
// Mutations: say the library's own words; look for the fault in the error alone, not in what it wraps.
func TestAFaultIsSaidWithoutTheTextsOwnWords(t *testing.T) {
	t.Parallel()
	const secret = "sk-ant-forgotten"
	for text, says := range map[string]string{
		"a = 1\napi_key = " + secret:                         ` (line 2, at the key "api_key")`,
		"= " + secret:                                        " (line 1)",
		secret + " = " + strings.Repeat("[", 500):            " (line 1: nested more than 240 levels deep)",
		"\n\n" + strings.Repeat("a.", 500) + secret + " = 1": " (line 3: nested more than 240 levels deep)",
	} {
		var into map[string]any
		err := tomltext.Decode(text, &into)
		if err == nil {
			t.Fatalf("the premise: %.80q is read", text)
		}
		if got := tomltext.Fault(fmt.Errorf("reading it: %w", err)); got != says {
			t.Errorf("the fault of %.80q is said as %q, want %q", text, got, says)
		}
	}
	var number struct{ A int }
	if err := tomltext.Decode(`a = "`+secret+`"`, &number); err == nil || strings.Contains(tomltext.Fault(err), secret) {
		t.Errorf("a value of the wrong kind is said as %q (%v)", tomltext.Fault(err), err)
	}
}

// NO OTHER PACKAGE READS TOML BY THE LIBRARY, which would read a text of any size and depth: two megabytes of brackets end the
// process. A test may, of texts it wrote itself.
//
// Mutation: import it anywhere else.
func TestNoOtherPackageLinksTheLibrary(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	var by []string
	err := sourcetree.Walk(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return err
		}
		text, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(text), `"github.com/BurntSushi/toml`) {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(file))
		by = append(by, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"internal/tomltext"}; !slices.Equal(slices.Compact(by), want) {
		t.Errorf("the TOML library is linked by %q, want %q alone: read TOML through internal/tomltext", by, want)
	}
}
