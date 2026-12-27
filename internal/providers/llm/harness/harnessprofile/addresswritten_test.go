package harnessprofile

import (
	"cmp"
	"maps"
	"reflect"
	"regexp"
	"slices"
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
	line := func(variable string) string { return markedLine("${"+variable+"}", "") + "\n" }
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
			want: "fallback_model:\n  provider: openrouter\n  " + or + "  " + markOf("fallback_model.base_url: "+whyAddress) + "base_url: https://old.example.com/v1\n"},
		"another address before, in one line": {by: router, file: "fallback_model: {provider: openrouter, base_url: \"https://old.example.com/v1\"}\n",
			want: "fallback_model:\n  provider: openrouter\n  " + or + "  " + markOf("fallback_model.base_url: "+whyAddress) + "base_url: \"https://old.example.com/v1\"\n"},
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
	flow := "fallback_providers:\n  - {provider: openrouter, base_url: \"${OPENROUTER_BASE_URL}\"} " + addedSetting{value: "${OPENROUTER_BASE_URL}"}.mark() + "\n"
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
	launchs := markedLine("${OPENROUTER_BASE_URL}", "")
	own := markedLine(usual, "one")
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
	keyless := "auxiliary:\n  vision:\n    provider: openrouter\n    " + own + "\n    model: m2\n"
	if settled, err := settledAlone(t, keyless, by, nil); err != nil || strings.Contains(string(settled.Content), usual) || !strings.Contains(string(settled.Content), launchs) {
		t.Errorf("without the person's key: %v, leaving\n%s", err, settled.Content)
	}
}

