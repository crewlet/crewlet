package harnessprofile

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// A NAME WRITTEN AS A REFERENCE IS JUDGED AS THE NAME IT COMES TO, in each setting that
// carries one and whoever sets the variable: a file settles as it does with the name written
// out. Nobody is asked whose the reference itself is.
//
// Mutations, each red: read any of these settings as it is written; follow no value of the
// login's file, of the environment, of the login shell or of another file; follow no env: form,
// or none with text around it; ask the shell for none.
func TestANameByReferenceIsJudgedAsTheNameItComesTo(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	login := settings.OfLogin(".hermes/.env")
	const step = "https://step.example.com"
	entry := map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com",
		"OPENAI_API_KEY": "sk-launch-2", "OPENAI_BASE_URL": "https://entry.example.com/v1",
		"OPENROUTER_API_KEY": "sk-launch-3", "OPENROUTER_BASE_URL": "https://entry.example.com/v1", "MINE": "own-key-0123"}
	files := map[string]struct{ name, file string }{
		"a fallback's, its key and address": {"anthropic", "fallback_providers:\n  - provider: NAMED\n    model: m2\n    key_env: MINE\n    base_url: " + step + "\n"},
		"a fallback's with no address":      {"openrouter", "fallback_providers:\n  - provider: NAMED\n    model: m2\n"},
		"the model's":                       {"anthropic", "model:\n  provider: NAMED\n  default: m\n  base_url: " + step + "\n"},
		"a helper's that never signs":       {"anthropic", "auxiliary:\n  curator:\n    provider: NAMED\n    base_url: " + step + "\n    api_key: own-key-0123\n"},
		"one in a part of nobody's":         {"anthropic", "somewhere:\n  provider: NAMED\n  base_url: " + step + "\n"},
		"an endpoint's own":                 {"anthropic", "custom_providers:\n  - name: NAMED\n    base_url: " + step + "\n"},
		"a vendor's entry's endpoint":       {"mine", "image_gen:\n  openai:\n    provider: NAMED\nproviders:\n  mine:\n    base_url: " + step + "\n"},
		"a key's within another, at one": {"anthropic", "providers:\n  anthropic:\n    base_url: " + step + "\nauxiliary:\n  vision:\n    provider: zai\n" +
			"    model: m\n    other:\n      provider: NAMED\n      api_key: own-key-0123\n"},
		"a key's endpoint": {"mine", "fallback_model:\n  provider: custom:NAMED\n  model: m2\n  api_key: own-key-0123\n" +
			"providers:\n  mine:\n    base_url: " + step + "\n    api_key: ${ANTHROPIC_API_KEY}\n"},
	}
	settle := func(file, dotenv string, env, shell map[string]string) (string, *AddressNames) {
		t.Helper()
		by := Launched{Keys: []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY"}, Env: maps.Clone(entry)}
		maps.Copy(by.Env, env)
		between := &AddressNames{Release: "0.23.3", Shell: shell}
		between.Gather([]AddressRule{settings, login}, [][]byte{[]byte(file), []byte(dotenv)}, by)
		settled, err := settings.Settle([]byte(file), by, between)
		if err != nil {
			t.Fatal(err)
		}
		return string(settled.Content), between
	}
	for kind, tc := range files {
		written := strings.ReplaceAll(tc.file, "NAMED", tc.name)
		want, _ := settle(written, "", nil, nil)
		if want == written {
			t.Errorf("%s: written out it stays as it is, so the case says nothing", kind)
		}
		for _, ref := range []string{"${PV}", "${env:PV}", "${ PV }"} {
			file := strings.ReplaceAll(tc.file, "NAMED", ref)
			for source, set := range map[string]struct {
				dotenv     string
				env, shell map[string]string
			}{
				"the login's file":              {dotenv: "PV=" + tc.name + "\n"},
				"the login's file over the env": {dotenv: "PV=" + tc.name + "\n", env: map[string]string{"PV": "xai"}},
				"the environment":               {env: map[string]string{"PV": tc.name}},
				"the login shell":               {shell: map[string]string{"PV": tc.name}},
				"the login shell over the env":  {env: map[string]string{"PV": "xai"}, shell: map[string]string{"PV": tc.name}},
			} {
				got, between := settle(file, set.dotenv, set.env, set.shell)
				if got != strings.ReplaceAll(want, written, file) && strings.ReplaceAll(got, ref, tc.name) != want {
					t.Errorf("%s, as %s by %s: it settles as\n%s\nwant as written out\n%s", kind, ref, source, got, want)
				}
				if slices.ContainsFunc(between.Asks(), func(name string) bool { return strings.Contains(name, "$") }) {
					t.Errorf("%s, as %s: the harness is asked whose %q is", kind, ref, between.Asks())
				}
				if asked := slices.Contains(settings.AsksAddresses(between), "PV"); asked != (set.dotenv == "") {
					t.Errorf("%s, by %s: the login shell is asked for it %v", kind, source, asked)
				}
			}
		}
	}
	// WHAT NOTHING SETS stays the text the harness has then: nobody's name.
	if _, between := settle("fallback_model: {provider: \"${PV}\", model: m2}\n", "", nil, nil); !slices.Equal(between.Asks(), []string{"${pv}"}) {
		t.Errorf("the harness is asked whose %q are, want the text it has itself", between.Asks())
	}
}

