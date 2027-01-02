package harnessprofile

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// boxedBuiltin is a built-in profile's run in a closed box.
func boxedBuiltin(t *testing.T, name string) Profile {
	t.Helper()
	p, ok := Builtin(name)
	if !ok {
		t.Fatalf("no built-in profile %s", name)
	}
	boxed, ok := p.BoxedRun()
	if !ok {
		t.Fatalf("%s %s", name, p.BoxedProblem())
	}
	return boxed
}

// THE HARNESSES THAT ASK CREWLET RUNS ON HAVE A RUN IN A BOX, with the tools of the box
// and none that acts on its vendor's side; every other says that it has none.
//
// Mutation: allow the vendor's web search there, or leave one of the engine's own
// arguments out.
func TestARunInABoxHasTheBoxsToolsAlone(t *testing.T) {
	t.Parallel()
	for name, tools := range map[string][]string{
		"claude-code": {"--tools", "Bash,Read,Write,Edit"},
	} {
		p, _ := Builtin(name)
		boxed := boxedBuiltin(t, name)
		argv := slices.Concat(boxed.MCP.CompleteArgs, boxed.MCP.Args, boxed.MCP.AllowArgs)
		if at := slices.Index(argv, "--tools"); at < 0 || !slices.Equal(argv[at:at+2], tools) || slices.Contains(argv[at+1:], "--tools") {
			t.Errorf("%s runs with %q, want %q once", name, argv, tools)
		}
		if slices.Contains(argv, "--dangerously-skip-permissions") {
			t.Errorf("%s runs past its own permissions: %q", name, argv)
		}
		// What the harness is told of its session and of the engine's server is said
		// there too, or a run in a box is another harness's.
		for _, kept := range slices.Concat(p.MCP.CompleteArgs, p.MCP.Args) {
			if strings.HasPrefix(kept, "-") && !slices.Contains(argv, kept) {
				t.Errorf("%s runs without %s, which its other runs have", name, kept)
			}
		}
		if !boxed.Requests.ReadsAnswers() || p.Requests.ReadsAnswers() {
			t.Errorf("%s reads what its tools answered: in a box %v, elsewhere %v", name, boxed.Requests.ReadsAnswers(), p.Requests.ReadsAnswers())
		}
		if boxed.ToolsOffProblem(nil) == "" || boxed.LocalTools != "" || boxed.Boxed != nil {
			t.Errorf("%s in a box still says that it has no tools of its own", name)
		}
	}
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		if _, ok := p.BoxedRun(); ok != (p.Boxed != nil) || ok != (p.BoxedProblem() == "") {
			t.Errorf("%s: a run in a box %v, for the reason %q", name, ok, p.BoxedProblem())
		}
	}
	// What has two sides in Claude Code: its shell's background commands, which would
	// outlive the answer that they belong to.
	if claude := boxedBuiltin(t, "claude-code"); claude.Env["CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"] != "1" {
		t.Error("Claude Code's shell has background commands in a box")
	}
}

// changedClaude is Claude Code's profile as a case changes it.
func changedClaude(change func(*Profile)) *Profile {
	p, _ := Builtin("claude-code")
	p = p.Clone()
	change(&p)
	return &p
}

// A BOXED BLOCK IS HELD WHERE IT IS WRITTEN to what it says of itself.
//
// Mutation: drop one of the checks.
func TestABrokenBoxedBlockIsRefused(t *testing.T) {
	t.Parallel()
	for what, one := range map[string]struct {
		breaks func(*Profile)
		want   string
	}{
		"no argv":          {func(p *Profile) { p.Boxed.CompleteArgs = nil }, "boxed needs complete_args"},
		"nothing measured": {func(p *Profile) { p.Boxed.Note = " " }, "a note of how the run was measured"},
		"no proof":         {func(p *Profile) { p.Boxed.Args = nil }, "the args runs that they must carry"},
		"an empty proof":   {func(p *Profile) { p.Boxed.Args = [][]string{{}} }, "the args runs that they must carry"},
		"no answers":       {func(p *Profile) { p.Boxed.Answers = nil }, "boxed.answers reads what no tool answered"},
		"another tool": {func(p *Profile) {
			p.Boxed.CompleteArgs[slices.Index(p.Boxed.CompleteArgs, "Bash,Read,Write,Edit")] = "default"
		}, "boxed does not keep to its own args and refuses: the argv does not carry"},
		"a server of a file": {func(p *Profile) { p.Boxed.CompleteArgs = append(p.Boxed.CompleteArgs, "--mcp-config", "more.json") },
			"boxed does not keep to its own args and refuses: the argv carries --mcp-config"},
	} {
		if told := strings.Join(changedClaude(one.breaks).problems(), "\n"); !strings.Contains(told, one.want) {
			t.Errorf("%s: %q, want it refused for %q", what, told, one.want)
		}
	}
}

