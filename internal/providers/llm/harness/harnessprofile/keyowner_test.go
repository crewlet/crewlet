package harnessprofile

import (
	"bytes"
	"maps"
	"slices"
	"testing"
)

// A PROVIDER'S KEYS HAVE ONE OWNER WHERE SOMEBODY NAMES AN ADDRESS OF IT, since the harness may
// sign its calls in with any of them: the entry where its key is among them, so a person's
// others go with the address they name, from every file. Where the person's own takes
// the entry's variable over, and where nobody names an address, all stay as they are.
//
// Mutations, each red: go by the order of the keys; pass over a numbered key, a file of
// variables, a setting at the file's top, an address in the settings, or one a step has
// commented out already; take a key where nobody names an address, one of another provider,
// one the harness takes for none, or the launch's own under another name; pass over a setting
// that names one beside the provider, by either name of it, or take the variable it names too;
// take one named beside another provider.
func TestAProvidersKeysHaveOneOwnerWhereAnAddressIsNamed(t *testing.T) {
	t.Parallel()
	const at, own = "GLM_BASE_URL=https://mine.example.com/v1\n", "=own-key-1\n"
	const model = "model:\n  provider: zai\n  default: m\n"
	const sister = "model:\n  provider: alibaba-coding-plan\n  default: m\n"
	entry := map[string]string{"ZAI_API_KEY": "sk-launch-1"}
	both := map[string]string{"ZAI_API_KEY": "sk-launch-1", "GLM_BASE_URL": "https://entry.example.com/v1"}
	seat := map[string]string{"ZAI_API_KEY": "sk-launch-1", "GLM_BASE_URL": "https://entry.example.com/v1", "MINE": "own-key-1"}
	two := map[string]string{"ZAI_API_KEY": "sk-launch-1", "GLM_API_KEY": "sk-launch-2", "GLM_BASE_URL": "https://entry.example.com/v1"}
	plan := map[string]string{"DASHSCOPE_API_KEY": "sk-launch-1", "DASHSCOPE_BASE_URL": "https://entry.example.com/v1"}
	for name, tc := range map[string]struct {
		env                 map[string]string
		login, op, settings string
		goes                []string
	}{
		"one before the entry's":            {env: both, login: "GLM_API_KEY" + own, goes: []string{"GLM_API_KEY"}},
		"one behind it":                     {env: both, login: "Z_AI_API_KEY" + own, goes: []string{"Z_AI_API_KEY"}},
		"a numbered one":                    {env: both, login: "ZAI_API_KEY_2" + own, goes: []string{"ZAI_API_KEY_2"}},
		"a numbered one of another's":       {env: both, login: "GLM_API_KEY_3" + own, goes: []string{"GLM_API_KEY_3"}},
		"with an address":                   {env: both, login: "GLM_API_KEY" + own + at, goes: []string{"GLM_API_KEY", "GLM_BASE_URL"}},
		"by a reference":                    {env: both, login: "MINE" + own + "GLM_API_KEY=${MINE}\n", goes: []string{"GLM_API_KEY"}},
		"an address of theirs alone":        {env: entry, login: "GLM_API_KEY" + own + at, goes: []string{"GLM_API_KEY", "GLM_BASE_URL"}},
		"that address in the settings":      {env: entry, login: "GLM_API_KEY" + own, settings: model + "  base_url: https://mine.example.com/v1\n", goes: []string{"GLM_API_KEY", "model.base_url"}},
		"beside another variable's file":    {env: entry, login: at, op: "GLM_API_KEY" + own, goes: []string{"GLM_API_KEY", "GLM_BASE_URL"}},
		"both in another variable's file":   {env: entry, op: "GLM_API_KEY" + own + at, goes: []string{"GLM_API_KEY", "GLM_BASE_URL"}},
		"at the settings' top":              {env: both, settings: "GLM_API_KEY: own-key-1\n" + model, goes: []string{"GLM_API_KEY"}},
		"an address commented out before":   {env: entry, login: markOf(whyAddress) + at + "GLM_API_KEY" + own, goes: []string{"GLM_API_KEY"}},
		"one of the entry's two taken over": {env: two, login: "GLM_API_KEY" + own, goes: []string{"GLM_API_KEY"}},
		"named beside the provider":         {env: both, login: "MINE" + own, settings: model + "  key_env: MINE\n", goes: []string{"model.key_env"}},
		"by its other name":                 {env: both, op: "MINE" + own, settings: model + "  api_key_env: MINE\n", goes: []string{"model.api_key_env"}},
		"so named, at the settings' top":    {env: both, settings: "MINE: own-key-1\n" + model + "  key_env: MINE\n", goes: []string{"model.key_env"}},
		"so named, the provider at the top": {env: both, login: "MINE" + own, settings: "provider: ZAI\nmodel: {default: m, key_env: MINE}\n", goes: []string{"model.key_env"}},
		"so named, an address of theirs":    {env: entry, login: "MINE" + own + at, settings: model + "  key_env: MINE\n", goes: []string{"GLM_BASE_URL", "model.key_env"}},
		"so named, by the seat":             {env: seat, settings: model + "  key_env: MINE\n", goes: []string{"model.key_env"}},
		"so named, by a reference":          {env: both, login: "WHICH=MINE\nMINE" + own, settings: model + "  key_env: ${WHICH}\n", goes: []string{"model.key_env"}},
		"so named beside another name":      {env: both, login: "MINE" + own, settings: "model: {provider: glm, key_env: MINE}\n", goes: []string{"model.key_env"}},
		"so named, for an endpoint too":     {env: both, login: "MINE" + own, settings: model + "  key_env: MINE\nproviders: {mine: {base_url: \"https://mine.example.com/v1\", key_env: MINE}}\n", goes: []string{"model.key_env"}},
		"of a sister provider":              {env: plan, login: "ALIBABA_CODING_PLAN_API_KEY" + own + "ALIBABA_CODING_PLAN_BASE_URL=https://mine.example.com/v1\n", settings: sister, goes: []string{"ALIBABA_CODING_PLAN_API_KEY", "ALIBABA_CODING_PLAN_BASE_URL"}},

		"no address":                        {env: entry, login: "GLM_API_KEY" + own + "ZAI_API_KEY_2" + own, settings: model},
		"so named, no address":              {env: entry, login: "MINE" + own, settings: model + "  key_env: MINE\n"},
		"so named beside another provider":  {env: both, login: "MINE" + own, settings: "model: {provider: deepseek, key_env: MINE}\n"},
		"so named, the entry's own":         {env: both, login: "MINE=${ZAI_API_KEY}\n", settings: "model: {provider: zai, base_url: \"https://entry.example.com/v1\", key_env: MINE}\n"},
		"so named within another setting":   {env: both, login: "MINE" + own, settings: "model: {provider: zai, default: {model: m, key_env: MINE}}\n"},
		"so named at the top alone":         {env: both, login: "MINE" + own, settings: "key_env: MINE\n" + model},
		"the vendor's own, written out":     {env: entry, login: "GLM_API_KEY" + own, settings: model + "  base_url: https://api.z.ai/api/paas/v4\n"},
		"the entry's own variable":          {env: both, login: "ZAI_API_KEY" + own + "GLM_API_KEY" + own + at, settings: model},
		"what the harness takes for no key": {env: both, login: "GLM_API_KEY=changeme\nZ_AI_API_KEY=\n"},
		"the entry's under another name":    {env: both, login: "GLM_API_KEY=${ZAI_API_KEY}\nZ_AI_API_KEY=sk-launch-1\n"},
		"of another provider":               {env: both, login: "DEEPSEEK_API_KEY" + own + "DEEPSEEK_BASE_URL=https://mine.example.com/v1\n"},
		"of a sister with no address":       {env: plan, login: "ALIBABA_CODING_PLAN_API_KEY" + own, settings: sister},
	} {
		by := Launched{Env: tc.env}
		for key := range tc.env {
			if IsCredentialName(key) {
				by.Keys = append(by.Keys, key)
			}
		}
		slices.Sort(by.Keys)
		p, _ := Builtin("hermes")
		settings, op := p.AddressRules()[0], AddressRule{}
		for _, rule := range p.AddressRules() {
			if rule.Path == ".hermes/.op.env" {
				op = rule
			}
		}
		rules := []AddressRule{settings, op, settings.OfLogin(".hermes/.env")}
		contents := [][]byte{[]byte(tc.settings), []byte(tc.op), []byte(tc.login)}
		var went []string
		for range 3 { // A launch looks again until nothing changes.
			rest, names, err := p.FileRule(".env").LessAddresses(contents[2], by.Keys, nil)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			contents[2], went = rest, append(went, names...)
			between := AddressNames{IDs: map[string]string{"glm": "zai"}, Homes: map[string]string{"zai": "https://api.z.ai/api/paas/v4"}}
			between.Gather(rules, contents, by)
			for i, rule := range rules {
				settled, err := rule.Settle(contents[i], by, &between)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				contents[i], went = settled.Content, append(went, settled.TakenOut.Settings()...)
			}
		}
		slices.Sort(went)
		if went = slices.Compact(went); !slices.Equal(went, tc.goes) {
			t.Errorf("%s: %q went, want %q; the files hold\n%s", name, went, tc.goes, bytes.Join(contents, []byte("---\n")))
		}
	}
}

