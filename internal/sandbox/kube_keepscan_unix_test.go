//go:build unix

package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// scanTools is a PATH of each kind of tool a box's image has: this machine's,
// and busybox's own first.
func scanTools(t *testing.T) map[string]string {
	t.Helper()
	busybox := prereqtest.OnPath(t, "busybox", "a box's image may run its scripts under it", "install busybox, as ci.yml does")
	applets, err := exec.CommandContext(t.Context(), busybox, "--list").Output()
	if err != nil {
		t.Fatalf("listing busybox's applets: %v", err)
	}
	dir := t.TempDir()
	for applet := range strings.FieldsSeq(string(applets)) {
		if err := os.Symlink(busybox, filepath.Join(dir, applet)); err != nil {
			t.Fatal(err)
		}
	}
	return map[string]string{"this machine's tools": os.Getenv("PATH"),
		"busybox's": dir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// THE KEEP SCAN COVERS EVERY FILE OF THE HOME WHATEVER THEIR NUMBER, AND FAILS
// WHERE IT CANNOT, with each kind of tool a box has: more files than one command
// may name are all read and counted, and a batch that does not run, of any of its
// passes, fails it.
//
// Mutations, each red: go on past the failure of the names' pass, the contents' or
// the count's.
func TestTheKeepScanCoversEveryFileOfTheHomeOrFails(t *testing.T) {
	t.Parallel()
	const word, every = "a-word-of-its-own", 10
	script, values := kubeKeepScan([]string{word})
	// The sweep before it ends processes, so the scan alone is run.
	from := "H=" + shellword.Quote(DefaultHome) + "; P=" + shellword.Quote(KubeBoxStateDir+"/keep-scan") + "\n"
	_, scan, ok := strings.Cut(script, from)
	if !ok {
		t.Fatalf("the premise: the scan no longer begins with %q", from)
	}
	for tools, search := range scanTools(t) {
		for name, tc := range map[string]struct {
			files   int
			refused string // the words of the batches that do not run
		}{
			"more files than a command names":        {files: 1500},
			"a batch of names that does not run":     {files: every, refused: "-L"},
			"a batch of contents that does not run":  {files: every, refused: "held -F"},
			"a batch of the count that does not run": {files: every, refused: "ls -ln"},
		} {
			t.Run(tools+"/"+name, func(t *testing.T) {
				t.Parallel()
				home, state, xargs := t.TempDir(), t.TempDir(), ""
				if tc.refused != "" {
					// A shell function: a busybox built to prefer its own tools runs
					// them whatever PATH says.
					xargs = `xargs() { case " $* " in *" ` + tc.refused + ` "*) cat > /dev/null; return 126;; esac; command xargs "$@"; }` + "\n"
				}
				for i := range tc.files {
					text := "text\n"
					if i%every == 0 {
						text = word + "\n"
					}
					at := filepath.Join(home, fmt.Sprintf("%s %d", strings.Repeat("n", 100), i))
					if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				// The least stack bounds a command to 128 KiB. uutils' wc needs more
				// for itself, and is handed no file's name.
				const wc = `wc() { (ulimit -S -s "$(ulimit -H -s)"; command wc "$@"); }` + "\n"
				cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "ulimit -S -s 512; exec /bin/sh -c \"$1\"", "sh", //nolint:gosec // the scan's own script
					xargs+wc+"H="+shellword.Quote(home)+"; P="+shellword.Quote(filepath.Join(state, "scan"))+"\n"+scan)
				cmd.Env, cmd.Stdin = append(os.Environ(), "PATH="+search), strings.NewReader(values)
				out, err := cmd.Output()
				if tc.refused != "" {
					if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) {
						t.Fatalf("a scan none of whose %s ran answered %q (%v), want it failed", tc.refused, out, err)
					}
					return
				}
				if err != nil {
					said := (*exec.ExitError)(nil)
					_ = errors.As(err, &said)
					t.Fatalf("the scan failed: %v: %s", err, cmp.Or(said, &exec.ExitError{}).Stderr)
				}
				removed, bytes, err := kubeScanSaid(string(out))
				left, readErr := os.ReadDir(home)
				if err != nil || readErr != nil {
					t.Fatal(err, readErr)
				}
				gone := tc.files / every
				if want := int64((tc.files - gone) * len("text\n")); len(removed) != gone || len(left) != tc.files-gone || bytes != want {
					t.Errorf("the scan removed %d files and left %d of %d bytes, want %d, %d and %d", len(removed), len(left),
						bytes, gone, tc.files-gone, want)
				}
			})
		}
	}
}

// EACH NAME IS JUDGED ALONE WHERE THE LOOK AT ITS BATCH FAILS, with each kind of
// tool a box has: the grep that looks at all of them, or one name's way into it.
// The scan still passes, and removes the file whose name holds a value.
//
// Mutation: read a grep that fails as finding nothing, or go on past a name that was
// not handed over, and a case goes red.
func TestTheKeepScanJudgesEachNameWhereItsLookAtABatchFails(t *testing.T) {
	t.Parallel()
	const word = "a-word-of-its-own"
	script, values := kubeKeepScan([]string{word})
	// The sweep before it ends processes, so the scan alone is run.
	from := "H=" + shellword.Quote(DefaultHome) + "; P=" + shellword.Quote(KubeBoxStateDir+"/keep-scan") + "\n"
	_, scan, ok := strings.Cut(script, from)
	const names = "shift 3\nholds() {"
	if !ok || strings.Count(scan, names) != 1 {
		t.Fatalf("the premise: the scan no longer begins with %q, or its names' pass with %q", from, names)
	}
	for tools, search := range scanTools(t) {
		// Each fails once: the first call is the batch's.
		for name, stub := range map[string]string{
			"its grep":             `grep() { [ -e "$P.once" ] && { command grep "$@"; return; }; : > "$P.once"; cat > /dev/null; return 2; }`,
			"a name's way into it": `printf() { [ -e "$P.once" ] && { command printf "$@"; return; }; : > "$P.once"; return 1; }`,
		} {
			t.Run(tools+"/"+name, func(t *testing.T) {
				t.Parallel()
				home, state := t.TempDir(), t.TempDir()
				// Its directory's name follows it in the batch, and gets there.
				dir := filepath.Join(home, "dir")
				if err := errors.Join(os.Mkdir(dir, 0o700), os.WriteFile(filepath.Join(dir, word), nil, 0o600)); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", //nolint:gosec // the scan's own script
					"H="+shellword.Quote(home)+"; P="+shellword.Quote(filepath.Join(state, "scan"))+"\n"+
						strings.Replace(scan, names, "shift 3\n"+stub+"\nholds() {", 1))
				cmd.Env, cmd.Stdin = append(os.Environ(), "PATH="+search), strings.NewReader(values)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("the scan failed: %v: %s", err, out)
				}
				if _, err := os.Stat(filepath.Join(state, "scan.once")); err != nil {
					t.Fatalf("the premise: the look at the batch did not fail: %v", err)
				}
				if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
					t.Errorf("the scan left %v (%v), want the file named by a value removed: %s", left, err, out)
				}
			})
		}
	}
}