// A VARIABLE THAT A SHELL PROFILE SETS TO NOTHING is in no name, whatever the launch's
// environment has in it, and one it doesn't set stays the text it is.
//
// Mutations, each red: take one set to nothing for one that isn't set, or the other way
// round; go by the environment's value where the profile empties it.
func TestAVariableSetToNothingIsInNoName(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	r := p.AddressRules()[0]
	settle := func(file string, env, shell map[string]string, has map[string]bool) string {
		t.Helper()
		by := Launched{Keys: []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1",
			"ANTHROPIC_BASE_URL": "https://entry.example.com", "OPENAI_API_KEY": "sk-launch-2", "OPENAI_BASE_URL": "https://entry.example.com/v1", "MINE": "own-key-0123"}}
		maps.Copy(by.Env, env)
		between := &AddressNames{Release: "0.23.3", IDs: map[string]string{}, Shell: shell, Has: has}
		between.Gather([]AddressRule{r}, [][]byte{[]byte(file)}, by)
		settled, err := r.Settle([]byte(file), by, between)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(settled.TakenOut.Settings(), ",")
	}
	const step = "https://step.example.com"
	for kind, tc := range map[string]struct{ name, file string }{
		"a fallback's":                {"anthropic", "fallback_model:\n  provider: \"NAMED\"\n  model: m2\n  key_env: MINE\n  base_url: " + step + "\n"},
		"the model's":                 {"anthropic", "model:\n  provider: \"NAMED\"\n  default: m\n  base_url: " + step + "\n"},
		"an endpoint's own":           {"anthropic", "custom_providers:\n  - name: \"NAMED\"\n    base_url: " + step + "\n"},
		"a vendor's entry's endpoint": {"mine", "image_gen:\n  openai:\n    provider: \"NAMED\"\nproviders:\n  mine:\n    base_url: " + step + "\n"},
	} {
		as := func(name string) string { return strings.ReplaceAll(tc.file, "NAMED", name) }
		none, written, empty := map[string]bool{"PV": true}, settle(as(tc.name), nil, nil, nil), settle(as(""), nil, nil, nil)
		if written == "" {
			t.Errorf("%s: written out it stays, so the case says nothing", kind)
		}
		env, emptied := map[string]string{"PV": "xai"}, map[string]string{"PV": ""}
		for name, got := range map[string][2]string{
			"beside a name":             {settle(as(tc.name+"${PV}"), nil, nil, none), written},
			"beside a name, over a set": {settle(as(tc.name+"${PV}"), env, emptied, none), written},
			"alone":                     {settle(as("${PV}"), nil, nil, none), empty},
			"alone, over a set":         {settle(as("${PV}"), env, emptied, none), empty},
			"not set":                   {settle(as(tc.name+"${PV}"), nil, nil, map[string]bool{"PV": false}), settle(as(tc.name+"${PV}"), nil, nil, nil)},
			"taken away":                {settle(as(tc.name+"${PV}"), env, emptied, map[string]bool{"PV": false}), settle(as(tc.name+"${PV}"), nil, nil, nil)},
		} {
			if got[0] != got[1] {
				t.Errorf("%s, %s: %q taken out, want %q", kind, name, got[0], got[1])
			}
		}
	}
}

