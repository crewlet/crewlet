package executor

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path"
	"regexp"
	"testing"
	"testing/fstest"
)

// relativeImport is an ES module's load of a file by a relative specifier: a
// static import or re-export (`import … from`, `export … from`, `import "…"`)
// or a dynamic `import()`.
var relativeImport = regexp.MustCompile(`(?m)(?:^(?:import|export)\s[^"'();]*?\bfrom\s*|^import\s*|\bimport\(\s*)["'](\.\.?/[^"']+)["']`)

// stagedBox is what localImportsStaged reads a box through.
type stagedBox interface {
	ReadFile(context.Context, string) ([]byte, error)
}

// importsChecker is the part of a test localImportsStaged reports through.
type importsChecker interface {
	Helper()
	Errorf(format string, args ...any)
	Context() context.Context
}

// localImportsStaged fails t unless the box holds, for each module the script
// staged at entry loads by a relative specifier (read off source, the script),
// and for each module those load in turn, that module's file of this directory
// at the path the specifier resolves to: a harness loads the script from
// there, and an import it cannot resolve loses the whole script, which no
// node-only probe shows.
func localImportsStaged(t *testing.T, box stagedBox, entry string, source []byte) {
	t.Helper()
	importsStagedFrom(t, os.DirFS("."), box, entry, source)
}

// importsStagedFrom is localImportsStaged with this directory's files read
// from local.
func importsStagedFrom(t importsChecker, local fs.FS, box stagedBox, entry string, source []byte) {
	t.Helper()
	if !walkImports(t, local, box, entry, ".", source, map[string]bool{}) {
		t.Errorf("the script at %s imports nothing by a relative specifier", entry)
	}
}

// walkImports checks each module source loads, the box's at entry and this
// directory's under dir, and walks on into each; whether source loads any.
func walkImports(t importsChecker, local fs.FS, box stagedBox, entry, dir string, source []byte, seen map[string]bool) bool {
	t.Helper()
	imports := relativeImport.FindAllSubmatch(source, -1)
	for _, m := range imports {
		spec := string(m[1])
		mine, staged := path.Join(dir, spec), path.Join(path.Dir(entry), spec)
		if seen[staged] {
			continue
		}
		seen[staged] = true
		want, err := fs.ReadFile(local, mine)
		got, gone := box.ReadFile(t.Context(), staged)
		if err != nil || gone != nil || !bytes.Equal(got, want) {
			t.Errorf("the script at %s loads %q, which the box holds at %s as %d bytes (%v), want %s (%v)",
				entry, spec, staged, len(got), gone, mine, err)
		}
		if err == nil {
			walkImports(t, local, box, staged, path.Dir(mine), want, seen)
		}
	}
	return len(imports) > 0
}

// mapBox is a box holding files, for the guard's own case.
type mapBox map[string][]byte

func (b mapBox) ReadFile(_ context.Context, name string) ([]byte, error) {
	if data, ok := b[name]; ok {
		return data, nil
	}
	return nil, fs.ErrNotExist
}

// importsHeard is a checker that keeps what it was told.
type importsHeard struct {
	*testing.T
	said []string
}

func (h *importsHeard) Errorf(format string, args ...any) { h.said = append(h.said, format) }

// THE STAGED-IMPORTS GUARD FOLLOWS EVERY RELATIVE LOAD: a re-export and a
// dynamic import are loads as an import is, and a module the script loads is
// walked for its own, so a box missing a module two loads down fails it, and
// one holding them all passes; a path that is no relative load is not read.
//
// Mutations: read static imports alone, or walk no module past the script:
// red.
func TestTheStagedImportsGuardFollowsEveryRelativeLoad(t *testing.T) {
	t.Parallel()
	script := []byte("import fs from \"node:fs\"\nimport { e } from \"./e.mjs\"\nexport { a } from \"./lib/a.mjs\"\nconst b = await import(\"./b.mjs\")\nexport const c = \"./c.mjs\"\n")
	local := fstest.MapFS{
		"lib/a.mjs": {Data: []byte("import { d } from \"../d.mjs\"\nexport const a = d\n")},
		"b.mjs":     {Data: []byte("export const b = 1\n")},
		"d.mjs":     {Data: []byte("export const d = 1\n")},
		"e.mjs":     {Data: []byte("export const e = 1\n")},
	}
	whole := mapBox{"/box/lib/a.mjs": local["lib/a.mjs"].Data, "/box/b.mjs": local["b.mjs"].Data, "/box/d.mjs": local["d.mjs"].Data,
		"/box/e.mjs": local["e.mjs"].Data}
	for _, c := range []struct {
		name   string
		drop   string
		failed bool
	}{
		{"every load staged", "", false},
		{"an import unstaged", "/box/e.mjs", true},
		{"a re-export unstaged", "/box/lib/a.mjs", true},
		{"a dynamic import unstaged", "/box/b.mjs", true},
		{"a load of a load unstaged", "/box/d.mjs", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			box := mapBox{}
			for k, v := range whole {
				if k != c.drop {
					box[k] = v
				}
			}
			heard := &importsHeard{T: t}
			importsStagedFrom(heard, local, box, "/box/script.mjs", script)
			if failed := len(heard.said) > 0; failed != c.failed {
				t.Errorf("the guard said %q, want a failure %v", heard.said, c.failed)
			}
		})
	}
}
