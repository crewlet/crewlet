package executor_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// The sessions of a linked directory: a person's, another run's, and the one
// the continuing launches carry into it.
const (
	plantedPerson  = "11111111-aaaa-4aaa-8aaa-00000000000a"
	plantedOther   = "22222222-bbbb-4bbb-8bbb-00000000000b"
	plantedCarried = "33333333-cccc-4ccc-8ccc-00000000000c"
)

// linkedHome is a runner whose harness keeps its files in a directory the
// box's home links to.
type linkedHome struct {
	// box replaces [creditBoxes]' where its stand-in cannot restore a session.
	box func(t *testing.T) (*executor.Runner, sandbox.Sandbox)
	// dirs is directories of the harness's in the home, each a link out: none a
	// launch reads or writes a file in itself, which its box refuses through such a
	// link. What a take or a thread's read opens there is not this test's.
	dirs []string
	// refused is the harness's directories no launch starts with linked out.
	refused []refusedLink
	// noSkills says the harness takes no skills of its own.
	noSkills bool
	// own is where in the box a run keeps its sessions with dirs linked out; nil
	// where it keeps them in dirs.
	own func(executor.Paths) string
	// files is what single files of the harness's hold, below the home, each a
	// link out by itself, which the run reads and writes through.
	files map[string]string
	// session is the files a session of that id has there, below the home, as
	// the harness lays them out; state is one more file, no session's.
	session func(id string) map[string]string
	state   string
	// also is more files there of nobody's session, below the home.
	also []string
	// plant writes a file only a program can make, below the linked home at
	// home, and answers its path.
	plant func(t *testing.T, home string) string
	// archive is a session's archive, in format, by the release that wrote it.
	archive func(t *testing.T, id string) []byte
	format  int
	release string
	// id is the runner's own shape of a session id; nil keeps it.
	id func(string) string
	// fallsBack is why a continuing launch starts a session of its own after
	// it restored the archive.
	fallsBack string
}

// refusedLink is a directory of a harness's in the home that no launch starts
// with linked out: the engine reads or writes at in it itself, which its box
// refuses through the link.
type refusedLink struct {
	dir, at string
	// skill says only a launch handed a skill does.
	skill bool
}

