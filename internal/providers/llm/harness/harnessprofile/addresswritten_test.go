package harnessprofile

import (
	"maps"
	"strings"
	"testing"
)

// settledAlone is [AddressRule.Settle] of Hermes's settings where no other file says more.
func settledAlone(t *testing.T, content string, by Launched, ids map[string]string) (Settled, error) {
	t.Helper()
	p, _ := Builtin("hermes")
	rule := p.AddressRules()[0]
	between := AddressNames{IDs: ids}
	between.Gather([]AddressRule{rule}, [][]byte{[]byte(content)}, by)
	return rule.Settle([]byte(content), by, &between)
}

// AN ENTRY WITH NO ADDRESS IS GIVEN THE LAUNCH'S FOR ITS KEY, on a line of its own with every other byte as it was, and a second launch changes nothing.
//
// Mutations, each red: write none; the address and not the reference; one beside an address
// that is there; beside a key of a person's own; for a provider the profile doesn't list
// there; for a launch that says no address, or brings no key; beside an endpoint of that name.
func TestAnEntryWithNoAddressIsGivenTheLaunchs(t *testing.T) {
	t.Parallel()
	router := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{"OPENROUTER_BASE_URL": "https://entry.example.com/v1"}}
	zai := Launched{Keys: []string{"GLM_API_KEY"}, Env: map[string]string{"GLM_BASE_URL": "https://entry.example.com/v4"}}
	openai := Launched{Keys: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_BASE_URL": "https://entry.example.com/v1"}}
	line := func(variable string) string { return `base_url: "${` + variable + `}" ` + writtenMark + "\n" }
	or, glm, oai := line("OPENROUTER_BASE_URL"), line("GLM_BASE_URL"), line("OPENAI_BASE_URL")
	for name, tc := range map[string]struct {
		by         Launched
		file, want string
		ids        map[string]string
	}{
		"a fallback": {by: router, file: "# mine\nfallback_providers:\n  - provider: openrouter # cheap\n    model: m2\nx: 1\n",
			want: "# mine\nfallback_providers:\n  - provider: openrouter # cheap\n    " + or + "    model: m2\nx: 1\n"},
		"a fallback, the login's file naming the address": {by: Launched{Keys: router.Keys, Login: map[string]string{"OPENROUTER_BASE_URL": "digest"}},
			file: "fallback_model:\n    model: m2\n    provider: openrouter", want: "fallback_model:\n    model: m2\n    provider: openrouter\n    " + or},
		"lines that end as Windows ends them": {by: router, file: "fallback_model:\r\n  provider: openrouter\r\n  model: m2\r\n",
			want: "fallback_model:\r\n  provider: openrouter\r\n  " + strings.TrimSuffix(or, "\n") + "\r\n  model: m2\r\n"},
		"a helper, and its own fallback": {by: router,
			file: "auxiliary:\n  compression:\n    provider: openrouter\n    fallback_chain:\n      - provider: openrouter\n        model: m2\n",
			want: "auxiliary:\n  compression:\n    provider: openrouter\n    " + or + "    fallback_chain:\n      - provider: openrouter\n        " + or + "        model: m2\n"},
		"by the key's own variable": {by: router, file: "fallback_model:\n  provider: openrouter\n  key_env: OPENROUTER_API_KEY\n",
			want: "fallback_model:\n  provider: openrouter\n  " + or + "  key_env: OPENROUTER_API_KEY\n"},
		"by another variable that holds the key": {by: router, file: "MY_KEY: ${OPENROUTER_API_KEY}\nfallback_model:\n  provider: openrouter\n  key_env: MY_KEY\n",
			want: "MY_KEY: ${OPENROUTER_API_KEY}\nfallback_model:\n  provider: openrouter\n  " + or + "  key_env: MY_KEY\n"},
		"the picture helper, at OpenRouter": {by: router, file: "auxiliary:\n  vision:\n    provider: openrouter\n    model: m2\n",
			want: "auxiliary:\n  vision:\n    provider: openrouter\n    " + or + "    model: m2\n"},
		"by another name of the provider's": {by: router, file: "fallback_model:\n  provider: Router\n", ids: map[string]string{"router": "openrouter"},
			want: "fallback_model:\n  provider: Router\n  " + or},
		"the picture helper": {by: zai, file: "auxiliary:\n  vision:\n    provider: zai\n  compression:\n    provider: zai\n",
			want: "auxiliary:\n  vision:\n    provider: zai\n    " + glm + "  compression:\n    provider: zai\n"},
		"speech, beside another key": {by: Launched{Keys: append([]string{"OPENROUTER_API_KEY"}, openai.Keys...), Login: map[string]string{"OPENAI_BASE_URL": "digest"}},
			file: "tts:\n  openai:\n    voice: alloy\n", want: "tts:\n  openai:\n    " + oai + "    voice: alloy\n"},
		"speech":                 {by: openai, file: "tts:\n  openai:\n    voice: alloy\n", want: "tts:\n  openai:\n    " + oai + "    voice: alloy\n"},
		"speech, no entry":       {by: openai, file: "tts:\n  provider: openai\n  speed: 1\n", want: "tts:\n  provider: openai\n  openai:\n    " + oai + "  speed: 1\n"},
		"speech, an empty entry": {by: openai, file: "tts:\n  provider: openai\n  openai:\n", want: "tts:\n  provider: openai\n  openai:\n    " + oai},
		"in one line": {by: router, file: "fallback_providers: [{provider: openrouter, model: m2}] # cheap\n",
			want: "fallback_providers:\n  # cheap\n  - provider: openrouter\n    model: m2\n    " + or},
		"speech, in one line": {by: openai, file: "tts: {provider: openai}\n", want: "tts:\n  provider: openai\n  openai:\n    " + oai},
		"another address before": {by: router, file: "fallback_model:\n  provider: openrouter\n  base_url: https://old.example.com/v1\n",
			want: "fallback_model:\n  provider: openrouter\n  " + or + "  " + markOf(whyAddress) + "base_url: https://old.example.com/v1\n"},
		"another address before, in one line": {by: router, file: "fallback_model: {provider: openrouter, base_url: \"https://old.example.com/v1\"}\n",
			want: "fallback_model:\n  provider: openrouter\n  " + markOf(whyAddress) + "base_url: https://old.example.com/v1\n  " + or},
		"one entry of two that share": {by: router, file: "fallback_model: &f\n  provider: openrouter\nz: *f\n",
			want: "fallback_model:\n  provider: openrouter\n  " + or + "z:\n  provider: openrouter\n"},
		"the launch's address there":    {by: router, file: "fallback_model:\n  provider: openrouter\n  base_url: https://entry.example.com/v1\n"},
		"a key of a person's own":       {by: router, file: "fallback_model:\n  provider: openrouter\n  api_key: own-1\n"},
		"a variable of a person's own":  {by: router, file: "MY_KEY: own-1\nfallback_model:\n  provider: openrouter\n  key_env: MY_KEY\n"},
		"speech by one it reads as is":  {by: openai, file: "tts:\n  provider: openai\n  openai:\n    api_key: abc\n"},
		"speech by a person's own key":  {by: openai, file: "tts:\n  provider: openai\n  openai:\n    api_key: own-1\n"},
		"speech by another":             {by: openai, file: "tts:\n  provider: edge\n"},
		"another provider":              {by: router, file: "fallback_model:\n  provider: deepseek\n"},
		"an endpoint by that name":      {by: router, file: "fallback_model:\n  provider: openrouter\nproviders:\n  openrouter:\n    base_url: https://entry.example.com/v1\n"},
		"a launch that says no address": {by: Launched{Keys: router.Keys}, file: "fallback_model:\n  provider: openrouter\n"},
		"a launch by another key":       {by: Launched{Keys: zai.Keys, Env: router.Env}, file: "fallback_model:\n  provider: openrouter\n"},
	} {
		if tc.want == "" {
			tc.want = tc.file
		}
		out, err := settledAlone(t, tc.file, tc.by, tc.ids)
		if err != nil || string(out.Content) != tc.want || (len(out.Written) == 0) != !strings.Contains(tc.want, writtenMark) {
			t.Errorf("%s: %q written, %v, leaving\n%s\nwant\n%s", name, out.Written, err, out.Content, tc.want)
			continue
		}
		again, err := settledAlone(t, string(out.Content), tc.by, tc.ids)
		if err != nil || len(again.Written)+len(again.TakenOut) > 0 || string(again.Content) != tc.want {
			t.Errorf("%s, launched again: %q written, %q taken out, %v, leaving\n%s", name, again.Written, again.TakenOut, err, again.Content)
		}
	}
	out, err := settledAlone(t, "tts:\n  provider: openai\n", openai, nil)
	if want := `tts.openai.base_url: "${OPENAI_BASE_URL}"`; err != nil || strings.Join(out.Written, ",") != want {
		t.Errorf("%q written, %v; want %q, which a person can write as it stands", out.Written, err, want)
	}
}

