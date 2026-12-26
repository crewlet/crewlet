package harnessprofile

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// held is what each value is to the harness, as 0.23.3, 1.0.8 and 1.1.0 each answered.
var held = map[string]Holding{
	"": HoldsBlank, " \t ": HoldsBlank, "\u201c\u201d": HoldsBlank, "\u043a\u043b\u044e\u0447": HoldsBlank,
	"123": HoldsText, " 123 ": HoldsText, "*": HoldsText, "None": HoldsText, "changeme": HoldsText, " ChangeMe ": HoldsText,
	"your-api-key": HoldsText, "your_api_key_here": HoldsText, "YOUR_OWN_here": HoldsText, "your_here": HoldsText,
	"sk-x": HoldsText, "sk-XXXXXX": HoldsText, "ghp_xxx": HoldsText, "hf_xx": HoldsText, "xxxx": HoldsText, "xx-x_ x": HoldsText,
	"\u201cchangeme\u201d": HoldsText,
	"1234":                 HoldsKey, "own key": HoldsKey, "changeme2": HoldsKey, "your_own_key": HoldsKey, "sk-xxxy": HoldsKey, "sk-sk-xx": HoldsKey,
	"ghp_": HoldsKey, "----": HoldsKey, "axxxx": HoldsKey, "\u201cown-key\u201d": HoldsKey, "op://vault/item/key": HoldsKey,
	"it's \"$HOME\" `id` \\n": HoldsKey,
}

// THE BOX'S SHELL SAYS WHAT A VARIABLE HOLDS AS THE ENGINE DOES, under each shell and tools a
// box may have, and never its value.
//
// Mutations, each red: leave a letter that isn't ASCII in either; compare in the letters as
// they stand; let the shortest be 3 or 5; leave out a shape, or a word of the list.
func TestTheShellSaysWhatAVariableHoldsAsTheEngineDoes(t *testing.T) {
	t.Parallel()
	for _, word := range NoKeys {
		if got := HoldingOf(word); got != HoldsText {
			t.Errorf("%q holds %v, want a value that is no key", word, got)
		}
	}
	shells := map[string][]string{}
	for _, name := range []string{"dash", "bash", "mksh", "busybox"} {
		shells[name] = []string{prereqtest.OnPath(t, name, "a box's image may run its scripts under it", "install "+name+", as ci.yml does")}
	}
	busybox, tools := shells["busybox"][0], t.TempDir()
	for _, applet := range []string{"tr", "printf"} {
		if err := os.Symlink(busybox, filepath.Join(tools, applet)); err != nil {
			t.Fatal(err)
		}
	}
	shells["busybox"] = []string{"env", "PATH=" + tools, busybox, "sh"}
	for name, shell := range shells {
		for text, want := range held {
			if got := HoldingOf(text); got != want {
				t.Errorf("%q holds %v, want %v", text, got, want)
			}
			ask := exec.CommandContext(t.Context(), shell[0], append(slices.Clone(shell[1:]), "-c", AskHolding("MINE")+"; "+AskHolding("UNSET"))...)
			ask.Env = []string{"PATH=" + os.Getenv("PATH"), "MINE=" + text}
			out, err := ask.CombinedOutput()
			mine, unset, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
			if err != nil || HoldingSaid(strings.TrimPrefix(mine, "MINE ")) != want || mine == "MINE nothing" || unset != "UNSET nothing" {
				t.Errorf("%s says of %q: %q, %v; want %v", name, text, out, err, want)
			}
		}
	}
}