// A PROFILE THAT AN OPERATOR CHANGED STILL RUNS where it ran, and is not run in a box that
// cannot give it what it now has or that it would bring more tools into: the reason is for
// whoever asks for a box.
//
// Mutation: drop one of the reasons, or refuse the profile for it.
func TestAChangedProfileSaysWhyItHasNoBox(t *testing.T) {
	t.Parallel()
	for what, one := range map[string]struct {
		change func(*Profile)
		want   string
	}{
		"never measured": {func(p *Profile) { p.Boxed = nil }, "has no measured run"},
		"no tools":       {func(p *Profile) { p.MCP, p.Requests = nil, nil }, "has no mcp block or no requests"},
		"no record":      {func(p *Profile) { p.Requests = nil }, "has no mcp block or no requests"},
		"an account's report": {func(p *Profile) {
			p.SessionArgs, p.UsageArgs = []string{"--session-id", "{session}"}, []string{"usage", "{session}"}
		}, `needs more of the engine's machine than a closed box has of it: "usage_args"`},
		"another's tool allowed": {func(p *Profile) { p.MCP.AllowArgs = append(p.MCP.AllowArgs, "mcp__other__send") },
			"keep to the tools of the box: mcp.allow_args admits"},
		"images with a server": {func(p *Profile) { p.ImageInput.Args = append(p.ImageInput.Args, "--mcp-config", "servers.json") },
			"keep to the tools of the box, with images: the argv carries --mcp-config"},
		"calls without an id": {func(p *Profile) {
			for _, e := range p.Requests.Events {
				if e.Blocks != nil {
					for i := range e.Blocks.Each {
						if call := e.Blocks.Each[i].Call; call != nil {
							call.ID = nil
						}
					}
				}
			}
		}, "would not be whole in a closed box: requests reads what calls were answered but a call rule names no id"},
	} {
		p := changedClaude(one.change)
		if told := p.problems(); len(told) > 0 {
			t.Errorf("%s: the profile is refused: %q", what, told)
		}
		_, ok := p.BoxedRun()
		if told := p.BoxedProblem(); ok || !strings.Contains(told, one.want) {
			t.Errorf("%s: a run in a box %v, for the reason %q, want %q", what, ok, told, one.want)
		}
	}
	of := changedClaude(func(*Profile) {})
	of.MCP.Lifecycle, of.HomeDaemon, of.CredentialStore = LifecycleServe, &HomeDaemon{}, &CredentialStore{}
	of.UsageFileArgs, of.LimitLog = []string{"usage"}, &LimitLog{}
	if told := of.BoxedProblem(); !strings.HasSuffix(told, `"mcp.serve", "home_daemon", "credential_store", "usage_file_args" and "limit_log"`) {
		t.Errorf("a harness that needs its machine says %q", told)
	}
}

// A RUN IN A BOX CHANGES NOTHING OF ITS PROFILE, which every other run is made of. Held to
// the profile written out, since a copy may share what it should not.
//
// Mutation: leave one list of the block as it is in a copy.
func TestABoxedRunOwnsItsProfile(t *testing.T) {
	t.Parallel()
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		if p.Boxed == nil {
			continue
		}
		written := func() string {
			text, err := yaml.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			return string(text)
		}
		before := written()
		boxed := boxedBuiltin(t, name)
		boxed.Env["OF_THE_BOX"], boxed.MCP.CompleteArgs[0] = "1", "-of-the-box"
		boxed.Requests.Events[len(boxed.Requests.Events)-1].ID = Path{"of", "the", "box"}
		boxed.MCP.Args[0] = "-of-the-box"
		if written() != before {
			t.Errorf("%s: making its run in a box changed the profile", name)
		}
		copied := p.Clone()
		copied.Boxed.Args[0][0], copied.Boxed.CompleteArgs[0] = "changed", "changed"
		copied.Boxed.Answers[0].Match[0].Equals = "changed"
		if written() != before {
			t.Errorf("%s: a copy shares its boxed block", name)
		}
	}
}