// ONE OF SEVERAL READINGS IS HELD TO EACH: a line that releases read differently may name
// either, and a name of more readings than are followed may be any provider's.
//
// Mutations, each red: go by the first reading; count a key as the person's where it is for one
// of them alone; take one of too many readings for nobody's.
func TestANameOfSeveralReadingsIsHeldToEach(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	r := p.AddressRules()[0]
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	many := make([]string, calledMax+1)
	for i := range many {
		many[i] = "x" + strings.Repeat("y", i)
	}
	for name, tc := range map[string]struct {
		values []string
		out    string
	}{
		"neither the launch's":  {[]string{"deepseek", "xai"}, ""},
		"one the launch's":      {[]string{"deepseek", "anthropic"}, "fallback_model.api_key,fallback_model.base_url"},
		"the last the launch's": {[]string{"alibaba", "anthropic"}, "fallback_model.api_key,fallback_model.base_url"},
		"too many":              {many, "fallback_model.api_key,fallback_model.base_url"},
	} {
		file := []byte("fallback_model:\n  provider: ${PV}\n  model: m2\n  base_url: https://step.example.com\n  api_key: own-key-0123\n")
		between := &AddressNames{Release: "0.23.3", IDs: map[string]string{}, given: map[string][]string{"PV": tc.values}}
		between.Gather([]AddressRule{r}, [][]byte{file}, by)
		settled, err := r.Settle(file, by, between)
		if got := strings.Join(settled.TakenOut.Settings(), ","); err != nil || got != tc.out {
			t.Errorf("%s: %q taken out, %v; want %q", name, got, err, tc.out)
		}
	}
}

// A NAME PAST THOSE THE HARNESS IS ASKED ABOUT is held as one it could not say, for as long as
// its answer is gone by: also once the names before it are gone from the file.
//
// Mutation: take one that was not asked about for one the harness doesn't know.
func TestANamePastThoseAskedAboutIsNotUnknown(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	r := p.AddressRules()[0]
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	entry := func(name string) string {
		return "  - {provider: " + name + ", model: m2, base_url: https://step.example.com, api_key: own-key-0123}\n"
	}
	many := "fallback_providers:\n"
	for i := range askedNamesMax {
		many += entry(fmt.Sprintf("a%03d", i))
	}
	var between AddressNames
	between.Gather([]AddressRule{r}, [][]byte{[]byte(many + entry("claude"))}, by)
	if asks := between.Asks(); len(asks) != askedNamesMax || slices.Contains(asks, "claude") {
		t.Fatalf("the premise: asked about %d names, want %d without the last", len(asks), askedNamesMax)
	}
	between.Answered(map[string]string{})
	between.Release = "0.23.3"
	for name, file := range map[string]string{"among them": many + entry("claude"), "alone": "fallback_providers:\n" + entry("claude")} {
		stands := &AddressNames{IDs: between.IDs, Release: between.Release}
		stands.Gather([]AddressRule{r}, [][]byte{[]byte(file)}, by)
		settled, err := r.Settle([]byte(file), by, stands)
		if err != nil || len(settled.TakenOut) != 2 {
			t.Errorf("%s: %q taken out, %v; want its key and address, and nothing else", name, settled.TakenOut.Settings(), err)
		}
	}
}

