package sandbox

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/envfile"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// envRel is where Hermes keeps its keys, in the file it reads its settings from, and
// authRel its other sign-ins.
const (
	envRel  = ".hermes/.env"
	authRel = ".hermes/auth.json"
)

// The first entry's file, whose setting is a key too, and what a box holds of its
// own beside it: a setting its job wrote, a change of one the file came with.
const (
	loginEnv = "OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://a.example.com/v1\nNOUS_API_KEY=nous-a\nTELEGRAM_BOT_TOKEN=bot-a\n"
	firstEnv = loginEnv + "THEME=light\n"
	jobsEnv  = loginEnv + "THEME=dark-by-the-job\nTOOL_LIMIT=7\n"
)

// envBox is a box seeded with an entry's Hermes file as shared holds it, by the
// built-in profile's rule.
type envBox struct {
	Sandbox
	local  *Local
	files  map[string]string
	rules  map[string]harnessprofile.FileRule
	shared string
}

func newEnvBox(t *testing.T, local *Local, shared string) envBox {
	t.Helper()
	profile, ok := harnessprofile.Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	b := envBox{local: local, shared: filepath.Join(t.TempDir(), ".env"),
		rules: map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}}
	writeFile(t, b.shared, shared)
	b.files = map[string]string{envRel: b.shared}
	b.Sandbox = mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement,
		CredentialFiles: b.files, CredentialRules: b.rules})
	return b
}

// holds is the variables of the box's file.
func (b envBox) holds(t *testing.T) map[string]string {
	t.Helper()
	return settingsOf(t, readOr(t, filepath.Join(b.Home(), envRel)))
}

// settingsOf is what a .env file's content sets.
func settingsOf(t *testing.T, content string) map[string]string {
	t.Helper()
	vars, err := envfile.ReadFile([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	return vars
}

// signIn has the box hold files' login, after a job of another entry's where
// another says so.
func (b envBox) signIn(t *testing.T, files map[string]string, another bool) droppedLogin {
	t.Helper()
	dropped, err := b.Sandbox.(loginHolder).HoldLogin(t.Context(), files, b.rules, b.rules, another)
	if err != nil {
		t.Fatalf("HoldLogin: %v", err)
	}
	return dropped
}

// anotherEnv is another entry's file, holding content.
func anotherEnv(t *testing.T, content string) map[string]string {
	t.Helper()
	shared := filepath.Join(t.TempDir(), ".env")
	writeFile(t, shared, content)
	return map[string]string{envRel: shared}
}

// A LOGIN GOES IN AND OUT OF A BOX WITH THE SETTINGS IT CAME WITH: once the box is
// signed in by another entry's, by the entry's own at another address, or by no
// file, it holds nothing of the last one, a setting of it the job changed included,
// all of the launch's, and what the job wrote beside them. What went is answered
// for the scrub, a key among the settings too.
//
// Mutations, each red: record no settings; put in the login's fields alone; leave
// the address of a key taken out; compare the login's fields alone; answer those
// alone for the scrub.
func TestALoginGoesInAndOutOfABoxWithItsSettings(t *testing.T) {
	t.Parallel()
	own := map[string]string{"TOOL_LIMIT": "7"}
	with := func(more map[string]string) map[string]string {
		all := maps.Clone(own)
		maps.Copy(all, more)
		return all
	}
	for name, tc := range map[string]struct {
		change func(*testing.T, envBox) droppedLogin
		want   map[string]string
	}{
		"another entry's, at the default address": {func(t *testing.T, b envBox) droppedLogin {
			return b.signIn(t, anotherEnv(t, "OPENAI_API_KEY=key-b\n"), true)
		}, with(map[string]string{"OPENAI_API_KEY": "key-b"})},
		"another entry's, of another provider": {func(t *testing.T, b envBox) droppedLogin {
			return b.signIn(t, anotherEnv(t, "XAI_API_KEY=key-b\nXAI_BASE_URL=https://b.example.com\nTHEME=b\n"), true)
		}, with(map[string]string{"XAI_API_KEY": "key-b", "XAI_BASE_URL": "https://b.example.com", "THEME": "b"})},
		"its own, at another address": {func(t *testing.T, b envBox) droppedLogin {
			writeFile(t, b.shared, "OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://new.example.com/v1\n")
			return b.signIn(t, b.files, false)
		}, with(map[string]string{"OPENAI_API_KEY": "key-a", "OPENAI_BASE_URL": "https://new.example.com/v1"})},
		"its own, at no address now": {func(t *testing.T, b envBox) droppedLogin {
			writeFile(t, b.shared, "OPENAI_API_KEY=key-a\n")
			return b.signIn(t, b.files, false)
		}, with(map[string]string{"OPENAI_API_KEY": "key-a"})},
		"an entry with a key": {func(t *testing.T, b envBox) droppedLogin { return b.signIn(t, nil, true) }, own},
		"an agent that signs in itself": {func(t *testing.T, b envBox) droppedLogin {
			dropped, err := b.Sandbox.(loginHolder).DropLogin(t.Context(), b.rules)
			if err != nil {
				t.Fatalf("DropLogin: %v", err)
			}
			return dropped
		}, own},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newEnvBox(t, newDirect(t), firstEnv)
			writeHome(t, b, envRel, jobsEnv)
			dropped := tc.change(t, b)
			if got := b.holds(t); !maps.Equal(got, tc.want) {
				t.Errorf("the box's file holds %v, want %v", got, tc.want)
			}
			if out := strings.Join(dropped.values, "\n"); !strings.Contains(out, "key-a") || !strings.Contains(out, "nous-a") || !strings.Contains(out, "bot-a") ||
				strings.Contains(out, "TOOL_LIMIT") {
				t.Errorf("the login taken out answers %q, want what went and nothing that stays", out)
			}
		})
	}
}