// AN ADDRESS A LAUNCH WROTE FOLLOWS THE ENTRY'S AND GOES WITH IT: another address at the
// entry needs no edit, and a launch that brings none leaves the file as it was before.
//
// Mutations, each red: leave the line; take out one whose variable is set; or a person's own
// reference to it.
func TestAWrittenAddressGoesOnceNoLaunchBringsIt(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.AddressRules()[0]
	first := Launched{Keys: []string{"OPENROUTER_API_KEY", "OPENAI_API_KEY"},
		Env: map[string]string{"OPENROUTER_BASE_URL": "https://entry.example.com/v1", "OPENAI_BASE_URL": "https://entry.example.com/v1"}}
	for name, tc := range map[string]struct{ file, left string }{
		"a fallback": {file: "fallback_providers:\n  - provider: openrouter # cheap\n    model: m2\n"},
		"speech":     {file: "tts:\n  provider: openai\n", left: "tts:\n  provider: openai\n  openai:\n"},
		"a person's own reference": {
			file: "fallback_model:\n  provider: openrouter\n  base_url: \"${OPENROUTER_BASE_URL}\" # ours\n  model: m2\nauxiliary:\n  compression:\n    provider: openrouter\n"},
	} {
		if tc.left == "" {
			tc.left = tc.file
		}
		wrote, err := settledAlone(t, tc.file, first, nil)
		if err != nil || len(wrote.Written) != 1 {
			t.Fatalf("%s: %q written, %v", name, wrote.Written, err)
		}
		moved := Launched{Keys: first.Keys, Env: map[string]string{"OPENROUTER_BASE_URL": "https://new.example.com", "OPENAI_BASE_URL": "https://new.example.com"}}
		if out, err := settledAlone(t, string(wrote.Content), moved, nil); err != nil || string(out.Content) != string(wrote.Content) {
			t.Errorf("%s, the entry's address changed: %v, leaving\n%s\nwant it as it was", name, err, out.Content)
		}
		if out, err := rule.LessWritten(wrote.Content, Launched{}, &AddressNames{}); err != nil || string(out) != tc.left {
			t.Errorf("%s, brought no more: %v, leaving\n%s\nwant\n%s", name, err, out, tc.left)
		}
		another := Launched{Keys: []string{"XAI_API_KEY"}, Env: map[string]string{"XAI_API_KEY": "k"}}
		if out, err := settledAlone(t, string(wrote.Content), another, nil); err != nil || string(out.Content) != tc.left {
			t.Errorf("%s, a launch by another key: %v, leaving\n%s\nwant\n%s", name, err, out.Content, tc.left)
		}
	}
	flow := "fallback_providers:\n  - {provider: openrouter, base_url: \"${OPENROUTER_BASE_URL}\"} " + writtenMark + "\n"
	if out, err := rule.LessWritten([]byte(flow), Launched{}, &AddressNames{}); err != nil || string(out) != flow {
		t.Errorf("a comment that is not the setting's: %v, leaving\n%s", err, out)
	}
}

