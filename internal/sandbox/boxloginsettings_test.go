package sandbox

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/envfile"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// envRel is where Hermes keeps its keys, in the file it reads its settings from.
const envRel = ".hermes/.env"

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
	vars, err := envfile.ReadFile([]byte(readOr(t, filepath.Join(b.Home(), envRel))))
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
	if _, err = local.KeepBox(t.Context(), b.ID(), nil); err != nil {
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
