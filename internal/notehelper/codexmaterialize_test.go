package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// codexCompressedFixture is [codexRolloutFixture] as Codex 0.171.0's
// local_thread_store_compression wrote it: the fixture aged 8 days in a
// CODEX_HOME, compressed at the next Codex start.
const codexCompressedFixture = "testdata/codex/0.171.0/rollout.jsonl.zst"

// codexFixtureThread is the thread [codexRolloutFixture] records.
const codexFixtureThread = "01a20695-4ebf-7ed3-874f-b28aac7c7b49"

// materialize runs codex-materialize with args, and returns its exit status
// and stderr.
func materialize(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stderr bytes.Buffer
	code, once := runOnce(context.Background(), append([]string{"-adapter", "codex-materialize"}, args...),
		func(string) string { return "" }, strings.NewReader(""), &bytes.Buffer{}, &stderr)
	if !once {
		t.Fatal("codex-materialize is not a one-shot adapter")
	}
	return code, stderr.String()
}

// compressedSessions is a sessions directory holding body as the compressed
// rollout of thread, dated where Codex dates it, its mtime at, and is the
// directory and the compressed file's path.
func compressedSessions(t *testing.T, thread string, body []byte, at time.Time) (string, string) {
	t.Helper()
	sessions := t.TempDir()
	dir := filepath.Join(sessions, "2026", "11", "21")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	z := filepath.Join(dir, "rollout-2026-11-21T18-33-59-"+thread+".jsonl.zst")
	if err := os.WriteFile(z, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(z, at, at); err != nil {
		t.Fatal(err)
	}
	return sessions, z
}

// leftovers is every file under dir whose name starts with a dot: a temporary
// file a materialize left behind.
func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), ".") && path != dir {
			out = append(out, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// A ROLLOUT A PERSON'S CODEX COMPRESSED IS WRITTEN PLAIN AS CODEX WOULD WRITE
// IT: the bytes Codex compressed, under the name less `.zst`, its mode and
// mtime kept (Codex's 7-day clock reads the mtime), the `.zst` removed and no
// temporary file left; another thread's compressed rollout is not touched.
// Read compressed, the gate's renew and every pack would read no line.
//
// Mutation: skip the decode, drop the Chtimes or the Chmod, keep the `.zst`,
// match any thread, or walk the link itself, and a check below fails.
func TestARolloutAPersonsCodexCompressedIsWrittenPlainAsCodexWouldWriteIt(t *testing.T) {
	t.Parallel()
	plain, err := os.ReadFile(codexRolloutFixture)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := os.ReadFile(codexCompressedFixture)
	if err != nil {
		t.Fatal(err)
	}
	aged := time.Now().Add(-8 * 24 * time.Hour).Truncate(time.Second)
	kept, z := compressedSessions(t, codexFixtureThread, compressed, aged)
	// A PERSON MAY KEEP THE DIRECTORY AS A LINK, which the walk enters.
	sessions := filepath.Join(t.TempDir(), "sessions")
	if err = os.Symlink(kept, sessions); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(z), "rollout-2026-11-21T18-33-59-01a20695-0000-7000-8000-000000000000.jsonl.zst")
	if err = os.WriteFile(other, compressed, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, said := materialize(t, "-sessions", sessions, "-thread", codexFixtureThread); code != exitDone {
		t.Fatalf("codex-materialize exited %d: %s", code, said)
	}
	got, err := os.ReadFile(strings.TrimSuffix(z, ".zst"))
	if err != nil {
		t.Fatalf("no plain rollout was written: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("the plain rollout is %d bytes, want the %d Codex compressed", len(got), len(plain))
	}
	info, err := os.Stat(strings.TrimSuffix(z, ".zst"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || !info.ModTime().Equal(aged) {
		t.Errorf("the plain rollout is mode %v at %v, want 0600 at %v", info.Mode().Perm(), info.ModTime(), aged)
	}
	if _, err = os.Stat(z); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the compressed rollout is left beside the plain one")
	}
	if _, err = os.Stat(other); err != nil {
		t.Errorf("another thread's compressed rollout was touched: %v", err)
	}
	if left := leftovers(t, kept); len(left) != 0 {
		t.Errorf("left behind %q", left)
	}
}

// A LINK BELOW THE SESSIONS DIRECTORY IS ENTERED BY NO WALK: a compressed
// rollout of the thread reached through a linked directory, or itself a link,
// is left as it was, no plain file beside it or the link.
//
// Mutation: enter a linked directory below the root, or take a link for a
// file, and a row fails.
func TestACodexRolloutBehindALinkBelowTheRootIsLeftAlone(t *testing.T) {
	t.Parallel()
	compressed, err := os.ReadFile(codexCompressedFixture)
	if err != nil {
		t.Fatal(err)
	}
	for name, at := range map[string]string{"a linked directory": "2026", "a linked file": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			beyond, z := compressedSessions(t, codexFixtureThread, compressed, time.Now())
			sessions := t.TempDir()
			target, link := filepath.Join(beyond, at), filepath.Join(sessions, at)
			if at == "" {
				target, link = z, filepath.Join(sessions, filepath.Base(z))
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if code, said := materialize(t, "-sessions", sessions, "-thread", codexFixtureThread); code != exitDone {
				t.Fatalf("codex-materialize exited %d: %s", code, said)
			}
			if got, err := os.ReadFile(z); err != nil || !bytes.Equal(got, compressed) {
				t.Errorf("the compressed rollout beyond the link is %d bytes (%v), want its %d", len(got), err, len(compressed))
			}
			if got, err := os.Readlink(link); err != nil || got != target {
				t.Errorf("the link leads to %q (%v), want %q", got, err, target)
			}
			for _, dir := range []string{filepath.Dir(z), sessions} {
				if plain, _ := filepath.Glob(filepath.Join(dir, "*.jsonl")); len(plain) != 0 {
					t.Errorf("a plain rollout was written: %q", plain)
				}
			}
		})
	}
}

// A PLAIN ROLLOUT BESIDE A COMPRESSED ONE WINS, the file itself or the one a
// link there leads to: Codex writes it before it removes the `.zst`, so it is
// the newer, and it is never overwritten; the stale `.zst` is removed, since a
// resume would take it over a plain copy elsewhere (measured on 0.171.0).
//
// Mutation: decode over the plain file, take a link for no file, or keep the
// `.zst`, and a row fails.
func TestAPlainCodexRolloutBesideACompressedOneWins(t *testing.T) {
	t.Parallel()
	compressed, err := os.ReadFile(codexCompressedFixture)
	if err != nil {
		t.Fatal(err)
	}
	newer := []byte(`{"type":"session_meta","payload":{"id":"` + codexFixtureThread + `"}}` + "\n")
	for name, linked := range map[string]bool{"the file": false, "a link to it": true} {
		sessions, z := compressedSessions(t, codexFixtureThread, compressed, time.Now())
		plain := strings.TrimSuffix(z, ".zst")
		file := plain
		if linked {
			file = filepath.Join(sessions, filepath.Base(plain))
			if err = os.Symlink(file, plain); err != nil {
				t.Fatal(err)
			}
		}
		if err = os.WriteFile(file, newer, 0o600); err != nil {
			t.Fatal(err)
		}
		if code, said := materialize(t, "-sessions", sessions, "-thread", codexFixtureThread); code != exitDone {
			t.Fatalf("%s: codex-materialize exited %d: %s", name, code, said)
		}
		if got, _ := os.ReadFile(plain); !bytes.Equal(got, newer) {
			t.Errorf("%s: the plain rollout became %d bytes, want the plain file kept", name, len(got))
		}
		if to, _ := os.Readlink(plain); linked && to != file {
			t.Errorf("%s: the link leads to %q, want it left leading to %s", name, to, file)
		}
		if _, err = os.Stat(z); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the stale compressed rollout is left for a resume to take", name)
		}
	}
}

// A LINK THAT LEADS NOWHERE IS NO PLAIN ROLLOUT: a run links where a person
// moved the file to the path Codex gave it, and Codex compressing it there
// leaves that link dead. The compressed rollout beside it is the session's
// only copy, so it is written plain in the link's place.
//
// Mutation: take any entry at the plain name for the rollout, or pass a link's
// refusal over, and the session is gone.
func TestACompressedCodexRolloutBesideADeadLinkIsWrittenPlain(t *testing.T) {
	t.Parallel()
	whole, err := os.ReadFile(codexRolloutFixture)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := os.ReadFile(codexCompressedFixture)
	if err != nil {
		t.Fatal(err)
	}
	sessions, z := compressedSessions(t, codexFixtureThread, compressed, time.Now())
	plain := strings.TrimSuffix(z, ".zst")
	if err = os.Symlink(filepath.Join(sessions, "nowhere", filepath.Base(plain)), plain); err != nil {
		t.Fatal(err)
	}
	if code, said := materialize(t, "-sessions", sessions, "-thread", codexFixtureThread); code != exitDone {
		t.Fatalf("codex-materialize exited %d: %s", code, said)
	}
	if got, err := os.ReadFile(plain); err != nil || !bytes.Equal(got, whole) {
		t.Errorf("the plain rollout is %d bytes (%v), want the %d Codex compressed", len(got), err, len(whole))
	}
	if info, err := os.Lstat(plain); err != nil || !info.Mode().IsRegular() {
		t.Errorf("the plain name is no file of its own: %v", err)
	}
	if _, err = os.Stat(z); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the compressed rollout is left beside the plain one")
	}
	if left := leftovers(t, sessions); len(left) != 0 {
		t.Errorf("left behind %q", left)
	}
}

// WHAT HOLDS NO ROLLOUT COSTS NO COMPRESSED ONE: where the plain name is a
// directory, an empty file, a file the box may not read (a row root, which
// reads any, has not) or a link to no file, both are left as they were, the
// helper exiting 1 and naming it.
//
// Mutation: ask only whether something is there, or whether it is a file, and
// a row loses its `.zst`.
func TestWhatHoldsNoCodexRolloutCostsNoCompressedOne(t *testing.T) {
	t.Parallel()
	compressed, err := os.ReadFile(codexCompressedFixture)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]func(string) error{
		"a directory":   func(at string) error { return os.Mkdir(at, 0o700) },
		"an empty file": func(at string) error { return os.WriteFile(at, nil, 0o600) },
		"a link to a directory": func(at string) error {
			return errors.Join(os.Mkdir(at+".d", 0o700), os.Symlink(at+".d", at))
		},
		"a link to itself": func(at string) error { return os.Symlink(at, at) },
	}
	if os.Geteuid() != 0 {
		rows["an unreadable file"] = func(at string) error { return os.WriteFile(at, []byte("{}\n"), 0) }
	}
	for name, put := range rows {
		sessions, z := compressedSessions(t, codexFixtureThread, compressed, time.Now())
		plain := strings.TrimSuffix(z, ".zst")
		if err = put(plain); err != nil {
			t.Fatal(err)
		}
		before, err := os.Lstat(plain)
		if err != nil {
			t.Fatal(err)
		}
		code, said := materialize(t, "-sessions", sessions, "-thread", codexFixtureThread)
		if code != exitError || !strings.Contains(said, plain) {
			t.Errorf("%s: codex-materialize exited %d saying %q, want %d naming %s", name, code, said, exitError, plain)
		}
		if got, err := os.ReadFile(z); err != nil || !bytes.Equal(got, compressed) {
			t.Errorf("%s: the compressed rollout did not stay as it was: %v", name, err)
		}
		if after, err := os.Lstat(plain); err != nil || !os.SameFile(before, after) {
			t.Errorf("%s: what was at the plain name did not stay: %v", name, err)
		}
		if left := leftovers(t, sessions); len(left) != 0 {
			t.Errorf("%s: left behind %q", name, left)
		}
	}
}

