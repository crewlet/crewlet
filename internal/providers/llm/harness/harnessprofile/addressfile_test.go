package harnessprofile

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// lessAlone is [AddressRule.LessAddress] of content where no other file of the launch's
// names anything, and nobody asked the harness.
func lessAlone(rule AddressRule, content []byte, by Launched) ([]byte, []string, error) {
	var between AddressNames
	between.Gather([]AddressRule{rule}, [][]byte{content}, by)
	rest, taken, err := rule.LessAddress(content, by, &between)
	return rest, taken.Settings(), err
}

func settingAt(doc map[string]any, path ...string) string {
	value, _ := lookupKey(doc, path)
	return textOf(value)
}

// A HARNESS'S SETTINGS FILE NAMES NO OTHER ADDRESS FOR A KEY OF THE LAUNCH'S: an address
// beside a provider that takes one is commented out, but the launch's own; every other byte
// stays. One beside a provider that takes none of them stays, and one beside none, or
// one that goes by the host, unless the host may be named for a key of the launch's.
//
// Mutations, each red: take out every address; keep one beside a name the profile does
// not know, or beside none; hold a machine's name or custom to every key; read a
// reference as an address; tell a capital from a small letter; read the address as written, its slash
// too; look at the environment alone; write the file anew where a line will do; leave a
// setting that is no line of its own; say it again at the next launch; take a file that
// does not read for one with none.
func TestASettingsFileNamesNoOtherAddressForAKeyOfTheLaunchs(t *testing.T) {
	t.Parallel()
	p, ok := Builtin("hermes")
	if !ok || len(p.AddressRules()) == 0 {
		t.Fatal("no hermes profile with address files")
	}
	rule := p.AddressRules()[0]
	const url = "https://step.example.com/v1"
	note := markOf("model.base_url: "+whyAddress) + "base_url: " + url
	model := func(lines string) string { return "# mine\nmodel:\n" + lines + "agent:\n  x: [1, 2]  # kept\n" }
	keys := func(names ...string) Launched { return Launched{Keys: names} }
	for name, tc := range map[string]struct {
		by   Launched
		file string
		want string // "" for the file as it is
	}{
		"the key's provider": {keys("ANTHROPIC_API_KEY"), model("  provider: anthropic\n  base_url: " + url + "\n"),
			model("  provider: anthropic\n  " + note + "\n")},
		"a byte order mark at the start": {keys("ANTHROPIC_API_KEY"), "\ufeffmodel:\n  provider: anthropic\n  base_url: " + url + "\n",
			"\ufeffmodel:\n  provider: anthropic\n  " + note + "\n"},
		"one value for two keys, beside its own": {by: Launched{Keys: []string{"OPENAI_API_KEY", "XAI_API_KEY"},
			Env: map[string]string{"OPENAI_API_KEY": "one-key", "XAI_API_KEY": "one-key", "OPENAI_BASE_URL": url}},
			file: "providers: {mine: {base_url: " + url + ", key_env: OPENAI_API_KEY}}\n"},
		"windows lines": {keys("ANTHROPIC_API_KEY"), "model:\r\n  provider: Anthropic\r\n  base_url: " + url + "\r\n",
			"model:\r\n  provider: Anthropic\r\n  " + note + "\r\n"},
		"a name the profile does not know": {keys("ANTHROPIC_API_KEY"), model("  base_url: " + url + "\n  provider: claude\n"),
			model("  " + note + "\n  provider: claude\n")},
		"a provider the model names": {keys("ANTHROPIC_API_KEY"), model("  default: {provider: anthropic, model: m}\n  base_url: " + url + "\n"),
			model("  default: {provider: anthropic, model: m}\n  " + note + "\n")},
		"said before": {keys("ANTHROPIC_API_KEY"), model("  " + note + "\n  provider: anthropic\n  base_url: " + url + "\n"),
			model("  " + note + "\n  provider: anthropic\n")},
		"a flow mapping": {keys("ANTHROPIC_API_KEY"), "model: {provider: anthropic, base_url: \"" + url + "\"}\nx: 1\n",
			"model:\n  provider: anthropic\n  " + markOf("model.base_url: "+whyAddress) + "base_url: \"" + url + "\"\nx: 1\n"},
		"no provider, a host named for the key": {keys("X_AI_API_KEY"), model("  default: m\n  base_url: https://X-AI.example:8443/v1\n"),
			model("  default: m\n  " + markOf("model.base_url: "+whyAddress) + "base_url: https://X-AI.example:8443/v1\n")},
		"the only setting": {keys("STEP_API_KEY"), "model:\n  base_url: " + url + "\nx: 1\n",
			"model:\n  " + markOfEmptied("model.base_url: "+whyAddress) + "base_url: " + url + "\n  base_url: \"\"\nx: 1\n"},
		"custom, a host named for the key": {keys("GROQ_API_KEY"), model("  provider: custom\n  base_url: api.groq.example\n"),
			model("  provider: custom\n  " + markOf("model.base_url: "+whyAddress) + "base_url: api.groq.example\n")},
		"custom, a host nobody can read": {keys("OPENAI_API_KEY"), model("  provider: Custom\n  base_url: https://${WHERE}/v1\n"),
			model("  provider: Custom\n  " + markOf("model.base_url: "+whyAddress) + "base_url: https://${WHERE}/v1\n")},
		"custom, another host":           {by: keys("OPENAI_API_KEY"), file: model("  provider: custom\n  base_url: " + url + "\n")},
		"a machine's own address":        {by: keys("OLLAMA_API_KEY"), file: model("  provider: custom\n  base_url: http://[::1]:11434/v1\n")},
		"an endpoint of its own":         {by: keys("OPENAI_API_KEY"), file: model("  provider: custom:mine\n  base_url: " + url + "\n")},
		"custom, a machine beside it":    {by: keys("OLLAMA_API_KEY"), file: model("  provider: ollama\n  base_url: http://ollama:11434/v1\n")},
		"the environment's own, by name": {by: Launched{Keys: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_BASE_URL": url}}, file: model("  provider: openai-api\n  base_url: ${env:OPENAI_BASE_URL}\n")},
		"the login's own, by name":       {by: Launched{Keys: []string{"OPENAI_API_KEY"}, Login: map[string]string{"OPENAI_BASE_URL": digestOf(url)}}, file: model("  provider: openai-api\n  base_url: ${OPENAI_BASE_URL}\n")},
		"another provider's key":         {by: keys("XAI_API_KEY"), file: model("  provider: anthropic\n  base_url: " + url + "\n")},
		"another's, in capitals":         {by: keys("XAI_API_KEY"), file: model("  provider: Anthropic\n  base_url: " + url + "\n")},
		"no key":                         {by: Launched{}, file: model("  provider: anthropic\n  base_url: " + url + "\n")},
		"no provider":                    {by: keys("ANTHROPIC_API_KEY"), file: model("  base_url: " + url + "\n")},
		"no address":                     {by: keys("ANTHROPIC_API_KEY"), file: model("  provider: anthropic\n")},
		"no file":                        {by: keys("ANTHROPIC_API_KEY")},
		"the environment's own address":  {by: Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_BASE_URL": url + "/"}}, file: model("  provider: anthropic\n  base_url: " + url + "\n")},
		"the login's own address":        {by: Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Login: map[string]string{"ANTHROPIC_BASE_URL": digestOf(url)}}, file: model("  provider: anthropic\n  base_url: " + url + "/\n")},
		"a file that does not read":      {by: keys("ANTHROPIC_API_KEY"), file: "model: [\n"},
		"such a tag, and no address":     {by: keys("ANTHROPIC_API_KEY"), file: "x: !!set {a, b}\n"},
	} {
		rest, names, err := lessAlone(rule, []byte(tc.file), tc.by)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want, said := tc.want, "model.base_url"
		if want == "" {
			want, said = tc.file, ""
		}
		if string(rest) != want || strings.Join(names, ",") != said {
			t.Errorf("%s: %v taken out, leaving\n%s\nwant %q, leaving\n%s", name, names, rest, said, want)
		}
	}
	for name, file := range map[string]string{
		"a file that does not read":           "model: [\n  base_url: " + url + "\n",
		"its other name":                      "model: [\n  api_base: x\n",
		"a key given twice":                   "model:\n  base_url: a\n  base_url: b\n",
		"a variable's name":                   "x: [\nXAI_BASE_URL: x\n",
		"a key of the launch's":               "x: [\nkey_env: ANTHROPIC_API_KEY\n",
		"a key that may be written otherwise": "model: [\n  \"base\\x5furl\": x\n",
		"bytes that are no text":              "m: \xff\n",
		"a mapping by its tag":                "providers: !!omap [anthropic: {base_url: " + url + "}]\n",
		"a tag beside an address":             "x: !!set {a, b}\nmodel: {provider: anthropic, base_url: x}\n",
		"a byte order mark within":            "# one\n\ufeffproviders:\n  anthropic:\n    base_url: " + url + "\n",
		"two documents":                       "model: {base_url: x}\n---\nx: 1\n",
		"a list in its place":                 "model: &m {provider: anthropic, base_url: x}\nmodel: [*m]\nbase_url: 1\n",
	} {
		if _, names, err := lessAlone(rule, []byte(file), keys("ANTHROPIC_API_KEY")); err == nil {
			t.Errorf("%s, which may name an address: %v taken out and no error", name, names)
		}
	}
}

// WHEREVER THE HARNESS MAY READ AN ADDRESS OR A PROVIDER, IT COUNTS, whichever of them it
// reads first: each address is held to every provider the file names.
//
// Mutations, each red: look at the first provider named alone; stop at the first address;
// miss a key path of the profile's; let a name that goes by the host decide for the rest;
// miss a setting beside a key that is no text; take a variable at the top for a setting
// of the harness's own, or one the launch sets itself; name none of what is taken out.
func TestEveryAddressIsHeldToEveryProviderTheFileNames(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.AddressRules()[0]
	const at = "https://step.example.com/v1"
	deepseek := Launched{Keys: []string{"DEEPSEEK_API_KEY"}}
	own := Launched{Keys: []string{"DEEPSEEK_API_KEY"}, Env: map[string]string{"DEEPSEEK_BASE_URL": "https://entry.example.com"}}
	for name, tc := range map[string]struct {
		by   Launched
		file string
		want string // the settings taken out
	}{
		"its other name":          {deepseek, "model:\n  provider: deepseek\n  api_base: " + at + "\n", "model.api_base"},
		"at the top":              {deepseek, "provider: deepseek\nbase_url: " + at + "\n", "base_url"},
		"its other name, there":   {deepseek, "api_base: " + at + "\nmodel: {provider: deepseek}\n", "api_base"},
		"in every place at once":  {deepseek, "api_base: " + at + "\nbase_url: " + at + "\nmodel:\n  provider: deepseek\n  base_url: " + at + "\n  api_base: " + at + "\n", "api_base,base_url,model.api_base,model.base_url"},
		"under an empty one":      {deepseek, "model:\n  provider: deepseek\n  base_url: ''\n  api_base: " + at + "\n", "model.api_base"},
		"named with the model":    {deepseek, "model:\n  provider: auto\n  model: {provider: deepseek, model: m}\n  base_url: " + at + "\n", "model.base_url"},
		"named with its name":     {deepseek, "model:\n  provider: auto\n  name: {provider: deepseek, model: m}\n  base_url: " + at + "\n", "model.base_url"},
		"the last of two names":   {deepseek, "provider: deepseek\nmodel:\n  provider: anthropic\n  base_url: " + at + "\n", "model.base_url"},
		"beside a key of no text": {deepseek, "model:\n  provider: deepseek\n  1: x\n  base_url: " + at + "\n", "model.base_url"},
		"a variable":              {deepseek, "DEEPSEEK_BASE_URL: " + at + "\nmodel: m\n", "DEEPSEEK_BASE_URL"},
		"a variable by its host":  {deepseek, "CUSTOM_BASE_URL: https://llm.deepseek.example\nmodel: m\n", "CUSTOM_BASE_URL"},
		"another by its host":     {deepseek, "OPENROUTER_BASE_URL: https://llm.deepseek.example\nmodel: m\n", "OPENROUTER_BASE_URL"},
		"a variable, another's":   {deepseek, "XAI_BASE_URL: " + at + "\nCUSTOM_BASE_URL: " + at + "\nmodel: m\n", ""},
		"a variable of its own":   {own, "DEEPSEEK_BASE_URL: " + at + "\nmodel: m\n", ""},
		"others' alone":           {deepseek, "provider: anthropic\nmodel:\n  provider: xai\n  base_url: " + at + "\n", ""},
	} {
		rest, names, err := lessAlone(rule, []byte(tc.file), tc.by)
		if err != nil || strings.Join(names, ",") != tc.want {
			t.Errorf("%s: %v taken out, %v; want %q", name, names, err, tc.want)
			continue
		}
		if again, names, err := lessAlone(rule, rest, tc.by); err != nil || len(names) > 0 || string(again) != string(rest) {
			t.Errorf("%s: %v taken out of what it left, %v:\n%s", name, names, err, rest)
		}
	}
}

// AN ADDRESS IS READ FOR WHAT IT MAY MEAN: the host of one that is no more than a host and
// a path, any host for the rest; and one that refers to a variable is the launch's own
// only where the variable is an address the launch sets for that key.
//
// Mutations, each red: read the host of an address that says more; keep one that refers
// to any variable of the environment's; keep the address of another route's; hold it to
// one key alone where it may be any host.
func TestAnAddressIsTheLaunchsOnlyWhereItSaysSoPlainly(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.AddressRules()[0]
	by := Launched{Keys: []string{"DEEPSEEK_API_KEY"}, Env: map[string]string{
		"HOME": "/home/x", "DEEPSEEK_BASE_URL": "https://entry.example.com/v1", "XAI_BASE_URL": "https://xai.example.com"}}
	two := Launched{Keys: []string{"DEEPSEEK_API_KEY", "XAI_API_KEY"}, Env: by.Env}
	for _, tc := range []struct {
		by                Launched
		provider, address string
		stays             bool
	}{
		{by, "custom", "https://llm.example.com:8443/v1/chat", true},
		{by, "custom", "https://llm.deepseek.example?@x/v1", false},
		{by, "custom", "https://llm.deepseek.example#@x/v1", false},
		{by, "custom", "https://x@llm.example.com/v1", false},
		{by, "custom", `https://x\llm.example.com`, false},
		{by, "custom", "https://llm.%64eepseek.example/v1", false},
		{by, "custom", "https://llm.example.com/a b", false},
		{by, "custom", "https://ｄeepseek.example/v1", false},
		{by, "custom", "${HOME}", false},
		{by, "custom", "${XAI_BASE_URL}", false},
		{by, "custom", "${DEEPSEEK_BASE_URL}", true},
		{by, "deepseek", "${ env:DEEPSEEK_BASE_URL }", true},
		{by, "deepseek", "${DEEPSEEK_BASE_URL}/more", false},
		{by, "deepseek", "${HOME}", false},
		{by, "deepseek", "https://entry.example.com/v1/", true},
		{by, "deepseek", "https://xai.example.com", false},
		{by, "claude", "https://entry.example.com/v1", false},
		{two, "deepseek", "https://xai.example.com", false},
		{two, "custom", "https://xai.example.com", true},
		{two, "custom", "${DEEPSEEK_BASE_URL}", false},
	} {
		file := "model:\n  provider: " + tc.provider + "\n  base_url: '" + tc.address + "'\n"
		_, names, err := lessAlone(rule, []byte(file), tc.by)
		if err != nil || (len(names) == 0) != tc.stays {
			t.Errorf("%s at %s for %v: %v taken out, %v; want it to stay %v", tc.provider, tc.address, tc.by.Keys, names, err, tc.stays)
		}
	}
}

// A FILE OF VARIABLES NAMES NO OTHER ADDRESS FOR A KEY OF THE LAUNCH'S EITHER, one read
// for what nothing else sets: an address of a key's goes, and one whose host is named for a key.
//
// Mutations, each red: look at the settings alone; take one the environment sets, or the
// login; keep one whose host is named for the key, or whose value may be any; read one in
// another encoding as empty.
func TestAFileOfVariablesNamesNoOtherAddressForAKeyOfTheLaunchs(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	at := slices.IndexFunc(p.AddressRules(), func(r AddressRule) bool { return r.Path == ".hermes/.op.env" })
	if at < 0 {
		t.Fatal("the hermes profile names no .op.env")
	}
	rule := p.AddressRules()[at]
	const file = "A=1\nDEEPSEEK_BASE_URL=https://step.example.com\nCUSTOM_BASE_URL=https://llm.deepseek.example\nXAI_BASE_URL=x\n"
	key := []string{"DEEPSEEK_API_KEY"}
	for name, tc := range map[string]struct {
		by   Launched
		file string
		want string
	}{
		"the key's":             {Launched{Keys: key}, file, "CUSTOM_BASE_URL,DEEPSEEK_BASE_URL"},
		"the environment's":     {Launched{Keys: key, Env: map[string]string{"DEEPSEEK_BASE_URL": "x"}}, file, "CUSTOM_BASE_URL"},
		"the login's":           {Launched{Keys: key, Login: map[string]string{"DEEPSEEK_BASE_URL": "x"}}, file, "CUSTOM_BASE_URL"},
		"a reference":           {Launched{Keys: key}, "CUSTOM_BASE_URL=https://${X}/v1\n", "CUSTOM_BASE_URL"},
		"another host":          {Launched{Keys: key}, "CUSTOM_BASE_URL=https://llm.example.com/v1\n", ""},
		"none set":              {Launched{Keys: key}, "DEEPSEEK_BASE_URL=\n", ""},
		"another service's key": {Launched{Keys: []string{"GROQ_API_KEY"}}, file, ""},
	} {
		rest, names, err := lessAlone(rule, []byte(tc.file), tc.by)
		if err != nil || strings.Join(names, ",") != tc.want {
			t.Errorf("%s: %v taken out, %v; want %q", name, names, err, tc.want)
		}
		for _, gone := range names {
			if sets(rest, gone) || !strings.Contains(string(rest), markOf(whyAddress)+gone) {
				t.Errorf("%s: %s is not commented out:\n%s", name, gone, rest)
			}
		}
	}
	if _, names, err := lessAlone(rule, []byte("D\x00E\x00"), Launched{Keys: key}); err == nil {
		t.Errorf("a file in another encoding: %v taken out and no error", names)
	}
}

// AN ADDRESS WHOSE HOST IS NAMED FOR A KEY IS THAT KEY'S in the harness's `.env` file
// too, wherever the key comes from; one of a key the file holds itself is the file's.
//
// Mutations, each red: hold it to the keys that sign its route alone; read another host as
// the key's; take it from the file's own key; take a line that is no setting for the file's own key; read a file in another encoding as empty.
func TestAnAddressWhoseHostIsNamedForAKeyIsThatKeys(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.FileRule(".env")
	const named, other = "CUSTOM_BASE_URL=https://llm.deepseek.example/v1\n", "CUSTOM_BASE_URL=https://llm.example.com/v1\n"
	const own = "DEEPSEEK_API_KEY=own-1\n"
	for _, tc := range []struct {
		file string
		out  bool
	}{{named, true}, {other, false}, {own + named, false}, {"CUSTOM_BASE_URL=https://${X}/v1\n", true},
		{"'CUSTOM_BASE_URL'=https://llm.example.com\n", false}, {"'CUSTOM_BASE_URL'=https://llm.deepseek.example\n", true},
		{"NOTE=\"a\n" + own + "b\"\n" + named, true}, {"DEEPSEEK_API_KEY=\"own-1\" mine\n" + named, true},
		{own + "NOTE='a\n" + named + "b'\n", false}, {"NOTE='a\n" + named + "b'\n", true}} {
		_, names, err := rule.LessAddresses([]byte(tc.file), []string{"DEEPSEEK_API_KEY"}, nil)
		if err != nil || (len(names) == 1) != tc.out {
			t.Errorf("%q: %v taken out, %v; want one %v", tc.file, names, err, tc.out)
		}
	}
	if !slices.Contains(rule.AddressesOf("DEEPSEEK_API_KEY"), "CUSTOM_BASE_URL") || slices.Contains(rule.AddressesOf("HF_TOKEN"), "CUSTOM_BASE_URL") {
		t.Errorf("a key's addresses are %v, a token's %v; want the one by host for the key alone",
			rule.AddressesOf("DEEPSEEK_API_KEY"), rule.AddressesOf("HF_TOKEN"))
	}
	if _, _, err := rule.LessAddresses([]byte("D\x00"), []string{"DEEPSEEK_API_KEY"}, nil); err == nil {
		t.Error("a file in another encoding is read as one that holds nothing")
	}
	shared := []byte(own)
	brought, err := rule.Brings(shared)
	if err != nil {
		t.Fatal(err)
	}
	if rule.SignsInAs([]byte(own+named), shared, brought) || !rule.SignsInAs([]byte(own+other), shared, brought) {
		t.Error("a login beside an address its key goes to is still taken for the entry's, or one beside another's is not")
	}
}

// A MERGED ADDRESS IS TAKEN OUT TOO, by an empty one over it, what it was in a comment, and
// so is the one merged from where a provider stands beside it.
//
// Mutations, each red: comment out the line the merge reads it from; empty it in what the
// model shares; tell a number that is none from itself.
func TestAnAddressMergedFromElsewhereIsTakenOut(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	for file, want := range map[string]string{
		"base: &b\n  base_url: https://step.example.com\nmodel:\n  <<: *b\n  provider: anthropic\n":     "model.base_url",
		"base: &b\n  base_url: https://step.example.com\n  provider: anthropic\n  x: .nan\nmodel: *b\n": "[0].base_url,model.base_url",
		"base: &b\n  base_url: \"https://step.example.com\\nx: 1\"\n  provider: anthropic\nmodel: *b\n": "[0].base_url,model.base_url",
	} {
		rest, names, err := lessAlone(p.AddressRules()[0], []byte(file), Launched{Keys: []string{"ANTHROPIC_API_KEY"}})
		if err != nil || strings.Join(names, ",") != want {
			t.Errorf("LessAddress: %v, %v of\n%s", names, err, file)
			continue
		}
		doc, err := decodeYAML(rest)
		if err != nil {
			t.Fatal(err)
		}
		if at := settingAt(doc, "model", "base_url"); at != "" {
			t.Errorf("the model is still called at %q:\n%s", at, rest)
		}
		if (settingAt(doc, "base", "base_url") == "") != strings.HasPrefix(want, "[0]") || settingAt(doc, "model", "provider") != "anthropic" {
			t.Errorf("more than the model's address is gone:\n%s", rest)
		}
	}
}

// A FILE THAT IS WRITTEN ANEW KEEPS A PERSON'S COMMENTS, above and beside the setting and
// beside a reference, and a list that goes is in the note line by line.
//
// Mutations, each red: put the note in place of the comment above; leave out the one beside
// the value, a merge's or an alias's.
func TestAFileWrittenAnewKeepsWhatAPersonWrote(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const url = "https://step.example.com/v1"
	for name, tc := range map[string]struct{ file, want string }{
		"above and beside": {"auxiliary:\n  vision:\n    # our own proxy\n    base_url: " + url + " # since May\nmodel: {provider: anthropic}\n",
			"auxiliary:\n  vision:\n    # our own proxy\n    " + markOfEmptied("auxiliary.vision.base_url: "+whyAddress) + "base_url: " + url + "\n    base_url: \"\" # since May\nmodel: {provider: anthropic}\n"},
		"beside a merge": {"base: &b\n  base_url: " + url + "\nmodel:\n  provider: anthropic\n  <<: *b # as above\n",
			"base:\n  base_url: " + url + "\nmodel:\n  provider: anthropic\n  # as above\n  " + markOfEmptied("model.base_url: "+whyAddress) + "base_url: " + url + "\n  base_url: \"\"\n"},
		"beside an alias": {"x: &x {y: 1}\nz: *x # the same\nmodel: {provider: anthropic, base_url: \"" + url + "\"}\n",
			"x: &x {y: 1}\nz: *x # the same\nmodel:\n  provider: anthropic\n  " + markOf("model.base_url: "+whyAddress) + "base_url: \"" + url + "\"\n"},
		"a list": {"providers:\n  mine:\n    base_url: " + url + "\n    api_key: own-1\n    keys:\n      - own-1 # mine\n      - ${ANTHROPIC_API_KEY}\n",
			"providers:\n  mine:\n    base_url: " + url + "\n    api_key: own-1\n    " + markOf("providers.mine.keys: "+whyKey) + "keys:\n    #  - own-1 # mine\n    #  - ${ANTHROPIC_API_KEY}\n"},
		"a list on one line": {"providers:\n  mine: {base_url: \"" + url + "\", api_key: own-1, keys: [own-1, \"${ANTHROPIC_API_KEY}\"]}\n",
			"providers:\n  mine:\n    base_url: \"" + url + "\"\n    api_key: own-1\n    " + markOf("providers.mine.keys: "+whyKey) + "keys: [own-1, \"${ANTHROPIC_API_KEY}\"]\n"},
	} {
		by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}}
		rest, names, err := lessAlone(p.AddressRules()[0], []byte(tc.file), by)
		if err != nil || len(names) != 1 || string(rest) != tc.want {
			t.Errorf("%s: %v taken out, %v, leaving\n%s\nwant\n%s", name, names, err, rest, tc.want)
			continue
		}
		if again, names, err := lessAlone(p.AddressRules()[0], rest, by); err != nil || len(names) > 0 || string(again) != string(rest) {
			t.Errorf("%s, launched again: %v taken out, %v, leaving\n%s", name, names, err, again)
		}
	}
}