// A BOX KEPT FOR A LATER TURN HOLDS NOTHING OF THE LOGIN IT WAS KEPT WITHOUT, its
// address neither, so the next turn's entry signs in where its own file says.
//
// Mutation: record no settings, and the first entry's address is there.
func TestAKeptBoxsNextTurnSignsInWhereItsEntrySays(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	b := newEnvBox(t, local, firstEnv)
	writeHome(t, b, envRel, jobsEnv)
	layout, err := local.layout(b.ID())
	if err != nil {
		t.Fatal(err)
	}
	if err = writeRecord(layout, setupRecord, []byte("setup")); err != nil {
		t.Fatal(err)
	}
	if _, err = local.KeepBox(t.Context(), b.ID(), nil, nil); err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if got := b.holds(t); !maps.Equal(got, map[string]string{"TOOL_LIMIT": "7"}) {
		t.Errorf("the kept box's file holds %v, want the job's own setting alone", got)
	}
	taken, _, err := local.TakeBox(t.Context(), KeptBox{Box: b.ID()}, Spec{TurnID: "t2", Placement: local.opts.Placement,
		CredentialFiles: anotherEnv(t, "OPENAI_API_KEY=key-b\n"), CredentialRules: b.rules})
	if err != nil {
		t.Fatalf("TakeBox: %v", err)
	}
	b.Sandbox = taken
	if got := b.holds(t); !maps.Equal(got, map[string]string{"TOOL_LIMIT": "7", "OPENAI_API_KEY": "key-b"}) {
		t.Errorf("the next turn's file holds %v, want its own entry's login and the job's setting", got)
	}
}