// NOTHING IS WRITTEN BESIDE A KEY OF A PERSON'S OWN, whatever the setting that names its
// variable is called, and a line written before they set it goes again: so does one whose
// entry has another provider since. A key of the launch's by another variable is none.
//
// Mutations, each red: go by the settings the profile lists alone; count each set variable
// as a person's; keep a line that is there.
func TestNoAddressIsLeftBesideAPersonsOwnKey(t *testing.T) {
	t.Parallel()
	by := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{
		"OPENROUTER_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": "https://entry.example.com/v1", "OWN_KEY": "own-1", "MY_KEY": "sk-launch-1"}}
	const model = "    model: m2\n"
	for part, file := range map[string]string{
		"a fallback":         "fallback_providers:\n  - provider: openrouter\n" + model,
		"the one fallback":   "fallback_model:\n    provider: openrouter\n" + model,
		"a helper":           "auxiliary:\n  compression:\n    provider: openrouter\n" + model,
		"the picture helper": "auxiliary:\n  vision:\n    provider: openrouter\n" + model,
	} {
		wrote, err := settledAlone(t, file, by, nil)
		if err != nil || len(wrote.Written) != 1 {
			t.Fatalf("%s: %q written, %v", part, wrote.Written, err)
		}
		for _, setting := range []string{"key_env", "api_key_env", "keyEnv", "apiKeyEnv", "some_new_key_env"} {
			own := "    " + setting + ": OWN_KEY\n"
			for when, content := range map[string]string{"before": file, "after": string(wrote.Content)} {
				if part == "the picture helper" && (setting == "key_env" || setting == "api_key_env") {
					continue // Given its provider's own (TestAKeyOfAPersonsOwnHasAnAddressWhereItNeedsOne).
				}
				out, err := settledAlone(t, content+own, by, nil)
				if err != nil || string(out.Content) != file+own {
					t.Errorf("%s, %s set %s the launch wrote: %v, leaving\n%s\nwant\n%s", part, setting, when, err, out.Content, file+own)
				}
			}
			theirs := "    " + setting + ": MY_KEY\n"
			if out, err := settledAlone(t, file+theirs, by, nil); err != nil || string(out.Content) != string(wrote.Content)+theirs {
				t.Errorf("%s, %s naming the launch's key: %v, leaving\n%s\nwant the address written", part, setting, err, out.Content)
			}
		}
		if part == "a fallback" { // Beside another entry's, which stays.
			both, err := settledAlone(t, file+"  - provider: openrouter\n"+model, by, nil)
			if err != nil || len(both.Written) != 2 {
				t.Fatalf("%s: %q written, %v", part, both.Written, err)
			}
			if out, err := settledAlone(t, string(both.Content)+"    key_env: OWN_KEY\n", by, nil); err != nil || strings.Count(string(out.Content), writtenMark) != 1 {
				t.Errorf("a key set for one of two: %v, leaving\n%s", err, out.Content)
			}
		}
		moved := strings.Replace(string(wrote.Content), "provider: openrouter", "provider: xai", 1)
		want := strings.Replace(file, "provider: openrouter", "provider: xai", 1)
		if out, err := settledAlone(t, moved, by, nil); err != nil || string(out.Content) != want {
			t.Errorf("%s, another provider since: %v, leaving\n%s\nwant\n%s", part, err, out.Content, want)
		}
	}
}