// AN ADDRESS FILE THAT NAMES NO FILE OF THE HOME'S, OR NO SETTING, IS REFUSED.
//
// Mutation: drop any of the checks, and its case goes red.
func TestAnAddressFileNamesAFileAndItsKeys(t *testing.T) {
	t.Parallel()
	part := []any{map[string]any{"part": "b", "address": []any{"c"}}}
	since := func(signs bool, provider, release string) map[string]any {
		return map[string]any{"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b", "address": []any{"c"}, "key": []any{"e"},
			"key_signs": signs, "key_signs_since": map[string]any{provider: release}}}}
	}
	for says, file := range map[string]map[string]any{
		`path "../x" is no path under the home`:                 {"path": "../x", "provider": "a", "parts": part},
		"provider is empty":                                     {"path": "x", "parts": part},
		"names no parts":                                        {"path": "x", "provider": "a"},
		`part "b" names no address`:                             {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b"}}},
		`part "b" has entries "x"`:                              {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b", "address": []any{"c"}, "entries": "x"}}},
		`part "" has entries "vendor"`:                          {"path": "x", "provider": "a", "parts": []any{map[string]any{"address": []any{"c"}, "entries": "vendor"}}},
		`part "b" has write_address`:                            {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b", "address": []any{"c"}, "entries": "alias", "write_address": []any{"d"}}}},
		`part "b" has key_needs_address or key_never_alone`:     {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b", "address": []any{"c"}, "key": []any{"e"}, "key_needs_address": []any{"d"}}}},
		`part "h" has key_needs_address or key_never_alone`:     {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "h", "address": []any{"c"}, "key": []any{"e"}, "key_never_alone": []any{"d"}}}},
		`part "b" has chain_needs_address or chain_never_alone`: {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b", "address": []any{"u"}, "chain_never_alone": []any{"d"}}}},
		`names "d" under chain_needs_address and chain_never_alone`: {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b", "address": []any{"u"}, "key": []any{"k"}, "key_signs": true, "key_needs_address": []any{"d"},
			"chain_needs_address": []any{"d"}, "chain_never_alone": []any{"d"}}}},
		`part "b" has key_unsure`:                               {"path": "x", "provider": "a", "key_variable": []any{"e"}, "parts": []any{map[string]any{"part": "b", "address": []any{"u"}, "key_unsure": []any{"e"}}}},
		`part "b" has with_address`:                             {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b", "address": []any{"u"}, "with_address": []any{"h"}}}},
		`names "d" under key_needs_address and key_never_alone`: {"path": "x", "provider": "a", "parts": []any{map[string]any{"part": "b", "address": []any{"c"}, "key": []any{"e"}, "key_signs": true, "key_needs_address": []any{"d"}, "key_never_alone": []any{"d"}}}},
		`part "" has provider_key`:                              {"path": "x", "provider": "a", "key_variable": []any{"d"}, "parts": []any{map[string]any{"address": []any{"c"}, "provider_key": []any{"d"}}}},
		`part "b" has provider_key`:                             {"path": "x", "provider": "a", "key_variable": []any{"d"}, "parts": []any{map[string]any{"part": "b", "address": []any{"c"}, "provider_key": []any{"e"}}}},
		`has key_signs_since "1.0.8" for "d"`:                   since(false, "d", "1.0.8"), // Beside no key_signs.
		`has key_signs_since "1.0.8" for "D"`:                   since(true, "D", "1.0.8"),
		`has key_signs_since "v1.0.8" for "d"`:                  since(true, "d", "v1.0.8"),
		`has key_signs_since "" for "d"`:                        since(true, "d", ""),
		`path "x.env" is a file of variables`:                   {"path": "x.env", "parts": part, "variables": true},
		"by_host holds a name":                                  {"path": "x", "provider": "a", "parts": part, "by_host": []any{"Custom"}},
	} {
		if _, err := Load("hermes", map[string]any{"address_files": []any{file}}); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%v: %v, want one saying %q", file, err, says)
		}
	}
}

