package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
	"github.com/crewlet/crewlet/internal/sandbox/homecache"
)

// A KEPT HOME LOSES THE SAME FILES WHEREVER ITS BOX RAN: the host's scan
// ([homecache.Scrub]) and the pod's ([kubeKeepScan], under GNU's grep and
// busybox's) each remove every file holding a value as any JSON encoder writes
// it, one naming it, and one holding an indented key, and leave every other: a
// value cut short, another key's file, a document's ordinary line.
//
// Mutation: look for the values as they are in either scan (`grep -F`, or
// [redact.Pattern] answering its value), or for a key's armour, or take a value
// of no letter for one no file holds ([redact.Core]), and the two part.
func TestBothKeepScansRemoveTheSameFiles(t *testing.T) {
	t.Parallel()
	const begin, end = "-----BEGIN " + "EC PRIVATE KEY-----\n", "-----END " + "EC PRIVATE KEY-----\n"
	secrets := []string{"plain-value-0123", `p&ss<w>"rd\é/+x`, `/begins&with/one`, `"quoted"'value'`, `ends-in-one\`,
		"caf\u00e9-\U0001f511-\u2028-key", "tab\tand\x01control", "^[a].b*c$(d)|{2}?", "not\xffutf8\xfe8", "&&&&<<<<>>>>",
		begin + "headline0000\nkeyline00001\nkeyline2==\n" + end}
	files := map[string]string{}
	var want []string
	for i, secret := range secrets[:len(secrets)-1] {
		for text := range redacttest.Spellings(secret) {
			name := fmt.Sprintf("value-%d-%d", i, len(files))
			files[name], want = `{"at":"`+text+`"}`+"\n", append(want, name)
		}
		files[fmt.Sprintf("clean-%d", i)] = secret[:len(secret)-1] + "\n"
	}
	files["deploy.yaml"] = "key: |\n  headline0000\n  keyline00001\n  keyline2==\n"
	files["plain-value-0123"] = "x"
	want = append(want, "deploy.yaml", "(a name in it)")
	files["clean-key"] = begin + "anotherline0\nanotherline1\n" + end
	files["clean-words"] = "the box runs a tool\n"
	home := func(t *testing.T) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "home")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	held := func(t *testing.T, removed []string) {
		t.Helper()
		for _, name := range slices.Concat(want, removed) {
			if in, out := slices.Contains(want, name), slices.Contains(removed, name); in != out {
				t.Errorf("%s, holding %q: removed %v, want %v", name, files[name], out, in)
			}
		}
	}

	t.Run("the host's", func(t *testing.T) {
		t.Parallel()
		removed, _, err := homecache.Scrub(home(t), secrets)
		if err != nil {
			t.Fatal(err)
		}
		held(t, removed)
	})
	script, err := kubeKeepScan(secrets)
	if err != nil {
		t.Fatal(err)
	}
	// The scan alone: the sweep before it ends processes, and is held apart.
	script = strings.TrimPrefix(script, kubeSweep(sweepEnd))
	if strings.Contains(script, "/proc") {
		t.Fatal("the scan's script does not begin with the sweep")
	}
	for _, name := range []string{"grep", "busybox"} {
		grep := prereqtest.OnPath(t, name, "a box's image may run its scripts under it",
			"install "+name+", as ci.yml does")
		t.Run("the pod's under "+name, func(t *testing.T) {
			t.Parallel()
			dir, bin, state := home(t), t.TempDir(), t.TempDir()
			if err := os.Symlink(grep, filepath.Join(bin, "grep")); err != nil {
				t.Fatal(err)
			}
			script := strings.NewReplacer(KubeBoxStateDir, state, DefaultHome, dir).Replace(script)
			run := exec.CommandContext(t.Context(), "/bin/sh", "-c", script) //nolint:gosec // the scan's own script
			run.Env = append(run.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			out, err := run.Output()
			if err != nil {
				t.Fatalf("the scan: %v", err)
			}
			removed, _, err := kubeScanSaid(string(out))
			if err != nil {
				t.Fatal(err)
			}
			held(t, removed)
			if left, _ := os.ReadDir(state); len(left) != 0 {
				t.Errorf("the scan left %v in the box's state directory", left)
			}
		})
	}
}