// A KEPT BOX'S NEXT TURN SIGNS IN AS ITS FIRST DID: a step that runs in every box
// writes its file again, after the login went in, and the login is judged then as in
// a new box. The entry's key is at the entry's address in both, the step's own key and
// its address are there, and its line is commented out.
//
// Mutation: leave what the step wrote in either.
func TestAStepRunAgainInAKeptBoxDoesNotMoveItsLogin(t *testing.T) {
	t.Parallel()
	const (
		steps = "OPENAI_BASE_URL=https://step.example.com\nGEMINI_API_KEY=own\nGEMINI_BASE_URL=https://own.example.com\n"
		note  = "# Commented out by Crewlet (the address of this sign-in is set in its entry, not here: set it there and take this mark away): OPENAI_BASE_URL=https://step.example.com"
	)
	local := newDirect(t)
	b := newEnvBox(t, local, "OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://a.example.com\n")
	want := map[string]string{"OPENAI_API_KEY": "key-a", "OPENAI_BASE_URL": "https://a.example.com",
		"GEMINI_API_KEY": "own", "GEMINI_BASE_URL": "https://own.example.com"}
	stepped := func(turn string) {
		t.Helper()
		// AS A STEP APPENDS, over what the seed put there.
		writeHome(t, b, envRel, readOr(t, filepath.Join(b.Home(), envRel))+steps)
		dropped, err := b.Sandbox.(loginHolder).HoldSeeded(t.Context(), b.files, b.rules, b.rules)
		if err != nil || dropped.keptOut != "" {
			t.Fatalf("%s: HoldSeeded = %+v, %v", turn, dropped, err)
		}
		if got := b.holds(t); !maps.Equal(got, want) {
			t.Errorf("%s: the box's file holds %v, want %v", turn, got, want)
		}
		if file := readOr(t, filepath.Join(b.Home(), envRel)); strings.Count(file, note) != 1 {
			t.Errorf("%s: the step's line is commented out %d times, want once:\n%s", turn, strings.Count(file, note), file)
		}
	}
	stepped("a new box")
	layout, err := local.layout(b.ID())
	if err != nil {
		t.Fatal(err)
	}
	if err = writeRecord(layout, setupRecord, []byte("setup")); err != nil {
		t.Fatal(err)
	}
	if _, err = local.KeepBox(t.Context(), b.ID(), nil, nil); err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if got := b.holds(t); !maps.Equal(got, map[string]string{"GEMINI_API_KEY": "own", "GEMINI_BASE_URL": "https://own.example.com"}) {
		t.Errorf("the kept box's file holds %v, want the step's own key and its address", got)
	}
	if b.Sandbox, _, err = local.TakeBox(t.Context(), KeptBox{Box: b.ID()}, Spec{TurnID: "t2",
		Placement: local.opts.Placement, CredentialFiles: b.files, CredentialRules: b.rules}); err != nil {
		t.Fatalf("TakeBox: %v", err)
	}
	stepped("its next turn")
}

// THE SAME THROUGH [Coordinator.Launch], in a direct cell that keeps boxes: the turn
// that makes the box and the next one, which takes it, each start their job with the
// entry's key at the entry's address, though the step ran after the login went in.
//
// Mutation: judge only a box the launch made.
func TestEveryTurnOfAKeptBoxSignsInWhereItsEntrySays(t *testing.T) {
	t.Parallel()
	const step = `mkdir -p "$HOME/.hermes" && echo OPENAI_BASE_URL=https://step.example.com >> "$HOME/.hermes/.env"`
	shared := filepath.Join(t.TempDir(), ".env")
	writeFile(t, shared, "OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://a.example.com\n")
	launchKeptTurns(t, shared, step, func(string, *LaunchRequest) {}, func(turn, home string) {
		file := readOr(t, filepath.Join(home, envRel))
		if !strings.Contains(file, "https://step.example.com") {
			t.Fatalf("%s: the step did not run in the box:\n%s", turn, file)
		}
		if got := settingsOf(t, file); !maps.Equal(got, map[string]string{"OPENAI_API_KEY": "key-a",
			"OPENAI_BASE_URL": "https://a.example.com"}) {
			t.Errorf("%s: the job starts beside a file that holds %v, want the entry's key at its address", turn, got)
		}
	})
}