// THE KEEP SCAN FAILS WHERE IT CANNOT DO ITS WORK, with each kind of tool a box
// has and wherever in a batch that is.
//
// It says which directory, in its own words: a tool's would name the file, whose
// name may hold a value.
//
// Mutations, each red: go on past a step that failed; go on past a name or a link
// that could not be read; say nothing; let rm say it.
func TestTheKeepScanFailsWhereItCannotDoItsWork(t *testing.T) {
	t.Parallel()
	const word = "a-word-of-its-own"
	script, values := kubeKeepScan([]string{word})
	// The sweep before it ends processes, so the scan alone is run.
	from := "H=" + shellword.Quote(DefaultHome) + "; P=" + shellword.Quote(KubeBoxStateDir+"/keep-scan") + "\n"
	_, scan, ok := strings.Cut(script, from)
	if !ok {
		t.Fatalf("the premise: the scan no longer begins with %q", from)
	}
	for tools, search := range scanTools(t) {
		leads := func(dir string) error { return os.Symlink("elsewhere", filepath.Join(dir, "a")) }
		for name, tc := range map[string]struct {
			plant  func(dir string) error
			mode   fs.FileMode // of the directory planted in, 0o500 where none is named
			before string      // run in the scan's shell before it
			passes bool
		}{
			"by its name": {plant: func(dir string) error { return os.WriteFile(filepath.Join(dir, word), nil, 0o600) }},
			"by what it holds": {plant: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "a"), []byte(word), 0o600)
			}},
			"by where it leads":      {plant: func(dir string) error { return os.Symlink(word, filepath.Join(dir, "a")) }},
			"nothing to remove":      {plant: func(dir string) error { return os.WriteFile(filepath.Join(dir, "a"), nil, 0o600) }, passes: true},
			"a link it cannot reach": {plant: leads, mode: 0o400},
			"no list to search for":  {plant: leads, before: `find() { rm -f "$P" "$C"; command find "$@"; }` + "\n"},
			"no patterns for a name that holds a core": {plant: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "a word"), nil, 0o600)
			}, before: `find() { rm -f "$P"; command find "$@"; }` + "\n"},
		} {
			t.Run(tools+"/"+name, func(t *testing.T) {
				t.Parallel()
				home, state := t.TempDir(), t.TempDir()
				// Its own directory follows it in the batch: find lists that last.
				dir := filepath.Join(home, "read-only")
				if err := errors.Join(os.Mkdir(dir, 0o700), tc.plant(dir), setDirMode(dir, cmp.Or(tc.mode, 0o500))); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = setDirMode(dir, 0o700) })
				cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", //nolint:gosec // the scan's own script
					"H="+shellword.Quote(home)+"; P="+shellword.Quote(filepath.Join(state, "scan"))+"\n"+tc.before+scan)
				cmd.Env, cmd.Stdin = append(os.Environ(), "PATH="+search), strings.NewReader(values)
				out, err := cmd.Output()
				exit := (*exec.ExitError)(nil)
				if failed := errors.As(err, &exit); failed == tc.passes || (err != nil && !failed) {
					t.Errorf("the scan answered %q (%v)", out, err)
				}
				if failed := exit != nil; failed && (!strings.Contains(string(exit.Stderr), "read-only") ||
					strings.Contains(string(exit.Stderr), word)) {
					t.Errorf("the scan said %q, want the directory named and no value", exit.Stderr)
				}
			})
		}
	}
}
