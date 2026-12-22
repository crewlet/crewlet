//go:build unix

package sandbox

import (
	"errors"
	"fmt"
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
// may name are all read and counted, and a batch that does not run, of either of
// its passes, fails it.
//
// Mutations, each red: go on past the first pass's failure, or the second's.
func TestTheKeepScanCoversEveryFileOfTheHomeOrFails(t *testing.T) {
	t.Parallel()
	const word, every = "a-word-of-its-own", 10
	script, err := kubeKeepScan([]string{word})
	if err != nil {
		t.Fatal(err)
	}
	// The sweep before it ends processes, so the scan alone is run.
	from := "H=" + shellword.Quote(DefaultHome) + "; P=" + shellword.Quote(KubeBoxStateDir+"/keep-scan") + "\n"
	_, scan, ok := strings.Cut(script, from)
	if !ok {
		t.Fatalf("the premise: the scan no longer begins with %q", from)
	}
	for tools, search := range scanTools(t) {
		for name, tc := range map[string]struct {
			files   int
			refused string // a program that runs nothing
		}{
			"more files than a command names":  {files: 1500},
			"a first batch that does not run":  {files: every, refused: "sh"},
			"a second batch that does not run": {files: every, refused: "ls"},
		} {
			t.Run(tools+"/"+name, func(t *testing.T) {
				t.Parallel()
				home, state, search := t.TempDir(), t.TempDir(), search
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
				if tc.refused != "" {
					dir := t.TempDir()
					if err := os.WriteFile(filepath.Join(dir, tc.refused), []byte("#!/bin/sh\nexit 126\n"), 0o700); err != nil { //nolint:gosec // a program must be executable
						t.Fatal(err)
					}
					search = dir + string(os.PathListSeparator) + search
				}
				// The least stack bounds a command to 128 KiB.
				cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "ulimit -s 512; exec /bin/sh -c \"$1\"", "sh", //nolint:gosec // the scan's own script
					"H="+shellword.Quote(home)+"; P="+shellword.Quote(filepath.Join(state, "scan"))+"\n"+scan)
				cmd.Env = append(os.Environ(), "PATH="+search)
				out, err := cmd.Output()
				if tc.refused != "" {
					if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) {
						t.Fatalf("a scan whose %s ran nothing answered %q (%v), want it failed", tc.refused, out, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("the scan failed: %v", err)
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