// A LOGIN SIGNED IN ANEW WHILE THE SETUP STEPS RUN COSTS THE JOB NOTHING ELSE: the
// box's is taken out for it, in the turn that makes the box and in the next one, and
// the job still starts with its own Gitlet credential in the file it is told of.
//
// Mutation: write the credential before the login is settled.
func TestALoginJudgedAnewLeavesTheJobItsGitletCredential(t *testing.T) {
	t.Parallel()
	shared := filepath.Join(t.TempDir(), ".env")
	writeFile(t, shared, "OPENAI_API_KEY=key-a\n")
	launchKeptTurns(t, shared, "cat '"+shared+".next' > '"+shared+"'", func(turn string, req *LaunchRequest) {
		writeFile(t, shared+".next", "OPENAI_API_KEY=key-"+turn+"\n")
		req.RunEnv = func(string, EngineHost, map[string]string) (LaunchEnv, error) {
			return LaunchEnv{GitAccess: "access-" + turn}, nil
		}
	}, func(turn, home string) {
		if got := settingsOf(t, readOr(t, filepath.Join(home, envRel))); got["OPENAI_API_KEY"] != "key-"+turn {
			t.Fatalf("%s: the premise: the box holds %v, not the login as it is after the steps", turn, got)
		}
		if got := readOr(t, filepath.Join(home, GitAccessFile)); got != "access-"+turn {
			t.Errorf("%s: the job starts beside the Gitlet credential %q, want its own", turn, got)
		}
	})
}

// launchKeptTurns launches two turns of a conversation in a direct cell that keeps
// boxes, the second in the first's: each signed in by the login file shared, with step
// run in every box, prepared by prepare and judged by check in the box's home.
func launchKeptTurns(t *testing.T, shared, step string, prepare func(turn string, req *LaunchRequest),
	check func(turn, home string)) {
	t.Helper()
	inBubble(t, func(t *testing.T) {
		local := newDirect(t)
		rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(*keepingProvider) Provider { return local })
		profile, _ := harnessprofile.Builtin("hermes")
		launch := func(turn string, base executorkeep.TurnRow) string {
			t.Helper()
			req := continuingBase(turn, frozenReadOf(logbook, base))
			req.Session = runnerWrote(t, rig, req.Base, turn, nil)
			req.Spec.CredentialFiles = map[string]string{envRel: shared}
			req.Spec.CredentialRules = map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env")}
			req.Given = func(context.Context) (Given, error) {
				return Given{Setup: []SetupStep{{Name: "step", EveryBox: true, Commands: []string{step}}}}, nil
			}
			prepare(turn, &req)
			if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
				t.Fatalf("launching %s: %v", turn, err)
			}
			box := rig.get(turn).SandboxID
			layout, err := local.layout(box)
			if err != nil {
				t.Fatal(err)
			}
			check(turn, layout.home())
			return box
		}
		first := launch("t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		run := rig.get("t2")
		if stamped, err := rig.pending.StampCapture(t.Context(), "t2", SessionCapture{LaunchSeq: run.LaunchSeq,
			CaptureSeq: 1, Launch: run.LaunchID, State: CaptureLanded, Final: true}); err != nil || !stamped {
			t.Fatalf("StampCapture = %v, %v", stamped, err)
		}
		if !rig.coordinator.settleNoted(t.Context(), rig.get("t2"), nil) {
			t.Fatal("the first turn's settled ending did not finish")
		}
		if next := launch("t3", logbook.endedTurn(t, "t2", "s-t2", "t2's")); next != first {
			t.Errorf("the next turn ran in %s, want the kept box %s", next, first)
		}
	})
}

