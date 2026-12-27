package harnessprofile

import (
	"strings"
	"testing"
)

// EACH LINE THAT GOES SAYS ITS OWN REASON, in the file and by name: it stays commented out
// once the reason is gone, so a person must see there what to do. NEITHER A
// REASON NOR A NAME HOLDS A WORD OF THE FILE'S that the profile doesn't know.
//
// Mutations, each red: say one reason for all; name the variable of the file's; hold a quote
// in a reason.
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
		"a key of the entry":   {file: endpoint + "    key_env: OPENAI_API_KEY\n", setting: "providers[0].key_env", why: whyKey},
		"a variable unset":     {file: fallback + "  api_key_env: MINE\n", setting: "fallback_model.api_key_env", why: whyUnset},
		"a reference to it":    {file: fallback + "  api_key: ${MINE}\n", setting: "fallback_model.api_key", why: whyUnset},
		"in one line":          {file: "fallback_model: {provider: openrouter, model: m, key_env: MINE}\n", setting: "fallback_model.key_env", why: whyUnset},
		"no variable's name":   {file: fallback + "  key_env: 0a1b2c3d4e\n", setting: "fallback_model.key_env", why: whyUnset},
		"what may be a key":    {file: fallback + "  key_env: a1b2c3d4e5\n", setting: "fallback_model.key_env", why: whyUnset},
		"an endpoint's, unset": {file: endpoint + "    key_env: MINE\n" + picture, setting: "image_gen.openai.provider", why: whyNoKey},
		"an endpoint's, none":  {file: endpoint + picture, setting: "image_gen.openai.provider", why: whyNoKey},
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
		if got := string(settled.Content); !strings.Contains(placesAway(got), "# Commented out by Crewlet ("+tc.why+" and take this mark away): "+short) {
			t.Errorf("%s: the file holds\n%s\nwant why %s went", name, got, tc.setting)
		}
	}
	for _, why := range []string{whyAddress, whyKey, whyBeside, whyLent, whyOpen, whyUnalike, whyUnset, whyNoKey, whyUnread, whyUnsure, whyOther("GLM_API_KEY"),
		whyNoneHere, whyNoneThere} {
		if mark := markOf(why); strings.ContainsAny(mark, "'\"`\\$\r\n") || !strings.HasPrefix(mark, commentMark) {
			t.Errorf("%q may end the value it stands in, or change how it is read", mark)
		}
	}
}

// A SETTING IS SAID BY ITS PLACE, AND NEVER BY A NAME THE PROFILE DOESN'T KNOW, for whoever's
// key stands in that name's place: no pattern tells every provider's. So is a line of `.env`,
// and what the parser repeats of a file it refuses.
//
// Mutations, each red: say a name that is no key by its form; count from the last, or by the
// names in order; say no place where a reference or a merge leads there; say an unknown
// variable of a line; repeat the parser's words.
func TestASettingIsSaidByItsPlaceAndNoNameOfTheFiles(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	by := Launched{Keys: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_API_KEY": "sk-launch-2", "OPENAI_BASE_URL": "https://entry.example.com/v1"}}
	const lends = "{base_url: https://step.example.com/v1, key_env: OPENAI_API_KEY}"
	for name, key := range map[string]string{"letters": "AIzaQwErTyUiOp1", "small letters": "gsk_qwertyuiop12", "a dot": "0a1b2c3d4e5f.QwErTy", "hex": "0123456789abcdef0123456789abcdef",
		"long": strings.Repeat("Ab3Cd4", 30), "a space": "Ab3Cd4 Ef5Gh6", "like a variable": "QWERTYUIOP12"} {
		quoted := `"` + key + `"`
		for how, tc := range map[string]struct{ file, want string }{
			"an endpoint":         {"providers:\n  a: {x: 1}\n  " + quoted + ": " + lends + "\n", "providers[1].key_env"},
			"within two":          {"later:\n  " + quoted + ":\n    " + quoted + ": {provider: xai, key_env: OPENAI_API_KEY}\n", "[0][0][0].key_env"},
			"by a reference":      {"x: &x\n  " + quoted + ": " + lends + "\nproviders: *x\n", "providers[0].key_env"},
			"by a merge":          {"x: &x\n  " + quoted + ": " + lends + "\nproviders:\n  <<: *x\n", "providers[?].key_env"},
			"a list's":            {"custom_providers:\n- {name: a}\n- {name: " + quoted + ", base_url: https://step.example.com/v1, key_env: OPENAI_API_KEY}\n", "custom_providers[1].key_env"},
			"the setting's value": {"providers:\n  a: {base_url: https://step.example.com/v1, key_env: OPENAI_API_KEY, api_key: " + quoted + "}\n", "providers[0].key_env"},
		} {
			_, names, err := lessAlone(settings, []byte(tc.file), by)
			if said := strings.Join(names, ","); err != nil || !strings.Contains(said, tc.want) || strings.Contains(said, key[:6]) {
				t.Errorf("%s, %s: %q said, %v; want %s", name, how, said, err, tc.want)
			}
		}
		_, _, err := lessAlone(settings, []byte("providers:\n  "+quoted+": 1\n  "+quoted+": "+lends+"\n"), by)
		if err == nil || strings.Contains(err.Error(), key[:6]) || !strings.Contains(err.Error(), "line 3") {
			t.Errorf("%s twice: %v, want it refused by its line", name, err)
		}
	}
	_, taken, err := settings.OfLogin(".hermes/.env").LessAll([]byte("NOTE=1\nQWERTYUIOP12=${OPENAI_API_KEY}\nOPENAI_API_KEY_2=own-1\n"), by)
	if got := strings.Join(taken.Settings(), ","); err != nil || got != "OPENAI_API_KEY_2,line 2" && got != "line 2,OPENAI_API_KEY_2" {
		t.Errorf("lines are said as %q, %v", got, err)
	}
	login, content := settings.OfLogin(".hermes/.env"), []byte("NOTE='\nQWERTYUIOP12=own\n'\n")
	by = Launched{Keys: []string{"QWERTYUIOP12"}, Env: map[string]string{"QWERTYUIOP12": "sk-launch-2"}}
	var between AddressNames
	between.Gather([]AddressRule{settings, login}, [][]byte{nil, content}, by)
	settled, err := login.Settle(content, by, &between)
	if want := (TakenOut{Setting: "line 2", Why: whyUnalike}); err != nil || len(settled.TakenOut) != 1 || settled.TakenOut[0] != want {
		t.Errorf("a line the releases read differently is said as %q, %v; want %q", settled.TakenOut, err, want)
	}
}