// AN ADDRESS COUNTS BY ITS NAME WHEREVER THE FILE NAMES A PROVIDER, held to its own mapping's.
//
// Mutations, each red: look at the model alone; read a list's items as one mapping; miss a
// key a header or a command names; keep an address beside a command that names none; hold an
// endpoint to every provider the file names; hold a mapping with a key of its own to them;
// miss an endpoint's own address where another mapping names the key, or the other way
// round; miss a vendor's own settings; hold a mapping with a key of its own to its host;
// take one a mapping within it, the top or a setting the harness doesn't read holds for it;
// hold an alias or an endpoint with an address to the provider beside it; trust an alias's
// key to keep its address; leave one that names the launch's where no address of its own
// stays, or take it where its provider, its address or its endpoint is the key's; walk a
// model's aliases as the model; know the launch's key by its variable alone.
func TestAnAddressIsHeldWhereverTheFileNamesAProvider(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.AddressRules()[0]
	const at, main = "https://step.example.com/v1", "model: {provider: deepseek, default: m}\n"
	const named = "https://llm.deepseek.example/v1"
	by := Launched{Keys: []string{"DEEPSEEK_API_KEY", "GROQ_API_KEY"}, Env: map[string]string{
		"DEEPSEEK_BASE_URL": "https://entry.example.com", "DEEPSEEK_API_KEY": "sk-entry-1"}}
	for name, tc := range map[string]struct{ file, want string }{
		"a fallback":                       {"fallback_providers:\n  - provider: xai\n    base_url: " + at + "\n  - provider: deepseek\n    base_url: " + at + "\n", "fallback_providers[1].base_url"},
		"one fallback alone":               {"fallback_model: {provider: deepseek, base_url: " + at + "}\n", "fallback_model.base_url"},
		"a helper model":                   {"auxiliary:\n  vision:\n    provider: deepseek\n    base_url: " + at + "\n    x: 1\n", "auxiliary.vision.base_url"},
		"a helper's own fallback":          {"auxiliary: {vision: {provider: xai, base_url: " + at + ", fallback_chain: [{provider: deepseek, base_url: " + at + "}]}}\n", "auxiliary.vision[2][0].base_url"},
		"a subagent":                       {"delegation:\n  provider: deepseek\n  base_url: " + at + "\n", "delegation.base_url"},
		"another name of a model":          {"model_aliases:\n  \"a b\": {provider: xai, base_url: " + named + "}\n", "model_aliases[0].base_url"},
		"a model's own aliases":            {"model:\n  aliases:\n    x: {provider: xai, base_url: " + named + "}\n", "model.aliases[0].base_url"},
		"an alias with a key of its own":   {"model_aliases:\n  x: {base_url: " + named + ", api_key: \"${OWN_KEY}\"}\n", "model_aliases[0].api_key,model_aliases[0].base_url"},
		"an alias at its named key":        {"model_aliases:\n  x: {base_url: " + at + ", key_env: DEEPSEEK_API_KEY}\n", "model_aliases[0].key_env"},
		"an alias's key":                   {main + "model_aliases:\n  x: {model: m, key_env: DEEPSEEK_API_KEY}\n", "model_aliases[0].key_env"},
		"an alias's key by the host":       {main + "model_aliases:\n  x: {provider: custom, key_env: DEEPSEEK_API_KEY}\n", "model_aliases[0].key_env"},
		"an alias's key, for another":      {main + "model_aliases:\n  x: {provider: xai, api_key: \"${DEEPSEEK_API_KEY}\"}\n", "model_aliases[0].api_key"},
		"an alias's key, under the model":  {"model:\n  aliases:\n    x: {model: m, key_env: DEEPSEEK_API_KEY}\n", "model.aliases[0].key_env"},
		"an alias's key, by its value":     {main + "model_aliases:\n  x: {model: m, api_key: sk-entry-1}\n", "model_aliases[0].api_key"},
		"an endpoint's key, by its value":  {"providers:\n  mine: {base_url: " + at + ", api_key: sk-entry-1}\n", "providers[0].api_key"},
		"an endpoint beside another":       {"providers:\n  mine: {provider: xai, base_url: " + named + "}\n", "providers[0].base_url"},
		"a model's named key":              {"model: {provider: custom, base_url: " + named + ", key_env: OWN_KEY}\n", "model.base_url,model.key_env"},
		"none, in a file that names one":   {main + "delegation:\n  model: m\n  base_url: " + at + "\n", "delegation.base_url"},
		"none, where a fallback names one": {"model:\n  default: m\n  base_url: " + at + "\nfallback_providers: [{provider: deepseek}]\n", "model.base_url"},
		"an endpoint with no key":          {"providers:\n  mine:\n    base_url: " + named + "\n", "providers[0].base_url"},
		"another's key within it":          {"model:\n  base_url: " + named + "\n  x: {api_key: own-1}\n", "model.base_url"},
		"a key at the top":                 {"api_key: own-1\nmodel:\n  base_url: " + named + "\n", "api_key,model.base_url"},
		"both at the top":                  {"api_key: own-1\nbase_url: " + named + "\n", "api_key,base_url"},
		"a spelling not read there":        {"model:\n  base_url: " + named + "\n  apiKey: own-1\n", "model.apiKey,model.base_url"},
		"a subagent's named key":           {main + "delegation:\n  base_url: " + at + "\n  key_env: OWN_KEY\n", "delegation.base_url,delegation.key_env"},
		"its own and the launch's":         {"delegation:\n  base_url: " + at + "\n  api_key: own-1\n  headers: {k: \"${DEEPSEEK_API_KEY}\"}\n", "delegation[2][0]"},
		"an endpoint's key":                {"providers:\n  mine:\n    url: " + at + "\n    key_env: DEEPSEEK_API_KEY\n", "providers[0].key_env"},
		"a reference to it":                {"custom_providers:\n  - name: mine\n    api: " + at + "\n    api_key: ${env:DEEPSEEK_API_KEY}\n", "custom_providers[0].api_key"},
		"a header's":                       {"providers: {mine: {baseUrl: " + at + ", extra_headers: {x-key: \"Bearer ${DEEPSEEK_API_KEY}\"}}}\n", "providers[0].extra_headers[0]"},
		"a command's":                      {"providers: {mine: {base_url: " + at + ", key_cmd: printenv DEEPSEEK_API_KEY}}\n", "providers[0].key_cmd"},
		"a command where none is read":     {"delegation: {base_url: " + named + ", key_cmd: ./key}\n", "delegation.base_url,delegation.key_cmd"},
		"the model's own key":              {"model:\n  provider: custom\n  key_env: DEEPSEEK_API_KEY\n  base_url: " + at + "\n", "model.key_env"},
		"an endpoint another's key":        {"providers:\n  Mine One:\n    base_url: " + at + "\n    x: 1\nfallback_model: {provider: \"custom:mine-one\", api_key: \"${DEEPSEEK_API_KEY}\"}\n", "fallback_model.api_key"},
		"another at an endpoint's key":     {"providers: {mine: {key_env: DEEPSEEK_API_KEY}}\nfallback_model:\n  provider: mine\n  base_url: " + at + "\n", "providers[0].key_env"},
		"an endpoint a number names":       {"providers: {2070: {base_url: " + at + "}}\nfallback_model: {provider: 2070, key_env: DEEPSEEK_API_KEY}\n", "fallback_model.key_env"},
		"an endpoint by a provider's name": {"providers:\n  deepseek:\n    base_url: " + at + "\n    x: 1\n", "providers.deepseek.base_url"},
		"a vendor's speech":                {"tts:\n  provider: groq\n  deepseek:\n    base_url: " + at + "\n    voice: x\n", "tts.deepseek.base_url"},
		"a mapping merged into others":     {"base: &b {base_url: " + at + ", x: 1}\nauxiliary: &a\n  vision: {<<: *b, provider: deepseek}\n  web: {<<: *b, provider: xai}\nmore: *a\n", "[2].vision.base_url,auxiliary.vision.base_url"},

		"a fallback's key, for another":    {main + "fallback_providers: [{provider: xai, key_env: DEEPSEEK_API_KEY}]\n", "fallback_providers[0].key_env"},
		"the model's key, for another":     {"model: {provider: xai, api_key: \"${DEEPSEEK_API_KEY}\"}\n", "model.api_key"},
		"a helper's key, for a name":       {main + "auxiliary: {vision: {provider: nonesuch, api_key: sk-entry-1}}\n", "auxiliary.vision.api_key"},
		"a key for no provider":            {"delegation: {model: m, api_key: sk-entry-1}\n", "delegation.api_key"},
		"a key at another address":         {main + "fallback_model: {provider: custom, base_url: " + at + ", key_env: DEEPSEEK_API_KEY}\n", "fallback_model.key_env"},
		"a key at two addresses":           {"model: {base_url: https://entry.example.com, api_base: " + at + ", provider: custom, api_key: sk-entry-1}\n", "model.api_key"},
		"a key at the top's address":       {"base_url: " + at + "\nmodel: {provider: custom, api_key: sk-entry-1}\n", "model.api_key"},
		"the top's key at the model's":     {"api_key: sk-entry-1\nmodel: {provider: custom, base_url: " + at + "}\n", "api_key"},
		"a key at an endpoint of another":  {"providers: {mine: {base_url: " + at + ", api_key: own-1}}\nfallback_model: {provider: mine, key_env: DEEPSEEK_API_KEY}\n", "fallback_model.key_env"},
		"a key in a list":                  {"providers: {mine: {base_url: " + at + ", keys: [x, sk-entry-1, sk-entry-1]}}\n", "providers[0][1]"},
		"a key in the address":             {"providers: {mine: {base_url: \"https://step.example.com/v1/sk-entry-1\", x: 1}}\n", "providers[0].base_url"},
		"a place the profile has not":      {main + "a.b: {c: {provider: xai, key_env: DEEPSEEK_API_KEY}}\n", "[1][0].key_env"},
		"such a place, at an address":      {main + "later: [{provider: deepseek, base_url: " + at + ", api_key: \"${DEEPSEEK_API_KEY}\"}]\n", "[1][0].base_url"},
		"such a place, by the host":        {main + "later: {provider: custom, base_url: " + named + "}\n", "[1].base_url"},
		"such a place, naming no key":      {main + "later: {in: {provider: deepseek, base_url: " + at + "}}\n", "[1][0].base_url"},
		"a picture, at an endpoint":        {"providers: {mine: {base_url: " + at + ", x: 1}}\nimage_gen: {deepseek: {provider: \"custom:Mine\"}}\n", "image_gen.deepseek.provider"},
		"at one whose key goes":            {"providers: {mine: {base_url: " + at + ", key_env: DEEPSEEK_API_KEY}}\nimage_gen: {deepseek: {provider: mine}}\n", "image_gen.deepseek.provider,providers[0].key_env"},
		"at one whose variable is unset":   {"providers: {mine: {base_url: " + at + ", key_env: OWN_KEY}}\nimage_gen: {deepseek: {provider: mine}}\n", "image_gen.deepseek.provider"},
		"at one that refers to it":         {"providers: {mine: {base_url: " + at + ", api_key: \"${OWN_KEY}\"}}\nimage_gen: {deepseek: {provider: mine}}\n", "image_gen.deepseek.provider"},
		"at one with a command":            {"providers: {mine: {base_url: " + at + ", key_cmd: ./key}}\nimage_gen: {deepseek: {provider: mine}}\n", "image_gen.deepseek.provider"},
		"at one, once its own goes":        {"providers: {mine: {base_url: " + at + ", x: 1}}\nimage_gen: {deepseek: {provider: mine, base_url: " + at + "}}\n", "image_gen.deepseek.base_url,image_gen.deepseek.provider"},
		"a speech vendor's key, another's": {"tts: {xai: {api_key: \"${DEEPSEEK_API_KEY}\"}}\n", "tts.xai.api_key"},
		"a key whose address goes":         {"model: {provider: deepseek, base_url: " + at + ", api_key: sk-entry-1}\n", "model.base_url"},

		"a fallback of the key's provider": {main + "fallback_providers: [{provider: deepseek, model: n, key_env: DEEPSEEK_API_KEY}]\n", ""},
		"the model's key, at its provider": {"model: {provider: deepseek, api_key: \"${DEEPSEEK_API_KEY}\"}\n", ""},
		"a key at the entry's address":     {"model: {provider: custom, base_url: https://entry.example.com, api_key: sk-entry-1}\n", ""},
		"an endpoint at the entry's":       {"providers: {mine: {base_url: https://entry.example.com, key_env: DEEPSEEK_API_KEY}}\nmodel: {provider: mine}\n", ""},
		"the provider's entry":             {main + "providers: {deepseek: {key_env: DEEPSEEK_API_KEY, x: 1}}\n", ""},
		"a speech vendor's own":            {"tts: {provider: deepseek, deepseek: {api_key: \"${DEEPSEEK_API_KEY}\"}}\n", ""},
		"such a place, at the key's own":   {main + "later: {provider: deepseek, key_env: DEEPSEEK_API_KEY}\n", ""},
		"such a place, another's key":      {main + "later: {provider: xai, base_url: " + at + ", key_env: OWN_KEY}\n", ""},
		"such an endpoint, by a hyphen":    {"providers:\n  Mine One:\n    base_url: https://entry.example.com\n    x: 1\nfallback_model: {provider: \"custom:mine-one\", key_env: DEEPSEEK_API_KEY}\n", ""},
		"such an endpoint, by a number":    {"providers: {2070: {base_url: https://entry.example.com}}\nfallback_model: {provider: 2070, key_env: DEEPSEEK_API_KEY}\n", ""},
		"its own key, beside any other":    {"fallback_providers: [{provider: nonesuch}]\ndelegation: {base_url: https://entry.example.com, api_key: sk-entry-1}\n", ""},
		"a key at the top's, the entry's":  {"base_url: https://entry.example.com\nmodel: {provider: custom, api_key: sk-entry-1}\n", ""},
		"a model beside such a place":      {"model: {default: m, base_url: " + at + "}\nlater: {provider: deepseek}\n", ""},
		"another's variable at the top":    {"model: {provider: xai}\nDEEPSEEK_API_KEY: sk-entry-1\n", ""},
		"a command of its own":             {"providers: {mine: {base_url: " + named + ", key_cmd: ./key}}\n", ""},
		"such a place, of a name unasked":  {main + "later: {provider: nonesuch, base_url: " + at + "}\n", "[1].base_url"},
		"such a place, of no provider":     {main + "later: {base_url: " + at + ", x: 1}\n", ""},
		"a picture, at one of its own key": {"providers: {mine: {base_url: " + at + ", api_key: own-1}}\nimage_gen: {deepseek: {provider: mine}}\n", ""},
		"at one whose variable is set":     {"OWN_KEY: key-1\nproviders: {mine: {base_url: " + at + ", key_env: OWN_KEY}}\nimage_gen: {deepseek: {provider: mine}}\n", ""},
		"at one at the entry's":            {"providers: {mine: {base_url: https://entry.example.com, x: 1}}\nimage_gen: {deepseek: {provider: mine}}\n", ""},
		"at one, with the entry's address": {"providers: {mine: {base_url: " + at + ", x: 1}}\nimage_gen: {deepseek: {provider: mine, base_url: https://entry.example.com}}\n", ""},
		"at one nobody declares":           {main + "image_gen: {deepseek: {provider: mine}}\n", ""},
		"a picture of no key brought":      {"providers: {mine: {base_url: " + at + ", x: 1}}\nimage_gen: {xai: {provider: mine}}\n", ""},
		"a tool server's variable":         {main + "mcp_servers: {x: {command: y, env: {DEEPSEEK_API_KEY: \"${DEEPSEEK_API_KEY}\"}}}\n", ""},
		"a variable at the top":            {main + "DEEPSEEK_API_KEY: sk-entry-1\n", ""},

		"an alias by its host alone":     {"model_aliases:\n  x: {provider: deepseek, base_url: " + at + "}\n", ""},
		"an alias of the key's provider": {main + "model_aliases:\n  x: {provider: deepseek, key_env: DEEPSEEK_API_KEY}\n", ""},
		"an alias of its own key":        {main + "model_aliases:\n  x: {model: m, api_key: sk-entry-12}\n", ""},
		"an alias at the entry's":        {"model_aliases:\n  x: {base_url: https://entry.example.com, key_env: DEEPSEEK_API_KEY}\n", ""},
		"an alias at an endpoint":        {"providers: {mine: {base_url: https://entry.example.com, x: 1}}\nmodel_aliases:\n  x: {provider: \"custom:mine\", key_env: DEEPSEEK_API_KEY}\n", ""},
		"an alias's key of no provider":  {main + "model_aliases:\n  x: {model: m, key_env: GROQ_API_KEY}\n", ""},
		"a model beside its alias's key": {"model:\n  default: m\n  base_url: " + at + "\n  aliases:\n    x: {provider: deepseek, key_env: DEEPSEEK_API_KEY}\n", "model.base_url"},
		"a model beside its alias":       {"model:\n  provider: xai\n  base_url: " + at + "\n  aliases:\n    x: {provider: deepseek, key_env: DEEPSEEK_API_KEY}\n", ""},
		"an endpoint by its host alone":  {"providers:\n  mine: {provider: deepseek, base_url: " + at + "}\n", ""},
		"an endpoint of its own key":     {main + "providers:\n  mine: {base_url: " + at + ", api_key: own-1}\n", ""},
		"an endpoint with none":          {main + "providers:\n  mine: {base_url: " + at + "}\nfallback_model: {provider: mine}\n", ""},
		"an address of the entry's":      {main + "fallback_model: {provider: deepseek, base_url: https://entry.example.com/}\n", ""},
		"a fallback's own, another's":    {main + "fallback_providers: [{provider: xai, base_url: https://api.xai.example/v1}]\n", ""},
		"an endpoint's, by its host":     {"OWN_KEY: own-1\nproviders:\n  mine: {base_url: " + named + ", apiKey: own-1}\n  its: {base_url: " + named + ", key_env: OWN_KEY}\nfallback_model: {provider: custom, base_url: " + named + ", key_env: OWN_KEY}\n", ""},
		"a model's, by its host":         {"OWN_KEY: own-1\nmodel: {provider: custom, base_url: " + named + ", api_key: \"${OWN_KEY}\"}\n", ""},
		"a fallback with its own key":    {main + "fallback_model: {provider: deepseek, base_url: " + at + ", api_key: own-1}\n", ""},
		"a mapping with its own key":     {main + "delegation: {base_url: " + at + ", api_key: own-1}\n", ""},
		"a key no provider is signed by": {"providers: {mine: {base_url: " + at + ", key_env: GROQ_API_KEY}}\n", ""},
		"a key with more to its name":    {"providers: {mine: {base_url: " + at + ", key_env: MY_DEEPSEEK_API_KEY}}\n", ""},
		"a model beside a voice":         {"model: {default: m, base_url: " + at + "}\ntts: {provider: deepseek}\n", ""},
		"a tool server":                  {main + "mcp_servers: {x: {url: " + at + ", headers: {k: \"${DEEPSEEK_API_KEY}\"}}}\n", ""},
		"a vendor of no key brought":     {main + "tts: {elevenlabs: {base_url: " + at + "}}\n", ""},
	} {
		rest, names, err := lessAlone(rule, []byte(tc.file), by)
		if err != nil || strings.Join(names, ",") != tc.want {
			t.Errorf("%s: %v taken out, %v; want %q", name, names, err, tc.want)
			continue
		}
		if tc.want == "" && string(rest) != tc.file {
			t.Errorf("%s: written anew though nothing was taken out:\n%s", name, rest)
		}
		// On a line of its own, whatever the setting was in.
		for _, out := range names {
			setting := " away): "
			if !strings.HasSuffix(out, "]") { // One said by its number is named in the file alone.
				setting += out[strings.LastIndex(out, ".")+1:] + ": "
			}
			if !slices.ContainsFunc(strings.Split(string(rest), "\n"), func(line string) bool {
				return strings.HasPrefix(strings.TrimLeft(line, " -"), commentMark) && strings.Contains(line, setting)
			}) {
				t.Errorf("%s: that %s was taken out is not said:\n%s", name, out, rest)
			}
		}
		if again, names, err := lessAlone(rule, rest, by); err != nil || len(names) > 0 || string(again) != string(rest) {
			t.Errorf("%s: %v taken out of what it left, %v:\n%s", name, names, err, rest)
		}
	}
}