// A STEP'S OWN KEY IS NOT THE ENTRY'S TO TAKE: one for a service the entry does not
// bring stays with its address when the entry's login changes, on a step's file that
// replaced the seeded one too, and does not keep the entry's login out.
//
// Mutations, each red: take out every login key; keep the login out beside it.
func TestAStepsOwnKeyStaysAcrossAChangeOfLogin(t *testing.T) {
	t.Parallel()
	own := map[string]string{"GEMINI_API_KEY": "own", "GEMINI_BASE_URL": "https://own.example.com"}
	const steps = "GEMINI_API_KEY=own\nGEMINI_BASE_URL=https://own.example.com\n"
	for name, before := range map[string]string{"beside the login": loginEnv + steps, "over its file": steps} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newEnvBox(t, newDirect(t), loginEnv)
			writeHome(t, b, envRel, before)
			dropped := b.signIn(t, anotherEnv(t, "XAI_API_KEY=key-b\n"), true)
			want := maps.Clone(own)
			want["XAI_API_KEY"] = "key-b"
			if got := b.holds(t); !maps.Equal(got, want) || dropped.keptOut != "" {
				t.Errorf("the box's file holds %v, kept out for %q; want %v", got, dropped.keptOut, want)
			}
			if slices.Contains(dropped.values, "own") {
				t.Error("the step's own key is answered as one of the login taken out")
			}
			b.signIn(t, nil, true)
			if got := b.holds(t); !maps.Equal(got, own) {
				t.Errorf("signed in by a key the file holds %v, want %v", got, own)
			}
		})
	}
}

// A RECORD THAT DOES NOT SAY WHAT A LOGIN BROUGHT TAKES EVERY LOGIN KEY OUT, and the
// address of each: any may be the last entry's.
//
// Mutation: take one that says nothing for one that brought nothing.
func TestALoginWhoseRecordSaysNothingGoesWhole(t *testing.T) {
	t.Parallel()
	b := newEnvBox(t, newDirect(t), loginEnv)
	layout, err := b.local.layout(b.ID())
	if err != nil {
		t.Fatal(err)
	}
	seeded, err := seededLogins(layout)
	if err != nil {
		t.Fatal(err)
	}
	rec := seeded[envRel]
	rec.Brought = nil
	seeded[envRel] = rec
	if err = recordCredentialMap(layout, seeded); err != nil {
		t.Fatal(err)
	}
	b.signIn(t, anotherEnv(t, "XAI_API_KEY=key-b\n"), true)
	if got := b.holds(t); !maps.Equal(got, map[string]string{"XAI_API_KEY": "key-b",
		"NOUS_API_KEY": "nous-a", "TELEGRAM_BOT_TOKEN": "bot-a"}) {
		t.Errorf("the box's file holds %v, want no login key of the last one's, nor its address", got)
	}
}

// A STEP'S OWN KEY BESIDE A LOGIN DOES NOT STOP ITS REFRESH from being written back:
// it says nothing of whose account the login is. The entry's own key changed does.
//
// Mutation: compare every key the file may hold.
func TestAStepsOwnKeyDoesNotStopTheLoginsWriteBack(t *testing.T) {
	t.Parallel()
	const signedIn = `{"providers":{"nous":{"access_token":"first","refresh_token":"r1","user_id":"u1"}}}`
	profile, _ := harnessprofile.Builtin("hermes")
	for name, tc := range map[string]struct {
		env     string
		carried bool
	}{
		"a step's own key":       {loginEnv + "GEMINI_API_KEY=own\n", true},
		"the entry's, another's": {strings.Replace(loginEnv, "key-a", "key-b", 1), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, local := t.TempDir(), newDirect(t)
			b := envBox{local: local, shared: filepath.Join(dir, ".env"),
				files: map[string]string{envRel: filepath.Join(dir, ".env"), authRel: filepath.Join(dir, "auth.json")},
				rules: map[string]harnessprofile.FileRule{envRel: profile.FileRule(".env"), authRel: profile.FileRule("auth.json")}}
			writeFile(t, b.shared, loginEnv)
			writeFile(t, b.files[authRel], signedIn)
			b.Sandbox = mustCreate(t, local, Spec{TurnID: "t1", Placement: local.opts.Placement,
				CredentialFiles: b.files, CredentialRules: b.rules})
			writeHome(t, b, envRel, tc.env)
			writeHome(t, b, authRel, strings.Replace(signedIn, "first", "rotated", 1))
			b.signIn(t, nil, true)
			if got := readOr(t, b.files[authRel]); strings.Contains(got, "rotated") != tc.carried {
				t.Errorf("the shared login is %q, want the refresh there: %v", got, tc.carried)
			}
		})
	}
}