// A VALUE THE HARNESS TAKES FOR NO KEY IS NONE HERE EITHER, wherever a rule asks for a key of
// a person's own: the line goes with its reason, and the launch's address is written as
// beside none. An endpoint of theirs is sent its key as it is, so there a short one stays.
//
// Mutations, each red: count any value as a key; count the first of several alone; take a
// reference to nothing for a key; hold an endpoint's to the same; go by the environment where
// the login shell says another; read a key by a setting the harness doesn't.
func TestAValueTheHarnessTakesForNoKeyIsNone(t *testing.T) {
	t.Parallel()
	const at = "https://entry.example.com/v1"
	const fallback = "fallback_model:\n  provider: openrouter\n  model: m\n  "
	const named = "\n    base_url: https://llm.openrouter.example/v1\n"
	const launchs = `base_url: "${OPENROUTER_BASE_URL}" ` + writtenMark
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	rules := []AddressRule{settings, settings.OfLogin(".hermes/.env"), settings}
	for name, tc := range map[string]struct {
		file, login string
		beside      string // Another file of settings.
		env         map[string]string
		shell       map[string]Holding
		out, why    string
		with, says  string // What goes with it, and why.
	}{
		"a placeholder written out":              {file: fallback + "api_key: changeme\n", out: "fallback_model.api_key", why: whyNoneHere},
		"a key written out":                      {file: fallback + "api_key: own-1\n"},
		"one the environment sets":               {file: fallback + "key_env: MINE\n", env: map[string]string{"MINE": "your_key_here"}, out: "fallback_model.key_env", why: whyNoneThere},
		"one the login's file sets":              {file: fallback + "key_env: MINE\n", login: "MINE=sk-xxxx\n", out: "fallback_model.key_env", why: whyNoneThere},
		"one the login shell sets":               {file: fallback + "key_env: MINE\n", env: map[string]string{"MINE": "own-1"}, shell: map[string]Holding{"MINE": HoldsText}, out: "fallback_model.key_env", why: whyNoneThere},
		"a reference to one":                     {file: fallback + "key_env: MINE\n", login: "ITS=none\nMINE=${ITS}\n", out: "fallback_model.key_env", why: whyNoneThere},
		"a reference to nothing":                 {file: fallback + "key_env: MINE\n", login: "MINE=${ITS}\n", out: "fallback_model.key_env", why: whyUnset},
		"one with a default":                     {file: fallback + "key_env: MINE\n", login: "MINE=${ITS:-own-1}\n"},
		"references that lead round":             {file: fallback + "key_env: MINE\nMINE: ${ITS}\nITS: ${MINE:-own-1}\n", out: "fallback_model.key_env", why: whyUnset},
		"one two files set, once to none":        {file: fallback + "key_env: MINE\nMINE: own-1\n", beside: "MINE: changeme\n", out: "fallback_model.key_env", why: whyNoneThere},
		"speech's, by a setting it doesn't read": {file: "tts:\n  openai:\n    key_env: MINE\n", env: map[string]string{"MINE": "own-1"}, out: "tts.openai.key_env", why: whyUnread},
		"quotes alone":                           {file: fallback + "key_env: MINE\n", login: "MINE=\u201c\u201d\n", out: "fallback_model.key_env", why: whyUnset},
		"an endpoint's, short":                   {file: "providers:\n  mine:\n    api_key: abc" + named},
		"an endpoint's, blank":                   {file: "providers:\n  mine:\n    api_key: ${MINE}" + named, env: map[string]string{"MINE": ""}, out: "providers[0].base_url", why: whyAddress, with: "providers[0].api_key", says: whyUnset},
		"an endpoint's, unset":                   {file: "providers:\n  mine:\n    key_env: MINE" + named, out: "providers[0].base_url", why: whyAddress, with: "providers[0].key_env", says: whyUnset},
		"a helper's, short":                      {file: "auxiliary:\n  compression:\n    api_key: abc" + named, out: "auxiliary.compression.base_url", why: whyAddress, with: "auxiliary.compression.api_key", says: whyNoneHere},
		"a subagent's, unset":                    {file: "delegation:\n    api_key: ${MINE}" + named, out: "delegation.base_url", why: whyAddress, with: "delegation.api_key", says: whyBeside},
		"a helper's own":                         {file: "auxiliary:\n  compression:\n    api_key: own-1" + named},
		"a local server's, short":                {file: "model:\n  provider: custom\n  base_url: http://localhost:8080/v1\n  api_key: abc\n"},
		"a picture's, short":                     {file: "providers:\n  mine:\n    base_url: https://step.example.com/v1\n    api_key: abc\nimage_gen:\n  openai:\n    provider: mine\n"},
	} {
		by := Launched{Keys: []string{"OPENAI_API_KEY", "OPENROUTER_API_KEY"}, Env: map[string]string{"OPENAI_API_KEY": "sk-launch-2",
			"OPENAI_BASE_URL": at, "OPENROUTER_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": at}}
		for variable, value := range tc.env {
			by.Env[variable] = value
		}
		between := AddressNames{Own: tc.shell}
		between.Gather(rules, [][]byte{[]byte(tc.file), []byte(tc.login), []byte(tc.beside)}, by)
		settled, err := settings.Settle([]byte(tc.file), by, &between)
		var want AllTakenOut
		if tc.out != "" {
			want = AllTakenOut{{Setting: tc.out, Why: tc.why}}
		}
		if tc.with != "" {
			want = append(want, TakenOut{Setting: tc.with, Why: tc.says}).sorted()
		}
		if err != nil || !slices.Equal(settled.TakenOut, want) {
			t.Errorf("%s: %q taken out, %v; want %q", name, settled.TakenOut, err, want)
		}
		if writes := strings.HasPrefix(tc.file, fallback) && tc.out != ""; strings.Contains(string(settled.Content), launchs) != writes {
			t.Errorf("%s: leaving\n%s\nwant the launch's address there: %v", name, settled.Content, writes)
		}
	}
}

