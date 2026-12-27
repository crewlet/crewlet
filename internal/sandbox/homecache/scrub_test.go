package homecache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A KEPT BOX'S HOME IS SCRUBBED BY THE PUBLISH'S OWN SCAN: every path whose
// contents (across a chunk boundary too), name or link target hold a value is
// removed and said without the value; what holds none stays and is counted; a
// value too short to tell from ordinary text removes nothing. A value in a
// document a tool wrote is found as its encoder escaped it, and a private key by
// a line of its body, indented as another tool wrote it, where a line of any
// other value is not looked for alone. Mutation: skip the name check, the link
// check or the chunk overlap, count the overlap by a value's own length, look for
// a value as it is alone or for a key only whole, and a path holding the value
// stays; split every value, and the settings' line goes.
func TestAScrubRemovesEveryPathHoldingAValue(t *testing.T) {
	t.Parallel()
	const secret = "ghs_0123456789abcdefSECRET"
	// Spelled far longer than any of the values is.
	escaped := "pass" + strings.Repeat("&", 40) + "word/0123"
	const key = "-----BEGIN " + "EC PRIVATE KEY-----\nheadline0000\nkeyline00001\nkeyline2==\n-----END " + "EC PRIVATE KEY-----\n"
	const settings = "{\n  \"type\": \"service\",\n  \"password\": \"correct-horse\"\n}"
	home := t.TempDir()
	files := map[string]string{
		".npmrc":                   "//registry/:_authToken=" + secret + "\n",
		"bin/tool":                 strings.Repeat("a", scanChunk-5) + secret + "b",
		".config/" + secret + "/x": "x",
		"cache/answer.json":        strings.Repeat("a", scanChunk-200) + `pass` + strings.Repeat(`\u0026`, 40) + `word\/0123`,
		"deploy.yaml":              "key: |\n  headline0000\n  keyline00001\n  keyline2==\n",
		"repo/main.go":             "package main // listens on 5432\n",
		"repo/tool.json":           "{\n  \"type\": \"service\",\n  \"line\": \"headline0000\"\n}",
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
	removed, kept, err := Scrub(t.Context(), home, []string{secret, escaped, key, settings, "5432"})
	if err != nil {
		t.Fatalf("Scrub: %v", err)
	}
	slices.Sort(removed)
	want := []string{".config/(a name in it)", ".npmrc", "bin/tool", "cache/answer.json", "deploy.yaml", "token"}
	if !slices.Equal(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	if strings.Contains(strings.Join(removed, " "), secret) {
		t.Errorf("the removed paths say the value: %v", removed)
	}
	for _, rel := range []string{".npmrc", "bin/tool", "cache/answer.json", "deploy.yaml", "token", ".config/" + secret} {
		if _, err := os.Lstat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Errorf("%s is still in the home: %v", rel, err)
		}
	}
	if clean := len(files["repo/main.go"]) + len(files["repo/tool.json"]); kept != int64(clean) {
		t.Errorf("kept %d bytes, want the clean files' %d", kept, clean)
	}
	if info, err := os.Stat(filepath.Join(home, "bin")); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the unwritable directory's mode after the scrub: %v, %v", info, err)
	}
}

// homeOf is a home of files.
func homeOf(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(home, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// WHAT A SCRUB REMOVED IS SAID IN THE HOME'S ORDER, whichever file was read first, so a turn
// is told the same of the same home.
//
// Mutation: add each path as its reader finds it, and the order is the readers'.
func TestAScrubSaysWhatItRemovedInTheHomesOrder(t *testing.T) {
	t.Parallel()
	const secret = "ghs_0123456789abcdefSECRET"
	files, want := map[string]string{}, []string{}
	for i := range 64 {
		name := fmt.Sprintf("%02d", i)
		// The first are the longest to read.
		files[name], want = strings.Repeat("a", (64-i)<<10)+secret, append(want, name)
	}
	removed, _, err := Scrub(t.Context(), homeOf(t, files), []string{secret})
	if err != nil || !slices.Equal(removed, want) {
		t.Errorf("removed %v (%v), want %v", removed, err, want)
	}
}

// A READER HOLDS NOTHING OF THE FILE BEFORE: the end of one file and the start of the next are
// not a value, though the buffers are the same.
//
// Mutation: keep the window from one file to the next, and the second file is removed.
func TestAReaderTakesNoValueAcrossTwoFiles(t *testing.T) {
	t.Parallel()
	const secret = "ghs_0123456789abcdefSECRET"
	home := homeOf(t, map[string]string{"a": "x" + secret[:12], "b": secret[12:] + "x"})
	r := fileReader{known: knownOf([]string{secret})}
	for _, name := range []string{"a", "b"} {
		f := &scanned{homeFile: homeFile{rel: name}}
		if err := r.read(t.Context(), filepath.Join(home, name), f); err != nil || f.holds {
			t.Errorf("%s holds the value: %v (%v), want half of it alone to hold none", name, f.holds, err)
		}
	}
}

// A SCAN READS ONLY IN THE NODE'S PLACES, whatever other homes are read, and one its context
// ends removes nothing: while others hold every place it reads no file, and once cut its home
// is as it was.
//
// Not parallel: it holds every place. Mutations: read outside the places, or give each scan its
// own, and it finishes; remove a path as it is found, and a cut scan has taken files.
func TestAScanReadsOnlyInTheNodesPlaces(t *testing.T) {
	const secret = "ghs_0123456789abcdefSECRET"
	home := homeOf(t, map[string]string{"token": secret})
	if err := os.Symlink("/tmp/"+secret, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	for range cap(scanReads) {
		scanReads <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	removed, _, err := Scrub(ctx, home, []string{secret})
	for range cap(scanReads) {
		<-scanReads
	}
	if !errors.Is(err, context.DeadlineExceeded) || len(removed) != 0 {
		t.Errorf("a scan with every place held removed %v (%v), want it to wait for one", removed, err)
	}
	for _, name := range []string{"token", "link"} {
		if _, err := os.Lstat(filepath.Join(home, name)); err != nil {
			t.Errorf("a cut scan removed %s: %v", name, err)
		}
	}
	if removed, _, err = Scrub(t.Context(), home, []string{secret}); err != nil || len(removed) != 2 {
		t.Errorf("the same home with the places free: removed %v (%v), want both", removed, err)
	}
}