// WHAT TOOK THE PLAIN NAME DURING THE DECODE IS JUDGED AS WHAT WAS THERE
// BEFORE IT: a rollout stays and wins, and anything else is an error, so the
// `.zst` is not removed for it.
//
// Mutation: pass a taken name over as done, or link over what took it, and a
// row fails.
func TestWhatTookThePlainCodexNameDuringTheDecodeIsJudgedToo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		put  func(string) error
		want string // what the plain name reads after, "" where linkPlain fails
	}{
		"a rollout":     {func(at string) error { return os.WriteFile(at, []byte("newer\n"), 0o600) }, "newer\n"},
		"a dead link":   {func(at string) error { return os.Symlink(at+".gone", at) }, "decoded\n"},
		"an empty file": {func(at string) error { return os.WriteFile(at, nil, 0o600) }, ""},
		"a directory":   {func(at string) error { return os.Mkdir(at, 0o700) }, ""},
	} {
		dir := t.TempDir()
		tmp, plain := filepath.Join(dir, ".materialize-1"), filepath.Join(dir, "rollout.jsonl")
		if err := errors.Join(os.WriteFile(tmp, []byte("decoded\n"), 0o600), c.put(plain)); err != nil {
			t.Fatal(err)
		}
		if err := linkPlain(tmp, plain); (err == nil) != (c.want != "") {
			t.Errorf("%s: linking the decoded rollout in answered %v", name, err)
		}
		if got, _ := os.ReadFile(plain); string(got) != c.want {
			t.Errorf("%s: the plain name reads %q, want %q", name, got, c.want)
		}
	}
}