// linkedHomes is, for every registered runner by name, its [linkedHome].
var linkedHomes = map[string]linkedHome{
	executor.ClaudeCodeName: {
		dirs: []string{".claude/projects", ".claude/file-history"},
		// The proxy its settings name, read for the run's own.
		refused: []refusedLink{{dir: ".claude", at: ".claude/settings.json"}},
		session: func(id string) map[string]string {
			project := executor.ClaudeProjectDir
			if id == plantedPerson {
				project = "-home-person-notes"
			}
			return map[string]string{".claude/projects/" + project + "/" + id + ".jsonl": plantedLine(id)}
		},
		state: ".claude/file-history/kept.json",
		archive: func(t *testing.T, id string) []byte {
			return plantedTar(t, map[string]string{"projects/" + executor.ClaudeProjectDir + "/" + id + ".jsonl": plantedLine(id)})
		},
		format: executor.ClaudeArchiveFormat, release: "2.1.310",
	},
	executor.CodexName: {
		dirs: []string{".codex"},
		// The run's skills, beside the home's.
		refused: []refusedLink{{dir: ".codex", at: ".codex/skills/", skill: true}},
		session: func(id string) map[string]string {
			return map[string]string{".codex/sessions/2026/11/20/rollout-2026-11-20T10-00-00-" + id + ".jsonl": plantedLine(id)}
		},
		state: ".codex/history.jsonl",
		also:  []string{".codex/skills/notes/SKILL.md"},
		archive: func(t *testing.T, id string) []byte {
			// A run renews its client's instructions in the rollout, or starts anew.
			return plantedTar(t, map[string]string{executor.CodexArchiveMember(id): `{"type":"session_meta","payload":{"id":"` + id +
				`","cli_version":"0.171.0"}}` + "\n" + `{"type":"response_item","payload":{"type":"message","role":"developer",` +
				`"content":[{"type":"input_text","text":"earlier"}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":` +
				`["generic.developer_instructions"],"content_item_metadata":[{"provenance":{"type":"generic.developer_instructions"}}]}}}` + "\n"})
		},
		format: executor.CodexArchiveFormat, release: "0.171.0",
	},
	executor.QwenCodeName: {
		box: func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return qwenBox(t, "[ \"$2\" = restore ] && exec "+shellword.Quote(nodeForQwen(t))+" \"$@\"\n"+
				"echo '{\"type\":\"crewlet_qwen_end\",\"stop_reason\":\"end_turn\"}'\n")
		},
		dirs: []string{".qwen"},
		session: func(id string) map[string]string {
			return map[string]string{".qwen/projects/-home-" + id[:8] + "-work/chats/" + id + ".jsonl": plantedLine(id),
				".qwen/debug/" + id + ".txt": plantedLine(id)}
		},
		state: ".qwen/usage_record.jsonl",
		also:  []string{".qwen/skills/notes/SKILL.md"},
		archive: func(t *testing.T, id string) []byte {
			return plantedTar(t, map[string]string{"projects/-work/chats/" + id + ".jsonl": plantedLine(id)})
		},
		format: executor.QwenArchiveFormat, release: "0.28.4",
	},
	// The stand-in keeps its store in the directory OpenCode keeps its own.
	executor.OpenCodeName: {
		box: func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			runner, b := openCodeBox(t, t.TempDir())
			writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/opencode",
				openCodeInItsData)
			return runner, b
		},
		dirs: []string{".local/share/opencode"},
		own:  executor.Paths.OpenCodeData,
		session: func(id string) map[string]string {
			return map[string]string{".local/share/opencode/sessions/" + id: plantedLine(id)}
		},
		state: ".local/share/opencode/opencode.db",
		also:  []string{".local/share/opencode/creds", ".local/share/opencode/log/opencode.log"},
		archive: func(t *testing.T, id string) []byte {
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			if _, err := zw.Write([]byte(openCodeExport(id))); err != nil {
				t.Fatal(err)
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			return buf.Bytes()
		},
		format: executor.OpenCodeArchiveFormat, release: "2.3.2",
		id: func(id string) string { return "ses_" + strings.ReplaceAll(id, "-", "") },
	},
	executor.CopilotName: {
		dirs: []string{".copilot/session-state", ".copilot/logs"},
		// The folders it trusts, read for the run's; its extension would be next.
		refused:  []refusedLink{{dir: ".copilot", at: ".copilot/config.json"}},
		noSkills: true,
		files: map[string]string{".copilot/config.json": "// kept by hand\n{\n  \"trustedFolders\": [\n    \"/srv/theirs\",\n" +
			"    \"/srv/mine\"\n  ],\n  \"copilotTokens\": {\"https://github.com:u\": \"gho_placeholder\"}\n}\n"},
		session: func(id string) map[string]string {
			return map[string]string{".copilot/session-state/" + id + "/events.jsonl": plantedLine(id)}
		},
		state: ".copilot/logs/kept.log",
		archive: func(t *testing.T, id string) []byte {
			return plantedTar(t, map[string]string{"session-state/" + id + "/events.jsonl": plantedLine(id)})
		},
		format: executor.CopilotArchiveFormat, release: "1.0.129",
	},
	executor.GrokName: {
		dirs: []string{".grok/agent-host", ".grok/logs"},
		// The settings the run writes its own over.
		refused: []refusedLink{{dir: ".grok", at: ".grok/config.toml"}},
		session: func(id string) map[string]string {
			return map[string]string{".grok/agent-host/sessions/" + id + "/session.sqlite": plantedLine(id),
				".grok/agent-host/sessions/" + id + "/meta.json":                                plantedLine(id),
				".grok/agent-host/projects/-work/agent-transcripts/" + id + "/" + id + ".jsonl": plantedLine(id)}
		},
		state: ".grok/logs/unified.jsonl",
		archive: func(t *testing.T, id string) []byte {
			return plantedTar(t, map[string]string{id + "/session.sqlite": plantedLine(id), id + "/meta.json": "{}"})
		},
		format: executor.GrokArchiveFormat, release: "2.0.15",
	},
	executor.MuseName: {
		dirs: []string{".local/share/muse", ".agents"},
		// The run's skills, beside the home's.
		refused: []refusedLink{{dir: ".agents", at: ".agents/skills/", skill: true}},
		session: func(id string) map[string]string {
			return map[string]string{".local/share/muse/sessions/2026/11/20/" + id + "/session.jsonl": plantedLine(id)}
		},
		state: ".local/share/muse/history.jsonl",
		also:  []string{".agents/skills/notes/SKILL.md"},
		archive: func(t *testing.T, id string) []byte {
			return plantedTar(t, map[string]string{"2026/11/22/" + id + "/session.jsonl": plantedLine(id)})
		},
		format: executor.MuseArchiveFormat, release: "1.4.25",
	},
	executor.KimiName: {
		box: func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			node := prereqtest.OnPath(t, "node", "a Kimi Code run files a session through its driver", "install any current node")
			runner, b := creditBoxes[executor.KimiName](t)
			writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/node",
				"#!/bin/sh\n[ \"$3\" != rekey ] || exec "+shellword.Quote(node)+" \"$@\"\n"+scenarioRun)
			return runner, b
		},
		dirs: []string{".kimi-code/sessions", ".kimi-code/logs"},
		// The run's agent profile.
		refused:  []refusedLink{{dir: ".kimi-code", at: ".kimi-code/agents/"}},
		noSkills: true,
		session: func(id string) map[string]string {
			dir := ".kimi-code/sessions/wd_" + id[len(id)-4:] + "_000000000000/" + id
			return map[string]string{dir + "/state.json": plantedLine(id), dir + "/agents/main/wire.jsonl": plantedLine(id)}
		},
		state: ".kimi-code/logs/kept.log",
		archive: func(t *testing.T, id string) []byte {
			dir := "wd_elsewhere_000000000000/" + id
			return plantedTar(t, map[string]string{dir + "/state.json": `{"id":"` + id + `","version":2,"cwd":"/elsewhere"}`,
				dir + "/agents/main/wire.jsonl": `{"type":"metadata"}` + "\n"})
		},
		format: executor.KimiArchiveFormat, release: "2.7.2",
		id: func(id string) string { return "session_" + id },
	},
	// Its sessions are rows of one store, which the run's own carry script
	// reads and writes, so that script runs whole here.
	executor.HermesName: {
		box: func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			runner, b, bin := hermesCheckoutBox(t)
			hermes := shellword.Quote(bin + "/hermes")
			writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/hermes", "#!/bin/sh\ncase \"$1\" in\n"+
				"--version) echo 'Hermes Agent v0.23.3 (2026.9.24)'; exit 0;;\n--run-module) exec "+hermes+" \"$@\";;\n"+
				"chat) cat "+shellword.Quote(bin+"/stream.jsonl")+";;\nesac\nexit 0\n")
			return runner, b
		},
		dirs:  []string{".hermes"},
		own:   executor.Paths.HermesRunHome,
		state: ".hermes/history.jsonl",
		also:  []string{".hermes/skills/notes/SKILL.md"},
		plant: plantHermesStore,
		archive: func(t *testing.T, id string) []byte {
			return plantedTar(t, map[string]string{"session.jsonl": hermesSessionTitled(t, id)})
		},
		format: executor.HermesArchiveFormat, release: "0.23.3",
		fallsBack: "no launch of it was kept to continue it under",
	},
	executor.PiName: {
		dirs: []string{".pi/agent", ".pi/sessions"},
		// The run's own directory, its extension and skills in it.
		refused: []refusedLink{{dir: ".pi", at: ".pi/crewlet/"}},
		session: func(id string) map[string]string {
			return map[string]string{".pi/sessions/" + id + ".jsonl": plantedLine(id)}
		},
		state: ".pi/agent/settings.json",
		also:  []string{".pi/agent/bin/rg", ".pi/agent/skills/notes/SKILL.md"},
		archive: func(t *testing.T, id string) []byte {
			return plantedTar(t, map[string]string{".pi/sessions/" + id + ".jsonl": `{"type":"session","version":3,"id":"` + id +
				`","timestamp":"2026-11-22T09:00:00.000Z","cwd":"/elsewhere"}` + "\n" + `{"type":"message","id":"m1"}` + "\n"})
		},
		format: executor.PiArchiveFormat, release: "1.6.0",
	},
	executor.AntigravityCLIName: {
		dirs:     []string{".gemini"},
		noSkills: true,
		session: func(id string) map[string]string {
			return map[string]string{".gemini/antigravity-cli/conversations/" + id + ".db": plantedLine(id),
				".gemini/antigravity-cli/brain/" + id + "/.system_generated/logs/transcript.jsonl": plantedLine(id)}
		},
		state: ".gemini/antigravity-cli/history.jsonl",
		also:  []string{".gemini/antigravity-cli/skills/notes/SKILL.md"},
		archive: func(t *testing.T, id string) []byte {
			return plantedTar(t, map[string]string{"conversations/" + id + ".db": plantedLine(id),
				"crewlet-roots/" + id: ""}) // no repository was given to it
		},
		format: executor.AgyArchiveFormat, release: "1.5.30",
	},
}