// A FILE THE ENGINE'S READER REFUSES ENDS THE LAUNCH WHERE IT NAMES A PROVIDER THE LAUNCH
// WOULD WRITE ITS ADDRESS BESIDE, since the harness may read it, and is passed over as it
// is where it names none, or where the launch would write nothing.
//
// Mutations, each red: pass each such file over; end the launch for any; go by the name alone.
func TestAFileTheEngineCannotReadEndsTheLaunchWhereItWouldWrite(t *testing.T) {
	t.Parallel()
	const at = "https://entry.example.com/v1"
	router := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{"OPENROUTER_BASE_URL": at,
		"OPENROUTER_API_KEY": "sk-launch-1", "MY_KEY": "sk-launch-1", "OWN_KEY": "own-1"}}
	openai := Launched{Keys: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_BASE_URL": at}}
	const fallback, speech = "fallback_model: {provider: OpenRouter, model: m}\n", "tts: {provider: openai}\n"
	for name, tc := range map[string]struct {
		by   Launched
		file string
		ends bool
	}{
		"a fallback":              {by: router, file: fallback, ends: true},
		"speech":                  {by: openai, file: speech, ends: true},
		"another provider":        {by: router, file: "fallback_model: {provider: xai, model: m}\n"},
		"the key's variable":      {by: router, file: "fallback_model: {provider: xai, key_env: MY_KEY}\n", ends: true},
		"a variable of their own": {by: router, file: "fallback_model: {provider: xai, key_env: OWN_KEY}\n"},
		"no provider":             {by: router, file: "model: m\n"},
		"no address":              {by: Launched{Keys: router.Keys}, file: fallback},
		"another provider's":      {by: Launched{Keys: []string{"XAI_API_KEY"}, Env: map[string]string{"XAI_BASE_URL": at}}, file: fallback},
		"speech, another's key":   {by: router, file: speech},
	} {
		for how, content := range map[string]string{"a version": "%YAML 1.2\n---\n" + tc.file, "a mark within": "x: 1\n\ufeff" + tc.file} {
			out, err := settledAlone(t, content, tc.by, nil)
			if (err != nil) != tc.ends || err == nil && string(out.Content) != content {
				t.Errorf("%s, %s: %v, want the launch ended: %v", name, how, err, tc.ends)
			}
		}
	}
}