// A COMPRESSED ROLLOUT THAT DOES NOT DECODE IS LEFT AS IT WAS, the helper
// exiting 1 and saying which, so the gate starts a session of its own rather
// than resume one Codex cannot read; nothing half written is left under the
// plain name or beside it. A command line naming no sessions directory or a
// thread a pattern could misread, or one with -config, is refused.
//
// Mutation: publish before the decode finishes, or exit 0 on a decode error,
// and a check fails.
func TestACompressedCodexRolloutThatDoesNotDecodeIsLeftAsItWas(t *testing.T) {
	t.Parallel()
	sessions, z := compressedSessions(t, codexFixtureThread, []byte("\x28\xb5\x2f\xfdnot a frame"), time.Now())
	code, said := materialize(t, "-sessions", sessions, "-thread", codexFixtureThread)
	if code != exitError || !strings.Contains(said, z) {
		t.Errorf("codex-materialize exited %d saying %q, want %d naming %s", code, said, exitError, z)
	}
	if _, err := os.Stat(z); err != nil {
		t.Errorf("the compressed rollout was removed: %v", err)
	}
	if _, err := os.Stat(strings.TrimSuffix(z, ".zst")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a plain rollout was written from what did not decode")
	}
	if left := leftovers(t, sessions); len(left) != 0 {
		t.Errorf("left behind %q", left)
	}
	for name, args := range map[string][]string{
		"no sessions":    {"-thread", codexFixtureThread},
		"no thread":      {"-sessions", sessions},
		"a pattern":      {"-sessions", sessions, "-thread", "*"},
		"with a -config": {"-sessions", sessions, "-thread", codexFixtureThread, "-config", "x.json"},
	} {
		if code, _ := materialize(t, args...); code != exitUsage {
			t.Errorf("%s: exited %d, want %d", name, code, exitUsage)
		}
	}
}
