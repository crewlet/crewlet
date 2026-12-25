package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// HermesArchiveFormat is the layout a Hermes run packs its session in.
const HermesArchiveFormat = hermesArchiveFormat

// HermesFixtureTitle is the title of the captured fixtures' session.
const HermesFixtureTitle = hermesFixtureTitle

// HermesStandIn is a new directory holding a stand-in of Hermes 0.23.3's
// launcher and of the modules the run's carry script reads, the box's managed
// scope at system ([hermesLauncherStandIn]).
func HermesStandIn(t *testing.T, system string) string {
	t.Helper()
	bin := t.TempDir()
	hermesLauncherIn(t, bin, system)
	return bin
}

// HermesHomeInBox makes a Hermes home in the box at p as a run's script leaves
// it: `.hermes` in the home, the run's own path a link to it ([hermesOwnHome]),
// which a box's later launch finds there.
func HermesHomeInBox(t *testing.T, p Paths) {
	t.Helper()
	for _, dir := range []string{p.WorkDir(), p.HermesHome()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(p.HermesHome(), p.HermesRunHome()); err != nil && !errors.Is(err, fs.ErrExist) {
		t.Fatal(err)
	}
}

// HermesModules is where each release that moved them keeps the modules a run
// reads, by where the stand-in of 0.23.3's has them (read in 0.23.4, 0.23.6 and
// 1.0.8, each function's own code the same).
var HermesModules = map[string]map[string]string{
	"0.23.6": {"tools/budget_config.py": "tools/results.py", "tools/mcp_tool_config.py": "tools/mcp/config.py"},
	"1.0.0":  {"tools/budget_config.py": "tools/results.py", "tools/mcp_tool_config.py": "tools/mcp/transport.py"},
}

// HermesAt moves the modules of the stand-in in bin to where release keeps them
// ([HermesModules]). 0.23.6 has 1.0.0's module of the servers' code too, without
// that code.
func HermesAt(t *testing.T, bin, release string) {
	t.Helper()
	modules, ok := HermesModules[release]
	if !ok {
		t.Fatalf("no layout of Hermes %s", release)
	}
	for from, to := range modules {
		to = filepath.Join(bin, "py", to)
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(bin, "py", from), to); err != nil {
			t.Fatal(err)
		}
	}
	if release == "0.23.6" {
		HermesModule(t, bin, "tools/mcp/transport.py", "from tools.mcp import config as _config\n")
	}
}

// HermesModule writes src as module of the stand-in in bin.
func HermesModule(t *testing.T, bin, module, src string) {
	t.Helper()
	path := filepath.Join(bin, "py", module)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
}

// HermesRenamed renames name in module of the stand-in in bin, its own uses with
// it, as a release that renamed it would.
func HermesRenamed(t *testing.T, bin, module, name string) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(bin, "py", module))
	if err != nil || !bytes.Contains(src, []byte("def "+name+"(")) {
		t.Fatalf("%s defines no %s (%v)", module, name, err)
	}
	HermesModule(t, bin, module, strings.ReplaceAll(string(src), name, "renamed_"+name))
}

// hermesFixture is one of the captures measured on Hermes Agent release.
func hermesFixture(t *testing.T, release, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "hermes", release, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// hermesSteeredNote is the note the steered fixture's plugin steered, and
// hermesFixtureTitle the session's title, the runner's id.
const (
	hermesSteeredNote  = "NOTE-VIA-RUNNER-PLUGIN"
	hermesFixtureTitle = "11111111-0000-4000-8000-000000000001"
)

// hermesDumpWith is the steered fixture's session dump, its steered note's
// words replaced by note, framed as Hermes frames a steer.
func hermesDumpWith(t *testing.T, note string) []byte {
	t.Helper()
	var out []byte
	for l := range bytes.Lines(hermesFixture(t, "0.23.3", "session-steered.jsonl")) {
		var row map[string]any
		if err := json.Unmarshal(l, &row); err == nil && row["t"] == "messages" {
			r := row["r"].(map[string]any)
			if text, ok := r["content"].(string); ok && strings.Contains(text, hermesSteeredNote) {
				r["content"] = hermesNoteOpen + note + hermesNoteClose
				raw, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				l = append(raw, '\n')
			}
		}
		out = append(out, l...)
	}
	return out
}

// hermesTranscriptOf is archive read as a transcript.
func hermesTranscriptOf(t *testing.T, archive []byte) []TranscriptEntry {
	t.Helper()
	got, err := newTranscriptBuilder(0, TranscriptReadBounds(), TranscriptFilter{}).decode(t.Context(), Hermes{},
		bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	return got.Entries
}

// HermesWakeRead is a Hermes session handed wake by its plugin, as a steered
// message in place of the fixture's note, read back as its transcript.
func HermesWakeRead(t *testing.T, wake string) []TranscriptEntry {
	t.Helper()
	return hermesTranscriptOf(t, kimiArchive(t, map[string][]byte{hermesArchiveMember: hermesDumpWith(t, wake)}))
}

// HermesConfirmsATake holds that a note the plugin steered in this launch is
// confirmed off Hermes's own record of the session, the box's store as the
// carry script dumps it, and a take it never steered is not.
func HermesConfirmsATake(t *testing.T) {
	if !confirms(Hermes{}) || !NewHermes().ThreadTraits().Receipts {
		t.Fatal("Hermes confirms no take")
	}
	box := sandbox.NewFakeSandbox("b")
	box.Put(PathsFor(box).HermesRunStart(), hermesFixtureTitle+" 0\n")
	dump := hermesFixture(t, "0.23.3", "session-steered.jsonl")
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if !strings.Contains(cmd, "hcarry dump ") || !strings.Contains(cmd, hermesFixtureTitle) {
			return sandbox.ExecResult{Stdout: shellword.LoginAnswer("crewlet-carry none\n")}, nil
		}
		box.Put(PathsFor(box).HermesRecordRead(), string(dump))
		return sandbox.ExecResult{Stdout: shellword.LoginAnswer("crewlet-carry ok\n")}, nil
	}
	held := ItemDigest(hermesSteeredNote)
	reading := NewHermes().ReadMainThread(t.Context(), box, sandbox.MainThreadAsk{Session: hermesFixtureTitle,
		Takes: []sandbox.AskedTake{{Take: "steered", Digest: held}, {Take: "never", Digest: ItemDigest("never")}}})
	if !slices.Equal(reading.Receipts.Held, []string{"steered"}) {
		t.Fatalf("receipts = %+v, want the steered note held", reading.Receipts)
	}
}