// EACH KEY STANDS BESIDE ITS OWN ADDRESS: a person's in a helper, or in a fallback at
// Anthropic, gets its provider's usual one where the launch brings another key of that
// provider's with an address. Where there is none to write the key goes, for the reason one
// goes whose address does. A second launch changes nothing.
//
// Mutations, each red: write none; for a provider the launch says no address of; for another
// than the launch's; leave the key where none is written; go by no release; take a list's
// entry for none; keep a variable nothing sets beside the key; pass over a helper no part of the
// profile names, or write an address beside a key it may not read there; keep its key at
// Anthropic; write over an address of its own; go by the helper's lists for its own fallbacks, or
// by theirs for a fallback of the run's; leave a fallback with a list of its own out; end the launch
// where the harness answers that it has no address, or take no answer for that one.
func TestAKeyOfAPersonsOwnStandsBesideItsOwnAddress(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const entry, usual = "https://entry.example.com/v1", "https://usual.example.com/v1"
	own := markedLine(usual, "one")
	helper := func(name, provider, key string) string {
		return "auxiliary:\n  " + name + ":\n    provider: " + provider + "\n    model: m2\n    " + key + "\n"
	}
	list := func(provider string) string {
		return "fallback_providers:\n  - provider: openrouter\n    model: m1\n  - provider: " + provider + "\n    model: m2\n    key_env: OWN_KEY\n"
	}
	one := func(provider string) string {
		return "fallback_model:\n  provider: " + provider + "\n  model: m2\n  api_key: own-key-0123\n"
	}
	chain := func(provider string) string {
		return "auxiliary:\n  vision:\n    provider: zai\n    fallback_chain:\n      - provider: " + provider + "\n        model: m2\n        key_env: OWN_KEY\n"
	}
	for name, tc := range map[string]struct {
		file, key, address string // The file, and the launch's variables.
		release            string
		has, none          bool // The usual address is written; the harness answers that it has none.
		out, why           string
	}{
		"a helper":                          {file: helper("compression", "deepseek", "key_env: OWN_KEY"), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL", has: true},
		"another, written out":              {file: helper("vision", "anthropic", "api_key: own-key-0123"), key: "ANTHROPIC_API_KEY", address: "ANTHROPIC_BASE_URL", has: true},
		"beside another of its keys":        {file: helper("approval", "anthropic", "api_key_env: OWN_KEY"), key: "ANTHROPIC_TOKEN", address: "ANTHROPIC_BASE_URL", has: true},
		"a helper that runs as an agent":    {file: helper("curator", "deepseek", "api_key: own-key-0123"), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL", has: true},
		"beside a variable nothing sets":    {file: helper("mcp", "xai", "api_key: own-key-0123\n    key_env: UNSET_KEY"), key: "XAI_API_KEY", address: "XAI_BASE_URL", has: true, out: "auxiliary.mcp.key_env"},
		"a fallback at Anthropic":           {file: list("anthropic"), key: "ANTHROPIC_API_KEY", address: "ANTHROPIC_BASE_URL", release: "1.0.8", has: true},
		"the one fallback":                  {file: one("anthropic"), key: "ANTHROPIC_API_KEY", address: "ANTHROPIC_BASE_URL", release: "1.1.1", has: true},
		"no address of the launch's":        {file: helper("compression", "deepseek", "key_env: OWN_KEY"), key: "DEEPSEEK_API_KEY"},
		"an address, and another's key":     {file: helper("compression", "deepseek", "key_env: OWN_KEY"), key: "XAI_API_KEY", address: "DEEPSEEK_BASE_URL"},
		"another provider's":                {file: helper("compression", "deepseek", "key_env: OWN_KEY"), key: "XAI_API_KEY", address: "XAI_BASE_URL"},
		"a fallback elsewhere":              {file: list("deepseek"), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL", has: true},
		"the one fallback elsewhere":        {file: one("gemini"), key: "GEMINI_API_KEY", address: "GEMINI_BASE_URL", has: true},
		"a fallback with two kinds of key":  {file: list("kimi-coding"), key: "KIMI_API_KEY", address: "KIMI_BASE_URL", has: true},
		"a fallback with two APIs":          {file: list("minimax"), key: "MINIMAX_API_KEY", address: "MINIMAX_BASE_URL", has: true},
		"the one with two APIs":             {file: one("minimax-cn"), key: "MINIMAX_CN_API_KEY", address: "MINIMAX_CN_BASE_URL", has: true},
		"one the harness has none for":      {file: list("gemini"), key: "GEMINI_API_KEY", address: "GEMINI_BASE_URL", none: true, out: "fallback_providers[1].key_env"},
		"an agent's at OpenRouter":          {file: helper("background_review", "openrouter", "api_key: own-key-0123"), key: "OPENROUTER_API_KEY", address: "OPENROUTER_BASE_URL", has: true},
		"another agent's at OpenRouter":     {file: helper("curator", "openrouter", "api_key: own-key-0123"), key: "OPENROUTER_API_KEY", address: "OPENROUTER_BASE_URL", has: true},
		"a plugin's at OpenRouter":          {file: helper("mine", "openrouter", "api_key: own-key-0123"), key: "OPENROUTER_API_KEY", address: "OPENROUTER_BASE_URL", has: true},
		"OpenRouter's, no picture helper's": {file: helper("compression", "openrouter", "key_env: OWN_KEY"), key: "OPENROUTER_API_KEY", address: "OPENROUTER_BASE_URL"},
		"a helper's own fallback":           {file: chain("deepseek"), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL", has: true},
		"a helper's own, unlike the helper": {file: chain("minimax"), key: "MINIMAX_API_KEY", address: "MINIMAX_BASE_URL", has: true},
		"a helper's own, none to write":     {file: chain("azure-foundry"), key: "AZURE_FOUNDRY_API_KEY", address: "AZURE_FOUNDRY_BASE_URL", out: "auxiliary.vision[1][0].key_env"},
		"none to write":                     {file: helper("compression", "gemini", "key_env: OWN_KEY"), key: "GEMINI_API_KEY", address: "GEMINI_BASE_URL", out: "auxiliary.compression.key_env"},
		"none that is the same for all":     {file: helper("vision", "kimi-coding", "api_key: own-key-0123"), key: "KIMI_API_KEY", address: "KIMI_BASE_URL", out: "auxiliary.vision.api_key"},
		"a fallback, none to write":         {file: list("custom"), key: "OPENAI_API_KEY", address: "CUSTOM_BASE_URL", out: "fallback_providers[1].key_env"},
		"a plugin's helper":                 {file: helper("mine", "deepseek", "api_key: own-key-0123"), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL", has: true},
		"a plugin's, by a reference":        {file: helper("mine", "xai", "api_key: ${OWN_KEY}"), key: "XAI_API_KEY", address: "XAI_BASE_URL", has: true},
		"a plugin's own fallback":           {file: strings.Replace(chain("deepseek"), "vision", "mine", 1), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL", out: "auxiliary[0][1][0].key_env", why: whyUnsure},
		"a plugin's, by a variable":         {file: helper("mine", "deepseek", "key_env: OWN_KEY"), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL", out: "auxiliary[0].key_env", why: whyUnsure},
		"a plugin's, by its second name":    {file: helper("mine", "zai", "api_key_env: OWN_KEY"), key: "GLM_API_KEY", address: "GLM_BASE_URL", out: "auxiliary[0].api_key_env", why: whyUnsure},
		"a plugin's, none to write":         {file: helper("mine", "gemini", "api_key: own-key-0123"), key: "GEMINI_API_KEY", address: "GEMINI_BASE_URL", out: "auxiliary[0].api_key"},
		"a plugin's at Anthropic":           {file: helper("mine", "anthropic", "api_key: own-key-0123"), key: "ANTHROPIC_API_KEY", address: "ANTHROPIC_BASE_URL", release: "1.1.1", out: "auxiliary[0].api_key"},
		"a plugin's with its own address":   {file: helper("mine", "deepseek", "api_key: own-key-0123\n    base_url: https://step.example.com"), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL"},
		"a plugin's with no key":            {file: helper("mine", "deepseek", "timeout: 9"), key: "DEEPSEEK_API_KEY", address: "DEEPSEEK_BASE_URL"},
		"a plugin's, nothing brought":       {file: helper("mine", "deepseek", "key_env: OWN_KEY"), key: "XAI_API_KEY", address: "XAI_BASE_URL"},
		"none to write, none brought":       {file: helper("compression", "gemini", "key_env: OWN_KEY"), key: "GEMINI_API_KEY"},
		"an agent of its own at Anthropic":  {file: helper("curator", "anthropic", "api_key: own-key-0123"), key: "ANTHROPIC_API_KEY", address: "ANTHROPIC_BASE_URL", release: "1.1.1", out: "auxiliary.curator.api_key"},
		"a fallback on an older release":    {file: list("anthropic"), key: "ANTHROPIC_API_KEY", address: "ANTHROPIC_BASE_URL", release: "0.23.3", out: "fallback_providers[1].key_env"},
		"on a release nobody said":          {file: one("anthropic"), key: "ANTHROPIC_API_KEY", address: "ANTHROPIC_BASE_URL", out: "fallback_model.api_key"},
	} {
		by := Launched{Keys: []string{tc.key}, Env: map[string]string{tc.key: "sk-launch-1", "OWN_KEY": "own-key-0123"}}
		if tc.address != "" {
			by.Env[tc.address] = entry
		}
		rules := []AddressRule{p.AddressRules()[0], p.AddressRules()[0].OfLogin(".hermes/.env")}
		settle := func(content []byte) Settled {
			between := AddressNames{Release: tc.release}
			between.Gather(rules, [][]byte{content, nil}, by)
			if asks := rules[0].AsksRelease(by, &between); string(content) == tc.file && asks != (tc.file == list("anthropic") || tc.file == one("anthropic")) {
				t.Errorf("%s: the harness is asked for its release: %v", name, asks)
			}
			between.Homes = map[string]string{}
			for _, id := range rules[0].AsksUsual(content, by, &between) {
				between.Homes[id] = map[bool]string{true: "", false: usual}[tc.none]
			}
			settled, err := rules[0].Settle(content, by, &between)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return settled
		}
		first := settle([]byte(tc.file))
		if got := string(first.Content); strings.Contains(got, own) != tc.has || strings.Join(first.TakenOut.Settings(), ",") != tc.out {
			t.Errorf("%s: %q taken out, leaving\n%s\nwant the usual address in it: %v, and %q out", name, first.TakenOut, got, tc.has, tc.out)
		}
		for _, one := range first.TakenOut {
			if want := cmp.Or(tc.why, map[bool]string{true: whyUnset, false: whyBeside}[tc.has]); one.Why != want {
				t.Errorf("%s: %s goes since %q, want %q", name, one.Setting, one.Why, want)
			}
		}
		if again := settle(first.Content); string(again.Content) != string(first.Content) {
			t.Errorf("%s: a second launch leaves\n%s\nafter\n%s", name, again.Content, first.Content)
		}
	}
	by := Launched{Keys: []string{"DEEPSEEK_API_KEY"}, Env: map[string]string{"DEEPSEEK_API_KEY": "sk-launch-1", "OWN_KEY": "own-key-0123", "DEEPSEEK_BASE_URL": entry}}
	// An entry of a helper's list goes by the list's own providers, whichever the helper's are.
	alone, content := p.AddressRules()[0], []byte(chain("deepseek"))
	alone.Parts = slices.Clone(alone.Parts)
	for i := range alone.Parts {
		alone.Parts[i].KeyNeedsAddress, alone.Parts[i].KeyNeverAlone = nil, nil
	}
	var between AddressNames
	between.Gather([]AddressRule{alone}, [][]byte{content}, by)
	between.Homes = map[string]string{"deepseek": usual}
	if out, err := alone.Settle(content, by, &between); err != nil || !strings.Contains(string(out.Content), own) || !slices.Contains(alone.AsksUsual(content, by, &between), "deepseek") {
		t.Errorf("a provider the list's own alone name: %v, leaving\n%s\nwant it asked for and its usual address in it", err, out.Content)
	}
	// A mark stays in a person's file for good, so none comes from a question nobody answered.
	for _, file := range []string{helper("compression", "deepseek", "key_env: OWN_KEY"), list("deepseek"), chain("deepseek")} {
		var between AddressNames
		between.Gather(p.AddressRules()[:1], [][]byte{[]byte(file)}, by)
		if out, err := p.AddressRules()[0].Settle([]byte(file), by, &between); err == nil || !strings.Contains(err.Error(), "deepseek") || len(out.TakenOut) > 0 {
			t.Errorf("where the harness calls its provider wasn't answered: %v, %q taken out, want the launch to end, naming it, of\n%s", err, out.TakenOut, file)
		}
	}
}

// A PERSON'S KEY STAYS IN THEIR FILE FOR GOOD where the run's own settings name its provider
// with an address and theirs doesn't: commented out, with why, each other line as it was.
//
// Mutations, each red: leave the key; leave the command; take one beside an address; go by the
// very spelling, or by the provider's id alone; do it where the launch states no provider; take
// another provider's; never look at a file for it.
func TestAKeyWithNoAddressIsKeptOutOfTheRunsOwnEntry(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	key := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	alone := Launched{Keys: key.Keys, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1"}}
	entry := func(name, settings string) string {
		return "# mine\nproviders:\n  " + name + ":\n    request_timeout_seconds: 9\n    " + settings + "\nx: 1\n"
	}
	for name, tc := range map[string]struct {
		by        Launched
		file, out string
	}{
		"a key":                       {by: key, file: entry("anthropic", "api_key: own-key-0123"), out: "providers.anthropic.api_key"},
		"a key's variable":            {by: key, file: entry("anthropic", "keyEnv: OWN_KEY"), out: "providers.anthropic.keyEnv"},
		"a command that prints one":   {by: key, file: entry("anthropic", "key_cmd: print-key"), out: "providers.anthropic.key_cmd"},
		"in another case":             {by: key, file: entry("Anthropic", "api_key: own-key-0123"), out: "providers.Anthropic.api_key"},
		"under another of its names":  {by: key, file: entry("claude", "api_key: own-key-0123"), out: "providers.claude.api_key"},
		"another's other name":        {by: key, file: entry("glm", "api_key: own-key-0123")},
		"an endpoint of their own":    {by: key, file: entry("proxy", "api_key: own-key-0123\n    url: https://own.example.com")},
		"beside the entry's address":  {by: key, file: entry("anthropic", "api_key: own-key-0123\n    url: https://entry.example.com")},
		"settings alone":              {by: key, file: entry("anthropic", "models: {m: {context_length: 123000}}")},
		"another provider's":          {by: key, file: entry("deepseek", "api_key: own-key-0123")},
		"no address of the launch's":  {by: alone, file: entry("anthropic", "api_key: own-key-0123")},
		"another name that begins so": {by: key, file: entry("anthropic-2", "api_key: own-key-0123")},
	} {
		rules := []AddressRule{p.AddressRules()[0], p.AddressRules()[0].OfLogin(".hermes/.env")}
		settle := func(content string) Settled {
			var between AddressNames
			between.Gather(rules, [][]byte{[]byte(content), nil}, tc.by)
			ids, _ := hermesNames(between.Asks())
			between.Answered(ids)
			settled, err := rules[0].Settle([]byte(content), tc.by, &between)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return settled
		}
		first := settle(tc.file)
		setting := first.TakenOut.Settings()
		at := setting
		for i := range at { // A name the profile doesn't know is said by its number.
			at[i] = strings.Replace(at[i], "providers[0]", strings.TrimSuffix(tc.out, tc.out[max(0, strings.LastIndex(tc.out, ".")):]), 1)
		}
		if got := strings.Join(at, ","); got != tc.out {
			t.Errorf("%s: %q goes, want %q, leaving\n%s", name, got, tc.out, first.Content)
		}
		for _, one := range first.TakenOut {
			if one.Why != whyBeside {
				t.Errorf("%s: %s goes since %q", name, one.Setting, one.Why)
			}
		}
		for line := range strings.Lines(tc.file) {
			if !strings.Contains(string(first.Content), strings.TrimSpace(line)) {
				t.Errorf("%s: the line %q is lost, leaving\n%s", name, line, first.Content)
			}
		}
		if again := settle(string(first.Content)); string(again.Content) != string(first.Content) {
			t.Errorf("%s: a second launch leaves\n%s\nafter\n%s", name, again.Content, first.Content)
		}
	}
}

// AN ENTRY LEFT WITH NOTHING GOES WHOLE, its name's line too, and the part it is the only one of: with
// the marks taken away the file is the one it was, and a second launch changes nothing. The mark says
// what each setting was by its place, and where the lines belong if the part stays.
//
// Mutations, each red: leave the name's line; leave the part; take an entry that says something else;
// leave one an address went out of; say no place.
func TestAnEntryLeftWithNothingGoesWhole(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"OWN_KEY": "own-key-0123",
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	const mine = "  mine:\n    base_url: https://own.example.com\n    key_env: OWN_KEY\n"
	const under = "these lines belong under providers"
	for name, tc := range map[string]struct {
		file, say string
		left      any
		lines     string // What a file with the entry within another's line is written out as.
	}{
		"within one line": {file: "providers: {other: {request_timeout_seconds: 60}, anthropic: {api_key: own-key-0123}} # mine\nx: 1\n", say: under, left: []string{"other"},
			lines: "providers:\n  # mine\n  other: {request_timeout_seconds: 60}\n  anthropic: {api_key: own-key-0123}\nx: 1\n"},
		"as JSON": {file: `{"providers": {"other": {"request_timeout_seconds": 60}, "claude": {"api_key": "own-key-0123"}}, "x": 1}`, say: under, left: []string{"other"},
			lines: "\"providers\":\n  \"other\": {\"request_timeout_seconds\": 60}\n  \"claude\": {\"api_key\": \"own-key-0123\"}\n\"x\": 1\n"},
		"alone":              {file: "providers:\n  anthropic:\n    api_key: own-key-0123\nx: 1\n", say: "of providers.anthropic.api_key: "},
		"in one line":        {file: "providers:\n  anthropic: {api_key: own-key-0123}\nx: 1\n", say: "of providers.anthropic.api_key: "},
		"a comment above":    {file: "providers:\n  anthropic:\n    # mine\n    api_key: own-key-0123\nx: 1\n", say: "of providers.anthropic.api_key: "},
		"turned off":         {file: "providers:\n  anthropic:\n    enabled: false\nx: 1\n", say: "of providers.anthropic.enabled: "},
		"last, at the end":   {file: "x: 1\nproviders:\n" + mine + "  anthropic:\n    api_key: own-key-0123\n", say: under, left: []string{"mine"}},
		"last, a part after": {file: "providers:\n" + mine + "  claude:\n    api_key: own-key-0123\nx: 1\n", say: under, left: []string{"mine"}},
		"two of its names":   {file: "providers:\n  anthropic:\n    api_key: own-key-0123\n  claude:\n    key_env: OWN_KEY\nx: 1\n", say: "of providers.anthropic.api_key, providers.claude.key_env: "},
		"with an address":    {file: "providers:\n" + mine + "  anthropic:\n    base_url: https://own.example.com\n    api_key: own-key-0123\nx: 1\n", say: under, left: []string{"mine"}},
		"with a word":        {file: "providers:\n  anthropic:\n    api_key: own-key-0123\n    request_timeout_seconds: 9\nx: 1\n", say: whyBeside, left: []string{"anthropic"}},
	} {
		settle := func(content string) string {
			var between AddressNames
			between.Gather(p.AddressRules()[:1], [][]byte{[]byte(content)}, by)
			ids, _ := hermesNames(between.Asks())
			between.Answered(ids)
			settled, err := p.AddressRules()[0].Settle([]byte(content), by, &between)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return string(settled.Content)
		}
		got, was := settle(tc.file), cmp.Or(tc.lines, tc.file)
		doc, err := decodeYAML([]byte(got))
		var left any
		if section, there := doc["providers"]; there {
			held, _ := section.(map[string]any)
			left = slices.Sorted(maps.Keys(held))
		}
		if err != nil || !reflect.DeepEqual(left, tc.left) || textOf(doc["x"]) != "1" {
			t.Errorf("%s: %v is left of the part (%v), want %v, in\n%s", name, left, err, tc.left, got)
		}
		if !strings.Contains(got, tc.say) {
			t.Errorf("%s: no mark says %q, in\n%s", name, tc.say, got)
		}
		var back strings.Builder
		for line := range strings.Lines(got) {
			if at := strings.Index(line, commentMark); at >= 0 {
				_, was, _ := strings.Cut(line, markEnd)
				line = line[:at] + was
			} else if !strings.Contains(was, line) {
				line = strings.Replace(line, "#", "", 1)
			}
			back.WriteString(line)
		}
		if back.String() != was {
			t.Errorf("%s: with the marks taken away it is\n%s\nwant\n%s", name, back.String(), was)
		}
		if again := settle(got); again != got {
			t.Errorf("%s: a second launch leaves\n%s\nafter\n%s", name, again, got)
		}
	}
}

// A SETTING COMMENTED OUT IS THERE AGAIN ONCE A PERSON DOES WHAT ITS MARK SAYS, whatever the file's notation was,
// and all else in the file reads as before, now and at the next launch.
//
// Mutations, each red: leave an empty line of the setting below a mark that names none; write what it was without
// its quotes, or the later lines of a text of several with no # of their own; write a line break of a name as one.
func TestWhatAMarkSaysPutsTheSettingBack(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"OWN_KEY": "own-key-0123",
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	const others = "n: \"0123\"\nu: no\nd: 2026-12-27\nz: 05 # behind\n\"a:b\": 'x: y # z'\nw: ~\nv: \"no\"\n"
	const inOne = `, "n": "0123", u: no, d: 2026-12-27, z: 05, "a:b": 'x: y # z', w: ~, v: "no"}` + "\n"
	for name, file := range map[string]string{
		"a key in its own line":              "providers:\n  claude:\n    request_timeout_seconds: 9\n    api_key: own-key-0123\n" + others,
		"a key within one line":              "providers:\n  claude: {request_timeout_seconds: 9, api_key: own-key-0123} # mine\n" + others,
		"a key first within one line":        "providers: {claude: {api_key: own-key-0123, request_timeout_seconds: 9}}\n" + others,
		"a key, all in one line":             `{providers: {claude: {request_timeout_seconds: 9, api_key: own-key-0123}}` + inOne,
		"a key as JSON":                      `{"providers": {"Claude": {"request_timeout_seconds": 9, "api_key": "own-key-0123"}}, "x": "0123"}`,
		"a key as JSON over several lines":   "{\"providers\": {\"claude\": {\n  \"api_key\": \"own-key-0123\",\n  \"request_timeout_seconds\": 9 } }, \"x\": \"0123\"}\n",
		"an address in braces over lines":    "model: {\n  provider: anthropic,\n  # mine\n  base_url: 'https://own.example.com'\n}\n" + others,
		"a key with a colon in it":           "providers:\n  claude: {request_timeout_seconds: 9, api_key: \"own: key #0123\"}\n" + others,
		"a key of digits":                    "providers:\n  claude: {request_timeout_seconds: 9, api_key: \"0123456789\"}\n" + others,
		"an address within one line":         "model: {provider: anthropic, default: m, base_url: \"https://own.example.com\"}\n" + others,
		"an address, all in one line":        `{model: {provider: anthropic, base_url: "https://own.example.com"}` + inOne,
		"an address that is all there":       "auxiliary:\n  vision:\n    base_url: https://own.example.com\nmodel: {provider: anthropic}\n" + others,
		"one that is all there, in one line": "auxiliary: {vision: {base_url: 'https://own.example.com'}}\nmodel: {provider: anthropic}\n" + others,
		"an address over two lines":          "model:\n  provider: anthropic\n  base_url: >-\n    https://own.example.com\n" + others,
		"a key over several lines":           "providers:\n  claude:\n    request_timeout_seconds: 9\n    api_key: |\n      own: key\n\n        # one\n      two\n" + others,
		"an address that is shared":          "base: &b\n  base_url: https://own.example.com\nmodel:\n  provider: anthropic\n  <<: *b\n" + others,
		"a key that is shared":               "base: &b {request_timeout_seconds: 9, api_key: \"own: key\"}\nproviders:\n  claude: *b\n" + others,
		"a list that is shared":              "base: &b\n  request_timeout_seconds: 9\n  extra_headers:\n    - X-Team: \"01\"\n    - b\nproviders:\n  claude:\n    api_key: k\n    <<: *b\n" + others,
		"a line break in an entry's name":    "providers:\n  \"my\\nbox: 1 # 2\":\n    base_url: https://mine.example.com\n    request_timeout_seconds: 9\n    key_env: ANTHROPIC_API_KEY\n" + others,
		"one in a name within one line":      "providers: {\"my\\nbox\": {base_url: 'https://mine.example.com', request_timeout_seconds: 9, key_env: ANTHROPIC_API_KEY}}\n" + others,
		"one in a shared one's name":         "base: &b {base_url: 'https://mine.example.com', key_env: ANTHROPIC_API_KEY}\nproviders:\n  \"my\\r\\L\\nbox\": *b\n" + others,
		"an entry in its own lines":          "providers:\n  mine:\n    base_url: https://mine.example.com\n    key_env: OWN_KEY\n  claude:\n    base_url: https://own.example.com\n    api_key: \"0123\"\n" + others,
		"an entry within one line":           "providers: {mine: {base_url: 'https://mine.example.com', key_env: OWN_KEY}, claude: {base_url: 'https://own.example.com', api_key: \"0123\"}}\n" + others,
		"an entry, all in one line":          `{providers: {mine: {base_url: 'https://mine.example.com', key_env: OWN_KEY}, claude: {api_key: "0: 1"}}` + inOne,
		"an entry that is shared":            "base: &b {api_key: \"0: 1\"}\nproviders:\n  mine: {base_url: 'https://mine.example.com', key_env: OWN_KEY}\n  claude: *b\n" + others,
	} {
		settle := func(content string) string {
			var between AddressNames
			between.Gather(p.AddressRules()[:1], [][]byte{[]byte(content)}, by)
			ids, _ := hermesNames(between.Asks())
			between.Answered(ids)
			settled, err := p.AddressRules()[0].Settle([]byte(content), by, &between)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return string(settled.Content)
		}
		got := settle(file)
		if !strings.Contains(got, commentMark) {
			t.Errorf("%s: nothing is commented out in\n%s", name, got)
		}
		if again := settle(got); again != got {
			t.Errorf("%s: a second launch leaves\n%s\nafter\n%s", name, again, got)
		}
		was, err := decodeYAML([]byte(file))
		back, backErr := decodeYAML([]byte(withMarksAway(got)))
		if err != nil || backErr != nil || !reflect.DeepEqual(back, was) {
			t.Errorf("%s: with the marks taken away it reads %v (%v), want %v (%v), from\n%s", name, back, backErr, was, err, got)
		}
	}
}

// THE MARK SAYS WHERE ITS SETTING STOOD, by what the file calls it: the comment may end up beside another entry
// once Hermes saves the file, and a number would be another's once an entry before it is gone. An entry of a list is
// called by its own name, else by its model and provider, and counted from 1 where neither tells it apart. So a mark
// that says the same of another entry's setting is no mark of this one's.
//
// Mutations, each red: say no place; say an entry's number though it has a name or a model; say a model without its
// provider; say what two entries have; count from 0; look for the name once settings are gone; write a name that is
// no plain word as it is; say one that is no text by its kind.
func TestAMarkSaysWhereItsSettingStood(t *testing.T) {
	t.Parallel()
	const file = `
model: {base_url: u}
providers:
  claude-code: {api_key: k}
  "Claude Code": {api_key: k}
  "a.b\n": {api_key: k}
  "a\r\Lb": {api_key: k}
  'say "a"': {api_key: k}
  2024: {api_key: k}
  0x10: {api_key: k}
  1.5: {api_key: k}
  ~: {api_key: k}
custom_providers:
  - {name: mine, base_url: u}
  - {base_url: u}
  - {name: "my\nbox: 1", base_url: u}
  - {name: Two one, base_url: u}
  - {name: two-one, base_url: u}
  - {name: Two one, model: only, base_url: u}
  - &shared {name: shared, base_url: u}
fallback_providers:
  - {provider: groq, model: a}
  - {provider: groq, model: "b:1", key_env: K}
  - {provider: groq, model: c, key_env: K}
  - {provider: openrouter, model: c, key_env: K}
  - {provider: groq, model: d, key_env: K}
  - {provider: groq, model: d, key_env: K}
  - {provider: groq, name: ~, key_env: K}
  - {<<: *shared, key_env: K}
auxiliary: {vision: {fallback_chain: [{model: m, x: 1}]}}
`
	_, places, err := withPlaces([]byte(file), nil)
	if err != nil {
		t.Fatal(err)
	}
	for want, path := range map[string][]any{
		"model.base_url":                                        {"model", "base_url"},
		"providers.claude-code.api_key":                         {"providers", "claude-code", "api_key"},
		`providers."Claude Code".api_key`:                       {"providers", "Claude Code", "api_key"},
		`providers."a.b\n".api_key`:                             {"providers", "a.b\n", "api_key"},
		`providers."a\r\u2028b".api_key`:                        {"providers", "a\r\u2028b", "api_key"},
		`providers."say \"a\"".api_key`:                         {"providers", `say "a"`, "api_key"},
		"providers.2024.api_key":                                {"providers", keyText(2024), "api_key"},
		"providers.0x10.api_key":                                {"providers", keyText(16), "api_key"},
		`providers."1.5".api_key`:                               {"providers", keyText(1.5), "api_key"},
		`providers."~".api_key`:                                 {"providers", keyText(nil), "api_key"},
		`custom_providers["mine"].base_url`:                     {"custom_providers", 0, "base_url"},
		"custom_providers[entry 2].base_url":                    {"custom_providers", 1, "base_url"},
		`custom_providers["my\nbox: 1"].base_url`:               {"custom_providers", 2, "base_url"},
		"custom_providers[entry 4].base_url":                    {"custom_providers", 3, "base_url"},
		"custom_providers[entry 5].base_url":                    {"custom_providers", 4, "base_url"},
		`custom_providers[model "only"].base_url`:               {"custom_providers", 5, "base_url"},
		`fallback_providers[model "b:1" of "groq"].key_env`:     {"fallback_providers", 1, "key_env"},
		`fallback_providers[model "c" of "groq"].key_env`:       {"fallback_providers", 2, "key_env"},
		`fallback_providers[model "c" of "openrouter"].key_env`: {"fallback_providers", 3, "key_env"},
		"fallback_providers[entry 5].key_env":                   {"fallback_providers", 4, "key_env"},
		"fallback_providers[entry 7].key_env":                   {"fallback_providers", 6, "key_env"},
		`fallback_providers["shared"].key_env`:                  {"fallback_providers", 7, "key_env"},
		`auxiliary.vision.fallback_chain[model "m"].x`:          {"auxiliary", "vision", "fallback_chain", 0, "x"},
	} {
		if got := places.of(path); got != want {
			t.Errorf("%v: the mark says %q, want %q", path, got, want)
		}
	}

	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	const word, key = "    request_timeout_seconds: 9\n", "api_key: own-key-0123\n"
	marked := func(name string) string {
		return "  " + name + ":\n" + word + "    " + markOf("providers."+name+".api_key: "+whyBeside) + key
	}
	const url, launchs = "    base_url: https://own.example.com\n", "key_env: ANTHROPIC_API_KEY\n"
	mine := func(place string) string { return url + "    " + markOf(place+".key_env: "+whyKey) + launchs }
	for name, tc := range map[string]struct{ file, want string }{
		"one that has the line of another": {"providers:\n" + marked("claude") + "  claude-code:\n" + word + "    " + key,
			"providers:\n" + marked("claude") + marked("claude-code")},
		"an entry before it goes whole": {"providers:\n  claude:\n    " + key + "  mine:\n" + url + "    " + launchs,
			"providers:\n  " + markOf(whyEntry([]string{"providers.claude.api_key"}, "providers")) + "claude:\n  #  " + key + "  mine:\n" + mine("providers.mine")},
		"listed, by its name": {"custom_providers:\n  - name: one\n" + word + "  - name: mine\n" + url + "    " + launchs,
			"custom_providers:\n  - name: one\n" + word + "  - name: mine\n" + mine(`custom_providers["mine"]`)},
		"listed, with no name": {"custom_providers:\n  - name: one\n" + word + "  - model: m\n" + url + "    " + launchs,
			"custom_providers:\n  - name: one\n" + word + "  - model: m\n" + mine(`custom_providers[model "m"]`)},
		"a fallback, by its model": {"fallback_providers:\n  - provider: groq\n    model: a\n  - provider: anthropic\n    model: b\n    base_url: https://own.example.com\n",
			"fallback_providers:\n  - provider: groq\n    model: a\n  - provider: anthropic\n    model: b\n    " + markOf("fallback_providers[model \"b\" of \"anthropic\"].base_url: "+whyAddress) + "base_url: https://own.example.com\n"},
		"listed, two of one name": {"custom_providers:\n  - name: mine\n" + word + "  - name: Mine\n" + url + "    " + launchs,
			"custom_providers:\n  - name: mine\n" + word + "  - name: Mine\n" + mine("custom_providers[entry 2]")},
	} {
		var between AddressNames
		between.Gather(p.AddressRules()[:1], [][]byte{[]byte(tc.file)}, by)
		ids, _ := hermesNames(between.Asks())
		between.Answered(ids)
		if settled, err := p.AddressRules()[0].Settle([]byte(tc.file), by, &between); err != nil || string(settled.Content) != tc.want {
			t.Errorf("%s (%v)\n%s\nwant\n%s", name, err, settled.Content, tc.want)
		}
	}

	// Its name goes as well, and is said of what goes with it.
	named := []goneSetting{{path: []any{"custom_providers", 0, "name"}, why: whyAll}, {path: []any{"custom_providers", 0, "base_url"}, why: whyAll}}
	rest, err := settingsOut([]byte("custom_providers:\n  - model: m\n    name: mine\n    base_url: https://own.example.com\n"), named)
	if err != nil || !strings.Contains(string(rest), markOf(`custom_providers["mine"].base_url: `+whyAll)) {
		t.Errorf("beside its name (%v)\n%s", err, rest)
	}
}

// NO MARK STANDS WITHIN BRACES, however many lines they are broken over: Hermes keeps no comment there when it saves
// the file. What it writes out in lines holds the mark as a line of its own.
//
// Mutation: comment the line out where it stands, and it goes red.
func TestASettingWithinBracesOfSeveralLinesIsWrittenOut(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	key := markOf("providers.claude.api_key: " + whyBeside)
	for name, tc := range map[string]struct{ file, want string }{
		"JSON": {"{\"providers\": {\"claude\": {\n  \"api_key\": \"own-key-0123\",\n  \"request_timeout_seconds\": 9 } } }\n",
			"\"providers\":\n  \"claude\":\n    " + key + "\"api_key\": \"own-key-0123\"\n    \"request_timeout_seconds\": 9\n"},
		"the entry's own": {"providers:\n  claude: {\n    request_timeout_seconds: 9,\n    api_key: own-key-0123,\n  }\nx: {\n  y: 1}\n",
			"providers:\n  claude:\n    request_timeout_seconds: 9\n    " + key + "api_key: own-key-0123\nx: {y: 1}\n"},
		"the part's": {"providers: {\n  claude: {request_timeout_seconds: 9,\n    api_key: own-key-0123}}\n",
			"providers:\n  claude:\n    request_timeout_seconds: 9\n    " + key + "api_key: own-key-0123\n"},
		"an address's": {"model: {\n  provider: anthropic,\n  base_url: \"https://own.example.com\"\n}\n",
			"model:\n  provider: anthropic\n  " + markOf("model.base_url: "+whyAddress) + "base_url: \"https://own.example.com\"\n"},
	} {
		settle := func(content string) string {
			var between AddressNames
			between.Gather(p.AddressRules()[:1], [][]byte{[]byte(content)}, by)
			ids, _ := hermesNames(between.Asks())
			between.Answered(ids)
			settled, err := p.AddressRules()[0].Settle([]byte(content), by, &between)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return string(settled.Content)
		}
		got := settle(tc.file)
		if got != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, tc.want)
		}
		if again := settle(got); again != got {
			t.Errorf("%s: a second launch leaves\n%s\nafter\n%s", name, again, got)
		}
	}
}

// A SETTING THAT COMES FIRST IN A LIST'S ENTRY IS A LINE OF ITS OWN ONCE IT IS MARKED, below one that stays: the first
// shares its line with the entry's dash, which would go with the mark. The comments about it stay where they were.
//
// Mutations, each red: leave it first; put it behind one that goes too; leave the comment of the one that stays
// below the dash; look for an entry within it where that stood before.
func TestTheFirstSettingOfAnEntryIsMarkedBelowOneThatStays(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	key := func(place string) string { return markOf(place+": "+whyKey) + "key_env: ANTHROPIC_API_KEY" }
	for name, tc := range map[string]struct{ file, want string }{
		"in lines": {"custom_providers:\n  - name: one\n  # two\n  - key_env: ANTHROPIC_API_KEY # its key\n    # where\n    base_url: https://own.example.com\n    name: mine\nx: 1\n",
			"custom_providers:\n  - name: one\n  # two\n  # where\n  - base_url: https://own.example.com\n    " + key(`custom_providers["mine"].key_env`) + " # its key\n    name: mine\nx: 1\n"},
		"within one line": {"custom_providers: [{key_env: ANTHROPIC_API_KEY, base_url: 'https://own.example.com', name: mine}]\n",
			"custom_providers:\n  - base_url: 'https://own.example.com'\n    " + key(`custom_providers["mine"].key_env`) + "\n    name: mine\n"},
	} {
		settle := func(content string) string {
			var between AddressNames
			between.Gather(p.AddressRules()[:1], [][]byte{[]byte(content)}, by)
			ids, _ := hermesNames(between.Asks())
			between.Answered(ids)
			settled, err := p.AddressRules()[0].Settle([]byte(content), by, &between)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return string(settled.Content)
		}
		got := settle(tc.file)
		if got != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, tc.want)
		}
		if again := settle(got); again != got {
			t.Errorf("%s: a second launch leaves\n%s\nafter\n%s", name, again, got)
		}
	}

	two := []goneSetting{{path: []any{"custom_providers", 0, "key_env"}, why: whyKey}, {path: []any{"custom_providers", 0, "base_url"}, why: whyAddress}}
	rest, err := settingsOut([]byte("custom_providers:\n  - key_env: K\n    base_url: https://own.example.com\n    name: mine\n    model: m\n"), two)
	if want := "custom_providers:\n  - name: mine\n    " + markOf(`custom_providers["mine"].key_env: `+whyKey) + "key_env: K\n    " +
		markOf(`custom_providers["mine"].base_url: `+whyAddress) + "base_url: https://own.example.com\n    model: m\n"; err != nil || string(rest) != want {
		t.Errorf("two that go (%v):\n%s\nwant\n%s", err, rest, want)
	}

	within := []goneSetting{{path: []any{"custom_providers", 0, "key_env"}, why: whyKey}, {path: []any{"custom_providers", 0, "models", 0, "key"}, why: whyKey}}
	rest, err = settingsOut([]byte("custom_providers:\n  - key_env: K\n    models:\n      - key: K\n        name: m\n    name: mine\n"), within)
	if want := "custom_providers:\n  - models:\n      - name: m\n        " + markOf(`custom_providers["mine"].models["m"].key: `+whyKey) + "key: K\n    " +
		markOf(`custom_providers["mine"].key_env: `+whyKey) + "key_env: K\n    name: mine\n"; err != nil || string(rest) != want {
		t.Errorf("first in an entry and in one within it (%v):\n%s\nwant\n%s", err, rest, want)
	}
}

// placesAway is content with no place in the marks that say one.
func placesAway(content string) string {
	return regexp.MustCompile(regexp.QuoteMeta(commentMark)+`(?:[^ "\[]|"[^"]*"|\[(?:model )?"[^"]*"(?: of "[^"]*")?\]|\[entry \d+\])+: `).ReplaceAllLiteralString(content, commentMark)
}

// withMarksAway is content once a person did what each mark in it says: the mark away, and the one # of each line
// below it that goes on with what it holds, and the empty line below where it names one.
func withMarksAway(content string) string {
	var out []string
	below, empty := "", false // What opens a line that goes on with it; that an empty one is still to go.
	for line := range strings.Lines(content) {
		at := strings.Index(line, commentMark)
		switch {
		case at >= 0:
			mark, was, _ := strings.Cut(line[at:], "): ")
			below, empty = line[:at]+"#", strings.Contains(mark, "the empty line below")
			line = line[:at] + was
		case below != "" && strings.HasPrefix(line, below):
			line = strings.Replace(line, "#", "", 1)
		case empty:
			below, empty = "", false
			if !strings.Contains(line, ": \"\"") {
				return "no empty line below a mark that names one: " + line
			}
			continue
		default:
			below = ""
		}
		out = append(out, line)
	}
	return strings.Join(out, "")
}

// AN ENDPOINT OF A PERSON'S OWN WITH A KEY OF ITS OWN IS NO ADDRESS OF THE PROVIDER WHOSE NAME IT HAS: listed under
// `custom_providers` it stays whole, whoever names it. With no key that holds a value its address goes, and so does all
// that stands under the provider's own name in `providers`.
//
// Mutations, each red: hold it to the provider's address; let one stay by a variable nothing sets, by a command, or
// by the launch's key; let an entry under `providers` stay; let one of another provider's name stay.
func TestAnEndpointWithItsOwnKeyIsNoneOfTheProviders(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY", "DEEPSEEK_API_KEY"}, Env: map[string]string{"OWN_KEY": "own-key-0123",
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com",
		"DEEPSEEK_API_KEY": "sk-launch-2", "DEEPSEEK_BASE_URL": "https://entry.example.com/v1"}}
	listed := func(name, key string) string {
		return "custom_providers:\n  - name: " + name + "\n    base_url: https://own.example.com\n" + key
	}
	const key, written = "    key_env: OWN_KEY\n", "    api_key: own-key-0123\n"
	const named = "auxiliary:\n  compression:\n    provider: anthropic\nfallback_model:\n  provider: custom:anthropic\n"
	for name, tc := range map[string]struct {
		file  string
		stays bool
	}{
		"by a variable":                  {listed("anthropic", key), true},
		"written out":                    {listed("Claude", written), true},
		"named by a helper":              {listed("anthropic", key) + named, true},
		"the run's":                      {"model:\n  provider: custom:claude\n" + listed("claude", written), true},
		"no key":                         {listed("anthropic", ""), false},
		"a variable nothing sets":        {listed("claude", "    key_env: NOBODY_SETS\n"), false},
		"a command alone":                {listed("anthropic", "    key_cmd: print-key\n"), false},
		"the launch's key":               {listed("anthropic", "    key_env: ANTHROPIC_API_KEY\n"), false},
		"under the provider's name":      {"providers:\n  anthropic:\n    base_url: https://own.example.com\n" + key, false},
		"another provider's, not stated": {listed("deepseek", key), false},
	} {
		var between AddressNames
		between.Gather(p.AddressRules()[:1], [][]byte{[]byte(tc.file)}, by)
		ids, _ := hermesNames(between.Asks())
		between.Answered(ids)
		got, err := p.AddressRules()[0].Settle([]byte(tc.file), by, &between)
		if err != nil || (string(got.Content) == tc.file) != tc.stays {
			t.Errorf("%s: want it to stay: %v (%v), in\n%s", name, tc.stays, err, got.Content)
		}
		for line := range strings.Lines(string(got.Content)) {
			if !tc.stays && !strings.Contains(line, "#") && strings.Contains(line, "https://own.example.com") {
				t.Errorf("%s: its address stays, in\n%s", name, got.Content)
			}
		}
	}
}

// WHAT A KILLED RUN'S SAVE LEFT EMPTY OF THE LAUNCH'S PROVIDER GOES BEFORE A PERSON'S SETTINGS ARE JUDGED, with
// no mark of it left, and nothing else does; alone it is said to be all, since a file that can't be changed may keep it.
//
// Mutations, each red: judge the file with it; take an entry that is no mapping, a name alone too, or one of another provider;
// leave a part with nothing in it; take a comment along; say that it is all where more changed.
func TestWhatASaveLeftEmptyGoesWithNoMark(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"OWN_KEY": "own-key-0123",
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	const mine = "  mine:\n    base_url: https://own.example.com\n    key_env: OWN_KEY\n"
	for name, tc := range map[string]struct {
		file, want string
		all        bool
	}{
		"alone":             {"providers:\n  anthropic: {}\n  claude: {}\nx: 1\n", "x: 1\n", true},
		"beside a person's": {"providers:\n  anthropic: {}\n" + mine + "  claude: {}\nx: 1\n", "providers:\n" + mine + "x: 1\n", true},
		"in lines":          {"providers:\n  claude:\n    # mine\n    extra_headers: {}\n" + mine, "providers:\n    # mine\n" + mine, true},
		"within one line":   {"providers: {anthropic: {}, other: {request_timeout_seconds: 60}}\nx: 1\n", "providers:\n  other: {request_timeout_seconds: 60}\nx: 1\n", true},
		"another's":         {"providers:\n  openrouter: {}\nx: 1\n", "providers:\n  openrouter: {}\nx: 1\n", false},
		"a name alone": {"providers:\n  anthropic:\n" + mine + "x: 1\n",
			"providers:\n  " + markOf(whyEntry(nil, "providers")) + "anthropic:\n" + mine + "x: 1\n", false},
		"beside one that goes": {"providers:\n  anthropic: {}\n" + mine + "  claude:\n    api_key: own-key-0123\n",
			"providers:\n" + mine + "  " + markOf(whyEntry([]string{"providers.claude.api_key"}, "providers")) + "claude:\n  #  api_key: own-key-0123\n", false},
	} {
		var between AddressNames
		between.Gather(p.AddressRules()[:1], [][]byte{[]byte(tc.file)}, by)
		ids, _ := hermesNames(between.Asks())
		between.Answered(ids)
		got, err := p.AddressRules()[0].Settle([]byte(tc.file), by, &between)
		if err != nil || string(got.Content) != tc.want || got.LeftOnly != tc.all {
			t.Errorf("%s: (all of it: %v, %v)\n%s\nwant (%v)\n%s", name, got.LeftOnly, err, got.Content, tc.all, tc.want)
		}
	}
}

// WHAT GOES WITH AN ADDRESS GOES WITH IT where the run's own settings give the entry another, and
// where it has none: each line of it commented out, its own comment kept, all else as it was.
//
// Mutations, each red: leave a setting of a kind; go by those that hold text alone; comment out the
// first line of one alone, or a line past its last; put a line's mark at its own depth, or past the
// start of a comment further left; write the file anew for a list as deep as its name; take what
// the entry says of its models or of time; say a setting by its number.
func TestWhatGoesWithAnAddressGoesWithIt(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"OWN_KEY": "own-key-0123",
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	const with = "    extra_headers: # what the gateway wants\n      X-Team: own-key-0123\n\n# and this\n      X-More: b\n" +
		"    extra_body:\n      route:\n      - a\n      - b\n    ssl_ca_cert: /own.pem\n    ssl_verify: false\n" +
		"    session_affinity_header: X-Session\n    transport: anthropic_messages\n    enabled: false\n"
	const stays = "    # my own\n    request_timeout_seconds: 9\n    models:\n      m:\n        context_length: 123000\n"
	const goes = "enabled extra_body extra_headers session_affinity_header ssl_ca_cert ssl_verify transport"
	for name, tc := range map[string]struct{ name, file, goes string }{
		"with an address":       {"anthropic", "    base_url: https://own.example.com\n    key_env: OWN_KEY\n" + with + stays, "base_url " + "enabled extra_body extra_headers key_env session_affinity_header ssl_ca_cert ssl_verify transport"},
		"with none":             {"anthropic", stays + with, goes},
		"another of its names":  {"claude", with + stays, goes},
		"empty":                 {"anthropic", "    extra_headers: {}\n    extra_body:\n    ssl_ca_cert: ''\n" + stays, ""},
		"an endpoint of theirs": {"mine", "    base_url: https://own.example.com\n    key_env: OWN_KEY\n" + with + stays, ""},
	} {
		rules := []AddressRule{p.AddressRules()[0], p.AddressRules()[0].OfLogin(".hermes/.env")}
		file := "providers:\n  " + tc.name + ":\n" + tc.file + "x: 1\n"
		settle := func(content string) Settled {
			var between AddressNames
			between.Gather(rules, [][]byte{[]byte(content), nil}, by)
			ids, _ := hermesNames(between.Asks())
			between.Answered(ids)
			settled, err := rules[0].Settle([]byte(content), by, &between)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return settled
		}
		first := settle(file)
		var out []string
		for _, setting := range first.TakenOut.Settings() {
			out = append(out, setting[strings.LastIndex(setting, ".")+1:])
		}
		if slices.Sort(out); strings.Join(out, " ") != tc.goes {
			t.Errorf("%s: %q goes, want %q", name, out, tc.goes)
		}
		got, want := string(first.Content), file
		if tc.goes != "" {
			want = "providers:\n  " + tc.name + ":\n" + stays + "x: 1\n"
		}
		now, err := decodeYAML([]byte(got))
		if left, wantErr := decodeYAML([]byte(want)); err != nil || wantErr != nil || !reflect.DeepEqual(now, left) {
			t.Errorf("%s: what is left is %v (%v), want %v, in\n%s", name, now, err, left, got)
		}
		for line := range strings.Lines(file) {
			if !strings.Contains(got, strings.TrimSpace(line)) {
				t.Errorf("%s: the line %q is lost, leaving\n%s", name, line, got)
			}
		}
		var back strings.Builder // with each mark taken away again
		for line := range strings.Lines(strings.NewReplacer(markOf(whyBeside), "", markOf(whyAddress), "").Replace(placesAway(got))) {
			if !strings.Contains(file, line) {
				line = strings.Replace(line, "#", "", 1)
			}
			back.WriteString(line)
		}
		if back.String() != file {
			t.Errorf("%s: with the marks taken away it is\n%s\nwant\n%s", name, back.String(), file)
		}
		if !strings.Contains(got, stays) {
			t.Errorf("%s: a setting that stays was written anew, leaving\n%s", name, got)
		}
		if again := settle(got); string(again.Content) != got {
			t.Errorf("%s: a second launch leaves\n%s\nafter\n%s", name, again.Content, got)
		}
	}
}

// AN ADDRESS A PERSON CHANGED IS THEIRS, whatever comment a harness kept beside it: it stays, their
// key with it, and nothing is written over it. Set back to the one the launch wrote, it is the
// launch's again.
//
// Mutations, each red: go by the comment alone, for either kind; by the value alone.
func TestAnAddressAPersonChangedIsTheirs(t *testing.T) {
	t.Parallel()
	const usual, changed = "https://usual.example.com/v1", "https://mine.example.com/v1"
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"DEEPSEEK_API_KEY", "OPENROUTER_API_KEY"}, Env: map[string]string{
		"DEEPSEEK_API_KEY": "sk-launch-1", "DEEPSEEK_BASE_URL": "https://entry.example.com/v1", "OWN_KEY": "own-key-0123",
		"OPENROUTER_API_KEY": "sk-launch-2", "OPENROUTER_BASE_URL": "https://entry.example.com/or"}}
	rule := p.AddressRules()[0]
	settle := func(content string) (Settled, error) {
		between := AddressNames{Homes: map[string]string{"deepseek": usual}}
		between.Gather([]AddressRule{rule}, [][]byte{[]byte(content)}, by)
		return rule.Settle([]byte(content), by, &between)
	}
	for name, tc := range map[string]struct{ file, wrote string }{
		"a provider's usual one": {"auxiliary:\n  compression:\n    provider: deepseek\n    model: m2\n    key_env: OWN_KEY\n", usual},
		"the launch's":           {"auxiliary:\n  compression:\n    provider: openrouter\n    model: m2\n", "${OPENROUTER_BASE_URL}"},
	} {
		first, err := settle(tc.file)
		wrote := string(first.Content)
		if err != nil || strings.Count(wrote, `"`+tc.wrote+`" `+writtenMark+tc.wrote+",") != 1 {
			t.Fatalf("%s: %v, and the comment doesn't name the address:\n%s", name, err, wrote)
		}
		for _, form := range []string{changed, `"` + changed + `"`} {
			edited := strings.Replace(wrote, `"`+tc.wrote+`"`, form, 1)
			if tc.wrote != usual {
				edited += "    key_env: OWN_KEY\n"
			}
			if out, err := settle(edited); err != nil || string(out.Content) != edited || len(out.Written) > 0 {
				t.Errorf("%s, changed to %s: %v, %q written, leaving\n%s\nwant it as it was", name, form, err, out.Written, out.Content)
			}
		}
		back := strings.Replace(wrote, `"`+tc.wrote+`"`, tc.wrote, 1)
		if out, err := rule.LessWritten([]byte(back), Launched{}, &AddressNames{}); err != nil || string(out) != tc.file {
			t.Errorf("%s, set back, once no launch brings the key: %v, leaving\n%s\nwant\n%s", name, err, out, tc.file)
		}
	}
	const alone = "auxiliary:\n  compression:\n    provider: deepseek\n    base_url: \"" + usual + "\" # mine\n    key_env: OWN_KEY\n"
	if out, err := rule.LessWritten([]byte(alone), Launched{}, &AddressNames{}); err != nil || string(out) != alone {
		t.Errorf("the usual address with a person's comment: %v, leaving\n%s", err, out)
	}
}

// markedLine is the line a launch writes of an address: its own, or usual's.
func markedLine(address, usual string) string {
	return `base_url: "` + address + `" ` + addedSetting{value: address, usual: usual}.mark()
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
		"what has the launch's":   {own: map[string]Holding{"OPENROUTER_API_KEY": HoldsKey}, login: "MY_KEY=sk-launch-1\n", file: mine, out: "providers[0].key_env"},
		"what refers to launch's": {login: "MY_KEY=${OPENROUTER_API_KEY}\n", file: mine, launchs: true, out: "providers[0].key_env"},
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
		"one the settings name":    {file: "model: {provider: zai, key_env: MINE}\n", want: "GLM_API_KEY,GLM_API_KEY_2,ZAI_API_KEY,ZAI_API_KEY_2,Z_AI_API_KEY,Z_AI_API_KEY_2"},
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
