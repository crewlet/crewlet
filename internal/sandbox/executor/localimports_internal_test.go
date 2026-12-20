package executor

import (
	"bytes"
	"context"
	"os"
	"path"
	"regexp"
	"testing"
)

// relativeImport is an ES module's import of a file by a relative specifier.
var relativeImport = regexp.MustCompile(`(?m)^import\s[^"']*["'](\.\.?/[^"']+)["']`)

// localImportsStaged fails t unless the box holds, for each module the script
// staged at entry imports by a relative specifier (read off source, the
// script), that module's file of this directory at the path the specifier
// resolves to from entry: a harness loads the script from there, and an import
// it cannot resolve loses the whole script, which no node-only probe shows.
func localImportsStaged(t *testing.T, box interface {
	ReadFile(context.Context, string) ([]byte, error)
}, entry string, source []byte) {
	t.Helper()
	imports := relativeImport.FindAllSubmatch(source, -1)
	if len(imports) == 0 {
		t.Errorf("the script at %s imports nothing by a relative specifier", entry)
	}
	for _, m := range imports {
		spec := string(m[1])
		want, err := os.ReadFile(path.Clean(spec))
		got, staged := box.ReadFile(t.Context(), path.Join(path.Dir(entry), spec))
		if err != nil || staged != nil || !bytes.Equal(got, want) {
			t.Errorf("the script at %s imports %q, which the box holds at %s as %d bytes (%v), want %s (%v)",
				entry, spec, path.Join(path.Dir(entry), spec), len(got), staged, spec, err)
		}
	}
}