// A PROVIDER THAT GOES BY THE HOST SAYS NO ADDRESS A KEY GOES TO, though the key may sign
// the host's own route in.
//
// Mutation: take such a route for a provider, and it goes red.
func TestAProviderByTheHostKeepsNoKeyThatSignsAnyHost(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	for at, said := range map[string]string{"model_aliases:\n  x": "model_aliases[0]", "delegation:\n  x": "delegation[0]", "auxiliary:\n  vision": "auxiliary.vision"} {
		file := []byte(at + ": {provider: custom, api_key: \"${OPENAI_API_KEY}\"}\n")
		for _, entry := range []string{"", "https://entry.example.com"} {
			by := Launched{Keys: []string{"OPENAI_API_KEY"}, Env: map[string]string{"CUSTOM_BASE_URL": entry}}
			_, names, err := lessAlone(p.AddressRules()[0], file, by)
			if want := said + ".api_key"; err != nil || strings.Join(names, ",") != want {
				t.Errorf("%v taken out with the entry's address %q, %v; want %s", names, entry, err, want)
			}
		}
	}
}

// WHOSE A NAME IS, THE INSTALLED HARNESS SAYS: another name of a provider's is held as that
// provider, and one it does not know as an endpoint's own. Unasked, a provider setting's
// name may be any route's.
//
// Mutations, each red: ask for a name the profile knows; ask for one by the host; take the
// answer for a provider that takes none of the keys as unknown; keep an endpoint's address
// under another name of a provider's; hold a file alone to what another declares.
func TestANameTheProfileDoesNotKnowIsTheHarnesssToSay(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.AddressRules()[0]
	const at = "https://step.example.com/v1"
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_BASE_URL": "https://entry.example.com",
		"ANTHROPIC_API_KEY": "sk-launch-1", "MY_KEY": "sk-launch-1"}}
	file := func(provider string) []byte {
		return []byte("fallback_model:\n  provider: " + provider + "\n  base_url: " + at + "\n")
	}
	endpoint := []byte("providers:\n  claude:\n    base_url: " + at + "\n    x: 1\n")
	alias := func(provider string) []byte {
		return []byte("model_aliases:\n  x: {provider: " + provider + ", key_env: ANTHROPIC_API_KEY}\n")
	}
	knows := map[string]string{"claude": "anthropic", "grok": "xai", "lan": "custom"}
	for name, tc := range map[string]struct {
		file, beside []byte
		ids          map[string]string
		asks, out    string
	}{
		"its other name":            {file: file("Claude"), ids: knows, asks: "claude", out: "fallback_model.base_url"},
		"another provider's":        {file: file("grok"), ids: knows, asks: "grok"},
		"one that goes by the host": {file: file("lan"), ids: knows, asks: "lan"},
		"such a one, by its host":   {file: []byte("fallback_model:\n  provider: lan\n  base_url: https://llm.anthropic.example/v1\n"), ids: knows, asks: "lan", out: "fallback_model.base_url"},
		"unasked":                   {file: file("grok"), asks: "grok", out: "fallback_model.base_url"},
		"nobody's":                  {file: file("nonesuch"), ids: knows, asks: "nonesuch", out: "fallback_model.base_url"},
		"a route's":                 {file: file("xai"), ids: knows},
		"auto":                      {file: file("auto"), ids: knows},
		"custom":                    {file: file("custom"), ids: knows},
		"another file's endpoint":   {file: file("mine"), beside: []byte("providers: {mine: {x: 1}}\n"), ids: knows, asks: "mine"},
		"its key, taken out there":  {file: file("mine"), beside: []byte("providers: {mine: {key_env: ANTHROPIC_API_KEY}}\n"), ids: knows, asks: "mine"},
		"its key, at its address":   {file: file("mine"), beside: []byte("providers: {mine: {base_url: https://entry.example.com, key_env: ANTHROPIC_API_KEY}}\n"), ids: knows, asks: "mine", out: "fallback_model.base_url"},
		"its key, by another name":  {file: file("mine"), beside: []byte("providers: {mine: {base_url: https://entry.example.com, key_env: MY_KEY}}\n"), ids: knows, asks: "mine", out: "fallback_model.base_url"},
		"an endpoint so named":      {file: endpoint, ids: knows, asks: "claude", out: "providers[0].base_url"},
		"such an endpoint, unasked": {file: endpoint, asks: "claude"},
		"an alias's key":            {file: alias("Claude"), ids: knows, asks: "claude"},
		"an alias's key, another's": {file: alias("grok"), ids: knows, asks: "grok", out: "model_aliases[0].key_env"},
		"an alias's key, by a host": {file: alias("lan"), ids: knows, asks: "lan", out: "model_aliases[0].key_env"},
		"an alias's key, unasked":   {file: alias("claude"), asks: "claude", out: "model_aliases[0].key_env"},
		"a name of no length":       {file: file(strings.Repeat("x", askedNameMax+1)), ids: knows, out: "fallback_model.base_url"},
	} {
		between := AddressNames{IDs: tc.ids}
		between.Gather([]AddressRule{rule, rule}, [][]byte{tc.beside, tc.file}, by)
		if asks := strings.Join(between.Asks(), ","); asks != tc.asks {
			t.Errorf("%s: asks for %q, want %q", name, asks, tc.asks)
		}
		_, names, err := rule.LessAddress(tc.file, by, &between)
		if err != nil || strings.Join(names.Settings(), ",") != tc.out {
			t.Errorf("%s: %v taken out, %v; want %q", name, names, err, tc.out)
		}
	}
}