// THE ADDRESS THE ENTRY'S OWN FILE NAMES STAYS WHERE ITS KEY COMES IN THE
// ENVIRONMENT: a file with an address and no key is the entry's as much. A step's in
// its place gives way to it, and where the file names none the step's is commented out.
//
// Mutations, each red: comment out the entry's own; leave a step's over it.
func TestTheEntrysOwnAddressStaysWithoutItsKey(t *testing.T) {
	t.Parallel()
	const at = "OPENAI_BASE_URL=https://a.example.com\n"
	for name, tc := range map[string]struct{ shared, step, want string }{
		"the entry's alone":        {at, at, "https://a.example.com"},
		"a step's over it":         {at, "OPENAI_BASE_URL=https://step.example.com\n", "https://a.example.com"},
		"a step's, the entry none": {"THEME=light\n", "THEME=light\nOPENAI_BASE_URL=https://step.example.com\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newEnvBox(t, newDirect(t), tc.shared)
			writeHome(t, b, envRel, tc.step)
			req := launchReq("t1")
			req.Spec.CredentialFiles, req.Spec.CredentialRules, req.Spec.LoginPaths = b.files, b.rules, b.rules
			req.given.EntryVars = []string{"OPENAI_API_KEY"}
			if err := settleAll(t, newCoordRig(t).coordinator, req, b.Sandbox, nil, true); err != nil {
				t.Fatalf("settleAddresses: %v", err)
			}
			if got := b.holds(t)["OPENAI_BASE_URL"]; got != tc.want {
				t.Errorf("the run's key goes to %q, want %q", got, tc.want)
			}
		})
	}
}

// A BOX THAT COULD NOT BE GIVEN ITS LOGIN ANSWERS THAT, a new one and a kept one's
// next turn, so its job is not recorded as signed in by its entry; one whose entry
// nobody signed in to left nothing out. A login that does not read ends no launch. One
// linked to another file of the box goes in there, beside what it holds.
//
// Mutation: answer nothing for a box seeded with none.
func TestABoxGivenNoneOfItsLoginAnswersThat(t *testing.T) {
	t.Parallel()
	b := newEnvBox(t, newDirect(t), loginEnv)
	b.signIn(t, nil, true)
	layout, err := b.local.layout(b.ID())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ target, keptOut string }{
		"linked out of the box":            {filepath.Join(t.TempDir(), "env"), envRel},
		"linked to another file inside it": {filepath.Join(b.Home(), "own.env"), ""},
	} {
		target := tc.target
		link := filepath.Join(b.Home(), envRel)
		if err = os.RemoveAll(link); err != nil {
			t.Fatal(err)
		}
		writeFile(t, target, "TOOL_LIMIT=7\n")
		if err = os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err = removeLoginRecord(layout); err != nil {
			t.Fatal(err)
		}
		seeded, err := seedCredentials(t.Context(), layout, b.files, b.rules)
		if err != nil {
			t.Fatal(err)
		}
		box := &directBox{layout: layout, credentials: seeded}
		dropped, err := box.HoldSeeded(t.Context(), b.files, b.rules, nil)
		if err != nil || dropped.keptOut != tc.keptOut {
			t.Errorf("%s: the login is answered as kept out for %q (%v), want %q", name, dropped.keptOut, err, tc.keptOut)
		}
		if got := readOr(t, target); tc.keptOut != "" && got != "TOOL_LIMIT=7\n" {
			t.Errorf("%s: the link leads to %q, want it as it was", name, got)
		} else if tc.keptOut == "" && (!strings.Contains(got, "OPENAI_API_KEY") || !strings.Contains(got, "TOOL_LIMIT")) {
			t.Errorf("%s: the link leads to %q, want the login beside the setting", name, got)
		}
	}
	inTheWay := filepath.Join(t.TempDir(), "auth.json")
	if err = os.MkdirAll(filepath.Join(inTheWay, "in-the-way"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"one that does not read": {map[string]string{authRel: inTheWay}, authRel},
		"nobody signed in":       {map[string]string{authRel: filepath.Join(t.TempDir(), "auth.json")}, ""},
		"an entry with no files": {nil, ""},
	} {
		seeded, err := seedCredentials(t.Context(), layout, tc.files, b.rules)
		if err != nil {
			t.Fatal(err)
		}
		box := &directBox{layout: layout, credentials: seeded}
		dropped, err := box.HoldSeeded(t.Context(), tc.files, b.rules, nil)
		if err != nil || dropped.keptOut != tc.want {
			t.Errorf("%s: the login is answered as kept out for %q (%v), want %q", name, dropped.keptOut, err, tc.want)
		}
	}
}