// A LAUNCH, A RUN'S END AND A CLEAR LEAVE WHAT ANOTHER RUN OR A PERSON KEEPS
// IN A LINKED DIRECTORY AS IT STANDS. A person's box home may link a harness's
// directory to one that other boxes, and the person's own harness, use too. In
// each runner's, a person's session, another run's and a state file stand byte
// for byte after a fresh launch, one restoring a carried session, one restoring
// it over the copy it left, one handed a skill, each run's end, and the clear;
// and the carried session is restored where the harness keeps its own.
//
// Mutations, each red: a restore that removes more than its own session's
// files, for each runner; a clear that empties the directory, or a launch the
// person's skills.
func TestALinkedDirectorysOtherFilesOutliveARun(t *testing.T) {
	t.Parallel()
	for name := range linkedHomes {
		if !slices.Contains(executor.Names(), name) {
			t.Errorf("linkedHomes holds %s, which is no registered runner", name)
		}
	}
	for _, name := range executor.Names() {
		home, ok := linkedHomes[name]
		if !ok {
			t.Errorf("runner %s has no entry in linkedHomes, so nothing shows what its runs leave in a linked directory", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			linkedHomeOutlivesARun(t, name, home)
		})
	}
}

// A LAUNCH THAT A LINKED DIRECTORY REFUSES CHANGES NOTHING THERE, and says the file:
// each [refusedLink], what a person keeps there standing after the launch and the
// clear. A harness whose launch comes to start through it leaves the list.
//
// Mutation: name another file, or have the launch write past its box: red.
func TestALaunchALinkedDirectoryRefusesLeavesItAsItStands(t *testing.T) {
	t.Parallel()
	for name, home := range linkedHomes {
		for _, link := range home.refused {
			t.Run(name+" at "+link.dir, func(t *testing.T) {
				t.Parallel()
				runner, b := linkedBox(t, name, home)
				notes := linkedHome{dirs: []string{link.dir}, state: link.dir + "/skills/notes/SKILL.md"}
				stood := plantLinked(t, b.Home(), nil, notes)
				req := sandbox.RunRequest{Brief: "go"}
				if link.skill {
					req = handedASkill()
				}
				_, err := runner.Start(t.Context(), b, req)
				var refused *sandbox.PathRefusedError
				if !errors.As(err, &refused) || !strings.HasPrefix(refused.Path, b.Home()+"/"+link.at) {
					t.Errorf("Start = %v, want the box refusing %s", err, link.at)
				}
				stillStands(t, stood, "the refused launch")
				if _, err = runner.ClearArtifacts(t.Context(), b); err != nil {
					t.Fatalf("ClearArtifacts: %v", err)
				}
				stillStands(t, stood, "the clear")
			})
		}
	}
}