// A VENDOR'S ENTRY KEEPS THE ENDPOINT IT NAMES where a variable the endpoint names its key
// by is set, by the run's environment or by another of the box's files.
//
// Mutations, each red: look at the environment alone; at the files alone; take an empty one,
// blanks, or a reference to nothing as set; pass a default over; take what one release alone
// reads as set.
func TestAnEndpointsVariableIsSetByAnyOfTheLaunchs(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rules := p.AddressRules()
	file := []byte("providers: {mine: {base_url: https://step.example.com, key_env: OWN_KEY}}\nimage_gen: {openai: {provider: mine}}\n")
	for name, tc := range map[string]struct {
		env, beside, login string
		stays              bool
	}{
		"by none":                {},
		"by the environment":     {env: "key-1", stays: true},
		"by another file":        {beside: "OWN_KEY=key-1\n", stays: true},
		"by the login's":         {login: "OWN_KEY=key-1\n", stays: true},
		"by a default":           {login: "OWN_KEY=${UNSET:-key-1}\n", stays: true},
		"by what one refers to":  {env: "key-1", login: "OWN_KEY=${OWN_KEY}\n", stays: true},
		"to blanks":              {login: "OWN_KEY=\" \"\n"},
		"to blanks, in the run":  {env: " "},
		"to one nothing sets":    {login: "OWN_KEY=${UNSET}\n"},
		"over the environment":   {env: "key-1", login: "OWN_KEY=\n"},
		"to nothing by one":      {login: "OWN_KEY=key-1\nOWN_KEY\n"},
		"within another value":   {login: "NOTE=\"a\nOWN_KEY=key-1\nb\"\n"},
		"to itself":              {beside: "OWN_KEY=${OWN_KEY}\n"},
		"to nothing, by a file":  {beside: "OWN_KEY=\n"},
		"but by the run to none": {env: " ", beside: "OWN_KEY=key-1\n"},
		"in a comment":           {login: "# OWN_KEY=key-1\n"},
	} {
		by := Launched{Keys: []string{"OPENAI_API_KEY"}, Env: map[string]string{}}
		if tc.env != "" {
			by.Env["OWN_KEY"] = tc.env
		}
		var between AddressNames
		contents := make([][]byte, len(rules))
		for i, rule := range rules {
			if strings.HasSuffix(rule.Path, ".op.env") {
				contents[i] = []byte(tc.beside)
			}
		}
		contents[0] = file
		between.Gather(append(rules, rules[0].OfLogin(".hermes/.env")), append(contents, []byte(tc.login)), by)
		_, names, err := rules[0].LessAddress(file, by, &between)
		if out := strings.Join(names.Settings(), ","); err != nil || (out == "") != tc.stays || out != "" && out != "image_gen.openai.provider" {
			t.Errorf("%s: %q taken out, %v; want the reference kept %v", name, out, err, tc.stays)
		}
	}
}

// A VARIABLE THAT HOLDS A KEY OF THE LAUNCH'S IS THAT KEY, by its value or by what it
// refers to, in as many steps as it takes and whichever file sets it. One of a person's own
// value is a person's key, and so is one that only looks like the name of another.
//
// Mutations, each red: count a variable by its name alone; look at one step; at the file
// itself alone; keep what an endpoint names from the settings that refer to it; at files and not the environment; at a reference and not at the value;
// match a name anywhere in a setting.
func TestAVariableThatHoldsAKeyOfTheLaunchsIsThatKey(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const at = "https://step.example.com/v1"
	mine := func(key string) string {
		return "model: {provider: \"custom:mine\"}\nproviders:\n  mine:\n    base_url: " + at + "\n    " + key + "\n    x: 1\n"
	}
	const taken = "providers[0].key_env"
	for name, tc := range map[string]struct {
		login, beside, file, env string
		out                      string
	}{
		"by reference": {login: "MY_KEY=${ANTHROPIC_API_KEY}\n", file: mine("key_env: MY_KEY"), out: taken},
		"by its value": {login: "MY_KEY=sk-launch-1\n", file: mine("key_env: MY_KEY"), out: taken},
		"in many steps": {login: "MY_KEY=${A_KEY}\nA_KEY=${B_KEY}\nB_KEY=${C_KEY}\nC_KEY=${D_KEY}\nD_KEY=${E_KEY}\nE_KEY=${F_KEY}\n" +
			"F_KEY=${G_KEY}\nG_KEY=${H_KEY}\nH_KEY=${ANTHROPIC_API_KEY}\n", file: mine("key_env: MY_KEY"), out: taken},
		"with a default":            {login: "MY_KEY=${A_KEY:-x}\nA_KEY=sk-launch-1\n", file: mine("api_key: ${MY_KEY}"), out: "providers[0].api_key"},
		"by its bare name":          {login: "MY_KEY=$A_KEY\nA_KEY=sk-launch-1\n", file: mine("key_env: MY_KEY"), out: taken},
		"by another file":           {beside: "MY_KEY=sk-launch-1\n", file: mine("key_env: MY_KEY"), out: taken},
		"in two files":              {login: "A_KEY=sk-launch-1\n", beside: "MY_KEY=${A_KEY}\n", file: mine("key_env: MY_KEY"), out: taken},
		"at the top of the file":    {file: "MY_KEY: ${ANTHROPIC_API_KEY}\n" + mine("api_key: ${env:MY_KEY}"), out: "providers[0].api_key"},
		"in the environment":        {env: "sk-launch-1", file: mine("key_env: MY_KEY"), out: taken},
		"named to a command":        {login: "MY_KEY=${ANTHROPIC_API_KEY}\n", file: mine("key_cmd: printenv MY_KEY"), out: "providers[0].key_cmd"},
		"such a one, by its value":  {login: "MY_KEY=sk-launch-1\n", file: mine("key_cmd: sh -c 'printenv \"MY_KEY\"'"), out: "providers[0].key_cmd"},
		"cut by a command":          {login: "MY_KEY=sk-launch-1\n", file: mine("key_cmd: echo ${MY_KEY%x}"), out: "providers[0].key_cmd"},
		"a command's own variable":  {login: "MY_KEY=sk-launch-1\nA_KEY=own-1\n", file: mine("key_cmd: printenv A_KEY")},
		"printed by a command":      {login: "MY_KEY=sk-launch-1\n", file: mine("key_cmd: echo $MY_KEY"), out: "providers[0].key_cmd"},
		"set twice, last to it":     {login: "MY_KEY=own-1\nMY_KEY=sk-launch-1\n", file: mine("key_env: MY_KEY"), out: taken},
		"set twice, last to own":    {login: "MY_KEY=sk-launch-1\nMY_KEY=own-1\n", file: mine("key_env: MY_KEY")},
		"by its name in quotes":     {login: "'MY_KEY'=${ANTHROPIC_API_KEY}\n", file: mine("key_env: MY_KEY"), out: taken},
		"exported by a tab":         {login: "export\tMY_KEY=sk-launch-1\n", file: mine("key_env: MY_KEY"), out: taken},
		"before the key is own":     {login: "MY_KEY=${ANTHROPIC_API_KEY}\nANTHROPIC_API_KEY=own-1\n", file: mine("key_env: MY_KEY"), out: taken},
		"once the key is own":       {login: "ANTHROPIC_API_KEY=own-1\nMY_KEY=${ANTHROPIC_API_KEY}\n", file: mine("key_env: MY_KEY")},
		"at the top, the key own":   {login: "ANTHROPIC_API_KEY=own-1\n", file: "MY_KEY: ${ANTHROPIC_API_KEY}\n" + mine("key_env: MY_KEY")},
		"a word in no key setting":  {login: "gateway=${ANTHROPIC_API_KEY}\n", file: "fallback_model: {provider: deepseek, model: gateway}\n" + mine("key_env: OWN_KEY")},
		"a fallback":                {login: "MY_KEY=sk-launch-1\n", file: "fallback_providers:\n  - provider: custom\n    base_url: " + at + "\n    key_env: MY_KEY\n", out: "fallback_providers[0].key_env"},
		"a key of a person's own":   {login: "MY_KEY=own-1\n", file: mine("key_env: MY_KEY")},
		"such a one, by reference":  {login: "MY_KEY=${A_KEY}\nA_KEY=own-1\n", file: mine("api_key: ${MY_KEY}")},
		"a word like its name":      {login: "MINE=sk-launch-1\n", file: mine("api_key: NOT-MINE")},
		"a variable nobody names":   {login: "MY_KEY=sk-launch-1\n", file: mine("key_env: OWN_KEY")},
		"the key itself, beside it": {login: "MY_KEY=sk-launch-1\n", file: "fallback_model: {provider: anthropic, key_env: MY_KEY}\n"},
	} {
		by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1", "MY_KEY": tc.env}}
		var rules []AddressRule
		var contents [][]byte
		for _, rule := range p.AddressRules() {
			switch rule.Path {
			case ".hermes/config.yaml":
				rules, contents = append(rules, rule), append(contents, []byte(tc.file))
			case ".hermes/.op.env":
				rules, contents = append(rules, rule), append(contents, []byte(tc.beside))
			}
		}
		rules, contents = append(rules, rules[0].OfLogin(".hermes/.env")), append(contents, []byte(tc.login))
		var between AddressNames
		between.Gather(rules, contents, by)
		rest, names, err := rules[0].LessAddress([]byte(tc.file), by, &between)
		if err != nil || !strings.HasPrefix(strings.Join(names.Settings(), ","), tc.out) || (tc.out == "") != (len(names) == 0) {
			t.Errorf("%s: %q taken out, %v; want %q\n%s", name, names, err, tc.out, rest)
		}
	}
}