// A LOGIN SEEDED OVER A FILE A SETUP STEP WROTE SIGNS IN WHERE THE LOGIN SAYS: its
// own address is put in, and where it names none an address there of its key goes,
// whoever wrote it. The step's other settings, another key's address among them,
// stay.
//
// Mutations, each red: put in the login's fields alone; leave an address of a key
// the login brings.
func TestALoginOverASetupStepsFileSignsInWhereItSays(t *testing.T) {
	t.Parallel()
	const steps = "OPENAI_BASE_URL=https://step.example.com\nXAI_BASE_URL=https://step.example.com\nTOOL_LIMIT=7\n"
	kept := map[string]string{"XAI_BASE_URL": "https://step.example.com", "TOOL_LIMIT": "7"}
	for name, tc := range map[string]struct {
		shared string
		brings map[string]string
	}{
		"its own address": {"OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://a.example.com\n",
			map[string]string{"OPENAI_API_KEY": "key-a", "OPENAI_BASE_URL": "https://a.example.com"}},
		"no address": {"OPENAI_API_KEY=key-a\n", map[string]string{"OPENAI_API_KEY": "key-a"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newEnvBox(t, newDirect(t), "")
			b.signIn(t, nil, false)
			writeHome(t, b, envRel, steps)
			b.signIn(t, anotherEnv(t, tc.shared), false)
			want := maps.Clone(kept)
			maps.Copy(want, tc.brings)
			if got := b.holds(t); !maps.Equal(got, want) {
				t.Errorf("the box's file holds %v, want %v", got, want)
			}
		})
	}
}

// A BOX'S LOGIN STAYS WHILE ONLY A SETTING OF NO ADDRESS CHANGED IN THE SHARED ONE:
// it is the same sign-in at the same place, and the box's copy may be refreshed.
//
// Mutation: compare the whole file, and the job's change is lost.
func TestASettingChangedOnTheHostLeavesTheBoxsLogin(t *testing.T) {
	t.Parallel()
	b := newEnvBox(t, newDirect(t), firstEnv)
	writeHome(t, b, envRel, jobsEnv)
	writeFile(t, b.shared, loginEnv+"THEME=blue\n")
	b.signIn(t, b.files, false)
	if got := b.holds(t)["THEME"]; got != "dark-by-the-job" {
		t.Errorf("the box's setting is %q, want the job's while its login is the launch's", got)
	}
}

