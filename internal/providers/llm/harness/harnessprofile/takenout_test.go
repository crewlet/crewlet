package harnessprofile

import (
	"strings"
	"testing"
)

// EACH LINE THAT GOES SAYS ITS OWN REASON, in the file and by name: it stays commented out
// once the reason is gone, so a person must see there what to do. It names the variable
// that nothing sets, and never what may be a key put in its name's place.
//
// Mutations, each red: say one reason for all; name no variable; name whatever stands there;
// hold a quote in a reason; say a key by its first bytes.
func TestEachLineThatGoesSaysItsOwnReason(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	login := settings.OfLogin(".hermes/.env")
	const fallback = "fallback_model:\n  provider: openrouter\n  model: m\n"
	const endpoint = "providers:\n  mine:\n    base_url: https://step.example.com/v1\n"
	const picture = "image_gen:\n  openai:\n    provider: mine\n    model: m\n"
	for name, tc := range map[string]struct{ file, login, setting, why string }{
		"an address":           {file: "model:\n  provider: openrouter\n  base_url: https://step.example.com/v1\n", setting: "model.base_url", why: whyAddress},
		"a key of the entry":   {file: endpoint + "    key_env: OPENAI_API_KEY\n", setting: "providers.mine.key_env", why: whyKey},
		"a variable unset":     {file: fallback + "  api_key_env: MINE\n", setting: "fallback_model.api_key_env", why: "nothing sets MINE: set it in .env or role.sandbox.env"},
		"a reference to it":    {file: fallback + "  api_key: ${MINE}\n", setting: "fallback_model.api_key", why: "nothing sets MINE: set it in .env or role.sandbox.env"},
		"in one line":          {file: "fallback_model: {provider: openrouter, model: m, key_env: MINE}\n", setting: "fallback_model.key_env", why: "nothing sets MINE: set it in .env or role.sandbox.env"},
		"no variable's name":   {file: fallback + "  key_env: 0a1b2c3d4e\n", setting: "fallback_model.key_env", why: whyUnset("")},
		"what may be a key":    {file: fallback + "  key_env: a1b2c3d4e5\n", setting: "fallback_model.key_env", why: whyUnset("")},
		"an endpoint's, unset": {file: endpoint + "    key_env: MINE\n" + picture, setting: "image_gen.openai.provider", why: "the launch sees no key of the endpoint it names: set MINE in .env or role.sandbox.env"},
		"an endpoint's, none":  {file: endpoint + picture, setting: "image_gen.openai.provider", why: whyNoKey("")},
		"a line that lends":    {login: "OPENAI_API_KEY=${OPENROUTER_API_KEY}\nOPENAI_BASE_URL=https://step.example.com/v1\n", file: "model: {provider: openai-api, default: m}\n", setting: "OPENAI_API_KEY", why: whyLent},
		"another key":          {login: "OPENROUTER_API_KEY_2=own-1\n", setting: "OPENROUTER_API_KEY_2", why: whyOther("OPENROUTER_API_KEY")},
		"a line's address":     {login: "OPENROUTER_API_KEY=sk-launch-1\nOPENROUTER_BASE_URL=https://step.example.com/v1\n", setting: "OPENROUTER_BASE_URL", why: whyAddress},
	} {
		by := Launched{Keys: []string{"OPENAI_API_KEY", "OPENROUTER_API_KEY"}, Env: map[string]string{"OPENAI_API_KEY": "sk-launch-2",
			"OPENAI_BASE_URL": "https://entry.example.com/v1", "OPENROUTER_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": "https://entry.example.com/v1"}}
		if name == "a line that lends" {
			by.Keys = by.Keys[1:]
			delete(by.Env, "OPENAI_API_KEY")
			delete(by.Env, "OPENAI_BASE_URL")
		}
		var between AddressNames
		between.Gather([]AddressRule{settings, login}, [][]byte{[]byte(tc.file), []byte(tc.login)}, by)
		rule, content := settings, tc.file
		if tc.login != "" {
			rule, content = login, tc.login
		}
		settled, err := rule.Settle([]byte(content), by, &between)
		if want := (TakenOut{Setting: tc.setting, Why: tc.why}); err != nil || len(settled.TakenOut) != 1 || settled.TakenOut[0] != want {
			t.Errorf("%s: %q taken out, %v; want %q", name, settled.TakenOut, err, want)
			continue
		}
		short := tc.setting[strings.LastIndex(tc.setting, ".")+1:]
		if got := string(settled.Content); !strings.Contains(got, "# Commented out by Crewlet ("+tc.why+" and take this mark away): "+short) {
			t.Errorf("%s: the file holds\n%s\nwant why %s went", name, got, tc.setting)
		}
	}
	// A KEY PUT IN A NAME'S PLACE is said as every log says one, however long the name.
	key := "sk-ant-" + strings.Repeat("Ab3Cd4", 14)
	rest, names, err := lessAlone(settings, []byte("providers:\n  "+key+":\n    base_url: https://step.example.com/v1\n    key_env: OPENAI_API_KEY\n"),
		Launched{Keys: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_API_KEY": "sk-launch-2"}})
	if err != nil || len(names) == 0 || strings.Contains(strings.Join(names, " "), "Ab3Cd4") || !strings.Contains(string(rest), key) {
		t.Errorf("%q taken out, %v; want the key named by none, and left in the file:\n%s", names, err, rest)
	}
	for _, why := range []string{whyAddress, whyKey, whyLent, whyOpen, whyUnalike, whyUnset(""), whyUnset("MINE"), whyNoKey(""), whyNoKey("MINE"), whyUnread, whyOther("GLM_API_KEY"),
		whyNone("", HoldsText), whyNone("MINE", HoldsText)} {
		if mark := markOf(why); strings.ContainsAny(mark, "'\"`\\$\r\n") || !strings.HasPrefix(mark, commentMark) {
			t.Errorf("%q may end the value it stands in, or change how it is read", mark)
		}
	}
	for _, name := range []string{"mine", "MINE-1", "", "A B", "AKIA" + "QWERTYUIOPASDFGH"} {
		if sayable(name) {
			t.Errorf("%q is said in a log", name)
		}
	}
}
