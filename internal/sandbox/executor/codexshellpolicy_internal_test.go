package executor

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// codexModelPolicy is a shell policy as Codex 0.171.0 reads one.
type codexModelPolicy struct {
	Inherit     string            `toml:"inherit"`
	Defaults    *bool             `toml:"ignore_default_excludes"`
	Exclude     []string          `toml:"exclude"`
	IncludeOnly []string          `toml:"include_only"`
	Filters     map[string]string `toml:"filters"`
	Set         map[string]string `toml:"set"`
}

// codexModelMerged is the policy Codex settles on over layers, configurations
// lowest first, written from its merge (config/src/merge.rs) and apart from the
// runner's own, failing t on a layer Codex refuses.
func codexModelMerged(t *testing.T, layers ...string) codexModelPolicy {
	t.Helper()
	var p codexModelPolicy
	for _, layer := range layers {
		var loaded struct {
			Policy codexModelPolicy `toml:"shell_environment_policy"`
		}
		if _, err := toml.Decode(layer, &loaded); err != nil {
			t.Fatalf("a layer does not read: %v\n%s", err, layer)
		}
		over := loaded.Policy
		if over.Filters != nil && (over.Exclude != nil || over.IncludeOnly != nil) {
			t.Fatalf("Codex refuses a layer of both forms:\n%s", layer)
		}
		if over.Filters != nil {
			p.Exclude, p.IncludeOnly = nil, nil
			merged, own := map[string]string{}, map[string]bool{}
			for pattern, action := range p.Filters {
				merged[strings.ToLower(pattern)] = action
			}
			for pattern, action := range over.Filters {
				if own[strings.ToLower(pattern)] {
					t.Fatalf("Codex refuses two filters of one name, case aside:\n%s", layer)
				}
				own[strings.ToLower(pattern)] = true
				merged[strings.ToLower(pattern)] = action
			}
			p.Filters = merged
		}
		if over.Exclude != nil || over.IncludeOnly != nil {
			p.Filters = nil
		}
		if over.Exclude != nil {
			p.Exclude = over.Exclude
		}
		if over.IncludeOnly != nil {
			p.IncludeOnly = over.IncludeOnly
		}
		if over.Inherit != "" {
			p.Inherit = over.Inherit
		}
		if over.Defaults != nil {
			p.Defaults = over.Defaults
		}
		if p.Set == nil {
			p.Set = map[string]string{}
		}
		maps.Copy(p.Set, over.Set)
	}
	return p
}

// codexModelGlob is Codex's own reading of a pattern: `*` any run, `?` any one
// character, case aside.
func codexModelGlob(pattern, name string) bool {
	if pattern == "" {
		return name == ""
	}
	if pattern[0] == '*' {
		return codexModelGlob(pattern[1:], name) || name != "" && codexModelGlob(pattern, name[1:])
	}
	return name != "" && (pattern[0] == '?' || strings.EqualFold(pattern[:1], name[:1])) &&
		codexModelGlob(pattern[1:], name[1:])
}

// env is what a command starts with under p over a server holding vars, in the
// order Codex applies it (protocol/src/shell_environment.rs).
func (p codexModelPolicy) env(vars map[string]string) map[string]string {
	exclude, include := slices.Clone(p.Exclude), slices.Clone(p.IncludeOnly)
	for pattern, action := range p.Filters {
		if action == "include" {
			include = append(include, pattern)
		} else {
			exclude = append(exclude, pattern)
		}
	}
	if p.Defaults != nil && !*p.Defaults {
		exclude = append(exclude, "*KEY*", "*SECRET*", "*TOKEN*")
	}
	matches := func(patterns []string, name string) bool {
		return slices.ContainsFunc(patterns, func(pattern string) bool { return codexModelGlob(pattern, name) })
	}
	env := maps.Clone(vars)
	maps.DeleteFunc(env, func(name, _ string) bool {
		return p.Inherit == "none" || p.Inherit == "core" && name != "PATH" && name != "HOME" || matches(exclude, name)
	})
	maps.Copy(env, p.Set)
	maps.DeleteFunc(env, func(name, _ string) bool { return len(include) > 0 && !matches(include, name) })
	return env
}

