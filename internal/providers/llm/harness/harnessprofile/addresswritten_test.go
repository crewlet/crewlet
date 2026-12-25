package harnessprofile

import (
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
			want: "fallback_model:\n  provider: openrouter\n  " + or + "  " + commentMark + "base_url: https://old.example.com/v1\n"},
		"another address before, in one line": {by: router, file: "fallback_model: {provider: openrouter, base_url: \"https://old.example.com/v1\"}\n",
			want: "fallback_model:\n  provider: openrouter\n  " + commentMark + "base_url: https://old.example.com/v1\n  " + or},
		"one entry of two that share": {by: router, file: "fallback_model: &f\n  provider: openrouter\nz: *f\n",
			want: "fallback_model:\n  provider: openrouter\n  " + or + "z:\n  provider: openrouter\n"},
		"the launch's address there":    {by: router, file: "fallback_model:\n  provider: openrouter\n  base_url: https://entry.example.com/v1\n"},
		"a key of a person's own":       {by: router, file: "fallback_model:\n  provider: openrouter\n  api_key: own\n"},
		"a variable of a person's own":  {by: router, file: "fallback_model:\n  provider: openrouter\n  key_env: MY_KEY\n"},
		"speech by a person's own key":  {by: openai, file: "tts:\n  provider: openai\n  openai:\n    api_key: own\n"},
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
		if out, err := rule.LessWritten(wrote.Content, Launched{}); err != nil || string(out) != tc.left {
			t.Errorf("%s, brought no more: %v, leaving\n%s\nwant\n%s", name, err, out, tc.left)
		}
		another := Launched{Keys: []string{"XAI_API_KEY"}, Env: map[string]string{"XAI_API_KEY": "k"}}
		if out, err := settledAlone(t, string(wrote.Content), another, nil); err != nil || string(out.Content) != tc.left {
			t.Errorf("%s, a launch by another key: %v, leaving\n%s\nwant\n%s", name, err, out.Content, tc.left)
		}
	}
	flow := "fallback_providers:\n  - {provider: openrouter, base_url: \"${OPENROUTER_BASE_URL}\"} " + writtenMark + "\n"
	if out, err := rule.LessWritten([]byte(flow), Launched{}); err != nil || string(out) != flow {
		t.Errorf("a comment that is not the setting's: %v, leaving\n%s", err, out)
	}
}
