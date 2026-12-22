package homecache

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A KEPT BOX'S HOME IS SCRUBBED BY THE PUBLISH'S OWN SCAN: every path whose
// contents (across a chunk boundary too), name or link target hold a value is
// removed and said without the value; what holds none stays and is counted; a
// value too short to tell from ordinary text removes nothing. A value in a
// document a tool wrote is found as its encoder escaped it. Mutation: skip the
// name check, the link check or the chunk overlap, count the overlap by a value's
// own length, or look for a value as it is alone, and a path holding the value
// stays.
func TestAScrubRemovesEveryPathHoldingAValue(t *testing.T) {
	t.Parallel()
	const secret = "ghs_0123456789abcdefSECRET"
	// Spelled far longer than any of the values is.
	escaped := "pass" + strings.Repeat("&", 40) + "word/0123"
	home := t.TempDir()
	files := map[string]string{
		".npmrc":                   "//registry/:_authToken=" + secret + "\n",
		"bin/tool":                 strings.Repeat("a", scanChunk-5) + secret + "b",
		".config/" + secret + "/x": "x",
		"cache/answer.json":        strings.Repeat("a", scanChunk-200) + `pass` + strings.Repeat(`\u0026`, 40) + `word\/0123`,
		"repo/main.go":             "package main // listens on 5432\n",
	}
	for rel, body := range files {
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/tmp/"+secret, filepath.Join(home, "token")); err != nil {
		t.Fatal(err)
	}
	// A directory the box left unwritable is opened for the removal in it.
	if err := os.Chmod(filepath.Join(home, "bin"), 0o500); err != nil {
		t.Fatal(err)
	}
	removed, kept, err := Scrub(home, []string{secret, escaped, "5432"})
	if err != nil {
		t.Fatalf("Scrub: %v", err)
	}
	slices.Sort(removed)
	want := []string{".config/(a name in it)", ".npmrc", "bin/tool", "cache/answer.json", "token"}
	if !slices.Equal(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	if strings.Contains(strings.Join(removed, " "), secret) {
		t.Errorf("the removed paths say the value: %v", removed)
	}
	for _, rel := range []string{".npmrc", "bin/tool", "cache/answer.json", "token", ".config/" + secret} {
		if _, err := os.Lstat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Errorf("%s is still in the home: %v", rel, err)
		}
	}
	if clean := len(files["repo/main.go"]); kept != int64(clean) {
		t.Errorf("kept %d bytes, want the clean file's %d", kept, clean)
	}
	if info, err := os.Stat(filepath.Join(home, "bin")); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the unwritable directory's mode after the scrub: %v, %v", info, err)
	}
}