// codexAnswerOf is a `config/read` answer over the layers below the home, the
// machine's and then an organization's, and above it, each lowest first, with two disabled repositories' among
// them: one of no shape Codex reads, and one whose policy would show.
func codexAnswerOf(t *testing.T, below []string, home string, above []string) string {
	t.Helper()
	type layer struct {
		Name           map[string]string `json:"name"`
		Config         map[string]any    `json:"config"`
		DisabledReason string            `json:"disabledReason,omitempty"`
	}
	read := func(text string) map[string]any {
		config := map[string]any{}
		if _, err := toml.Decode(text, &config); err != nil {
			t.Fatalf("a layer does not read: %v\n%s", err, text)
		}
		return config
	}
	var layers []layer
	for i, text := range below {
		kind := "system"
		if i > 0 {
			kind = codexOrganizationLayer
		}
		layers = append(layers, layer{Name: map[string]string{"type": kind}, Config: read(text)})
	}
	layers = append(layers, layer{Name: map[string]string{"type": "user"}, Config: read(home)},
		layer{Name: map[string]string{"type": "project"}, DisabledReason: "untrusted",
			Config: map[string]any{"shell_environment_policy": "none", "analytics": 1}},
		layer{Name: map[string]string{"type": "project"}, DisabledReason: "untrusted",
			Config: read("[shell_environment_policy]\nexclude = [\"RUST_LOG\", \"GIT_*\"]")})
	for _, text := range above {
		layers = append(layers, layer{Name: map[string]string{"type": "project"}, Config: read(text)})
	}
	layers = append(layers, layer{Name: map[string]string{"type": "sessionFlags"},
		Config: read("[shell_environment_policy]\ninherit = \"none\"")})
	slices.Reverse(layers)
	raw, err := json.Marshal(map[string]any{"id": 2, "result": map[string]any{"config": map[string]any{}, "layers": layers}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// codexPolicyText is policy as a configuration holding it, one naming another
// table as written.
func codexPolicyText(policy string) string {
	if policy == "" || strings.HasPrefix(policy, "model") {
		return policy
	}
	return "[shell_environment_policy]\n" + policy + "\n"
}

// THE SHELL POLICY A PERSON'S SESSION SETTLES ON HOLDS IN A RUN, whichever
// layer says it: the commands its model runs start with what each case writes
// out, whether or not the box sets a log filter, and never with the filter the
// run's server logs by. Nothing on the command line names the policy.
//
// Mutations, each red: pass `inherit` or `exclude` on the command line; always
// write one form; read no layer but the home's; take none of the patterns an
// `exclude` replaces; hand back a name the policy hides or sets; write over an
// entry somebody wrote for one; keep a disabled layer.
func TestTheShellPolicyOfEveryLayerHoldsInACodexRun(t *testing.T) {
	t.Parallel()
	const all = "AWS_KEY=k HOME=/h LOG_FORMAT=pretty PATH=/bin RUST_LOG=debug SEAT_TOKEN=t"
	without := func(names ...string) string {
		return strings.Join(slices.DeleteFunc(strings.Fields(all), func(kv string) bool {
			name, _, _ := strings.Cut(kv, "=")
			return slices.Contains(names, name)
		}), " ")
	}
	for name, tc := range map[string]struct {
		below []string
		home  string
		above []string
		want  string
	}{
		"none":                         {want: all},
		"another table alone":          {home: "model = \"gpt-test\"\n", want: all},
		"inherit core":                 {home: `inherit = "core"`, want: "HOME=/h PATH=/bin"},
		"inherit none, a set":          {home: "inherit = \"none\"\nset = { X = \"1\" }", want: "X=1"},
		"an exclude":                   {home: `exclude = ["AWS_*"]`, want: without("AWS_KEY")},
		"an empty exclude":             {home: `exclude = []`, want: all},
		"an exclude of the filter":     {home: `exclude = ["rust_lo?"]`, want: without("RUST_LOG")},
		"an include_only without it":   {home: `include_only = ["PATH"]`, want: "PATH=/bin"},
		"an include_only with it":      {home: `include_only = ["PATH", "RUST_*"]`, want: "PATH=/bin RUST_LOG=debug"},
		"a set of the filter":          {home: `set = { RUST_LOG = "warn" }`, want: strings.Replace(all, "debug", "warn", 1)},
		"a set of what it excludes":    {home: "exclude = [\"RUST_LOG\"]\nset = { RUST_LOG = \"warn\" }", want: strings.Replace(all, "debug", "warn", 1)},
		"filters":                      {home: `filters = { "AWS_*" = "exclude" }`, want: without("AWS_KEY")},
		"filters excluding the filter": {home: `filters = { rust_log = "exclude" }`, want: without("RUST_LOG")},
		"filters including the filter": {home: `filters = { rust_log = "include", PATH = "include" }`, want: "PATH=/bin RUST_LOG=debug"},
		"filters including PATH alone": {home: `filters = { PATH = "include" }`, want: "PATH=/bin"},
		"filters naming it twice":      {home: `filters = { RUST_LOG = "exclude", "rust_lo?" = "exclude" }`, want: without("RUST_LOG")},
		"a bracket, no class to Codex": {home: `exclude = ["RUST_LO[G]"]`, want: all},
		"all said aloud":               {home: "inherit = \"all\"\nexclude = [\"LOG_*\"]", want: without("LOG_FORMAT")},
		"Codex's own exclusions":       {home: `ignore_default_excludes = false`, want: without("AWS_KEY", "SEAT_TOKEN")},

		"a machine's include_only":           {below: []string{`include_only = ["PATH", "HOME"]`}, want: "HOME=/h PATH=/bin"},
		"one under a home that inherits all": {below: []string{`include_only = ["PATH"]`}, home: `inherit = "all"`, want: "PATH=/bin"},
		"one under a home that sets":         {below: []string{`include_only = ["PATH"]`}, home: `set = { X = "1" }`, want: "PATH=/bin"},
		"one under a home's filters":         {below: []string{`include_only = ["PATH"]`}, home: `filters = { "AWS_*" = "exclude" }`, want: without("AWS_KEY")},
		"a machine's exclude":                {below: []string{`exclude = ["*TOKEN*", "*KEY*"]`}, want: without("AWS_KEY", "SEAT_TOKEN")},
		"one under a home's include_only":    {below: []string{`exclude = ["*TOKEN*"]`}, home: `include_only = ["PATH", "*TOKEN*"]`, want: "PATH=/bin"},
		"one of the filter":                  {below: []string{`exclude = ["RUST_LOG"]`}, want: without("RUST_LOG")},
		"a machine's filters":                {below: []string{`filters = { "*TOKEN*" = "exclude" }`}, want: without("SEAT_TOKEN")},
		"some including the filter":          {below: []string{`filters = { rust_log = "include", PATH = "include" }`}, want: "PATH=/bin RUST_LOG=debug"},
		"some under a home's exclude":        {below: []string{`filters = { "*TOKEN*" = "exclude" }`}, home: `exclude = ["AWS_*"]`, want: without("AWS_KEY")},
		"a machine's inherit":                {below: []string{`inherit = "core"`}, want: "HOME=/h PATH=/bin"},
		"a machine's set of the filter":      {below: []string{`set = { RUST_LOG = "warn" }`}, want: strings.Replace(all, "debug", "warn", 1)},

		"a repository's filter of the format": {above: []string{`filters = { log_format = "exclude" }`}, want: without("LOG_FORMAT")},
		"a repository's inherit":              {above: []string{`inherit = "none"`}, want: ""},
	} {
		var below, above []string
		for _, policy := range tc.below {
			below = append(below, codexPolicyText(policy))
		}
		for _, policy := range tc.above {
			above = append(above, codexPolicyText(policy))
		}
		home := codexPolicyText(tc.home)
		layers := codexConfigAnswer(codexAnswerOf(t, below, home, above)).layers()
		config, err := codexConfigOver(home, codexConfigTOML(nil, ""), layers, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, own := range []map[string]string{{}, {"RUST_LOG": "debug", "LOG_FORMAT": "pretty"}} {
			server := map[string]string{"PATH": "/bin", "HOME": "/h", "AWS_KEY": "k", "SEAT_TOKEN": "t",
				"RUST_LOG": "error,codex_core=warn", "LOG_FORMAT": "json"}
			flags := ""
			for _, n := range codexLogHandedBack(layers.commandPolicy(home)) {
				if v, ok := own[n]; ok {
					flags += "shell_environment_policy.set." + n + " = \"" + v + "\"\n"
				}
			}
			var got []string
			for n, v := range codexModelMerged(t, append(append(slices.Clone(below), config), append(slices.Clone(above), flags)...)...).env(server) {
				got = append(got, n+"="+v)
			}
			slices.Sort(got)
			want := strings.Fields(tc.want)
			if len(own) == 0 {
				want = slices.DeleteFunc(want, func(kv string) bool { return kv == "RUST_LOG=debug" || kv == "LOG_FORMAT=pretty" })
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, a box setting %v: the model's commands start with %q, want %q\n%s", name, own, got, want, config)
			}
		}
	}
	if argv := strings.Join(codexPosture(sandbox.RunRequest{}), " "); strings.Contains(argv, codexShellPolicyKey) {
		t.Errorf("the command line, above the home, sets a shell policy: %s", argv)
	}
}

// WHERE NOBODY READ THE LAYERS THE RUN'S EXCLUSIONS ARE AN ARRAY, and the
// policy below the home holds, as do the filters known where another layer
// was not read.
//
// Mutations, each red: always write one form; leave the filters known out.
func TestARunOfUnreadLayersWritesItsExclusionsAsAnArray(t *testing.T) {
	t.Parallel()
	config, err := codexConfigOver("", codexConfigTOML(nil, ""), codexLayers{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := codexModelMerged(t, codexPolicyText(`include_only = ["PATH"]`), config)
	if got := p.env(map[string]string{"PATH": "/bin", "SEAT_TOKEN": "t", "RUST_LOG": "error"}); len(got) != 1 || got["PATH"] == "" {
		t.Errorf("the model's commands start with %v, want PATH alone\n%s", got, config)
	}
	for policy, want := range map[string]string{
		`filters = { "*TOKEN*" = "exclude" }`:                     "OTHER PATH",
		`filters = { "*TOKEN*" = "exclude", "path" = "include" }`: "PATH",
	} {
		below := codexPolicyText(policy)
		layers := codexConfigAnswer(codexAnswerOf(t, []string{below}, "", nil)).layers()
		layers.read = false
		if config, err = codexConfigOver("", codexConfigTOML(nil, ""), layers, nil); err != nil {
			t.Fatal(err)
		}
		got := codexModelMerged(t, below, config).env(map[string]string{"PATH": "/bin", "SEAT_TOKEN": "t", "OTHER": "o"})
		if names := strings.Join(slices.Sorted(maps.Keys(got)), " "); names != want {
			t.Errorf("under a machine's %s the commands start with %s, want %s\n%s", policy, names, want, config)
		}
	}
}

// A PATTERN MATCHES AS CODEX MATCHES IT, each answer written out.
//
// Mutation: read a bracket or a dot as a regular expression does, or mind case.
func TestACodexEnvironmentPatternMatchesAsCodexReadsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern string
		want    bool
	}{
		{"RUST_LOG", true}, {"rust_lo?", true}, {"*", true}, {"RUST_*", true}, {"*_LOG", true}, {"R*G", true},
		{"RUST_LO[G]", false}, {"RUST.LOG", false}, {"RUST_LO", false}, {"RUST_LOG?", false}, {"UST_LOG", false}, {"", false},
	} {
		if got := codexEnvPatternMatches(tc.pattern, "RUST_LOG"); got != tc.want {
			t.Errorf("%q matches RUST_LOG: %t, want %t", tc.pattern, got, tc.want)
		}
	}
}

// A SETTING CODEX WOULD REFUSE IS LEFT FOR IT TO REFUSE, and one the run's own
// would be written over refuses the launch, naming the key and what it holds
// in plain words.
//
// Mutation: write the run's over any of them, or name a Go type.
func TestAHomeSettingOfAnotherShapeIsNotWrittenOver(t *testing.T) {
	t.Parallel()
	layers := codexLayers{read: true}
	for _, home := range []string{"exclude = \"AWS_*\"", "filters = [\"AWS_*\"]"} {
		config, err := codexConfigOver(codexPolicyText(home), codexConfigTOML(nil, ""), layers, nil)
		if err != nil || !strings.Contains(config, home) || strings.Contains(config, "RUST_LOG") {
			t.Errorf("%s became %v\n%s", home, err, config)
		}
	}
	for home, says := range map[string]string{
		"shell_environment_policy = \"all\"":  "holds shell_environment_policy as text, not a table",
		"shell_environment_policy = [\"A\"]":  "holds shell_environment_policy as a list, not a table",
		"mcp_servers = true":                  "holds mcp_servers as true or false, not a table",
		"developer_instructions = 7":          "holds developer_instructions as a number, not text",
		"[developer_instructions]\nx = \"y\"": "holds developer_instructions as a table, not text",
	} {
		_, err := codexConfigOver(home+"\n", codexConfigTOML(map[string]sandbox.MCPServer{"s": {Command: "x"}}, "Be brief."), layers, nil)
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s answered %v, want it to say %q", home, err, says)
		}
	}
}

// CREWLET'S PREFERENCE YIELDS TO ANYBODY'S ANSWER: no analytics where nobody
// says, and a person's own setting, or one of a layer below the home's, as they
// wrote it, their other keys of the table beside it.
//
// Mutations, each red: set it on the command line; write over the home's; look
// at no layer below; drop a key beside it.
func TestAPersonsAnalyticsSettingHolds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ below, home, want string }{
		"nobody says":            {want: "enabled = false"},
		"the home turns it on":   {home: "[analytics]\nenabled = true\n", want: "enabled = true"},
		"the home says the rest": {home: "[analytics]\nother = 1\n", want: "enabled = false other = 1"},
		"the machine says":       {below: "[analytics]\nenabled = true\n", want: ""},
	} {
		layers := codexConfigAnswer(codexAnswerOf(t, []string{tc.below}, tc.home, nil)).layers()
		config, err := codexConfigOver(tc.home, codexConfigTOML(nil, ""), layers, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var loaded struct {
			Analytics map[string]any `toml:"analytics"`
		}
		if _, err = toml.Decode(config, &loaded); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var b strings.Builder
		if err = toml.NewEncoder(&b).Encode(loaded.Analytics); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(strings.Fields(b.String()), " "); got != tc.want {
			t.Errorf("%s: the run's copy says %q of analytics, want %q", name, got, tc.want)
		}
	}
	if argv := strings.Join(codexPosture(sandbox.RunRequest{}), " "); strings.Contains(argv, codexAnalyticsKey) {
		t.Errorf("the command line, above the home, sets analytics: %s", argv)
	}
}

// CREWLET TURNS CODEX'S MEMORY ON WHERE NOBODY ANSWERS, and a person's own
// answer holds, the home's or a layer's below it, by the feature's name or its
// old one; which format it is kept in is said nowhere, Codex's own choice. Where
// a layer could not be read, it may answer, so nothing is turned on.
//
// Mutations, each red: write over the home's; look at no layer below; turn it on
// where the layers were not read; choose the format.
func TestAPersonsMemorySettingHolds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		below, home string
		off         bool
		want        string
	}{
		"nobody says":           {want: "[features] memories = true"},
		"the home turns it off": {home: "[features]\nmemories = false\n", want: "[features] memories = false"},
		"the home, by its old name": {home: "[features]\nmemory_tool = false\n",
			want: "[features] memories = true memory_tool = false"},
		"the home says the rest": {home: "[features]\nother = true\n", want: "[features] memories = true other = true"},
		"the home chooses the format": {home: "[memories]\nversion = \"v1\"\n",
			want: "[features] memories = true [memories] version = \"v1\""},
		"the machine says":          {below: "[features]\nmemories = false\n", want: ""},
		"a layer nobody could read": {off: true, want: ""},
	} {
		layers := codexConfigAnswer(codexAnswerOf(t, []string{tc.below}, tc.home, nil)).layers()
		layers.remembers = !tc.off
		config, err := codexConfigOver(tc.home, codexConfigTOML(nil, ""), layers, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var loaded struct {
			Features map[string]any `toml:"features,omitempty"`
			Memories map[string]any `toml:"memories,omitempty"`
		}
		if _, err = toml.Decode(config, &loaded); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var b strings.Builder
		if err = toml.NewEncoder(&b).Encode(loaded); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(strings.Fields(b.String()), " "); got != tc.want {
			t.Errorf("%s: the run's copy says %q of the memory, want %q", name, got, tc.want)
		}
	}
}

// ONLY A MEMORY A TAKE CAN READ IS TURNED ON: not in a home whose ~/.codex
// really lies outside the box's, which may be a person's own and another run's,
// nor where a layer that may answer could not be read.
//
// Mutations, each red: ask neither; turn it on where the home cannot be told.
func TestCodexsMemoryIsTurnedOnOnlyWhereItIsTheSeats(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ read, linked, want bool }{
		"the box's own home": {read: true, want: true},
		"a layer unread":     {},
		"a home linked away": {read: true, linked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			if tc.linked {
				if err := os.RemoveAll(paths.CodexHome()); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), paths.CodexHome()); err != nil {
					t.Fatal(err)
				}
			}
			got, err := codexRemembers(t.Context(), box, paths, codexLayers{read: tc.read})
			if err != nil || got != tc.want {
				t.Errorf("the memory is turned on: %t (%v), want %t", got, err, tc.want)
			}
		})
	}
}