// handedASkill is a run handed one skill, no tool held to it.
func handedASkill() sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "go", MCPServers: bridgeOnly, Skills: handedSkills()[1:], SkillLoads: skillWiring()}
}

// linkedBox is a box of name's runner, as home has it.
func linkedBox(t *testing.T, name string, home linkedHome) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	if home.box != nil {
		return home.box(t)
	}
	return creditBoxes[name](t)
}

// stillStands holds each file of stood to its bytes, named once, at the step after.
func stillStands(t *testing.T, stood map[string][]byte, after string) {
	t.Helper()
	for _, file := range slices.Sorted(maps.Keys(stood)) {
		got, err := os.ReadFile(file) //nolint:gosec // the test's own file
		switch {
		case err != nil:
			t.Errorf("after %s, %s is gone: %v", after, file, err)
		case !bytes.Equal(got, stood[file]):
			t.Errorf("after %s, %s is changed:\n%.200q\nwant\n%.200q", after, file, got, stood[file])
		default:
			continue
		}
		delete(stood, file)
	}
}

// holdsSession reports whether dir holds a session of id: a file of its name, or,
// with text, one that has it in its text, as a store does.
func holdsSession(t *testing.T, dir, id string, text bool) bool {
	t.Helper()
	held := false
	err := filepath.WalkDir(dir, func(at string, d os.DirEntry, err error) error {
		if err != nil || held || !d.Type().IsRegular() {
			return err
		}
		var body []byte
		if text {
			body, err = os.ReadFile(at) //nolint:gosec // the test's own file
		}
		held = strings.Contains(at, id) || bytes.Contains(body, []byte(id))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// linkedHomeOutlivesARun is one runner's row of the test above.
func linkedHomeOutlivesARun(t *testing.T, name string, home linkedHome) {
	t.Helper()
	id := home.id
	if id == nil {
		id = func(id string) string { return id }
	}
	runner, b := linkedBox(t, name, home)
	if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte(":\n")); err != nil {
		t.Fatal(err)
	}
	stood := plantLinked(t, b.Home(), id, home)
	outside, carried := linkedOutside(b.Home()), id(plantedCarried)
	launches := []string{"a fresh run", "a run restoring its session", "a run restoring its session over the copy held"}
	for i, launch := range launches {
		req := sandbox.RunRequest{Brief: "go"}
		if i > 0 {
			raw := home.archive(t, carried)
			req.Resume = carried
			req.Carried = &sandbox.CarriedSession{Replace: i == 2, Body: bytes.NewReader(raw), Archive: sandbox.SessionArchive{
				Harness: name, SessionID: carried, Format: home.format, Version: home.release, Size: int64(len(raw))}}
		}
		runToEnd(t, runner, b, req)
		said := boxFile(t, b, executor.PathsFor(b).Err())
		_, own, fell := strings.Cut(said, "was asked to continue")
		if i > 0 && (fell != (home.fallsBack != "") || !strings.Contains(own, home.fallsBack)) {
			t.Errorf("%s did not restore it, so it shows nothing of a restore:\n%s", launch, said)
		}
		stillStands(t, stood, launch)
		if i == 0 {
			continue
		}
		if home.own == nil {
			if !holdsSession(t, outside, carried, false) {
				t.Errorf("%s left no file of the session in the linked directory, where its harness keeps it", launch)
			}
			continue
		}
		if holdsSession(t, outside, carried, true) {
			t.Errorf("%s left its session in the linked directory", launch)
		}
		// One that fell back has dropped what it restored as it started its own.
		if own := home.own(executor.PathsFor(b)); home.fallsBack == "" && !holdsSession(t, own, carried, true) {
			t.Errorf("%s left no session in %s, where its harness keeps it", launch, own)
		}
	}
	// A skill goes through a link the box refuses in the other test.
	if through := slices.ContainsFunc(home.refused, func(l refusedLink) bool { return l.skill }); !through && !home.noSkills {
		runToEnd(t, runner, b, handedASkill())
		stillStands(t, stood, "a run handed a skill")
	}
	if _, err := runner.ClearArtifacts(t.Context(), b); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	stillStands(t, stood, "the clear")
}

// plantLinked moves the directories home names out of the box, leaves a link to
// each and to each file it names, and plants a person's and another run's files there: their
// bytes by path.
func plantLinked(t *testing.T, boxHome string, id func(string) string, home linkedHome) map[string][]byte {
	t.Helper()
	outside := linkedOutside(boxHome)
	for _, dir := range home.dirs {
		in, out := filepath.Join(boxHome, dir), filepath.Join(outside, dir)
		for _, parent := range []string{filepath.Dir(in), filepath.Dir(out)} {
			if err := os.MkdirAll(parent, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(in, out); os.IsNotExist(err) {
			err = os.Mkdir(out, 0o700)
			if err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(out, in); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{home.state: "{\"kept\":\"by the person\"}\n"}
	for name, body := range home.files {
		in := filepath.Join(boxHome, name)
		if err := os.MkdirAll(filepath.Dir(in), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(in); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, name), in); err != nil {
			t.Fatal(err)
		}
		files[name] = body
	}
	for _, name := range home.also {
		files[name] = "kept by the person\n"
	}
	if home.session != nil {
		maps.Copy(files, home.session(id(plantedPerson)))
		maps.Copy(files, home.session(id(plantedOther)))
	}
	for name, body := range files {
		at := filepath.Join(outside, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stood := map[string][]byte{}
	for name, body := range files {
		stood[filepath.Join(outside, name)] = []byte(body)
	}
	if home.plant != nil {
		at := home.plant(t, outside)
		raw, err := os.ReadFile(at) //nolint:gosec // the test's own file
		if err != nil {
			t.Fatal(err)
		}
		stood[at] = raw
	}
	return stood
}

// linkedOutside is where [plantLinked] keeps what a box's home links to: beside the
// boxes, so a directory is moved there within one file system.
func linkedOutside(boxHome string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(boxHome))), "outside")
}

// plantedLine is a session's one line, in no harness's own words: nothing here
// reads more than its first line's id.
func plantedLine(id string) string {
	return `{"sessionId":"` + id + `","type":"user","cwd":"/elsewhere"}` + "\n"
}

// plantedTar is a gzipped tar of files, each with the directories above it.
func plantedTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(files[name])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// hermesSessionTitled is a captured Hermes session's dump under the title id,
// which is how a run's own session is named.
func hermesSessionTitled(t *testing.T, id string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "hermes", "0.23.3", "session-steered.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), executor.HermesFixtureTitle, id)
}

// plantHermesStore makes home's Hermes store with a person's session and
// another run's, through the carry script's own restore.
func plantHermesStore(t *testing.T, home string) string {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "the store is made by the run's carry script", "install python3")
	script, err := filepath.Abs("hermes_carry.py")
	if err != nil {
		t.Fatal(err)
	}
	dump := filepath.Join(t.TempDir(), "session.jsonl")
	if err = os.WriteFile(dump, []byte(hermesSessionTitled(t, plantedPerson)), 0o600); err != nil {
		t.Fatal(err)
	}
	const plant = `import runpy, sqlite3, sys
script, dump, store, person, other = sys.argv[1:]
said = runpy.run_path(script, run_name="carry")["restore"](dump, store, store + ".policy", person)
assert said.startswith("ok"), said
db = sqlite3.connect(store)
cols = [c[1] for c in db.execute("pragma table_info(sessions)")]
row = dict(zip(cols, db.execute("select * from sessions where title = ?", (person,)).fetchone()))
row.update(id="local-other", title=other, session_key="agent:main:local:dm:local-other")
db.execute("insert into sessions (%s) values (%s)" % (",".join(cols), ",".join("?" * len(cols))), [row[c] for c in cols])
db.commit()
db.close()
`
	store := filepath.Join(home, ".hermes", "state.db")
	out, err := exec.Command(python, "-I", "-c", plant, script, dump, store, plantedPerson, plantedOther).CombinedOutput() //nolint:gosec // the suite's own script
	if err != nil {
		t.Fatalf("plant the store: %v\n%s", err, out)
	}
	return store
}