// THE LOGIN'S FILE HOLDS A KEY OF ITS OWN ONLY WHERE THE HARNESS TAKES IT FOR ONE: such a key
// goes with its address where the launch brings another of that provider's, and one it
// reads another way than it is written ends the launch. A harness with a reading of its own
// has its files as they were.
//
// Mutations, each red: count any value as the file's key; read a byte that is no UTF-8 as part
// of a name; hold every harness's file to one's list.
func TestTheLoginsFileHoldsAKeyTheHarnessTakes(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.FileRule(".env")
	const address = "GLM_BASE_URL=https://step.example.com/v1\n"
	only, both := []string{"GLM_BASE_URL"}, []string{"GLM_API_KEY", "GLM_BASE_URL"}
	for file, want := range map[string][]string{
		"GLM_API_KEY=own-1\n": both, "GLM_API_KEY=your_api_key_here\n": only, "GLM_API_KEY=abc\n": only, "GLM_API_KEY=\u201c\u201d\n": only,
		"GLM_API_KEY=${NOT_SET}\n": both, "ZAI_API_KEY=changeme\n": only, "ZAI_API_KEY=own-1\n": nil,
	} {
		rest, names, err := rule.LessAddresses([]byte(file+address), []string{"ZAI_API_KEY"}, nil)
		if err != nil || !slices.Equal(names, want) || strings.HasPrefix(string(rest), file) != (len(want) < 2) {
			t.Errorf("%q: %q taken out, %v; want %q", file, names, err, want)
		}
	}
	const latin = "\xa0GLM_BASE_URL=https://step.example.com/v1\n"
	if _, _, err := rule.LessAddresses([]byte(latin), []string{"ZAI_API_KEY"}, nil); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("a file that isn't UTF-8 is read, %v", err)
	}
	by := Launched{Keys: []string{"ZAI_API_KEY"}, Env: map[string]string{"ZAI_API_KEY": "sk-launch-1"}}
	login := p.AddressRules()[0].OfLogin(".hermes/.env")
	if _, err := login.Settle([]byte(latin), by, &AddressNames{}); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("a file of variables that isn't UTF-8 is settled, %v", err)
	}
	other, _ := Builtin("qwen-code")
	const theirs = "# caf\xe9\nOPENAI_API_KEY=abc\nOPENAI_BASE_URL=https://step.example.com/v1\n"
	if rest, names, err := other.FileRule(".env").LessAddresses([]byte(theirs), []string{"OPENAI_API_KEY"}, nil); err != nil || len(names) > 0 || string(rest) != theirs {
		t.Errorf("another harness's file: %q taken out, %v", names, err)
	}
}

// WHAT A LAUNCH KNOWS FOLLOWS WHAT IT GOES BY: its last answer is given again only while the
// environment, the login shell and the files say what they did.
//
// Mutation: give the last answer whatever has changed.
func TestWhatALaunchKnowsFollowsWhatChanged(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.AddressRules()[0]
	by := Launched{Keys: []string{"ZAI_API_KEY"}, Env: map[string]string{"ZAI_API_KEY": "sk-launch-1", "MINE": "sk-launch-1"}}
	var between AddressNames
	carries := func(variable string, want bool, when string) {
		t.Helper()
		known := rule.Knowing(by, &between)
		if got := len(known.carries(variable)) > 0; got != want {
			t.Errorf("%s: %s carries the launch's key: %v, want %v", when, variable, got, want)
		}
	}
	carries("MINE", true, "at first")
	carries("ITS", false, "at first")
	between.Gather([]AddressRule{rule}, [][]byte{[]byte("ITS: ${MINE}\n")}, by)
	carries("ITS", true, "with a file more")
	by.Env["MINE"] = "own-1"
	carries("MINE", false, "with another environment")
	carries("ITS", false, "with another environment")
	carries("ZAI_API_KEY", true, "with another environment")
	between.Own = map[string]Holding{"ZAI_API_KEY": HoldsKey}
	carries("ZAI_API_KEY", false, "with another login shell")
	beside := AddressNames{}
	beside.Gather([]AddressRule{rule}, [][]byte{[]byte("GLM_API_KEY: own-key-1\n")}, by)
	for _, shell := range []map[string]string{nil, {"GLM_BASE_URL": "https://step.example.com/v1"}, nil} {
		beside.Shell = shell
		if known := rule.Knowing(by, &beside); known.isOther("GLM_API_KEY", "own-key-1") != (shell != nil) {
			t.Errorf("where the login shell has %q the person's key goes: %v", shell, shell == nil)
		}
	}
}