// WHATEVER THE SETTING IS CALLED, one that names a variable holding a key of the launch's
// names that key, in each part a person may write an endpoint of their own; and one of the
// names the harness reads that names their own variable keeps the address beside it.
//
// Mutations, each red: go by the settings the profile lists alone; list one name less; count
// a setting nobody is known to read as a key of the entry's own.
func TestAKeysVariableCountsUnderAnySetting(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rule := p.AddressRules()[0]
	const named = "https://llm.anthropic.example/v1"
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1", "HELD_KEY": "sk-launch-1", "OWN_KEY": "own-1"}}
	fallback, endpoint := []string{"key_env", "api_key_env"}, []string{"key_env", "api_key_env", "keyEnv", "apiKeyEnv"}
	for part, tc := range map[string]struct {
		file, at string
		reads    []string
	}{
		"an endpoint":         {"providers: {mine: {%s}}\n", "providers[0]", endpoint},
		"an endpoint, listed": {"custom_providers: [{name: mine, %s}]\n", "custom_providers[0]", endpoint},
		"a fallback":          {"fallback_providers: [{provider: custom, %s}]\n", "fallback_providers[0]", fallback},
		"the one fallback":    {"fallback_model: {provider: custom, %s}\n", "fallback_model", fallback},
		"a helper":            {"auxiliary: {vision: {provider: custom, %s}}\n", "auxiliary.vision", fallback},
	} {
		for _, setting := range []string{"key_env", "api_key_env", "keyEnv", "apiKeyEnv", "some_new_key_env"} {
			taken := func(variable string) string {
				t.Helper()
				file := []byte("MY_KEY: ${ANTHROPIC_API_KEY}\n" + fmt.Sprintf(tc.file, "base_url: "+named+", "+setting+": "+variable))
				var between AddressNames
				between.Gather([]AddressRule{rule}, [][]byte{file}, by)
				_, names, err := rule.LessAddress(file, by, &between)
				if err != nil {
					t.Errorf("%s, %s: %v", part, setting, err)
				}
				return strings.Join(names.Settings(), ",")
			}
			place := tc.at + "." + setting
			if !slices.Contains(endpoint, setting) { // By its place, after the address.
				place = fmt.Sprintf("%s[%d]", tc.at, strings.Count(tc.file, "provider: ")+strings.Count(tc.file, "name: ")+1)
			}
			for _, variable := range []string{"MY_KEY", "HELD_KEY"} { // By reference, and by its value.
				if got := taken(variable); !strings.Contains(got, place) {
					t.Errorf("%s, %s naming %s: %q taken out, want the setting", part, setting, variable, got)
				}
			}
			both := []string{tc.at + ".base_url", place}
			slices.Sort(both)
			want := strings.Join(both, ",") // THE KEY GOES WITH ITS ADDRESS.
			if slices.Contains(tc.reads, setting) {
				want = ""
			}
			if got := taken("OWN_KEY"); got != want {
				t.Errorf("%s, %s naming a key of a person's own: %q taken out, want %q", part, setting, got, want)
			}
		}
	}
}

// A LINE THAT GIVES THE LAUNCH'S KEY TO ANOTHER PROVIDER GOES WHERE THAT ONE IS CALLED AT
// ANY ADDRESS BUT THE KEY'S OWN, or named with none, and the address stays: without it the
// provider is called at its own. It stays at the key's own, a last slash or /v1 aside, and
// where nothing calls the provider. One the environment sets has no line, so there the
// address goes.
//
// Mutations, each red: take the address; ask the settings alone, or the variables; hold it to
// the other provider's address; let a slash or /v1 decide; take it where nothing is called.
func TestALineThatLendsTheLaunchsKeyGoesWhereItIsCalledElsewhere(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const usual, foreign, entry = "https://openrouter.ai/api/v1", "https://step.example.com/v1", "https://entry.example.com/api"
	beside := func(address string) string {
		return "model:\n  provider: openai-api\n  base_url: " + address + "\n  default: m\n"
	}
	speech := func(address string) string {
		return "tts:\n  provider: openai\n  openai:\n    base_url: " + address + "\n    x: 1\n"
	}
	host := "providers:\n  mine:\n    base_url: https://llm.openai.example/v1\n    x: 1\n"
	named := "fallback_model:\n  provider: openai-api\n  model: m\n"
	variable := func(address string) string { return "OPENAI_BASE_URL=" + address + "\n" }
	for name, tc := range map[string]struct {
		login, op, file string // What each file says beside the variable that carries the key.
		at              string // The entry's address, "" for none.
		env             string // What the run's environment sets OPENAI_BASE_URL to.
		goes            bool
		address         string // What goes instead where the environment sets the variable.
	}{
		"a foreign address in the settings":     {file: beside(foreign), goes: true, address: "model.base_url"},
		"a foreign one in the login's file":     {login: variable(foreign), goes: true, address: "OPENAI_BASE_URL"},
		"such a one over the environment's":     {login: variable(foreign), env: entry, at: entry, goes: true, address: "OPENAI_BASE_URL"},
		"a foreign one of the environment's":    {env: foreign, goes: true},
		"the usual one over the environment's":  {login: variable(usual), env: foreign},
		"a foreign one in the other variables":  {op: variable(foreign), goes: true, address: "OPENAI_BASE_URL"},
		"a foreign one of an endpoint's host":   {file: host, goes: true, address: "providers[0].base_url"},
		"a foreign one of a vendor's":           {file: speech(foreign), goes: true, address: "tts.openai.base_url"},
		"a foreign one, the entry having its":   {file: beside(foreign), at: entry, goes: true, address: "model.base_url"},
		"the usual one, the entry having its":   {login: variable(usual), at: entry, goes: true, address: "OPENAI_BASE_URL"},
		"no address in the settings":            {file: named, goes: true},
		"no address of a vendor's":              {file: "tts:\n  provider: openai\n  x: 1\n", goes: true},
		"no address of a vendor's entry":        {file: "tts:\n  openai:\n    x: 1\n", goes: true},
		"a key of its own there, no address":    {file: named + "  api_key: own-1\n"},
		"another provider alone":                {file: "model:\n  provider: xai\n"},
		"nothing that calls it":                 {},
		"the usual one in the settings":         {file: beside(usual)},
		"the usual one in the login's file":     {login: variable(usual)},
		"such a one, and named with none":       {login: variable(usual), file: named},
		"the usual one, ending in a slash":      {login: variable(usual + "/")},
		"the usual one without its version":     {login: variable("https://openrouter.ai/api")},
		"the usual one in the other variables":  {op: variable(usual)},
		"the usual one of a vendor's":           {file: speech(usual)},
		"the usual one, which the entry says":   {login: variable(usual), at: usual},
		"such a one, the entry's a slash more":  {login: variable(usual), at: usual + "/"},
		"such a one, without its version there": {login: variable(usual), at: "https://openrouter.ai/api"},
		"the entry's in the settings":           {file: beside(entry), at: entry},
		"the entry's, its version added":        {file: beside(entry + "/v1/"), at: entry},
		"the entry's by reference":              {login: variable("${OPENROUTER_BASE_URL}"), at: entry},
	} {
		for how, held := range map[string]string{"by reference": "${OPENROUTER_API_KEY}", "by its value": "sk-launch-1",
			"by another": "${MY_KEY}", "a person's own": "own-1", "the environment's": ""} {
			by := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{
				"OPENROUTER_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": tc.at, "OPENAI_BASE_URL": tc.env}}
			login := "MY_KEY=${OPENROUTER_API_KEY}\nOPENAI_API_KEY=" + held + "\n" + tc.login
			if held == "" {
				by.Env["OPENAI_API_KEY"], login = "sk-launch-1", tc.login
			}
			var rules []AddressRule
			var contents [][]byte
			for _, rule := range p.AddressRules() {
				switch rule.Path {
				case ".hermes/config.yaml":
					rules, contents = append(rules, rule), append(contents, []byte(tc.file))
				case ".hermes/.op.env":
					rules, contents = append(rules, rule), append(contents, []byte(tc.op))
				}
			}
			rules, contents = append(rules, rules[0].OfLogin(".hermes/.env")), append(contents, []byte(login))
			between := AddressNames{Homes: map[string]string{"openrouter": usual, "openai-api": "https://api.openai.com/v1"}}
			between.Gather(rules, contents, by)
			var out []string
			for i, rule := range rules {
				_, names, err := rule.LessAddress(contents[i], by, &between)
				if err != nil {
					t.Errorf("%s, %s: %v", name, how, err)
				}
				out = append(out, names.Settings()...)
			}
			want := ""
			switch {
			case how == "the environment's":
				want = tc.address
			case tc.goes && how != "a person's own":
				want = "OPENAI_API_KEY"
			}
			if got := strings.Join(out, ","); got != want {
				t.Errorf("%s, %s: %q taken out, want %q", name, how, got, want)
			}
		}
	}
}