// A NAME THE HARNESS COULD NOT SAY may be a provider's the launch signs in to, in every place
// that names one: also for one more key of the model's, and in a part the profile doesn't
// know. One it was asked about and doesn't know is nobody's, and so is a declared endpoint's.
//
// Mutations, each red: take such a name for nobody's, at the model's further key or in an
// unknown part; hold a declared endpoint's to it, or a launch that signs nobody in there.
func TestANameTheHarnessCouldNotSayMayBeTheLaunchs(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	r := p.AddressRules()[0]
	entry := map[string]string{"ZAI_API_KEY": "sk-launch-1", "GLM_BASE_URL": "https://entry.example.com/v1", "MINE": "own-key-0123"}
	unplaced := map[string]string{"ZAI_API_KEY": "sk-launch-1", "MINE": "own-key-0123"}
	many := "delegation:\n"
	for i := range askedNamesMax {
		many += fmt.Sprintf("  a%03d: {provider: a%03d}\n", i, i)
	}
	const model, part = "model: {provider: glm, default: m, key_env: MINE}\n", "somewhere: {provider: glm, base_url: \"https://step.example.com\"}\n"
	for name, tc := range map[string]struct {
		file, out string
		ids       map[string]string
		env       map[string]string
	}{
		"the model's key":                   {file: model, out: "model.key_env"},
		"an unknown part":                   {file: part, out: "[0].base_url"},
		"the model's key, past the bound":   {file: many + model, ids: map[string]string{}, out: "model.key_env"},
		"an unknown part, past the bound":   {file: many + part, ids: map[string]string{}, out: "[1].base_url"},
		"the model's key, asked":            {file: model, ids: map[string]string{}},
		"an unknown part, asked":            {file: part, ids: map[string]string{}},
		"the model's key, its endpoint's":   {file: model + "providers: {glm: {x: 1}}\n"},
		"the model's key, no address named": {file: model, env: unplaced},
	} {
		by := Launched{Keys: []string{"ZAI_API_KEY"}, Env: entry}
		if tc.env != nil {
			by.Env = tc.env
		}
		var between AddressNames
		between.Gather([]AddressRule{r}, [][]byte{[]byte(tc.file)}, by)
		between.Answered(tc.ids)
		settled, err := r.Settle([]byte(tc.file), by, &between)
		if got := strings.Join(settled.TakenOut.Settings(), ","); err != nil || got != tc.out {
			t.Errorf("%s: %q taken out, %v; want %q", name, got, err, tc.out)
		}
	}
}

// A KEY THAT IS USED BESIDE AN ADDRESS ALONE is a person's only where that holds for each
// provider the name may be.
//
// Mutation: count it where it holds for one of them.
func TestAKeyThatNeedsAnAddressIsHeldToEachReading(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	r := p.AddressRules()[0]
	r.Parts = slices.Clone(r.Parts)
	at := slices.IndexFunc(r.Parts, func(part AddressPart) bool { return len(part.KeyNeedsAddress) > 0 })
	r.Parts[at].KeySigns = false
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com"}}
	file := []byte("auxiliary:\n  vision:\n    provider: ${PV}\n    base_url: https://step.example.com\n    api_key: own-key-0123\n")
	for out, values := range map[string][]string{"": {"openrouter"}, "auxiliary.vision.api_key,auxiliary.vision.base_url": {"anthropic", "openrouter"}} {
		between := &AddressNames{given: map[string][]string{"PV": values}}
		between.Gather([]AddressRule{r}, [][]byte{file}, by)
		settled, err := r.Settle(file, by, between)
		if got := strings.Join(settled.TakenOut.Settings(), ","); err != nil || got != out {
			t.Errorf("%q: %q taken out, %v; want %q", values, got, err, out)
		}
	}
}

