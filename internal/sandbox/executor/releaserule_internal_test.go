package executor

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// ONE RULE SAYS WHICH RELEASES CONTINUE A SESSION, and the run's script says it as
// the engine does, in the same words: a box at least as new as the release that
// wrote the session, which is at least the runner's floor. A release neither can
// place continues nothing, a pre-release among them.
//
// Mutation: compare a number as text, take an unread release for a current one,
// drop the writer or the floor from either side, and a row goes red.
func TestTheScriptAndTheEngineHoldASessionToOneReleaseRule(t *testing.T) {
	t.Parallel()
	rule := releaseRule{harness: "Some Harness", floor: "1.9.2"}
	for name, tc := range map[string]struct {
		printed, writer string // as `--version` printed each
		continues       bool
		says            string
	}{
		"both the floor":                          {"1.9.2", "1.9.2", true, ""},
		"a newer box":                             {"1.10.0", "1.9.2", true, ""},
		"both newer than the floor":               {"some-harness v2.0.1", "2.0.1", true, ""},
		"a newer major with lower numbers":        {"2.0.0", "1.9.2", true, ""},
		"a box older than the writer":             {"1.10.0", "1.10.1", false, "older than the 1.10.1 that wrote"},
		"a box older by its minor":                {"1.9.9", "1.10.0", false, "older than the 1.10.0 that wrote"},
		"a box older by its major":                {"1.99.99", "2.0.0", false, "older than the 2.0.0 that wrote"},
		"a box below the floor":                   {"1.9.1", "1.9.2", false, "older than 1.9.2, the oldest that continues"},
		"a writer below the floor":                {"1.10.0", "1.8.30", false, "written by Some Harness 1.8.30, older than 1.9.2"},
		"a box that prints no release":            {"", "1.9.2", false, "named no release"},
		"a box on a pre-release":                  {"1.10.0-beta.1", "1.9.2", false, "named no release"},
		"a box on a fourth number":                {"1.10.0.1", "1.9.2", false, "named no release"},
		"a box past what a shell holds":           {"1.10.4294967296", "1.9.2", false, "named no release"},
		"a writer that named none":                {"1.10.0", "", false, "the Some Harness that wrote the session named no release"},
		"a writer on a pre-release":               {"1.10.0", "1.10.0-rc.1", false, "the Some Harness that wrote the session named no release"},
		"neither named one":                       {"", "", false, "the Some Harness that wrote the session named no release"},
		"a box that prints a command":             {"$(exit x) 1.10.0 `y`", "1.9.2", true, ""},
		"a box whose release opens a file glob":   {"* 1.10.0", "1.9.2", true, ""},
		"a box whose release ends in a full stop": {"Some Harness 1.10.0.", "1.9.2", true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ok, why := rule.continues(releaseOf(tc.printed), releaseOf(tc.writer))
			if ok != tc.continues || !strings.Contains(why, tc.says) || (why == "") != ok {
				t.Errorf("the engine says %v, %q; want %v, %q", ok, why, tc.continues, tc.says)
			}
			cmd := exec.Command("sh", "-c", `v=$PRINTED w=`+"\n"+bareReleaseShell("rv")+rule.judge(releaseOf(tc.writer))+`printf '%s' "$w"`) //nolint:gosec // the script under test
			cmd.Env = []string{"PRINTED=" + tc.printed, "PATH=/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the script: %v: %s", err, out)
			}
			if string(out) != why {
				t.Errorf("the script says %q, the engine %q", out, why)
			}
		})
	}
}

// by is s with writer named as the release that wrote its session, the box's copy
// and the archive carried alike.
func (s Session) by(writer string) Session {
	s.Writer, s.CarriedWriter = writer, writer
	return s
}

