package harnessprofile

import (
	"cmp"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// hermesNames answers as Hermes's own table of names does.
func hermesNames(names []string) (map[string]string, error) {
	table, ids := map[string]string{"claude": "anthropic", "claude-code": "anthropic", "glm": "zai"}, map[string]string{}
	for _, name := range names {
		if id := table[name]; id != "" {
			ids[name] = id
		}
		// `provider:model`, or `provider/model` of one the settings have an entry for, which is when it is asked.
		if model, asks := strings.CutPrefix(name, "-m "); asks {
			if i := strings.IndexAny(model, ":/"); i > 0 {
				ids[name] = cmp.Or(table[model[:i]], model[:i]) + " " + model[i+1:]
			} else if model == "best" { // An alias of the settings'.
				ids[name] = "anthropic a-model"
			}
		}
	}
	return ids, nil
}

// A CALL ON THE ENGINE'S HOST STATES WHAT A LAUNCH WOULD, under each name the harness has for the
// provider, only where the call or something beside it calls it, and nothing over a seeded setting.
//
// Mutations, each red: state it with no address, over one seeded, always, for the call alone, or
// under its id alone; leave out the API or a seeded auto; name a provider over a seeded one, or one
// the harness wouldn't pick; drop the rest of the settings; take another provider's name for one;
// go by the settings before the model's own provider, or say one on the command then; go on where
// a part has a key of its own and the harness doesn't say.
func TestACallOnTheHostStatesWhatALaunchWould(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const block = "${ANTHROPIC_BASE_URL}"
	signs := func(more ...string) map[string]string {
		env := map[string]string{"ANTHROPIC_API_KEY": "k", "ANTHROPIC_BASE_URL": "https://entry.example.com"}
		for _, name := range more {
			name, value, is := strings.Cut(name, "=")
			if env[name] = value; !is {
				env[name] = "other"
			}
		}
		return env
	}
	for name, tc := range map[string]struct {
		env          map[string]string
		seeded       string
		states       bool
		named, holds string
		login        string
		also         string // The other name it is stated under.
		picks        string // The provider the harness says it picks, "" for a call that doesn't ask.
		says         string // The provider the command names.
		off          bool   // Nothing is said of the call's model.
		model        string // The call's, "" for a plain one.
	}{
		"chosen by the model":                 {env: signs(), seeded: "model: {provider: xai}\n", model: "anthropic:a-model", states: true},
		"by the model, with settings of it":   {env: signs(), seeded: "model: {provider: 'custom:mine'}\nproviders: {anthropic: {request_timeout_seconds: 9}}\nauxiliary: {vision: {provider: anthropic}}\n", model: "anthropic/a-model", states: true},
		"another chosen by the model":         {env: signs(), seeded: "model: {provider: anthropic}\n", model: "xai:a-model"},
		"another so, beside a helper":         {env: signs(), seeded: "model: {provider: anthropic}\nauxiliary: {vision: {provider: anthropic}}\n", model: "xai:a-model", states: true, off: true},
		"by an alias":                         {env: signs(), seeded: "model: {provider: xai}\nmodel_aliases: {best: {provider: anthropic, model: a-model}}\n", model: "best", states: true},
		"a model's own colon":                 {env: signs(), seeded: "model: {provider: xai}\n", model: ":free"},
		"a helper's, on another provider":     {env: signs(), seeded: "model: {provider: xai}\nauxiliary: {vision: {provider: Anthropic}}\n", states: true, says: "xai", off: true},
		"a fallback's, by its other name":     {env: signs("HERMES_INFERENCE_PROVIDER=xai"), seeded: "fallback_providers: [{provider: claude, model: m}]\n", states: true, also: "claude", says: "xai", off: true},
		"a helper's, the harness picks":       {env: signs("OPENROUTER_API_KEY"), seeded: "auxiliary: {vision: {provider: anthropic}}\n", states: true, picks: "openrouter", says: "openrouter", off: true},
		"a tool server's word":                {env: signs(), seeded: "model: {provider: xai}\ncustom_providers: [{name: mine, provider: anthropic}]\n"},
		"picked, with another's key before":   {env: signs("GLM_API_KEY"), states: true, picks: "anthropic"},
		"the file's before the environment's": {env: signs("HERMES_INFERENCE_PROVIDER=xai"), seeded: "model: {provider: anthropic}\n", states: true},
		"another name":                        {env: signs("HERMES_INFERENCE_PROVIDER=Claude"), states: true, also: "claude"},
		"another name seeded":                 {env: signs(), seeded: "model: {provider: claude}\n", states: true, also: "claude"},
		"one for a fallback seeded":           {env: signs(), seeded: "fallback_providers: [{provider: claude, model: m}]\n", states: true, named: "anthropic", also: "claude"},
		"one in the login's file":             {env: signs(), login: "HERMES_INFERENCE_PROVIDER=claude\n", states: true, also: "claude"},
		"one with settings seeded":            {env: signs("HERMES_INFERENCE_PROVIDER=claude"), seeded: "providers: {Claude: {request_timeout_seconds: 9}}\n", states: true, also: "Claude", holds: "request_timeout_seconds: 9"},
		"another's other name, beside it":     {env: signs(), seeded: "fallback_providers: [{provider: glm, model: m}]\n", states: true, named: "anthropic"},
		"another provider's other name":       {env: signs("HERMES_INFERENCE_PROVIDER=glm")},
		"a name nobody has":                   {env: signs("HERMES_INFERENCE_PROVIDER=nonesuch")},
		"an endpoint of the other name":       {env: signs("HERMES_INFERENCE_PROVIDER=claude"), seeded: "custom_providers: [{name: Claude, url: 'https://own.example.com'}]\n", states: true, holds: "own.example.com"},
		"an entry of the other name":          {env: signs("HERMES_INFERENCE_PROVIDER=claude"), seeded: "providers: {claude: {url: 'https://own.example.com'}}\n", states: true, holds: "own.example.com"},
		"one shown under it":                  {env: signs("HERMES_INFERENCE_PROVIDER=claude"), seeded: "providers: {mine: {name: Claude, url: 'https://own.example.com'}}\n", states: true, holds: "own.example.com"},
		"both":                                {env: signs(), states: true, named: "anthropic", holds: "coding_context"},
		"no address":                          {env: map[string]string{"ANTHROPIC_API_KEY": "k"}},
		"no key":                              {env: map[string]string{"ANTHROPIC_BASE_URL": "https://entry.example.com"}},
		"another key of the provider's":       {env: signs(anotherKeyOf(&p, "anthropic")), named: "anthropic"},
		"a key the harness picks before":      {env: signs("GLM_API_KEY"), picks: "zai"},
		"OpenRouter's key too":                {env: signs("OPENROUTER_API_KEY"), picks: "openrouter"},
		"a key the harness picks after":       {env: signs("DEEPSEEK_API_KEY"), states: true, named: "anthropic"},
		"a provider seeded":                   {env: signs(), seeded: "model: {provider: xai}\n"},
		"auto seeded":                         {env: signs(), seeded: "model:\n  provider: auto\n  default: m\n", states: true, named: "anthropic", holds: "default: m"},
		"its address seeded":                  {env: signs(), seeded: "providers: {anthropic: {url: 'https://own.example.com'}}\n"},
		"an endpoint of its name seeded":      {env: signs(), seeded: "custom_providers: [{name: Anthropic, base_url: 'https://own.example.com'}]\n"},
		"its settings seeded":                 {env: signs(), seeded: "providers: {Anthropic: {request_timeout_seconds: 9}}\n", states: true, named: "anthropic", holds: "request_timeout_seconds: 9"},
		"another's seeded":                    {env: signs(), seeded: "providers: {mine: {url: 'https://own.example.com'}}\n", states: true, named: "anthropic", holds: "own.example.com"},
		"OpenRouter's alone":                  {env: map[string]string{"OPENROUTER_API_KEY": "k", "OPENROUTER_BASE_URL": "https://entry.example.com"}, named: "openrouter"},
		"OpenRouter's, auto seeded":           {env: map[string]string{"OPENROUTER_API_KEY": "k", "OPENROUTER_BASE_URL": "https://entry.example.com"}, seeded: "model:\n  provider: auto\n  default: m\n", named: "openrouter", holds: "default: m"},
	} {
		seeded := "agent:\n  coding_context: \"off\"\n" + tc.seeded
		at, err := p.HostSignIn(tc.env, cmp.Or(tc.model, "a-model"), func(rel string) ([]byte, error) {
			switch rel {
			case ".hermes/config.yaml":
				return []byte(seeded), nil
			case ".hermes/.env":
				return []byte(tc.login), nil
			}
			return nil, nil
		}, func(names []string) (map[string]string, error) {
			ids, err := hermesNames(names)
			if open := slices.Contains(names, ""); open != (tc.picks != "") {
				t.Errorf("%s: the harness is asked which provider it picks: %v", name, open)
			} else if open {
				ids[""] = tc.picks
			}
			return ids, err
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if at.Says != tc.says || tc.states && strings.Contains(string(at.Content), "a-model") == tc.off {
			t.Errorf("%s: the command names %q, want %q, and the call's model is in the settings: %v\n%s", name, at.Says, tc.says, !tc.off, at.Content)
		}
		got := string(at.Content)
		if states := strings.Contains(got, "base_url: "+block) && strings.Contains(got, "key_env: ANTHROPIC_API_KEY") &&
			strings.Contains(got, "api_mode: anthropic_messages"); states != tc.states || !strings.Contains(got, tc.holds) || strings.Contains(got, "provider: auto") {
			t.Errorf("%s: the settings are\n%s\nwant the sign-in stated: %v, and %q kept", name, got, tc.states, tc.holds)
		}
		if entries := strings.Count(strings.ToLower(got), "anthropic:\n"); tc.states && entries != 1 {
			t.Errorf("%s: the settings have %d entries for the provider, want one:\n%s", name, entries, got)
		}
		var doc struct {
			Providers map[string]map[string]any `yaml:"providers"`
		}
		if err := yaml.Unmarshal(at.Content, &doc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		under := []string{}
		for spelled, entry := range doc.Providers {
			if entry["base_url"] == block && !strings.EqualFold(spelled, "anthropic") {
				under = append(under, spelled)
			}
		}
		if strings.Join(under, ",") != tc.also {
			t.Errorf("%s: the sign-in is stated under %q too, want %q:\n%s", name, under, tc.also, got)
		}
		if at.Provider != tc.named || (at.Variable == "HERMES_INFERENCE_PROVIDER") != (tc.named != "") {
			t.Errorf("%s: %q set to %q, want the provider %q", name, at.Variable, at.Provider, tc.named)
		}
	}
	if _, err := p.HostSignIn(signs(), "", func(string) ([]byte, error) { return []byte("agent: [\n"), nil }, hermesNames); err == nil {
		t.Error("settings that can't be read were written over")
	}
	silent := func([]string) (map[string]string, error) { return nil, errors.New("it said nothing") }
	// ONE THAT ANSWERS AND NAMES NO PROVIDER for the call hasn't said it.
	at, err := p.HostSignIn(signs("GLM_API_KEY"), "", func(string) ([]byte, error) { return nil, nil },
		func([]string) (map[string]string, error) { return map[string]string{}, nil })
	if err != nil || at.Unsaid == nil || at.Content != nil {
		t.Errorf("a harness that names no provider for the call: %v, %v and %q stated, want that said and nothing stated", err, at.Unsaid, at.Content)
	}
	// THE MODEL'S NAME WITHOUT THE PROVIDER'S BEFORE IT IS SAID TOO, as the harness asks for it there, and no other part of one.
	for model, short := range map[string]bool{"anthropic/a-model": true, "team/a-model": false} {
		at, err := p.HostSignIn(signs(), model, func(string) ([]byte, error) { return nil, nil }, hermesNames)
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]bool{model: true, "a-model": short} {
			if strings.Contains(string(at.Content), "\n            "+name+":") != want {
				t.Errorf("for the model %q the settings say %q: want that %v\n%s", model, name, want, at.Content)
			}
		}
	}
	// ONE THAT CAN'T SAY WHOM THE CALL GOES TO ends it only where the settings have an address or a key of their own.
	type call struct{ named, model string }
	for call, asked := range map[call]bool{{"claude", ""}: true, {"anthropic", ""}: false, {"xai", ""}: false, {"auto", ""}: false, {"", ""}: false,
		{"xai", "anthropic:a-model"}: true} {
		for _, own := range []string{"", "auxiliary: {vision: {provider: xai, api_key: own-key-0123}}\n", "providers: {mine: {url: 'https://own.example.com'}}\n"} {
			at, err := p.HostSignIn(signs("HERMES_INFERENCE_PROVIDER="+call.named), call.model, func(rel string) ([]byte, error) {
				if rel == ".hermes/config.yaml" {
					return []byte(own), nil
				}
				return nil, nil
			}, silent)
			asked := asked || strings.Contains(own, "mine") // A name of their own is asked about too.
			if ends := asked && own != ""; (err != nil) != ends || ends && (!strings.Contains(err.Error(), "set model.provider") || strings.Contains(err.Error(), "own-key-0123")) ||
				!ends && (at.Unsaid != nil) != asked || asked && at.Content != nil {
				t.Errorf("a call %+v beside %q of a harness that says nothing: %v, %v and %q stated; want it to end: %v", call, own, err, at.Unsaid, at.Content, ends)
			}
		}
	}
}

// THE ENTRY A CALL ON THE HOST STATES HAS NO KEY AND NOTHING OF ANOTHER ADDRESS beside its own,
// and what is seeded there of its models stays, with the call's own said to keep a prompt's cache.
//
// Mutations, each red: leave a key seeded beside it, by either kind of setting; leave a header; say
// nothing of the model; say it over what is seeded of it; lose what is seeded of another, or a list;
// state the second of two spellings.
func TestTheEntryACallStatesStandsAlone(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	env := map[string]string{"ANTHROPIC_API_KEY": "k", "ANTHROPIC_BASE_URL": "https://entry.example.com"}
	const cached = "a-model: {prompt_caching: true}"
	for name, tc := range map[string]struct{ seeded, more, beside string }{
		"nothing seeded":        {"", "models: {" + cached + "}", ""},
		"a key and its headers": {"anthropic: {api_key: own-1, key_env: OWN_KEY, key_cmd: print, extra_headers: {X-Team: own}, request_timeout_seconds: 9}", "request_timeout_seconds: 9, models: {" + cached + "}", ""},
		"another model":         {"anthropic: {models: {m: {context_length: 5}}}", "models: {m: {context_length: 5}, " + cached + "}", ""},
		"the model":             {"anthropic: {models: {a-model: {context_length: 5}}}", "models: {a-model: {context_length: 5, prompt_caching: true}}", ""},
		"the model, off":        {"anthropic: {models: {a-model: {prompt_caching: false}}}", "models: {a-model: {prompt_caching: false}}", ""},
		"models in a list":      {"anthropic: {models: [m, {id: a-model, context_length: 5}]}", "models: {m: {}, a-model: {context_length: 5, prompt_caching: true}}", ""},
		"two spellings":         {"anthropic: {rate_limit_delay: 1}, Anthropic: {rate_limit_delay: 2}", "rate_limit_delay: 2, models: {" + cached + "}", ", anthropic: {rate_limit_delay: 1}"},
	} {
		at, err := p.HostSignIn(env, "a-model", func(rel string) ([]byte, error) {
			if rel == ".hermes/config.yaml" {
				return []byte("providers: {" + tc.seeded + "}\n"), nil
			}
			return nil, nil
		}, hermesNames)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		under := "anthropic"
		if tc.beside != "" {
			under = "Anthropic"
		}
		want, err := decodeYAML([]byte("providers: {" + under + ": {base_url: '${ANTHROPIC_BASE_URL}', key_env: ANTHROPIC_API_KEY, " +
			"api_mode: anthropic_messages, transport: anthropic_messages, " + tc.more + "}" + tc.beside + "}"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, gotErr := decodeYAML(at.Content); gotErr != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the settings are\n%s (%v)\nwant %v", name, at.Content, gotErr, want)
		}
	}
}