// EVERY HELPER THE PROFILE LISTS KEEPS ITS OWN KEY BESIDE ITS ADDRESS, and any other of the
// harness's loses both, since nothing says whose key signs its calls.
//
// Mutations, each red: a helper off the list; a part that signs by its own key said not to.
func TestTheHelpersThatAreCalledByTheirOwnKey(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	by := Launched{Keys: []string{"DEEPSEEK_API_KEY"}, Env: map[string]string{"DEEPSEEK_API_KEY": "sk-launch-1", "DEEPSEEK_BASE_URL": "https://entry.example.com/v1", "MINE": "own-key-0123"}}
	for _, r := range p.AddressRules() {
		if r.dotenv() {
			continue
		}
		for helper, keeps := range map[string]bool{"vision": true, "compression": true, "approval": true, "mcp": true, "title_generation": true,
			"memory_query_rewrite": true, "tts_audio_tags": true, "triage_specifier": true, "kanban_decomposer": true, "kanban_estimator": true,
			"profile_describer": true, "goal_judge": true, "group_router": true, "monitor": true, "review": false, "voice_chat": false, "moa_reference": false} {
			file := "auxiliary:\n  " + helper + ":\n    provider: deepseek\n    key_env: MINE\n    base_url: https://step.example.com\n"
			var between AddressNames
			between.Gather([]AddressRule{r}, [][]byte{[]byte(file)}, by)
			settled, err := r.Settle([]byte(file), by, &between)
			if went := len(settled.TakenOut); err != nil || keeps && went != 0 || !keeps && went != 2 {
				t.Errorf("%s: %s: %q taken out, %v; want its key and address kept %v", r.Path, helper, settled.TakenOut.Settings(), err, keeps)
			}
		}
	}
}

// AN ERROR OF THE PARSER'S REPEATS NO WORD OF THE FILE, however it quotes one: it may be a key.
//
// Mutations, each red: leave what stands in single quotes, or in back quotes; hand a second
// document's error on as it is.
func TestAnUnreadableFilesErrorRepeatsNoWordOfIt(t *testing.T) {
	t.Parallel()
	for name, file := range map[string]string{
		"an anchor nobody sets": "a: *own_key_0123\n",
		"a value of its tag":    "a: !!int own_key_0123\n",
		"in a second document":  "a: 1\n---\nb: *own_key_0123\n",
	} {
		if _, err := decodeYAML([]byte(file)); err == nil || strings.Contains(err.Error(), "own_key") || !strings.Contains(err.Error(), "…") {
			t.Errorf("%s: %v, want an error with the word left out", name, err)
		}
	}
}

// WHY AN ENDPOINT'S KEY GOES IS ITS ADDRESS, a short one's too: an endpoint is sent it as it is.
//
// Mutation: hold it to what a key looks like elsewhere.
func TestAnEndpointsShortKeyGoesForItsAddress(t *testing.T) {
	t.Parallel()
	by := Launched{Keys: []string{"DEEPSEEK_API_KEY"}, Env: map[string]string{"DEEPSEEK_API_KEY": "sk-launch-1", "DEEPSEEK_BASE_URL": "https://entry.example.com/v1"}}
	settled, err := settledAlone(t, "providers:\n  deepseek:\n    base_url: https://step.example.com\n    api_key: x\n", by, nil)
	if want := (TakenOut{Setting: "providers.deepseek.api_key", Why: whyBeside}); err != nil || !slices.Contains(settled.TakenOut, want) {
		t.Errorf("%v taken out, %v; want %v among it", settled.TakenOut, err, want)
	}
}

// A VENDOR'S ENTRY IS CALLED BY ITS NAME, by either spelling of one of two words.
//
// Mutation: know a vendor by one spelling.
func TestAVendorsEntryIsNamedByEitherSpelling(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	r := p.AddressRules()[0]
	place, two := r.placing(nil), 0
	for _, route := range r.Routes {
		for _, key := range route.Signs {
			vendor := strings.ToLower(vendorOf(key))
			if strings.Contains(vendor, "_") {
				two++
			}
			for _, vendor := range []string{vendor, strings.ReplaceAll(vendor, "_", "-")} {
				if got, want := place([]any{"tts", vendor, "base_url"}), "tts."+vendor+".base_url"; vendor != "" && got != want {
					t.Errorf("the setting is called %q, want %q", got, want)
				}
			}
		}
	}
	if two < 5 {
		t.Errorf("%d vendors of two words, want more of them", two)
	}
}