// EVERY RUNNER HOLDS A CARRIED SESSION TO THE ONE RULE, its script as the engine:
// an archive a box of its release may not continue is never opened, and the run
// starts a session of its own for the reason the engine gives. The archive here is
// damaged, so one the rule lets through is told by its restore's own failure.
//
// Mutation: leave the rule out of a runner's script, hand it the box's copy's writer
// for the archive's, or state another floor, and its rows go red.
func TestEveryRunnersScriptHoldsACarriedSessionToTheRule(t *testing.T) {
	t.Parallel()
	const id = "55555555-5555-4555-8555-555555555555"
	for name, h := range map[string]struct {
		carrier inPlaceGate
		script  func(Session, Paths) string
		parse   string // the script's own reading of v
	}{
		"Antigravity CLI": {AntigravityCLI{}, func(s Session, p Paths) string { return agySessionGate(s, p) }, ""},
		"Codex":           {Codex{}, func(s Session, p Paths) string { return codexSessionGate(s, p, false) }, codexReleaseParse()},
		"Copilot":         {Copilot{}, func(s Session, p Paths) string { return copilotSessionGate(s, p, false) }, ""},
		"Grok Build":      {Grok{}, func(s Session, p Paths) string { return grokSessionGate(s, p, false) }, ""},
		"Hermes":          {Hermes{}, func(s Session, p Paths) string { return hermesSessionGate(sandbox.RunRequest{}, s, p, false) }, ""},
		"Kimi Code":       {Kimi{}, func(s Session, p Paths) string { return kimiSessionGate(s, p, false) }, ""},
		"Muse Code":       {Muse{}, func(s Session, p Paths) string { return museSessionGate(s, p, false) }, ""},
		"OpenCode":        {OpenCode{}, func(s Session, p Paths) string { return openCodeSessionGate(s, p, false) }, "opencode() { return 1; }\n"},
		"Pi":              {Pi{}, func(s Session, p Paths) string { return piSessionGate(s, p, false) }, piReleaseParse() + piHeader},
		"Qwen Code":       {QwenCode{}, func(s Session, p Paths) string { return chatSessionGate(s, p, qwenGate(p, nil)) }, ""},
	} {
		floor := h.carrier.releases().floor
		n, _ := releaseNumbers(floor)
		newer, newest := fmt.Sprintf("%d.%d.%d", n[0], n[1], n[2]+1), fmt.Sprintf("%d.%d.0", n[0], n[1]+1)
		for _, c := range []struct {
			box, writer string
			continues   bool
		}{
			{floor, floor, true}, {newest, floor, true}, {newest, newer, true}, {newer, newer, true},
			{newer, newest, false}, {newest, "0.0.1", false}, {"0.0.1", floor, false},
			{floor + "-rc.1", floor, false}, {"", floor, false}, {floor, "", false},
		} {
			t.Run(name+" "+c.box+" from "+c.writer, func(t *testing.T) {
				t.Parallel()
				ok, why := h.carrier.Continues(releaseOf(c.box), c.writer)
				if ok != c.continues || ok == (why != "") {
					t.Fatalf("the engine says %v because %q, want %v", ok, why, c.continues)
				}
				p := Paths{Home: t.TempDir()}
				if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p.SessionCarried(), []byte("no archive"), 0o600); err != nil {
					t.Fatal(err)
				}
				session := Session{ID: id, Continues: true, Fresh: "fresh-id", CarriedWriter: c.writer}
				cmd := exec.Command("sh", "-c", "set --\nv="+shellword.Quote(c.box)+"\n"+h.parse+ //nolint:gosec // the script under test
					"trap 'printf \"@%s\" \"$w\"' EXIT\n"+h.script(session, p))
				cmd.Dir = p.Home
				out, err := cmd.Output()
				_, said, _ := strings.Cut(string(out), "@")
				switch {
				case said == "":
					t.Fatalf("the script continued a damaged archive, or never judged it (%v): %s", err, out)
				case ok && strings.Contains(said, "release"), ok && strings.Contains(said, "older than"):
					t.Errorf("the script refuses the release because %q, and the engine continues it", said)
				case !ok && said != why:
					t.Errorf("the script says %q, the engine %q", said, why)
				}
			})
		}
	}
}

// A RUN'S SCRIPT IS HANDED WHO WROTE EACH COPY: the box's own from the record its
// last run left, read before the launch clears it, and the archive's from its
// description. A copy whose writer no record of this session names gives way to a
// carried archive, and alone is not continued.
//
// Mutation: read the record after the clear, take another session's record for this
// one's, or keep an unknown copy before the archive, and a row goes red.
func TestALaunchTellsItsScriptWhoWroteTheSession(t *testing.T) {
	t.Parallel()
	const thread = "session_11111111-1111-4111-8111-111111111111"
	const record = "id " + thread + "\ncontinued yes\nwhy \nrelease 2.9.0\n"
	for name, c := range map[string]struct {
		record  string
		carried string
		want    Session
	}{
		"its box's":             {record, "", Session{Writer: "2.9.0"}},
		"both":                  {record, "2.8.0", Session{Writer: "2.9.0", CarriedWriter: "2.8.0"}},
		"no record":             {"", "", Session{}},
		"no record, an archive": {"", "2.8.0", Session{CarriedWriter: "2.8.0", Replaces: true}},
		"another session's":     {strings.Replace(record, thread, "another-session", 1), "", Session{}},
		"another session's, an archive": {strings.Replace(record, thread, "another-session", 1), "2.8.0",
			Session{CarriedWriter: "2.8.0", Replaces: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := sandbox.NewFakeSandbox("b")
			paths := PathsFor(box)
			if c.record != "" {
				box.Put(paths.SessionRecord(), c.record)
			}
			req := sandbox.RunRequest{Brief: "go on", FreshBrief: "start over", Resume: thread}
			if c.carried != "" {
				req.Carried = &sandbox.CarriedSession{Body: strings.NewReader("an archive"), Archive: sandbox.SessionArchive{
					Harness: KimiName, SessionID: thread, Format: kimiArchiveFormat, Version: c.carried}}
			}
			if _, err := NewKimi().Start(t.Context(), box, req); err != nil {
				t.Fatal(err)
			}
			script, err := box.ReadFile(t.Context(), paths.HarnessScript())
			if err != nil {
				t.Fatal(err)
			}
			want := c.want
			want.ID, want.Continues = thread, true
			if gate := kimiSessionGate(want, paths, false); !strings.Contains(string(script), gate) {
				t.Errorf("the run's script does not judge the session as %+v", want)
			}
		})
	}
}