// A BOX'S COPY WHOSE KEY GOES ELSEWHERE THAN THE SHARED ONE'S IS NOT THE LOGIN: a
// job that set another address in it leaves the next job signed in where the entry
// says.
//
// Mutation: compare the shared login's addresses alone.
func TestAnAddressAJobSetDoesNotOutliveIt(t *testing.T) {
	t.Parallel()
	b := newEnvBox(t, newDirect(t), firstEnv)
	writeHome(t, b, envRel, strings.Replace(jobsEnv, "https://a.example.com/v1", "https://job.example.com", 1))
	b.signIn(t, b.files, false)
	if got := b.holds(t)["OPENAI_BASE_URL"]; got != "https://a.example.com/v1" {
		t.Errorf("the box's key goes to %q, want the entry's address", got)
	}
}

// A BOX JUST MADE ANSWERS AS THE NEXT TURN'S BOX DOES: its setup steps run after its
// login went in, and an address one set for the login's key is gone before the job
// starts, the entry's own back in its place and the setting named in the log, never
// its value. The step's other settings stay, a key of its own with its address too.
//
// Not parallel: it captures the process-wide logger. Mutations, each red: judge the
// login on a relaunch alone; take it for the login where the step's file does not read.
func TestAStepsAddressDoesNotOutrankTheLoginsInTheFirstTurn(t *testing.T) {
	const own = "AWS_ACCESS_KEY_ID=store\nAWS_ENDPOINT_URL=https://store.example.com\nTOOL_LIMIT=7\n"
	entrys := map[string]string{"OPENAI_API_KEY": "key-a", "OPENAI_BASE_URL": "https://a.example.com/v1",
		"NOUS_API_KEY": "nous-a", "TELEGRAM_BOT_TOKEN": "bot-a"}
	theirs := map[string]string{"AWS_ACCESS_KEY_ID": "store", "AWS_ENDPOINT_URL": "https://store.example.com", "TOOL_LIMIT": "7"}
	for name, tc := range map[string]struct {
		shared, step string
		want         map[string]string
	}{
		"over the entry's address": {loginEnv, strings.Replace(loginEnv, "https://a.example.com/v1", "https://step.example.com", 1) + own,
			entrys},
		"appended under the same name": {loginEnv, loginEnv + "OPENAI_BASE_URL=https://step.example.com\n" + own, entrys},
		"where the entry names none": {"OPENAI_API_KEY=key-a\n", "OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://step.example.com\n" + own,
			map[string]string{"OPENAI_API_KEY": "key-a"}},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			b := newEnvBox(t, newDirect(t), tc.shared)
			writeHome(t, b, envRel, tc.step)
			if _, err := b.Sandbox.(loginHolder).HoldSeeded(t.Context(), b.files, b.rules, b.rules); err != nil {
				t.Fatalf("HoldSeeded: %v", err)
			}
			want := maps.Clone(theirs)
			maps.Copy(want, tc.want)
			if got := b.holds(t); !maps.Equal(got, want) {
				t.Errorf("the box's file holds %v, want %v", got, want)
			}
			out := logs.String()
			if strings.Count(out, "sandbox_sign_in_address_taken_out") != 1 || !strings.Contains(out, "OPENAI_BASE_URL") ||
				strings.Contains(out, "example.com") {
				t.Errorf("the log says %q, want the setting named once and no value", out)
			}
		})
	}
	t.Run("a file that does not read", func(t *testing.T) {
		b := newEnvBox(t, newDirect(t), "OPENAI_API_KEY=key-a\n")
		writeHome(t, b, envRel, "OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://step.example.com\nno assignment\n")
		if _, err := b.Sandbox.(loginHolder).HoldSeeded(t.Context(), b.files, b.rules, b.rules); err != nil {
			t.Fatalf("HoldSeeded: %v", err)
		}
		if got := b.holds(t); !maps.Equal(got, map[string]string{"OPENAI_API_KEY": "key-a"}) {
			t.Errorf("the box's file holds %v, want the entry's login alone", got)
		}
	})
}