// byRoute is a built-in profile; "by model" is OpenCode's, which is on the route that its
// model names, with routes made up for the cases here.
func byRoute(t *testing.T, name string) Profile {
	t.Helper()
	if name != "by model" {
		return mustBuiltin(t, name)
	}
	p, err := Load("opencode", map[string]any{"sign_in_routes": []any{
		map[string]any{"id": "maker", "signs": []any{"MAKER_API_KEY"}, "hosts": []any{"api.maker.example", "auth.maker.example"}},
		map[string]any{"id": "served", "address": []any{"SERVED_BASE_URL"}, "signs": []any{"SERVED_API_KEY"}},
		map[string]any{"id": "cloud", "signs": []any{"CLOUD_TOKEN"}, "may_sign": []any{"CLOUD_SKIP_AUTH"},
			"skip": "CLOUD_SKIP_AUTH", "hosts": []any{"models.cloud.example"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A MODEL'S CALLS GO WHERE ITS ROUTE SAYS: to the cloud that is switched on and no other
// route's, to its provider's where the model names it, and nowhere that is known for a
// provider without an address of its own.
//
// Mutation: take every route that needs no switch.
func TestAModelsHostsAreItsRoutes(t *testing.T) {
	t.Parallel()
	for what, one := range map[string]struct {
		harness, model string
		env            map[string]string
		want           []string
	}{
		"Anthropic's own":   {"claude-code", "opus", nil, []string{"api.anthropic.com", "platform.claude.com"}},
		"a cloud":           {"claude-code", "opus", map[string]string{"CLAUDE_CODE_USE_MANTLE": "1"}, []string{"bedrock-mantle.*.api.aws", "sts.amazonaws.com", "sts.*.amazonaws.com"}},
		"a gateway":         {"claude-code", "opus", map[string]string{"CLAUDE_CODE_USE_GATEWAY": "1"}, nil},
		"a resource's":      {"claude-code", "opus", map[string]string{"CLAUDE_CODE_USE_FOUNDRY": "1", "ANTHROPIC_FOUNDRY_RESOURCE": "mine"}, []string{"mine.services.ai.azure.com"}},
		"one of many":       {"by model", "maker/large", nil, []string{"api.maker.example", "auth.maker.example"}},
		"one at an address": {"by model", "served/large", nil, nil},
		"nobody's":          {"by model", "large", nil, nil},
	} {
		p := byRoute(t, one.harness)
		if got := p.ModelHosts(one.env, one.model); !slices.Equal(got, one.want) {
			t.Errorf("%s: %v, want %v", what, got, one.want)
		}
	}
	// Each of Claude Code's routes has one, but for the gateway that a company runs itself.
	claude := mustBuiltin(t, "claude-code")
	for _, r := range claude.SignInRoutes {
		if (len(r.Hosts) == 0) != (r.ID == "gateway") {
			t.Errorf("Claude Code's %s goes to %v", r.ID, r.Hosts)
		}
	}
}

// AN ENTRY ON A CLOUD WITH NOTHING TO SIGN IN BY SIGNS IN AS ITS MACHINE, which a box that
// reaches no metadata address cannot; on no cloud there is no such identity.
func TestAnEntrySignsInAsItsMachine(t *testing.T) {
	t.Parallel()
	for what, one := range map[string]struct {
		harness, model string
		env            map[string]string
		want           bool
	}{
		"no cloud":            {"claude-code", "", nil, false},
		"a cloud":             {"claude-code", "", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, true},
		"a cloud by its keys": {"claude-code", "", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_ACCESS_KEY_ID": "AKIAIOSFODNN7EXAMPLE"}, false},
		"unsigned":            {"claude-code", "", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "CLAUDE_CODE_SKIP_VERTEX_AUTH": "1"}, false},
		"a provider on one":   {"by model", "cloud/large", nil, true},
		"another provider":    {"by model", "maker/large", nil, false},
	} {
		p := byRoute(t, one.harness)
		if got := p.SignsAsMachine(one.env, one.model); got != one.want {
			t.Errorf("%s: %v", what, got)
		}
	}
}