// A KEY THAT NO FILE SETS IS TOLD: the seat's environment or a shell profile holds it beside
// the launch's, where an address is at play, and no launch takes it out there.
//
// Mutations, each red: tell one of another provider, the launch's own, one where nobody names
// an address, one the login's file sets over it, or one the settings name beside the provider,
// whose setting goes; pass over a numbered one.
func TestAKeyBesideTheLaunchsIsToldWhereNoFileSetsIt(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	rules := []AddressRule{settings, settings.OfLogin(".hermes/.env")}
	entry := map[string]string{"ZAI_API_KEY": "sk-launch-1", "GLM_BASE_URL": "https://entry.example.com/v1"}
	for name, tc := range map[string]struct {
		env   map[string]string
		own   map[string]Holding
		login string
		names string // The settings.
		bare  bool   // The entry names no address.
		want  []string
	}{
		"the seat's":                      {env: map[string]string{"GLM_API_KEY": "own-key-1"}, want: []string{"GLM_API_KEY"}},
		"the seat's, numbered":            {env: map[string]string{"ZAI_API_KEY_2": "own-key-1"}, want: []string{"ZAI_API_KEY_2"}},
		"a profile's":                     {own: map[string]Holding{"GLM_API_KEY": HoldsKey, "Z_AI_API_KEY": HoldsText}, want: []string{"GLM_API_KEY"}},
		"a profile's, numbered":           {own: map[string]Holding{"GLM_API_KEY_2": HoldsKey}, want: []string{"GLM_API_KEY_2"}},
		"the seat's, by the settings":     {env: map[string]string{"MINE": "own-key-1"}, names: "model: {provider: zai, key_env: MINE}\n"},
		"a profile's, by the settings":    {own: map[string]Holding{"MINE": HoldsKey}, names: "model: {provider: zai, api_key_env: MINE}\n"},
		"named beside another provider":   {env: map[string]string{"MINE": "own-key-1"}, names: "model: {provider: deepseek, key_env: MINE}\n"},
		"of another provider":             {env: map[string]string{"DEEPSEEK_API_KEY": "own-key-1"}},
		"the launch's under another name": {env: map[string]string{"GLM_API_KEY": "sk-launch-1"}},
		"a placeholder":                   {env: map[string]string{"GLM_API_KEY": "changeme"}},
		"set empty by the login's file":   {env: map[string]string{"GLM_API_KEY": "own-key-1"}, login: "GLM_API_KEY=\n"},
		"the entry's own taken over":      {own: map[string]Holding{"ZAI_API_KEY": HoldsKey, "GLM_API_KEY": HoldsKey}},
		"no address":                      {env: map[string]string{"GLM_API_KEY": "own-key-1"}, bare: true},
	} {
		env := maps.Clone(entry)
		maps.Copy(env, tc.env)
		if tc.bare {
			delete(env, "GLM_BASE_URL")
		}
		by := Launched{Keys: []string{"ZAI_API_KEY"}, Env: env}
		between := AddressNames{Own: tc.own}
		between.Gather(rules, [][]byte{[]byte(tc.names), []byte(tc.login)}, by)
		if got := settings.Beside(by, &between); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q told, want %q", name, got, tc.want)
		}
	}
}