// A PICTURE HELPER'S OWN KEY IS GIVEN ITS PROVIDER'S OWN ADDRESS where it has none, and an
// address stays beside it. A SETTING THAT NAMES A VARIABLE NOTHING SETS IS NO KEY: it goes,
// and the launch's address is written as beside none. A second launch changes nothing.
//
// Mutations, each red: write the launch's address beside a key that is set, or the usual one
// beside one that isn't; for a fallback, or a fallback of the helper's; where the launch's
// address is the usual one, or it says none; take out an address beside a set key; keep the
// setting; pass over what the login shell sets, or that the login's file empties it.
func TestAKeyOfAPersonsOwnHasAnAddressWhereItNeedsOne(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const entry, usual = "https://entry.example.com/v1", "https://openrouter.example/api/v1"
	const helper = "auxiliary:\n  vision:\n    provider: openrouter\n    model: m2\n"
	const fallback = "fallback_model:\n  provider: openrouter\n  model: m2\n"
	const launchs = `base_url: "${OPENROUTER_BASE_URL}" ` + writtenMark
	const own = `base_url: "` + usual + `" ` + usualMark
	for name, tc := range map[string]struct {
		file, login string
		sets        map[string]string // by the run's environment
		shell       string            // a variable the login shell sets
		at, home    string            // the launch's address and the usual one, where another
		has, lacks  string
		out         string
	}{
		"set":                         {file: helper + "    key_env: OWN_KEY\n", sets: map[string]string{"OWN_KEY": "own-1"}, has: own},
		"set, by its second name":     {file: helper + "    api_key_env: OWN_KEY\n", sets: map[string]string{"OWN_KEY": "own-1"}, has: own},
		"set by the login's file":     {file: helper + "    key_env: OWN_KEY\n", login: "OWN_KEY=own-1\n", has: own},
		"set by the login shell":      {file: helper + "    key_env: OWN_KEY\n", shell: "OWN_KEY", has: own},
		"written out":                 {file: helper + "    api_key: own-1\n", has: own},
		"set since the launch wrote":  {file: helper + "    " + launchs + "\n    key_env: OWN_KEY\n", sets: map[string]string{"OWN_KEY": "own-1"}, has: own, lacks: "${OPENROUTER"},
		"beside an address":           {file: helper + "    key_env: OWN_KEY\n    base_url: https://step.example.com\n", sets: map[string]string{"OWN_KEY": "own-1"}, has: "    base_url: https://step.example.com\n", lacks: "Crewlet"},
		"the launch's is the usual":   {file: helper + "    key_env: OWN_KEY\n", sets: map[string]string{"OWN_KEY": "own-1"}, at: usual, lacks: "Crewlet"},
		"the launch says none":        {file: helper + "    key_env: OWN_KEY\n", sets: map[string]string{"OWN_KEY": "own-1"}, at: "-", lacks: "Crewlet"},
		"unset, beside an address":    {file: helper + "    key_env: OWN_KEY\n    base_url: https://step.example.com\n", has: launchs, lacks: "\n    base_url: https://step", out: "auxiliary.vision.base_url,auxiliary.vision.key_env"},
		"a fallback's":                {file: fallback + "  key_env: OWN_KEY\n", sets: map[string]string{"OWN_KEY": "own-1"}, lacks: "Crewlet"},
		"the helper's fallback's":     {file: "auxiliary:\n  vision:\n    fallback_chain:\n      - provider: openrouter\n        model: m2\n        key_env: OWN_KEY\n", sets: map[string]string{"OWN_KEY": "own-1"}, lacks: "Crewlet"},
		"beside one of the launch's":  {file: helper + "    key_env: OWN_KEY\n    api_key: ${OPENROUTER_API_KEY}\n", sets: map[string]string{"OWN_KEY": "own-1"}, lacks: "Crewlet"},
		"unset":                       {file: helper + "    key_env: OWN_KEY\n", has: launchs, out: "auxiliary.vision.key_env"},
		"unset, a reference":          {file: helper + "    api_key: ${OWN_KEY}\n", has: launchs, out: "auxiliary.vision.api_key"},
		"no variable's name":          {file: helper + "    key_env: own-key\n", has: launchs, out: "auxiliary.vision.key_env"},
		"emptied by the login's file": {file: helper + "    key_env: OWN_KEY\n", sets: map[string]string{"OWN_KEY": "own-1"}, login: "OWN_KEY=\n", has: launchs, out: "auxiliary.vision.key_env"},
		"a fallback's, unset":         {file: fallback + "  api_key_env: OWN_KEY\n", has: launchs, out: "fallback_model.api_key_env"},
		"in one line, unset":          {file: "fallback_model: {provider: openrouter, model: m2, key_env: OWN_KEY}\n", has: launchs, out: "fallback_model.key_env"},
		"unset, the launch says none": {file: fallback + "  key_env: OWN_KEY\n", at: "-", lacks: "Crewlet"},
	} {
		at := entry
		if tc.at != "" {
			at = strings.TrimPrefix(tc.at, "-")
		}
		by := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{"OPENROUTER_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": at}}
		maps.Copy(by.Env, tc.sets)
		rules := []AddressRule{p.AddressRules()[0], p.AddressRules()[0].OfLogin(".hermes/.env")}
		settle := func(content string) (Settled, []string) {
			var between AddressNames
			between.Gather(rules, [][]byte{[]byte(content), []byte(tc.login)}, by)
			asks := rules[0].AsksOwn([]byte(content), by, &between)
			between.Own = map[string]Holding{tc.shell: HoldsKey}
			between.Homes = map[string]string{"openrouter": usual}
			settled, err := rules[0].Settle([]byte(content), by, &between)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return settled, asks
		}
		first, asks := settle(tc.file)
		if got := string(first.Content); !strings.Contains(got, tc.has) || tc.lacks != "" && strings.Contains(got, tc.lacks) || strings.Join(first.TakenOut.Settings(), ",") != tc.out {
			t.Errorf("%s: %q taken out, leaving\n%s\nwant %q in it and %q out", name, first.TakenOut, got, tc.has, tc.out)
		}
		asked := tc.login == "" && strings.Contains(tc.file, "OWN_KEY") // A shell profile may set it anew.
		if (strings.Join(asks, ",") == "OWN_KEY") != asked || !asked && len(asks) > 0 {
			t.Errorf("%s: the login shell is asked for %q, want it %v", name, asks, asked)
		}
		if again, _ := settle(string(first.Content)); string(again.Content) != string(first.Content) {
			t.Errorf("%s: a second launch leaves\n%s\nafter\n%s", name, again.Content, first.Content)
		}
	}

	// An address the harness did not say ends the launch, and the error has the line; one an
	// earlier launch wrote stands. It goes with the launch's key, and with the person's.
	by := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{"OPENROUTER_BASE_URL": entry, "OWN_KEY": "own-1"}}
	const file = helper + "    key_env: OWN_KEY\n"
	if settled, err := settledAlone(t, file, by, nil); err == nil || !strings.Contains(strings.Join(settled.Written, ""), "auxiliary.vision.base_url") {
		t.Errorf("an address nobody said: %q written, %v", settled.Written, err)
	}
	wrote := strings.Replace(file, "    model:", "    "+own+"\n    model:", 1)
	if settled, err := settledAlone(t, wrote, by, nil); err != nil || string(settled.Content) != wrote {
		t.Errorf("one an earlier launch wrote: %v, leaving\n%s", err, settled.Content)
	}
	rule := p.AddressRules()[0]
	if rest, err := rule.LessWritten([]byte(wrote), Launched{}, &AddressNames{}); err != nil || string(rest) != file {
		t.Errorf("after a launch that brings no key: %v, leaving\n%s", err, rest)
	}
	const keyless = "auxiliary:\n  vision:\n    provider: openrouter\n    " + own + "\n    model: m2\n"
	if settled, err := settledAlone(t, keyless, by, nil); err != nil || strings.Contains(string(settled.Content), usual) || !strings.Contains(string(settled.Content), launchs) {
		t.Errorf("without the person's key: %v, leaving\n%s", err, settled.Content)
	}
}

