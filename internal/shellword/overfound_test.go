package shellword_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// boxShells is each shell a box may run its commands under with this machine's
// tools, and busybox's with its own first on PATH, as an Alpine box has them.
func boxShells(t *testing.T) map[string][]string {
	t.Helper()
	shells := map[string][]string{}
	for _, name := range []string{"dash", "bash", "mksh", "busybox"} {
		shells[name] = []string{prereqtest.OnPath(t, name, "a box's image may run its scripts under it",
			"install "+name+", as ci.yml does")}
	}
	busybox := shells["busybox"][0]
	shells["busybox"] = []string{busybox, "sh"}
	applets, err := exec.CommandContext(t.Context(), busybox, "--list").Output()
	if err != nil {
		t.Fatalf("listing busybox's applets: %v", err)
	}
	tools := t.TempDir()
	for applet := range strings.FieldsSeq(string(applets)) {
		if err := os.Symlink(busybox, filepath.Join(tools, applet)); err != nil {
			t.Fatal(err)
		}
	}
	shells["busybox with its own tools"] = []string{"env", "PATH=" + tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		busybox, "sh"}
	return shells
}

// A RUN OVER EVERY FOUND FILE SUCCEEDS ONLY WHERE IT WAS HANDED EVERY ONE,
// under every shell and tool a box may have: more files than one command may
// name are all handed over (the stack's limit sets how many that is, so at its
// least a few thousand are more), and a find that failed, a batch that failed, a
// path longer than a batch and a box with no xargs each fail it.
//
// Mutations, each red: find's own `-exec … {} +`; read one status and not the
// other; run where nothing was found; drop the outer braces.
func TestARunOverEveryFoundFileFailsWhereItMissedOne(t *testing.T) {
	t.Parallel()
	const files = 5000
	dir := t.TempDir()
	for _, sub := range []string{"many", "none", "one"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for i := range files {
		name := filepath.Join(dir, "many", fmt.Sprintf("a file with a name of some length %d", i))
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "one", "a\nb"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const each = `sh -c 'for f; do printf "%s;" "$f"; done' sh`
	found := func(in string) string { return "find " + in + " -type f -print0" }
	for name, argv := range boxShells(t) {
		for _, tc := range []struct {
			what, command, want string
			handed              int
			fails               bool
		}{
			{what: "more files than a command names", command: shellword.OverFound(found("many"), each), handed: files},
			{what: "a name with a newline", command: shellword.OverFound(found("one"), each), want: "one/a\nb;", handed: 1},
			{what: "its output sent elsewhere", command: shellword.OverFound(found("one"), each) + " > /dev/null"},
			{what: "no file", command: shellword.OverFound(found("none"), "echo ran")},
			{what: "a find that failed", command: shellword.OverFound(found("one gone"), each), want: "one/a\nb;", handed: 1, fails: true},
			{what: "a batch that failed", command: shellword.OverFound(found("one"), "sh -c 'exit 3' sh"), fails: true},
			{what: "a path longer than a batch", command: shellword.OverFound(`head -c 70000 /dev/zero | tr '\000' a`, each), fails: true},
			{what: "a count of every file", command: shellword.OverFoundInto(found("many"), each, "tr -dc ';'"), handed: files},
			{what: "a count of a batch that failed", command: shellword.OverFoundInto(found("one"), "sh -c 'exit 3' sh", "cat"), fails: true},
			{what: "a count that failed", command: shellword.OverFoundInto(found("one"), each, "false"), fails: true},
			{what: "a count with a find that failed", command: shellword.OverFoundInto(found("gone"), each, "cat"), fails: true},
			{what: "a box with no xargs", command: "xargs() { return 127; }; " + shellword.OverFound(found("one"), each), fails: true},
		} {
			t.Run(name+"/"+tc.what, func(t *testing.T) {
				t.Parallel()
				cmd := exec.CommandContext(t.Context(), "sh", append([]string{"-c", `ulimit -s 512; exec "$@"`, "sh"},
					append(argv[:len(argv):len(argv)], "-c", tc.command)...)...)
				cmd.Dir = dir
				out, err := cmd.Output()
				if failed := err != nil; failed != tc.fails {
					t.Errorf("it failed: %v (%v), want %v", failed, err, tc.fails)
				}
				if n := strings.Count(string(out), ";"); n != tc.handed || (tc.want != "" || n == 0) && string(out) != tc.want {
					t.Errorf("it handed over %d files (%.80q), want %d (%q)", n, out, tc.handed, tc.want)
				}
			})
		}
	}
}

// NO BOX SCRIPT BATCHES ITS FILES WITH find's OWN `-exec … {} +`, in any string
// of the engine's: [shellword.OverFound] is the one way, where a batch that
// cannot run is an error, never an empty answer.
//
// Mutation: write one back.
func TestNoBoxScriptBatchesWithFind(t *testing.T) {
	t.Parallel()
	scripts := 0
	err := sourcetree.Walk(sourcetree.Root(t), func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Errorf("%s: %s: %v", name, lit.Value, err)
			}
			if strings.Contains(text, "find ") {
				scripts++
			}
			if finds.MatchString(text) {
				t.Errorf("%s: a script hands files over with find's own `-exec … {} +`: use shellword.OverFound", name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scripts < 20 {
		t.Errorf("%d strings hold a find, so the sweep reads too little", scripts)
	}
}

// finds is the end of find's batched -exec, as a string of the engine's holds it.
var finds = regexp.MustCompile(`\{\} *\\?\+`)
