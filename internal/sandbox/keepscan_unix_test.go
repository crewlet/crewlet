//go:build unix

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/redact/redacttest"
	"github.com/crewlet/crewlet/internal/sandbox/homecache"
)

// A KEPT HOME LOSES THE SAME FILES WHEREVER ITS BOX RAN: the host's scan
// ([homecache.Scrub]) and the pod's ([kubeKeepScan], with each kind of tool a box
// has) each remove what holds, names or leads to a value as any JSON encoder writes
// it, after a NUL byte too, and an indented key, and leave a value cut short and
// another key's or certificate's file. THE POD ALONE REMOVES A FILE THAT SHARES A
// LINE WITH A DOCUMENT it was handed: its grep reads a line at a time.
//
// Mutations, each red: look for the values as they are in either scan; for a key's
// armour or its first line; for a value by the key in it alone, or one with a
// NUL as one line; go by the cores in a name; look first without the NULs' ends;
// read a link by ls.
func TestBothKeepScansRemoveTheSameFiles(t *testing.T) {
	t.Parallel()
	const begin, end = "-----BEGIN " + "EC PRIVATE KEY-----\n", "-----END " + "EC PRIVATE KEY-----\n"
	values := []string{"plain-value-0123", `p&ss<w>"rd\é/+x`, `/begins&with/one`, `"quoted"'value'`, `ends-in-one\`,
		"caf\u00e9-\U0001f511-\u2028-key", "tab\tand\x01control", "^[anchor].b*c$(d)|{2}?", "not\xffutf8\xfe8",
		"ks\x00\x01part-9876543210"}
	const document = "{\n  \"type\": \"service_account\",\n  \"client_id\": \"id-0123456789\"\n}\n"
	const certBegin, certEnd = "-----BEGIN CERTIFICATE-----\n", "-----END CERTIFICATE-----\n"
	secrets := slices.Concat(values, []string{document, certBegin + "certline0001\ncertline0002\n" + certEnd,
		begin + "headline0000\nkeyline00001\nkeyline2==\n" + end,
		begin + "headline0001\nkeyline00002\n" + end + "beside: a-key-0123\n"})
	files, links := map[string]string{}, map[string]string{}
	var want []string
	for i, value := range values {
		for text := range redacttest.Spellings(value) {
			name := fmt.Sprintf("value-%d-%d", i, len(files))
			files[name], want = `{"at":"`+text+`"}`+"\n", append(want, name)
		}
		files[fmt.Sprintf("after-nul-%d", i)] = "SQLite format 3\x00\x01row" + value + "\x00tail"
		want = append(want, fmt.Sprintf("after-nul-%d", i))
		files[fmt.Sprintf("clean-%d", i)] = value[:len(value)-1] + "\n"
		if utf8.ValidString(value) && !strings.Contains(value, "\x00") { // not every file system takes another
			links[fmt.Sprintf("link-%d", i)] = "to/" + value
			want = append(want, fmt.Sprintf("link-%d", i))
		}
	}
	files["deploy.yaml"] = "key: |\n  headline0000\n  keyline00001\n  keyline2==\n"
	files["document"] = document
	files["plain-value-0123"] = "x"
	files["clean-plain-value-012"] = "x"
	files["beside-a-key"] = "beside: a-key-0123\n"
	want = append(want, "deploy.yaml", "document", "(a name in it)")
	files["clean-key"] = begin + "headline0000\nanotherline1\n" + end
	files["clean-certificate"] = certBegin + "certline0003\ncertline0004\n" + certEnd
	files["clean-nul"] = "\x00plain-value-012\x003\x00\x00"
	files["clean-words"] = "the box runs a tool\n"
	links["clean-link"] = "to/plain-value-012"
	files["another-document"] = "{\n  \"type\": \"service_account\",\n  \"client_id\": \"id-of-another\"\n}\n"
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
		for name, to := range links {
			if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	held := func(t *testing.T, removed, want []string) {
		t.Helper()
		for _, name := range slices.Concat(want, removed) {
			if in, out := slices.Contains(want, name), slices.Contains(removed, name); in != out {
				t.Errorf("%s, holding %q: removed %v, want %v", name, files[name]+links[name], out, in)
			}
		}
	}

	t.Run("the host's", func(t *testing.T) {
		t.Parallel()
		removed, _, err := homecache.Scrub(t.Context(), home(t), secrets)
		if err != nil {
			t.Fatal(err)
		}
		held(t, removed, want)
	})
	for tools, search := range scanTools(t) {
		t.Run("the pod's with "+tools, func(t *testing.T) {
			t.Parallel()
			held(t, podRemoves(t, search, home(t), secrets), append(slices.Clone(want), "another-document", "beside-a-key"))
		})
	}
}

// A VALUE OF NO LETTER AND NO DIGIT IS LOOKED FOR IN EVERY FILE of a pod's home,
// since it has no core for the scan to look for first ([redact.Core]).
//
// Mutation: leave a value of no core out of the first look.
func TestAPodsScanFindsAValueOfNoLetter(t *testing.T) {
	t.Parallel()
	for tools, search := range scanTools(t) {
		dir := t.TempDir()
		for name, body := range map[string]string{"held": `{"at":"\u0026&\u003c<\\\\\u0026&\u003c<"}`, "clean": "a & b < c\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if removed := podRemoves(t, search, dir, []string{`&&<<\&&<<`, "plain-value-0123"}); !slices.Equal(removed, []string{"held"}) {
			t.Errorf("with %s it removed %v, want the one file holding the value", tools, removed)
		}
	}
}

// A POD'S SCAN TAKES MORE VALUES THAN ONE ARGUMENT HOLDS, each looked for: they
// come on its stdin, and its script stays the size it is.
//
// Mutation: write the values into the script.
func TestAPodsScanTakesMoreValuesThanAnArgumentHolds(t *testing.T) {
	t.Parallel()
	var secrets []string
	total := 0
	for i := range 1200 {
		secrets = append(secrets, fmt.Sprintf("value-%04d-%s", i, strings.Repeat("0123456789", 11)))
		total += len(secrets[i])
	}
	if total <= 128<<10 {
		t.Fatalf("the premise: %d bytes of values fit an argument", total)
	}
	for tools, search := range scanTools(t) {
		dir := t.TempDir()
		for name, body := range map[string]string{"held": secrets[len(secrets)-1], "clean": "value-9999-0123456789"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if removed := podRemoves(t, search, dir, secrets); !slices.Equal(removed, []string{"held"}) {
			t.Errorf("with %s it removed %v, want the one file holding the last value", tools, removed)
		}
	}
}

// A POD'S SCAN CALLS A FILE CLEAN ONLY WHERE IT READ IT WHOLE, alone and among
// others, with each kind of tool a box has.
//
// Mutations, each red: go by grep's status alone; read a NUL as any other byte.
func TestAPodsScanCallsAFileCleanOnlyWhereItReadItWhole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	list := at("list", "thevalue0123\n")
	clean, held := at("clean", "some text\n"), at("held", "text\n\x00\x00 thevalue0123\x00")
	const has, hasNot, unsaid = "0", "1", "2"
	for tools, search := range scanTools(t) {
		for _, by := range []string{"-F", "-E"} {
			for name, tc := range map[string]struct {
				files []string
				want  string
			}{
				"a value after a NUL": {[]string{clean, held}, has},
				"none":                {[]string{clean, clean}, hasNot},
				"an empty file":       {[]string{at("empty", "")}, hasNot},
				"a directory":         {[]string{dir}, unsaid},
				"no such file":        {[]string{filepath.Join(dir, "missing"), clean}, unsaid},
				// Linux opens it and fails the read; elsewhere there is none.
				"a read that fails": {[]string{clean, "/proc/self/mem"}, unsaid},
			} {
				cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{"-c", //nolint:gosec // the scan's own script
					kubeScanHeld + "\nheld \"$@\"; echo $?", "sh", by, list}, tc.files...)...)
				cmd.Env = append(os.Environ(), "PATH="+search)
				if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != tc.want {
					t.Errorf("%s, by %s with %s: it answers %q (%v), want %s", name, by, tools, out, err, tc.want)
				}
			}
		}
	}
}

// A POD'S SCAN FAILS ON A LIST IT CANNOT GO BY, where its home holds nothing yet
// to judge too: one with a pattern grep refuses, one cut short, and none.
//
// Mutations, each red: try the patterns on no line; count neither list as written.
func TestAPodsScanFailsOnAListItCannotGoBy(t *testing.T) {
	t.Parallel()
	for tools, search := range scanTools(t) {
		for name, list := range map[string]string{"refused": "(\ncore\n", "cut short": "pattern\n", "none": ""} {
			if out, err := podScan(t, search, t.TempDir(), []string{"plain-value-0123"}, list); err == nil {
				t.Errorf("a list %s with %s: the scan passed and said %q", name, tools, out)
			}
		}
		// Handed whole, and written short.
		secrets := []string{"plain-value-0123", "other-value-4567"}
		_, list := kubeKeepScan(secrets)
		for which, short := range map[string]string{"patterns": `command awk "$@"; r=$?; command awk "NR == 1" "$P" > "$P-1"; mv "$P-1" "$P"; return "$r"`,
			"cores": `command awk "$@" | command awk "NR == 1"`} {
			if out, err := podScan(t, search, t.TempDir(), secrets, list, `awk() { case "$2" in n=*) `+short+` ;; *) command awk "$@" ;; esac; }`+"\n"); err == nil {
				t.Errorf("%s written short with %s: the scan passed and said %q", which, tools, out)
			}
		}
	}
}

// A POD'S SCAN LOOKS OVER A BATCH OF NAMES AT ONCE, a name alone only where a
// value's core is among them: a grep a name is minutes for a home of thousands.
//
// Mutation: judge each name whatever the batch's look says.
func TestAPodsScanLooksOverItsNamesABatchAtATime(t *testing.T) {
	t.Parallel()
	const files = 200
	for tools, search := range scanTools(t) {
		dir := t.TempDir()
		for i := range files {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%d", i)), []byte("text\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		aside := t.TempDir()
		started, counted := filepath.Join(aside, "started"), filepath.Join(aside, "counted")
		if err := os.WriteFile(counted, []byte("printf x >> '"+started+"'\nexec grep \"$@\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		secrets := []string{"plain-value-0123"}
		_, list := kubeKeepScan(secrets)
		if _, err := podScan(t, search, dir, secrets, list, "", "grep -q", `sh "`+counted+`" -q`); err != nil {
			t.Fatalf("the scan with %s: %v", tools, err)
		}
		if ran, err := os.ReadFile(started); err != nil || len(ran) == 0 || len(ran) >= files/4 {
			t.Errorf("with %s it started %d greps for %d files (%v), want a few", tools, len(ran), files, err)
		}
	}
}

// podRemoves is what [kubeKeepScan]'s script removes of the home at dir for
// secrets, run here with the tools search names.
func podRemoves(t *testing.T, search, dir string, secrets []string) []string {
	t.Helper()
	_, list := kubeKeepScan(secrets)
	out, err := podScan(t, search, dir, secrets, list)
	if err != nil {
		t.Fatalf("the scan: %v", err)
	}
	removed, _, err := kubeScanSaid(out)
	if err != nil {
		t.Fatal(err)
	}
	return removed
}

// podScan is what [kubeKeepScan]'s script for secrets says of the home at dir,
// handed list on its stdin and run here with the tools search names, edited as
// edit says: what it begins with, then pairs of what is written and what for it.
func podScan(t *testing.T, search, dir string, secrets []string, list string, edit ...string) (string, error) {
	t.Helper()
	script, _ := kubeKeepScan(secrets)
	// The scan alone: the sweep before it ends processes, and is held apart.
	script = strings.TrimPrefix(script, kubeSweep(sweepEnd))
	if strings.Contains(script, "/proc") {
		t.Fatal("the scan's script does not begin with the sweep")
	}
	state := t.TempDir()
	script = strings.NewReplacer(KubeBoxStateDir, state, DefaultHome, dir).Replace(script)
	if len(edit) > 0 {
		script = edit[0] + strings.NewReplacer(edit[1:]...).Replace(script)
	}
	run := exec.CommandContext(t.Context(), "/bin/sh", "-c", script) //nolint:gosec // the scan's own script
	run.Env, run.Stdin = append(os.Environ(), "PATH="+search), strings.NewReader(list)
	out, err := run.Output()
	if left, _ := os.ReadDir(state); len(left) != 0 {
		t.Errorf("the scan left %v in the box's state directory", left)
	}
	return string(out), err
}