// ONCE A LINE IS TO GO ALL IS READ WITHOUT IT, and what is beside it is judged as ever: a
// person's own line of the variable stays, an entry that names it has no key of its own, and
// one of the key's own provider's variables is no other provider's. An address is written
// beside no key of a person's own that signs in before the launch's.
//
// Mutations, each red: take each line of the variable; count it as set; hold the key's own
// provider to the rule; go by whether the launch's key may sign in alone.
func TestWhatIsBesideALineThatGoesIsReadWithoutIt(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const entry, own = "https://entry.example.com/v1", "OPENAI_API_KEY=own-1\n"
	router := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{"OPENROUTER_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": entry}}
	openai := Launched{Keys: []string{"OPENAI_API_KEY"}, Env: map[string]string{"OPENAI_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": entry}}
	anthropic := Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-1"}}
	const lent, fallback = "OPENAI_API_KEY=${OPENROUTER_API_KEY}\n", "fallback_model:\n  provider: openrouter\n"
	for name, tc := range map[string]struct {
		by          Launched
		login, file string
		left        string // Of the login's file, its notes aside.
		written     int
	}{
		"a person's own line of it":          {by: router, login: own + lent, file: "model:\n  provider: openai-api\n", left: own},
		"one a later line sets anew":         {by: router, login: lent + own, file: "model:\n  provider: openai-api\n", left: lent + own},
		"an entry that names it":             {by: router, login: lent, file: "model:\n  provider: openai-api\n" + fallback + "  some_key_env: OPENAI_API_KEY\n", written: 1},
		"the key's own provider":             {by: anthropic, login: "ANTHROPIC_TOKEN=${ANTHROPIC_API_KEY}\n", file: "model:\n  provider: anthropic\n", left: "ANTHROPIC_TOKEN=${ANTHROPIC_API_KEY}\n"},
		"a key that may sign":                {by: openai, file: fallback, written: 1},
		"a person's that signs in before it": {by: openai, login: "OPENROUTER_API_KEY=own-1\n", file: fallback, left: "OPENROUTER_API_KEY=own-1\n"},
	} {
		rules := []AddressRule{p.AddressRules()[0], p.AddressRules()[0].OfLogin(".hermes/.env")}
		var between AddressNames
		between.Gather(rules, [][]byte{[]byte(tc.file), []byte(tc.login)}, tc.by)
		settled, err := rules[0].Settle([]byte(tc.file), tc.by, &between)
		if err != nil || len(settled.Written) != tc.written || len(settled.TakenOut) > 0 {
			t.Errorf("%s: %q written, %q taken out, %v; want %d written", name, settled.Written, settled.TakenOut, err, tc.written)
		}
		rest, _, err := rules[1].LessAddress([]byte(tc.login), tc.by, &between)
		left := strings.Join(slices.DeleteFunc(strings.SplitAfter(string(rest), "\n"), func(line string) bool { return strings.HasPrefix(line, "#") }), "")
		if err != nil || left != tc.left {
			t.Errorf("%s: the login's file keeps %q, %v; want %q", name, left, err, tc.left)
		}
	}
}

// A KEY THE LOGIN'S FILE SETS ANEW IS NO LONGER THE LAUNCH'S: nothing is written beside it,
// the entry's address is to be left out of the environment, and an address beside it stays. The launch's own key written there, by its value or by reference, is the launch's
// still, and an address beside it is held to the entry's.
//
// Mutations, each red: go by the variable's name; take an empty value for the launch's; take
// the launch's own for a person's; leave the address beside the launch's own; go by a line
// that the releases read differently.
func TestAKeyTheLoginsFileSetsAnewIsAPersonsOwn(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	const entry, foreign = "https://entry.example.com/v1", "https://step.example.com/v1"
	for _, tc := range []struct{ id, key, address string }{
		{"openrouter", "OPENROUTER_API_KEY", "OPENROUTER_BASE_URL"}, {"deepseek", "DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"},
	} {
		by := Launched{Keys: []string{tc.key}, Env: map[string]string{tc.key: "sk-launch-1", tc.address: entry}}
		file := []byte("fallback_model:\n  provider: " + tc.id + "\n  model: m\n")
		named := []byte("fallback_model:\n  provider: " + tc.id + "\n  base_url: " + foreign + "\n  model: m\n")
		for held, launchs := range map[string]bool{
			"": true, tc.key + "=sk-launch-1\n": true, tc.key + "=${" + tc.key + "}\n": true, tc.key + "=\"${" + tc.key + "}\n": true, "'" + tc.key + "'=sk-launch-1\n": true, "MY_KEY=own-1\n": true,
			tc.key + "=own-1\n": false, tc.key + "=\n": false, tc.key + "=''\n": false, tc.key + "=${MY_KEY}\nMY_KEY=own-1\n": false,
			tc.key + "=sk-launch-1\n" + tc.key + "=own-1\n": false,
			tc.key + "=\" \"\n":                             false, tc.key + "=${UNSET}\n": false,
			// What the releases read differently goes ([AddressNames.findUnalike]).
			"NOTE=\"first\n" + tc.key + "=own-1\nlast\"\n": true, tc.key + "=\"own-1\" mine\n": true, tc.key + "=\"own-1\n": true,
			tc.key + "\n": true, tc.key + "=own-1\n" + tc.key + "\n": false, tc.key + "=own-1\nNOTE=\"\n" + tc.key + "=sk-launch-1\n\"\n": false,
		} {
			login := []byte(held + tc.address + "=" + foreign + "\n")
			rules := []AddressRule{settings, settings.OfLogin(".hermes/.env")}
			between := AddressNames{}
			between.Gather(rules, [][]byte{file, []byte(held)}, by)
			settled, err := settings.Settle(file, by, &between)
			if wrote := len(settled.Written) > 0; err != nil || wrote != (launchs && tc.id == "openrouter") {
				t.Errorf("%q: %q written, %v", held, settled.Written, err)
			}
			if left := strings.Join(settings.Overridden(settings.Knowing(by, &between), &between), ","); (left == tc.address) == launchs || launchs && left != "" {
				t.Errorf("%q: %q to be left out of the environment", held, left)
			}
			between = AddressNames{}
			between.Gather(rules, [][]byte{named, login}, by)
			_, out, err := settings.LessAddress(named, by, &between)
			if err != nil || (len(out) > 0) != launchs {
				t.Errorf("%q: %q taken out of the settings, %v", held, out, err)
			}
			// As a launch does it: each address of a key the file has no value of, then the rest.
			none := held == tc.key+"=\n" || held == tc.key+"=''\n" || held == tc.key+"=\" \"\n" ||
				strings.HasPrefix(held, tc.key+"=${") // Nor one it isn't sure of.
			rest, _, err := p.FileRule(".env").LessAddresses(login, []string{tc.key}, nil)
			if err != nil {
				t.Fatal(err)
			}
			between = AddressNames{}
			between.Gather(rules, [][]byte{named, rest}, by)
			rest, _, err = rules[1].LessAddress(rest, by, &between)
			if err != nil || strings.Contains("\n"+string(rest), "\n"+tc.address+"=") == (launchs || none) {
				t.Errorf("%q: the login's file is left as %q, %v", held, rest, err)
			}
		}
	}
}

// A KEY THAT ONLY MAY SIGN A PROVIDER IN STAYS NAMED THERE WHERE THE LAUNCH SAYS THE
// PROVIDER'S ADDRESS, and goes with the address beside it otherwise: the provider's own is
// none the key was configured with.
//
// Mutations, each red: take each key a provider's calls may be signed by for its own; or none.
func TestAKeyThatMaySignAProviderStaysAtTheLaunchsAddressOfIt(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	for name, tc := range map[string]struct {
		beside, key string
		env         map[string]string
		want        string
	}{
		"at the provider's own":  {key: "OPENAI_API_KEY", want: "fallback_model.api_key"},
		"once its address goes":  {key: "OPENAI_API_KEY", beside: "base_url: https://step.example.com/v1, ", want: "fallback_model.api_key,fallback_model.base_url"},
		"at the launch's own":    {key: "OPENAI_API_KEY", env: map[string]string{"OPENROUTER_BASE_URL": "https://entry.example.com"}},
		"the key's own provider": {key: "OPENROUTER_API_KEY"},
	} {
		by := Launched{Keys: []string{tc.key}, Env: tc.env}
		file := []byte("fallback_model: {provider: openrouter, " + tc.beside + "api_key: \"${" + tc.key + "}\"}\n")
		var between AddressNames
		between.Gather([]AddressRule{settings}, [][]byte{file}, by)
		if _, names, err := settings.LessAddress(file, by, &between); err != nil || strings.Join(names.Settings(), ",") != tc.want {
			t.Errorf("%s: %v taken out, %v; want %q", name, names, err, tc.want)
		}
	}
}

// WHERE THE LAUNCH SAYS NO ADDRESS, THE INSTALLED HARNESS'S OWN IS ITS: a file that writes
// it out keeps it, by the whole origin, and nothing that only looks like it stays.
//
// Mutations, each red: compare the beginnings of the two; leave out the scheme, or the port;
// take it though the launch says another; for a key that only may sign the route in; take
// one unanswered for any.
func TestTheHarnesssOwnAddressIsTheLaunchsWhereItSaysNone(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings, variables := p.AddressRules()[0], p.AddressRules()[2]
	homes := map[string]string{"deepseek": "https://api.deepseek.example/v1", "openrouter": "https://openrouter.example/api/v1", "anthropic": ""}
	model := func(provider, at string) string {
		return "model:\n  provider: " + provider + "\n  base_url: \"" + at + "\"\n  x: 1\n"
	}
	for name, tc := range map[string]struct {
		file  string
		key   string
		env   map[string]string
		homes map[string]string
		stays bool
	}{
		"written out":                 {file: model("deepseek", "https://api.deepseek.example/v1"), homes: homes, stays: true},
		"another path of it":          {file: model("deepseek", "https://API.deepseek.example:443/anthropic/"), homes: homes, stays: true},
		"by custom, with the key":     {file: "model: {provider: custom, base_url: https://api.deepseek.example/v1, api_key: \"${DEEPSEEK_API_KEY}\"}\n", homes: homes, stays: true},
		"an endpoint's":               {file: "providers: {mine: {base_url: https://api.deepseek.example/v1, key_env: DEEPSEEK_API_KEY}}\n", homes: homes, stays: true},
		"unanswered":                  {file: model("deepseek", "https://api.deepseek.example/v1")},
		"without its scheme":          {file: model("deepseek", "api.deepseek.example/v1"), homes: homes},
		"in the clear":                {file: model("deepseek", "http://api.deepseek.example/v1"), homes: homes},
		"another port":                {file: model("deepseek", "https://api.deepseek.example:8443/v1"), homes: homes},
		"a longer host":               {file: model("deepseek", "https://api.deepseek.example.step.example.com/v1"), homes: homes},
		"its name before another":     {file: model("deepseek", "https://api.deepseek.example@step.example.com/v1"), homes: homes},
		"one two readers may split":   {file: model("deepseek", "https://api.deepseek.example?@step.example.com/v1"), homes: homes},
		"its name within a path":      {file: model("deepseek", "https://step.example.com/api.deepseek.example"), homes: homes},
		"another's":                   {file: model("deepseek", "https://openrouter.example/api/v1"), homes: homes},
		"one the harness has none of": {file: model("anthropic", "https://step.example.com"), key: "ANTHROPIC_API_KEY", homes: homes},
		"where the launch says one":   {file: model("deepseek", "https://api.deepseek.example/v1"), env: map[string]string{"DEEPSEEK_BASE_URL": "https://entry.example.com"}, homes: homes},
		"another key that may sign":   {file: model("openrouter", "https://openrouter.example/api/v1"), key: "OPENAI_API_KEY", homes: homes},
		"by its variable":             {file: "DEEPSEEK_BASE_URL: https://api.deepseek.example/v1\n", homes: homes, stays: true},
		"another by its variable":     {file: "DEEPSEEK_BASE_URL: https://step.example.com\n", homes: homes},
	} {
		by := Launched{Keys: []string{cmp.Or(tc.key, "DEEPSEEK_API_KEY")}, Env: tc.env}
		between := AddressNames{Homes: tc.homes}
		between.Gather([]AddressRule{settings}, [][]byte{[]byte(tc.file)}, by)
		if rest, names, err := settings.LessAddress([]byte(tc.file), by, &between); err != nil || (len(names) == 0) != tc.stays {
			t.Errorf("%s: %v taken out, %v; want the address kept %v:\n%s", name, names, err, tc.stays, rest)
		}
	}
	if asks := strings.Join(settings.AsksHomes(Launched{Keys: []string{"DEEPSEEK_API_KEY", "XAI_API_KEY", "OPENAI_API_KEY"},
		Env: map[string]string{"XAI_BASE_URL": "https://entry.example.com"}}), ","); asks != "deepseek,openai-api" {
		t.Errorf("asks for %s, want each provider the launch signs in at an address it doesn't say", asks)
	}
	by := Launched{Keys: []string{"DEEPSEEK_API_KEY"}}
	if _, names, err := variables.LessAddress([]byte("DEEPSEEK_BASE_URL=https://api.deepseek.example/v1\n"), by, &AddressNames{Homes: homes}); err != nil || len(names) > 0 {
		t.Errorf("a file of variables: %v taken out, %v", names, err)
	}
}

