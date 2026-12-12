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
// value too short to tell from ordinary text removes nothing. Mutation: skip
// the name check, the link check or the chunk overlap, and a path holding the
// value stays.
func TestAScrubRemovesEveryPathHoldingAValue(t *testing.T) {
	t.Parallel()
	const secret = "ghs_0123456789abcdefSECRET"
	home := t.TempDir()
	files := map[string]string{
		".npmrc":                   "//registry/:_authToken=" + secret + "\n",
		"bin/tool":                 strings.Repeat("a", scanChunk-5) + secret + "b",
		".config/" + secret + "/x": "x",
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
	removed, kept, err := Scrub(home, []string{secret, "5432"})
	if err != nil {
		t.Fatalf("Scrub: %v", err)
	}
	slices.Sort(removed)
	want := []string{".config/(a name in it)", ".npmrc", "bin/tool", "token"}
	if !slices.Equal(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	if strings.Contains(strings.Join(removed, " "), secret) {
		t.Errorf("the removed paths say the value: %v", removed)
	}
	for _, rel := range []string{".npmrc", "bin/tool", "token", ".config/" + secret} {
		if _, err := os.Lstat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Errorf("%s is still in the home: %v", rel, err)
		}
	}
	if kept != int64(len(files["repo/main.go"])) {
		t.Errorf("kept %d bytes, want the clean file's %d", kept, len(files["repo/main.go"]))
	}
	if info, err := os.Stat(filepath.Join(home, "bin")); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the unwritable directory's mode after the scrub: %v, %v", info, err)
	}
}
