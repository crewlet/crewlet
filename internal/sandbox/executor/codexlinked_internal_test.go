package executor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// EVERY READ OF CODEX'S SESSIONS DIRECTORY FINDS THE SAME THROUGH A LINK a
// person keeps it as: the reads no launch of the linked rows reaches, each of a
// box that holds what it looks for, in a plain directory and in a linked one.
//
// Mutation: drop the -H of one's find, and its linked row goes red.
func TestCodexsScriptsFindASessionInALinkedDirectory(t *testing.T) {
	t.Parallel()
	const child, moved = "rollout-2026-11-21T18-40-00-child.jsonl", "rollout-2026-11-22T09-00-00-" + codexThread + ".jsonl"
	whole := codexRolloutFixture(t)
	carried := codexBox(t, whole)
	if _, said, code := codexShell(t, carried.Home, "sid="+codexThread+" packed=\n"+codexCapture(carried)); code != 0 {
		t.Fatalf("the capture exited %d: %s", code, said)
	}
	named := "sid=" + codexThread + " tid=" + codexThread + " before=0 packed= r=\n"
	for name, c := range map[string]struct {
		// files are the ones the sessions directory holds, by name, "" for a
		// directory where a file should be.
		files  map[string]string
		script func(p Paths) string
		want   func(p Paths) string // what the script prints
	}{
		"an interrupted turn": {
			files: map[string]string{filepath.Base(codexDated(Paths{})): `{"type":"event_msg","payload":` +
				`{"type":"turn_aborted","reason":"interrupted"}}` + "\n"},
			script: func(p Paths) string { return codexAborted(p) + "! aborted || echo ABORTED" },
			want:   func(Paths) string { return "ABORTED" },
		},
		"a record that is no file": {
			files:  map[string]string{filepath.Base(codexDated(Paths{})): ""},
			script: func(p Paths) string { return codexFinish(p) + "finish" },
			want:   func(Paths) string { return unreadRecordMark },
		},
		"the live count's record": {
			files:  map[string]string{filepath.Base(codexDated(Paths{})): string(whole)},
			script: func(p Paths) string { return codexPointer(p) + "rollout; cat " + p.CountRecord() },
			want:   codexDated,
		},
		"the live count's sub-agents": {
			files: map[string]string{child: "{}\n"},
			script: func(p Paths) string {
				return codexNamed + codexSpawnedPointer(p) + "spawned; cat " + p.CodexSpawnedRecords()
			},
			want: func(p Paths) string { return filepath.Join(filepath.Dir(codexDated(p)), child) },
		},
		"a sub-agent's shell": {
			files: map[string]string{child: strings.ReplaceAll(string(bytes.Join(codexShellsFixture(t, "shalone.rollout.jsonl.gz"),
				nil)), "01a280f0-6660-7a52-a95a-ee551a624445", codexThread)},
			script: func(p Paths) string { return unreadRecordShell + codexNamed + codexOwn + codexShells(p) },
			want:   func(Paths) string { return "sleep 100000" },
		},
		"a compressed copy": {
			files:  map[string]string{filepath.Base(codexDated(Paths{})) + ".zst": string(whole)},
			script: func(p Paths) string { return codexCompressedRollout(p, codexThread) },
			want:   func(p Paths) string { return codexDated(p) + ".zst" },
		},
		"a pack of a compressed copy": {
			files: map[string]string{filepath.Base(codexDated(Paths{})) + ".zst": string(whole)},
			script: func(p Paths) string {
				return Codex{}.Pack(p, codexThread, p.SessionPackStaging("p"), p.SessionPackHeld("p"), true) +
					"tar -xzOf " + p.SessionPackHeld("p") + " | cmp - " + codexDated(p) + " && echo PACKED"
			},
			want: func(Paths) string { return "PACKED" },
		},
		"the copies a restore replaces": {
			files: map[string]string{filepath.Base(codexDated(Paths{})): "stale\n", filepath.Base(codexDated(Paths{})) + ".zst": "stale\n", moved: "stale\n"},
			script: func(p Paths) string {
				return "cp " + carried.SessionCapture() + " " + p.SessionCarried() + "\n" + codexRestore(p, codexThread) +
					" && [ ! -e " + codexDated(p) + ".zst ] && [ ! -L " + codexDated(p) + " ] && cmp " + codexDated(carried) + " " + codexDated(p) +
					" && [ \"$(readlink " + filepath.Join(filepath.Dir(codexDated(p)), moved) + ")\" = \"$(readlink -f " + codexDated(p) + ")\" ] && echo RESTORED"
			},
			want: func(Paths) string { return "RESTORED" },
		},
	} {
		for _, linked := range []bool{false, true} {
			kind := " in a plain directory"
			if linked {
				kind = " in a linked one"
			}
			t.Run(name+kind, func(t *testing.T) {
				t.Parallel()
				p := codexBox(t, nil)
				writeHostProgram(t, p.CodexNoteHelper(), []byte(codexMaterializer), 0o600)
				// THE RUN'S RECORD is older than any sub-agent's rollout.
				if err := os.WriteFile(p.SessionRecord(), []byte("id "+codexThread+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(p.SessionRecord(), time.Unix(1, 0), time.Unix(1, 0)); err != nil {
					t.Fatal(err)
				}
				for file, body := range c.files {
					at := filepath.Join(filepath.Dir(codexDated(p)), file)
					if body == "" {
						if err := os.Mkdir(at, 0o700); err != nil {
							t.Fatal(err)
						}
					} else if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if linked {
					target := filepath.Join(t.TempDir(), "sessions")
					if err := os.Rename(p.CodexSessions(), target); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, p.CodexSessions()); err != nil {
						t.Fatal(err)
					}
				}
				out, said, _ := codexShell(t, p.Home, named+c.script(p))
				if want := c.want(p); !strings.Contains(out, want) {
					t.Errorf("the script printed %q (%s), want %q in it", out, said, want)
				}
			})
		}
	}
}