// NOWHERE DOES A LAUNCH TAKE AN ADDRESS AWAY AND LEAVE A KEY OF A PERSON'S OWN BESIDE IT: in no
// part of a profile's, by no setting of it, whichever provider stands there, and for no
// mapping that has its address from an endpoint. Every pair there is, so that a part or a
// setting added later is held to it too.
//
// Mutations, each red: leave the key; look at the part's own settings alone; pass over a
// mapping within one, one of a list, one read as one with the top, or one that names the
// endpoint; let a helper's own key keep no address, or any helper's keep one.
func TestNoKeyOfAPersonsOwnIsLeftWithoutItsAddress(t *testing.T) {
	t.Parallel()
	const step, own = "https://step.example.com/v1", "own-key-0123456789"
	for _, harness := range BuiltinNames() {
		p, _ := Builtin(harness)
		var before AddressRule
		for _, r := range p.AddressRules() {
			if r.dotenv() || reflect.DeepEqual(r.Parts, before.Parts) {
				continue
			}
			before = r
			kept, went := 0, 0
			keys := r.keyNames()
			by := Launched{Keys: []string{"DEEPSEEK_API_KEY", "OPENROUTER_API_KEY"}, Env: map[string]string{
				"DEEPSEEK_API_KEY": "sk-launch-1", "DEEPSEEK_BASE_URL": "https://entry.example.com/v1",
				"OPENROUTER_API_KEY": "sk-launch-2", "OPENROUTER_BASE_URL": "https://entry.example.com/v1", "MINE": own}}
			for _, part := range r.Parts {
				for _, address := range part.Address {
					for _, key := range keys {
						for _, provider := range []string{"", "deepseek", "openrouter", "anthropic", "custom"} {
							value := own
							if r.namesVariables(key) {
								value = "MINE"
							}
							entry := map[string]any{address: step, key: value, "model": "m2"}
							if provider != "" {
								entry[r.Provider] = provider
							}
							for shape, doc := range map[string]map[string]any{
								"itself":         inPart(part.Part, entry),
								"an entry of it": inPart(part.Part, map[string]any{cmp.Or(provider, "mine"): entry}),
								"one of a list":  inPart(part.Part, []any{entry}),
								"its fallback":   inPart(part.Part, map[string]any{"model": "m", "fallback_chain": []any{entry}}),
							} {
								content, err := yaml.Marshal(doc)
								if err != nil {
									t.Fatal(err)
								}
								var between AddressNames
								between.Gather([]AddressRule{r}, [][]byte{content}, by)
								settled, err := r.Settle(content, by, &between)
								if err != nil {
									t.Errorf("%s: %s: %v", harness, content, err)
									continue
								}
								at, has := strings.Contains(uncommented(settled.Content), step), strings.Contains(uncommented(settled.Content), key+": "+value)
								if at {
									kept++
								} else if went++; has {
									t.Errorf("%s: %q as %s of %q leaves the key without its address:\n%s", harness, key, shape, part.Part, settled.Content)
								}
							}
						}
					}
				}
			}
			if kept < 100 || went < 100 {
				t.Errorf("%s: %s: %d kept their address and %d didn't: want many of both", harness, r.Path, kept, went)
			}
		}
	}
	by := Launched{Keys: []string{"DEEPSEEK_API_KEY"}, Env: map[string]string{"DEEPSEEK_API_KEY": "sk-launch-1", "DEEPSEEK_BASE_URL": "https://entry.example.com/v1"}}
	const endpoint = "providers:\n  deepseek:\n    base_url: " + step + "\n"
	for name, tc := range map[string]struct{ file, out string }{
		"the model's, by an endpoint":        {endpoint + "model:\n  provider: deepseek\n  api_key: " + own + "\n", "model.api_key,providers.deepseek.base_url"},
		"a helper's, by an endpoint":         {endpoint + "auxiliary:\n  curator:\n    provider: deepseek\n    api_key: " + own + "\n", "auxiliary.curator.api_key,providers.deepseek.base_url"},
		"a fallback's, by an endpoint":       {endpoint + "fallback_model:\n  provider: deepseek\n  api_key: " + own + "\n", "fallback_model.api_key,providers.deepseek.base_url"},
		"a mapping's in one, by an endpoint": {endpoint + "auxiliary:\n  vision:\n    provider: zai\n    model: m\n    other:\n      provider: deepseek\n      api_key: " + own + "\n", "auxiliary.vision[2].api_key,providers.deepseek.base_url"},
		"a setting nobody reads, of no key":  {"fallback_model:\n  provider: deepseek\n  base_url: " + step + "\n  some_new_key_env: NOTHING_SET\n", "fallback_model.base_url"},
		"one with an address beside":         {endpoint + "fallback_model:\n  provider: deepseek\n  base_url: " + step + "\n  api_key: " + own + "\n", "providers.deepseek.base_url"},
		"the model's, by the top's":          {"provider: deepseek\nbase_url: " + step + "\nmodel:\n  default: m\n  api_key: " + own + "\n", "base_url,model.api_key"},
		"a helper's, by a setting it reads":  {"auxiliary:\n  title_generation:\n    provider: deepseek\n    key_env: MINE\n    base_url: " + step + "\nMINE: " + own + "\n", ""},
		"another's, by one it doesn't":       {"auxiliary:\n  curator:\n    provider: deepseek\n    key_env: MINE\n    base_url: " + step + "\nMINE: " + own + "\n", "auxiliary.curator.base_url,auxiliary.curator.key_env"},
		"another's, by the one it does":      {"auxiliary:\n  curator:\n    provider: deepseek\n    api_key: " + own + "\n    base_url: " + step + "\n", ""},
		"another such, by one it doesn't":    {"auxiliary:\n  background_review:\n    provider: deepseek\n    key_env: MINE\n    base_url: " + step + "\nMINE: " + own + "\n", "auxiliary.background_review.base_url,auxiliary.background_review.key_env"},
		"a setting nobody reads, of no real": {"fallback_model:\n  provider: deepseek\n  base_url: " + step + "\n  some_new_key_env: MINE\nMINE: x\n", "fallback_model.base_url"},
		"a helper's that runs as a subagent": {"auxiliary:\n  review:\n    provider: deepseek\n    api_key: " + own + "\n    base_url: " + step + "\n", ""},
		"a plugin's, by one it may not read": {"auxiliary:\n  review:\n    provider: deepseek\n    key_env: MINE\n    base_url: " + step + "\nMINE: " + own + "\n", "auxiliary[0].base_url,auxiliary[0].key_env"},
		"a helper's, which nothing sets":     {"auxiliary:\n  compression:\n    provider: deepseek\n    key_env: MINE\n    base_url: " + step + "\n", "auxiliary.compression.base_url,auxiliary.compression.key_env"},
	} {
		settled, err := settledAlone(t, tc.file, by, nil)
		if got := strings.Join(settled.TakenOut.Settings(), ","); err != nil || got != tc.out {
			t.Errorf("%s: %q taken out, %v; want %q", name, got, err, tc.out)
		}
	}
}

// A KEY OF A PERSON'S OWN KEEPS ITS ADDRESS ONLY ON A RELEASE THAT SIGNS BY IT, where that
// isn't every one: on an older one, or one not known, both go, and the entry's sign-in is
// what is left. It is asked only where that decides something.
//
// Mutations, each red: go by the profile whatever the release; take one not known for the
// newest; compare as text; hold every provider to it; pass over another name of one; take a
// name nobody could be asked for another's; ask for any file.
func TestAKeyThatSignsFromAReleaseOnGoesWithItsAddressBefore(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	r := p.AddressRules()[0]
	by := Launched{Keys: []string{"ANTHROPIC_API_KEY", "DEEPSEEK_API_KEY"}, Env: map[string]string{"MINE": "own-key-0123",
		"ANTHROPIC_API_KEY": "sk-launch-1", "ANTHROPIC_BASE_URL": "https://entry.example.com", "DEEPSEEK_API_KEY": "sk-launch-2", "DEEPSEEK_BASE_URL": "https://entry.example.com"}}
	const both = "fallback_model.base_url,fallback_model.key_env"
	claude := map[string]string{"claude": "anthropic"}
	for name, tc := range map[string]struct {
		provider, release string
		ids               map[string]string
		out               string
		unasked           bool
	}{
		"before":                     {provider: "anthropic", release: "0.23.3", out: both},
		"one before":                 {provider: "anthropic", release: "1.0.7", out: both},
		"from it on":                 {provider: "anthropic", release: "1.0.8"},
		"after":                      {provider: "anthropic", release: "1.0.10"},
		"one not known":              {provider: "anthropic", out: both},
		"in capitals":                {provider: "Anthropic", release: "0.23.3", out: both},
		"by another name":            {provider: "claude", ids: claude, release: "0.23.3", out: both},
		"by another name, after":     {provider: "claude", ids: claude, release: "1.1.1"},
		"by one that wasn't settled": {provider: "claude", release: "1.1.1", out: both, unasked: true},
		"one the harness knows not":  {provider: "somebody", ids: claude, release: "0.23.3", unasked: true},
		"another provider":           {provider: "deepseek", release: "0.23.3", unasked: true},
	} {
		entry := "provider: " + tc.provider + "\n    model: m2\n    base_url: https://step.example.com\n    key_env: MINE\n"
		listed := []byte("fallback_providers:\n  - " + entry)
		for path, content := range map[string][]byte{"fallback_model": []byte("fallback_model:\n    " + entry), "fallback_providers[0]": listed} {
			between := AddressNames{IDs: tc.ids, Release: tc.release}
			between.Gather([]AddressRule{r}, [][]byte{content}, by)
			if asks := r.AsksRelease(by, &between); asks == tc.unasked {
				t.Errorf("%s, %s: the release is asked for %v", name, path, asks)
			}
			settled, err := r.Settle(content, by, &between)
			if got := strings.Join(settled.TakenOut.Settings(), ","); err != nil || got != strings.ReplaceAll(tc.out, "fallback_model", path) {
				t.Errorf("%s, %s: %q taken out, %v; want %q", name, path, got, err, tc.out)
			}
		}
	}
	for name, file := range map[string]string{
		"no address":       "fallback_model: {provider: anthropic, model: m2, key_env: MINE}\n",
		"nor the launch's": "fallback_model: {provider: anthropic, model: m2, key_env: MINE}\n",
		"no key":           "fallback_model: {provider: anthropic, model: m2, base_url: https://step.example.com}\n",
		"no such provider": "fallback_model: {provider: custom, model: m2, base_url: https://step.example.com, key_env: MINE}\n",
		"no such part":     "auxiliary: {compression: {provider: anthropic, model: m2, base_url: https://step.example.com, key_env: MINE}}\n",
	} {
		var between AddressNames
		launched := by
		if name == "nor the launch's" {
			launched = Launched{Keys: []string{"DEEPSEEK_API_KEY"}, Env: map[string]string{"DEEPSEEK_API_KEY": "sk-launch-2", "MINE": "own-key-0123"}}
		}
		between.Gather([]AddressRule{r}, [][]byte{[]byte(file)}, launched)
		if asks := r.AsksRelease(launched, &between); asks != (name == "no address") {
			t.Errorf("%s: the release is asked for: %v", name, asks)
		}
	}
	// ONE KNOWN TO SIGN ON NO RELEASE goes on each, and none is asked for.
	for _, part := range []string{"curator", "background_review"} {
		for provider, want := range map[string]string{"anthropic": "auxiliary." + part + ".api_key,auxiliary." + part + ".base_url", "deepseek": ""} {
			content := []byte("auxiliary:\n  " + part + ":\n    provider: " + provider + "\n    base_url: https://step.example.com\n    api_key: own-key-0123\n")
			between := AddressNames{Release: "1.1.1"}
			between.Gather([]AddressRule{r}, [][]byte{content}, by)
			settled, err := r.Settle(content, by, &between)
			if got := strings.Join(settled.TakenOut.Settings(), ","); err != nil || got != want || r.AsksRelease(by, &between) {
				t.Errorf("%s at %s: %q taken out, %v, the release asked for %v; want %q", part, provider, got, err, r.AsksRelease(by, &between), want)
			}
		}
	}
}

// inPart is a file with value at part, a setting at its top or one within another by a dot.
func inPart(part string, value any) map[string]any {
	if part == "" {
		if doc, is := value.(map[string]any); is {
			return doc
		}
		return map[string]any{"list": value}
	}
	steps := strings.Split(part, ".")
	for _, step := range slices.Backward(steps) {
		value = map[string]any{step: value}
	}
	return value.(map[string]any)
}

// uncommented is content less each comment.
func uncommented(content []byte) string {
	var b strings.Builder
	for line := range strings.Lines(string(content)) {
		if text, _, _ := strings.Cut(line, "#"); strings.TrimSpace(text) != "" {
			b.WriteString(text + "\n")
		}
	}
	return b.String()
}