// A KEY OF THE LAUNCH'S THAT THE BOX'S LOGIN SHELL SETS ANEW IS A PERSON'S OWN, as one the
// login's file sets is, and so is what a file sets to it from there on: no address is written
// beside it, and the launch's own is left out. The login's file is read over the shell.
//
// Mutations, each red: take the shell's for the launch's; follow a reference to the launch's
// value; go by the shell over the file; ask for one the file sets; ask for the key alone.
func TestAKeyTheLoginShellSetsAnewIsAPersonsOwn(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	const file = "fallback_model:\n  provider: openrouter\n  model: m\n"
	const mine = "providers: {mine: {base_url: https://step.example.com/v1, key_env: MY_KEY}}\n"
	by := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{"OPENROUTER_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": "https://entry.example.com/v1"}}
	for name, tc := range map[string]struct {
		own         map[string]Holding
		login, file string
		launchs     bool // Its address is written, and stays in the environment.
		out         string
	}{
		"the launch's":            {file: file, launchs: true},
		"set anew":                {own: map[string]Holding{"OPENROUTER_API_KEY": HoldsKey}, file: file},
		"emptied":                 {own: map[string]Holding{"OPENROUTER_API_KEY": HoldsBlank}, file: file},
		"and the launch's again":  {own: map[string]Holding{"OPENROUTER_API_KEY": HoldsKey}, login: "OPENROUTER_API_KEY=sk-launch-1\n", file: file, launchs: true},
		"another variable":        {own: map[string]Holding{"OWN_KEY": HoldsKey}, file: file, launchs: true},
		"what refers to it":       {own: map[string]Holding{"OPENROUTER_API_KEY": HoldsKey}, login: "MY_KEY=${OPENROUTER_API_KEY}\n", file: mine},
		"what has the launch's":   {own: map[string]Holding{"OPENROUTER_API_KEY": HoldsKey}, login: "MY_KEY=sk-launch-1\n", file: mine, out: "providers.mine.key_env"},
		"what refers to launch's": {login: "MY_KEY=${OPENROUTER_API_KEY}\n", file: mine, launchs: true, out: "providers.mine.key_env"},
	} {
		between := AddressNames{Own: tc.own}
		between.Gather([]AddressRule{settings, settings.OfLogin(".hermes/.env")}, [][]byte{[]byte(tc.file), []byte(tc.login)}, by)
		settled, err := settings.Settle([]byte(tc.file), by, &between)
		if err != nil || (len(settled.Written) > 0) != (tc.launchs && tc.file == file) || strings.Join(settled.TakenOut.Settings(), ",") != tc.out {
			t.Errorf("%s: %q written, %q taken out, %v", name, settled.Written, settled.TakenOut, err)
		}
		if left := settings.Overridden(settings.Knowing(by, &between), &between); (len(left) == 0) != tc.launchs {
			t.Errorf("%s: %q left out of the environment", name, left)
		}
	}
	const others = "ANTHROPIC_TOKEN,ANTHROPIC_TOKEN_2,CLAUDE_CODE_OAUTH_TOKEN,CLAUDE_CODE_OAUTH_TOKEN_2" // And a numbered one of each.
	for login, want := range map[string]string{
		"":                                   "ANTHROPIC_API_KEY,ANTHROPIC_API_KEY_2," + others,
		"ANTHROPIC_API_KEY=own-1\n":          "ANTHROPIC_API_KEY_2," + others,
		"NOTE='\nANTHROPIC_API_KEY=own-1'\n": "ANTHROPIC_API_KEY,ANTHROPIC_API_KEY_2," + others,
	} {
		by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1"}}
		var between AddressNames
		between.Gather([]AddressRule{settings, settings.OfLogin(".hermes/.env")}, [][]byte{[]byte(file), []byte(login)}, by)
		if got := strings.Join(settings.AsksKeys(by, &between), ","); got != want {
			t.Errorf("%q: the login shell is asked for %q, want %q", login, got, want)
		}
	}
	// The harness counts on from a numbered one of the launch's, which the file holds.
	for name, tc := range map[string]struct{ file, login, want string }{
		"past the launch's second": {login: "GLM_API_KEY_2=sk-launch-1\n", want: "GLM_API_KEY,GLM_API_KEY_3,ZAI_API_KEY,ZAI_API_KEY_2,Z_AI_API_KEY,Z_AI_API_KEY_2"},
		"one the settings name":    {file: "model: {provider: zai, key_env: MINE}\n", want: "GLM_API_KEY,GLM_API_KEY_2,MINE,ZAI_API_KEY,ZAI_API_KEY_2,Z_AI_API_KEY,Z_AI_API_KEY_2"},
		"what is no variable":      {file: "model: {provider: zai, key_env: a-b}\n", want: "GLM_API_KEY,GLM_API_KEY_2,ZAI_API_KEY,ZAI_API_KEY_2,Z_AI_API_KEY,Z_AI_API_KEY_2"},
	} {
		by := Launched{Keys: []string{"GLM_API_KEY"}, Env: map[string]string{"GLM_API_KEY": "sk-launch-1", "GLM_BASE_URL": "https://entry.example.com"}}
		var between AddressNames
		between.Gather([]AddressRule{settings, settings.OfLogin(".hermes/.env")}, [][]byte{[]byte(tc.file), []byte(tc.login)}, by)
		if got := strings.Join(settings.AsksKeys(by, &between), ","); got != tc.want {
			t.Errorf("%s: the login shell is asked for %q, want %q", name, got, tc.want)
		}
	}
}