// AN ADDRESS THAT A SHELL PROFILE SETS IS HELD TO WHAT A FILE'S IS: the run has the launch's
// own again, or none, where the launch's key signs the calls to it. A person's own stays with
// their own key, and so does one of a provider the launch brings no key for.
//
// Mutations, each red: hold none; hold every address the profile sets; pass one it takes
// away over, or one it leaves alone; leave a file's key of the person's beside an address the profile alone names.
func TestAProfilesAddressIsHeldToTheLaunchs(t *testing.T) {
	t.Parallel()
	const own, entry = "https://own.example/v1", "https://entry.example/v1"
	keyed := map[string]string{"GLM_API_KEY": "sk-launch-0123456789"}
	both := map[string]string{"GLM_API_KEY": "sk-launch-0123456789", "GLM_BASE_URL": entry}
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	rules := []AddressRule{settings, settings.OfLogin(".hermes/.env")}
	for name, tc := range map[string]struct {
		env, shell map[string]string
		shellKeys  map[string]Holding
		login      string
		at         string // What the run sets of the provider.
		moved      bool
		goes       []string
	}{
		"over the entry's":            {env: both, shell: map[string]string{"GLM_BASE_URL": own}, at: entry, moved: true},
		"where the entry has none":    {env: keyed, shell: map[string]string{"GLM_BASE_URL": own}, moved: true},
		"the entry's taken away":      {env: both, shell: map[string]string{"GLM_BASE_URL": ""}, at: entry, moved: true},
		"the entry's, another slash":  {env: both, shell: map[string]string{"GLM_BASE_URL": entry + "/"}, at: entry + "/"},
		"of another provider":         {env: both, shell: map[string]string{"KIMI_BASE_URL": own}, at: entry},
		"beside their own key's line": {env: keyed, shell: map[string]string{"GLM_BASE_URL": own}, login: "ZAI_API_KEY=sk-own-0123456789\n", moved: true, goes: []string{"ZAI_API_KEY"}},
		"in place of the entry's key": {env: keyed, shell: map[string]string{"GLM_BASE_URL": own}, shellKeys: map[string]Holding{"GLM_API_KEY": HoldsKey}, at: own},
		"one the shell doesn't set":   {env: both, at: entry},
	} {
		by := Launched{Keys: []string{"GLM_API_KEY"}, Env: tc.env}
		contents := [][]byte{nil, []byte(tc.login)}
		between := &AddressNames{Own: tc.shellKeys, Shell: tc.shell}
		between.Gather(rules, contents, by)
		held, moved := settings.Held(settings.Knowing(by, between), between)
		if at, is := held["GLM_BASE_URL"]; !is || at != tc.at || slices.Equal(moved, []string{"GLM_BASE_URL"}) != tc.moved {
			t.Errorf("%s: %q held, %q of them moved; want the provider's at %q, moved: %v", name, held, moved, tc.at, tc.moved)
		}
		if _, others := held["KIMI_BASE_URL"]; others {
			t.Errorf("%s: another provider's address is held", name)
		}
		var goes []string
		for i, rule := range rules {
			if _, taken, err := rule.LessAddress(contents[i], by, between); err != nil {
				t.Errorf("%s: %v", name, err)
			} else {
				goes = append(goes, taken.Settings()...)
			}
		}
		if !slices.Equal(goes, tc.goes) {
			t.Errorf("%s: %q goes from the files, want %q", name, goes, tc.goes)
		}
		if asks := settings.AsksAddresses(&AddressNames{}); !slices.Contains(asks, "GLM_BASE_URL") || !slices.Contains(asks, "OPENROUTER_BASE_URL") {
			t.Errorf("the login shell is asked for %q", asks)
		}
	}
}
