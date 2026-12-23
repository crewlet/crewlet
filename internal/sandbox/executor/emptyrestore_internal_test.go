package executor

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// AN ARCHIVE WHOSE CONVERSATION IS EMPTY IS NOT RESTORED, by the three harnesses
// that start an empty session under an id they do not hold rather than refuse
// it: the run starts a session of its own, on the brief of a fresh one, its
// record and its error stream saying why.
//
// Mutation: ask in any of the three restores that the record is there, not that
// it is not empty, or leave the run the brief of a continued one, and its case
// goes red.
func TestAnArchiveWithAnEmptyConversationIsNotRestored(t *testing.T) {
	for _, tool := range []string{"tar", "gzip", "cksum"} {
		prereqtest.OnPath(t, tool, "the case runs the box's restore", "install "+tool)
	}
	prereqtest.OnPath(t, "node", "Kimi Code's driver files its session", "install Node.js")
	const id = "55555555-5555-4555-8555-555555555555"
	session := Session{ID: id, Continues: true, Fresh: "fresh-id"}
	for name, tc := range map[string]struct {
		record  string
		beside  map[string]string
		release string
		gate    func(Paths) string
		brief   string // the shell printing the brief the run was left to read
	}{
		"Copilot": {"session-state/" + id + "/events.jsonl", nil, "GitHub Copilot CLI " + copilotFloor() + ".",
			func(p Paths) string { return copilotSessionGate(session.by(copilotFloor()), p, false) }, "cat"},
		"Kimi Code": {"wd_work_0123456789ab/" + id + "/agents/main/wire.jsonl",
			map[string]string{"wd_work_0123456789ab/" + id + "/state.json": `{"cwd":"/w"}`}, kimiSupported(),
			// In the directory its driver files a session under.
			func(p Paths) string {
				return "cd " + shellword.Quote(p.WorkDir()) + "; export KIMI_CODE_HOME=" + shellword.Quote(p.KimiHome()) + "\n" +
					kimiSessionGate(session.by(kimiSupported()), p, false)
			}, "cat"},
		"Muse Code": {"2026/11/22/" + id + "/session.jsonl", nil, "Muse Code " + museSupported(),
			func(p Paths) string { return museSessionGate(session.by(museSupported()), p, false) }, `cat "${p:-/dev/null}"`},
	} {
		t.Run(name, func(t *testing.T) {
			paths := museScriptHome(t, nil)
			for file, body := range map[string]string{paths.KimiDriver(): kimiDriverSource, paths.KimiSettings(): `{}`,
				paths.HoldClient(): string(holdClient)} {
				kimiWrite(t, file, body)
			}
			files := map[string][]byte{tc.record: nil}
			for member, body := range tc.beside {
				files[member] = []byte(body)
			}
			if err := os.WriteFile(paths.SessionCarried(), kimiArchive(t, files), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(paths.FreshBrief(), []byte("the fresh brief"), 0o600); err != nil {
				t.Fatal(err)
			}
			const why = "its archive could not be restored"
			out := string(runSh(t, fmt.Sprintf("exec 2>&1\nset --\nv=%s\n%sprintf '|%%s|%%s|' \"$k\" \"$w\"\n%s",
				shellword.Quote(tc.release), tc.gate(paths), tc.brief)))
			said, recorded, _ := strings.Cut(out, "|")
			if recorded != "no|"+why+"|the fresh brief" {
				t.Errorf("the run is left with %q, want a session of its own, why, and the fresh brief", recorded)
			}
			if !strings.Contains(said, "this run was asked to continue") || !strings.Contains(said, why) {
				t.Errorf("the run's error stream says %q, want why it starts a session of its own", said)
			}
		})
	}
}
