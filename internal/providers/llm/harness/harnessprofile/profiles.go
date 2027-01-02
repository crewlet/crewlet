package harnessprofile

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/words"
)

//go:embed profiles.yaml
var profilesYAML []byte

// builtins is the parsed profile table, decoded once.
//
// sync.OnceValue rather than an init() so a malformed table fails at the
// first Load with a message naming the file, instead of during package
// initialisation where the panic has no caller to blame.
var builtins = sync.OnceValue(func() map[string]Profile {
	table, err := decodeTable(profilesYAML)
	if err != nil {
		// The file is embedded from this repository, so a decode failure
		// is a build that shipped a broken table — there is no operator
		// input to blame and no correct behaviour to fall back to.
		panic(fmt.Sprintf("harnessprofile: profiles.yaml: %v", err))
	}
	return table
})

// builtinEntry is one profile as profiles.yaml writes it: the profile, and
// its runner's facts.
type builtinEntry struct {
	Profile `yaml:",inline"`
	// Executor is the harness's runner facts, read apart from the profile
	// ([ExecutorRunners]) and never merged with it: held raw here, so its one
	// reader, [decodeExecutors], names the profile and the field of a fault.
	Executor yaml.Node `yaml:"executor,omitempty"`
}

// decodeTable decodes a profile table.
func decodeTable(raw []byte) (map[string]Profile, error) {
	var entries map[string]builtinEntry
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&entries); err != nil {
		return nil, fmt.Errorf("does not decode: %w", err)
	}
	table := make(map[string]Profile, len(entries))
	for name, entry := range entries {
		// The table keeps each template ([Profile.DenyReasons]), so an
		// override of a reason reaches the command; every copy handed out is
		// filled ([Builtin], [Load]), and a key a template names is checked here.
		filled := entry.Profile.Clone()
		if err := filled.fillRefusals(); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		table[name] = entry.Profile
	}
	return table, nil
}

// BuiltinNames lists the profiles this build ships, sorted.
func BuiltinNames() []string {
	table := builtins()
	names := slices.Sorted(maps.Keys(table))
	return names
}

// HelperEligible lists the built-in profiles a helper (Ask Crewlet, the Advisor,
// a check of email) can run on, sorted: those whose web-denied run is left with no
// tool of its own by construction ([Profile.ToolsOffProblem]). Derived from the
// table, as [WebDeniable] is, of which it is a subset.
func HelperEligible() []string {
	var out []string
	for _, name := range WebDeniable() {
		p, err := Load(name, map[string]any{"web_tools": string(WebToolsDenied)})
		if err == nil && p.ToolsOffProblem(nil) == "" {
			out = append(out, name)
		}
	}
	return out
}

// WebDeniable lists the built-in profiles that can run with their web tools
// off ([Profile.CanDenyWeb]), sorted: the harnesses an entry may point the
// Dashboard Assistant at. Derived from the table, so a profile that gains a
// measured web_denial is named everywhere this list is printed.
func WebDeniable() []string {
	var out []string
	for _, name := range BuiltinNames() {
		if p := builtins()[name]; p.CanDenyWeb() {
			out = append(out, name)
		}
	}
	return out
}

// Builtin returns a copy of one built-in profile.
//
// A copy because callers merge overrides into it, and a shared map value
// would let one provider's `overrides` rewrite the table every later
// provider reads.
func Builtin(name string) (Profile, bool) {
	p, ok := builtins()[name]
	if !ok {
		return Profile{}, false
	}
	out := p.Clone()
	if err := out.fillRefusals(); err != nil {
		panic(fmt.Sprintf("harnessprofile: profiles.yaml: %s: %v", name, err)) // checked at decode
	}
	return out, true
}

// Clone deep-copies a profile. Every slice and map is copied because
// overrides replace them in place.
func (p Profile) Clone() Profile {
	out := p
	out.VersionArgs = slices.Clone(p.VersionArgs)
	out.PrepareArgs = slices.Clone(p.PrepareArgs)
	out.ProviderNamesArgs = slices.Clone(p.ProviderNamesArgs)
	out.ProviderArgs = slices.Clone(p.ProviderArgs)
	out.CompleteArgs = slices.Clone(p.CompleteArgs)
	out.ModelArgs = slices.Clone(p.ModelArgs)
	out.KeyArgs = slices.Clone(p.KeyArgs)
	out.SubscriptionArgs = slices.Clone(p.SubscriptionArgs)
	out.Effort = p.Effort.clone()
	out.SystemPrompt = p.SystemPrompt.clone()
	out.AppendSystemPrompt = p.AppendSystemPrompt.clone()
	out.PromptArgs = slices.Clone(p.PromptArgs)
	out.UsageFileArgs = slices.Clone(p.UsageFileArgs)
	out.SessionArgs = slices.Clone(p.SessionArgs)
	out.UsageArgs = slices.Clone(p.UsageArgs)
	out.LoginArgs = slices.Clone(p.LoginArgs)
	out.CaptureTokenArgs = slices.Clone(p.CaptureTokenArgs)
	out.StatusArgs = slices.Clone(p.StatusArgs)
	out.LogoutArgs = slices.Clone(p.LogoutArgs)
	out.LogoutFailureMarkers = slices.Clone(p.LogoutFailureMarkers)
	out.PassthroughEnv = slices.Clone(p.PassthroughEnv)
	out.CredentialPaths = slices.Clone(p.CredentialPaths)
	out.VolatilePaths = slices.Clone(p.VolatilePaths)
	out.AncestorFiles = slices.Clone(p.AncestorFiles)
	out.HostCredentialPaths = slices.Clone(p.HostCredentialPaths)
	out.TextPaths = clonePaths(p.TextPaths)
	out.ErrorPaths = clonePaths(p.ErrorPaths)
	if p.ErrorMatch != nil {
		out.ErrorMatch = make([]ErrorMatch, len(p.ErrorMatch))
		for i, m := range p.ErrorMatch {
			out.ErrorMatch[i] = ErrorMatch{Match: cloneMatches(m.Match), Says: m.Says, Unasked: m.Unasked}
		}
	}
	out.Usage = UsagePaths{
		Input:      clonePaths(p.Usage.Input),
		Output:     clonePaths(p.Usage.Output),
		CacheRead:  clonePaths(p.Usage.CacheRead),
		CacheWrite: clonePaths(p.Usage.CacheWrite),
		Reasoning:  clonePaths(p.Usage.Reasoning),

		InputIncludesCache: p.Usage.InputIncludesCache,
	}
	out.EventTypePath = slices.Clone(p.EventTypePath)
	out.TextEvents = slices.Clone(p.TextEvents)
	if p.LimitEvents != nil {
		out.LimitEvents = make([]LimitEvent, len(p.LimitEvents))
		for i, e := range p.LimitEvents {
			out.LimitEvents[i] = LimitEvent{Match: cloneMatches(e.Match),
				SaidPath: slices.Clone(e.SaidPath), Reset: e.Reset, In: e.In}
		}
	}
	out.LimitMarkers = slices.Clone(p.LimitMarkers)
	if p.LimitLog != nil {
		out.LimitLog = &LimitLog{Args: slices.Clone(p.LimitLog.Args), Refusal: p.LimitLog.Refusal}
	}
	out.AuthMarkers = slices.Clone(p.AuthMarkers)
	out.MarkerEvents = slices.Clone(p.MarkerEvents)
	out.MarkerPath = slices.Clone(p.MarkerPath)
	out.SeedFiles = slices.Clone(p.SeedFiles)
	out.DenyReasons = cloneMap(p.DenyReasons)
	out.KeySeedFiles = slices.Clone(p.KeySeedFiles)
	out.ConfigEnv = cloneMap(p.ConfigEnv)
	out.WorkConfigEnv = cloneMap(p.WorkConfigEnv)
	out.IsolationEnv = cloneMap(p.IsolationEnv)
	out.Env = cloneMap(p.Env)
	out.SubscriptionEnv = cloneMap(p.SubscriptionEnv)
	if p.LoginKeys != nil {
		out.LoginKeys = make(map[string][]string, len(p.LoginKeys))
		for name, keys := range p.LoginKeys {
			out.LoginKeys[name] = slices.Clone(keys)
		}
	}
	out.CommentLines = slices.Clone(p.CommentLines)
	if p.RefreshKeys != nil {
		out.RefreshKeys = make(map[string][]string, len(p.RefreshKeys))
		for name, keys := range p.RefreshKeys {
			out.RefreshKeys[name] = slices.Clone(keys)
		}
	}
	if p.TokenKeys != nil {
		out.TokenKeys = make(map[string][]string, len(p.TokenKeys))
		for name, keys := range p.TokenKeys {
			out.TokenKeys[name] = slices.Clone(keys)
		}
	}
	out.AddressFiles = slices.Clone(p.AddressFiles)
	for i := range out.AddressFiles {
		f := &out.AddressFiles[i]
		f.KeyCommand, f.KeyVariable, f.ByHost = slices.Clone(f.KeyCommand), slices.Clone(f.KeyVariable), slices.Clone(f.ByHost)
		f.Parts = slices.Clone(f.Parts)
		for k := range f.Parts {
			f.Parts[k].Address = slices.Clone(f.Parts[k].Address)
			f.Parts[k].Key = slices.Clone(f.Parts[k].Key)
			f.Parts[k].WriteAddress = slices.Clone(f.Parts[k].WriteAddress)
			f.Parts[k].KeyNeedsAddress = slices.Clone(f.Parts[k].KeyNeedsAddress)
			f.Parts[k].KeyNeverAlone = slices.Clone(f.Parts[k].KeyNeverAlone)
			f.Parts[k].ChainNeedsAddress = slices.Clone(f.Parts[k].ChainNeedsAddress)
			f.Parts[k].ChainNeverAlone = slices.Clone(f.Parts[k].ChainNeverAlone)
			f.Parts[k].KeyUnsure = slices.Clone(f.Parts[k].KeyUnsure)
			f.Parts[k].WithAddress = slices.Clone(f.Parts[k].WithAddress)
			f.Parts[k].ProviderKey = slices.Clone(f.Parts[k].ProviderKey)
			f.Parts[k].KeySignsSince = maps.Clone(f.Parts[k].KeySignsSince)
		}
	}
	if p.IdentityKeys != nil {
		out.IdentityKeys = make(map[string][]string, len(p.IdentityKeys))
		for name, keys := range p.IdentityKeys {
			out.IdentityKeys[name] = slices.Clone(keys)
		}
	}
	if p.StdinLogin != nil {
		login := *p.StdinLogin
		login.Args = slices.Clone(p.StdinLogin.Args)
		out.StdinLogin = &login
	}
	if p.WebDenial != nil {
		// slices.Clone keeps a nil list nil, and nil is meaningful here:
		// an unset field leaves its profile field alone.
		out.WebDenial = &WebDenial{
			CompleteArgs: slices.Clone(p.WebDenial.CompleteArgs),
			SeedFiles:    slices.Clone(p.WebDenial.SeedFiles),
		}
		out.WebDenial.SystemPrompt = p.WebDenial.SystemPrompt.clonePtr()
		out.WebDenial.AppendSystemPrompt = p.WebDenial.AppendSystemPrompt.clonePtr()
		if dm := p.WebDenial.MCP; dm != nil {
			out.WebDenial.MCP = &WebDenialMCP{CompleteArgs: slices.Clone(dm.CompleteArgs),
				Seed: slices.Clone(dm.Seed)}
		}
	}
	if p.WebSearch != nil {
		search := *p.WebSearch
		search.CompleteArgs = slices.Clone(search.CompleteArgs)
		search.Args = make([][]string, len(p.WebSearch.Args))
		for i, run := range p.WebSearch.Args {
			search.Args[i] = slices.Clone(run)
		}
		search.Refuses = slices.Clone(search.Refuses)
		out.WebSearch = &search
	}
	if p.ImageInput != nil {
		image := *p.ImageInput
		image.Args = slices.Clone(image.Args)
		out.ImageInput = &image
	}
	out.HostTools = p.HostTools.clone()
	out.HostSettings = p.HostSettings.clone()
	if p.ToolsOff != nil {
		off := *p.ToolsOff
		off.Args, off.TextArgs = cloneRuns(off.Args), cloneRuns(off.TextArgs)
		off.Refuses, off.RefusesEnv = slices.Clone(off.Refuses), slices.Clone(off.RefusesEnv)
		off.Policy = off.Policy.clone()
		out.ToolsOff = &off
	}
	out.Boxed = p.Boxed.clone()
	if p.HomeDaemon != nil {
		out.HomeDaemon = &HomeDaemon{PIDFile: p.HomeDaemon.PIDFile,
			StopArgs: slices.Clone(p.HomeDaemon.StopArgs)}
	}
	if p.CredentialStore != nil {
		out.CredentialStore = &CredentialStore{
			ExportArgs: slices.Clone(p.CredentialStore.ExportArgs),
			ImportArgs: slices.Clone(p.CredentialStore.ImportArgs),
		}
	}
	out.MCP = p.MCP.clone()
	out.Requests = p.Requests.clone()
	out.Cap = p.Cap.clone()
	out.FailureMarkers = slices.Clone(p.FailureMarkers)
	out.PlanRead = p.PlanRead.clone()
	p.cloneSignIn(&out)
	return out
}

func clonePaths(in []Path) []Path {
	if in == nil {
		return nil
	}
	out := make([]Path, len(in))
	for i, p := range in {
		out[i] = slices.Clone(p)
	}
	return out
}

// cloneRuns deep-copies argument runs; nil stays nil.
func cloneRuns(in [][]string) [][]string {
	out := slices.Clone(in)
	for i, run := range out {
		out[i] = slices.Clone(run)
	}
	return out
}

func cloneMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ErrOverrides marks an `overrides` map that does not decode into a
// profile — a key no profile field has, or a value of the wrong shape — as
// opposed to a merged profile that decodes and breaks a rule. Config reports
// the two under different kinds, so an editor can be pointed at the typo.
var ErrOverrides = errors.New("overrides does not decode into a profile")

// Load resolves the profile for one provider entry: the built-in table
// entry for name, with overrides merged in, validated.
//
// The merge round-trips through YAML, so an override typo is a VALIDATION
// failure at `crewlet validate` instead of a field ignored until a first turn:
// the re-decode uses KnownFields, so `complete_arg` is an error naming itself.
// Validated as [Profile.Validate] does, and against the built-in: an override
// moving a relocation directory must move what the built-in keeps under it
// ([Profile.strandedBy]). The profile it returns is the one the HARNESS RUNS: a
// merged `web_tools: denied` comes back with its [WebDenial] applied.
//
// THE SAME QUESTION IS READ ONCE ([loadMemo]), and each caller gets a copy of its own.
func Load(name string, overrides map[string]any) (Profile, error) {
	return loads.load(name, overrides, read)
}

// read is [Load], reading each time.
func read(name string, overrides map[string]any) (Profile, error) {
	builtin, ok := Builtin(name)
	if !ok {
		return Profile{}, fmt.Errorf("harness: unknown agent %q (want %s)",
			name, words.Or(BuiltinNames()))
	}
	if _, set := overrides["executor"]; set {
		return Profile{}, fmt.Errorf("harness %q: %w", name, ErrExecutorOverride)
	}
	if len(overrides) == 0 {
		if err := builtin.Validate(name); err != nil {
			return Profile{}, err
		}
		return builtin, nil
	}
	merged, err := applyOverrides(builtins()[name].Clone(), overrides)
	if err != nil {
		return Profile{}, fmt.Errorf("harness %q: %w: %w", name, ErrOverrides, err)
	}
	bad := merged.webOverrideConflicts(overrides)
	if merged.EffectiveWebTools() == WebToolsDenied && merged.WebDenial != nil {
		// A RUN WITH TOOLS IS DENIED THE WEB TOO, or the entry is refused:
		// see [WebDenial]. Asked of the entry that denies, never of a
		// profile that only carries a denial, so an operator's own mcp
		// route on a seat that keeps its web is not refused for a stance
		// it does not take.
		if uncovered := merged.WebDenial.mcpUncovered(merged.MCP); len(uncovered) > 0 {
			bad = append(bad, "web_tools is denied, but web_denial leaves "+
				words.And(uncovered)+" in place, which a run with tools uses "+
				"instead of what the denial replaces, so the web would stay on where a seat "+
				"works: set web_denial.mcp to what that run uses with web denied")
		}
		merged = merged.withWebDenied()
	}
	if merged.EffectiveWebTools() == WebToolsSearch && merged.CanSearchWeb() {
		merged = merged.withWebSearch()
	}
	bad = append(bad, merged.problems()...)
	if err := profileError(name, append(bad, merged.strandedBy(&builtin)...)); err != nil {
		return Profile{}, err
	}
	return merged, nil
}

// webOverrideConflicts refuses an override the web denial would silently
// discard: a complete_args or seed_files written beside `web_tools: denied`
// when the profile's web_denial replaces that same field. Applied as written,
// the denial wins and the operator's edit never runs; applied the other way,
// the edit wins and the denial never runs. Neither is what was written, so
// the operator is told which field to edit instead. An entry that writes both
// has said what each run uses, a seat's and a helper's.
func (p *Profile) webOverrideConflicts(overrides map[string]any) []string {
	if p.EffectiveWebTools() != WebToolsDenied || p.WebDenial == nil {
		return nil
	}
	denial, _ := overrides["web_denial"].(map[string]any)
	discarded := func(field string) bool {
		_, set := overrides[field]
		_, both := denial[field]
		return set && !both
	}
	var bad []string
	if discarded("complete_args") && p.WebDenial.CompleteArgs != nil {
		bad = append(bad, "complete_args is overridden, but web_tools is denied and "+
			"web_denial.complete_args replaces it; override web_denial.complete_args instead")
	}
	if discarded("seed_files") && p.WebDenial.SeedFiles != nil {
		bad = append(bad, "seed_files is overridden, but web_tools is denied and "+
			"web_denial.seed_files replaces it; override web_denial.seed_files instead")
	}
	for _, c := range []struct {
		field    string
		replaced bool
	}{{"system_prompt", p.WebDenial.SystemPrompt != nil}, {"append_system_prompt", p.WebDenial.AppendSystemPrompt != nil}} {
		if discarded(c.field) && c.replaced {
			bad = append(bad, c.field+" is overridden, but web_tools is denied and web_denial."+c.field+
				" replaces it; override web_denial."+c.field+" instead")
		}
	}
	return bad
}

// applyOverrides merges an operator's override map into a profile.
//
// Maps merge key-wise so `env: {A: 1}` adds rather than replaces. EVERYTHING
// ELSE REPLACES WHOLESALE — in particular lists, because position matters in
// an argv and an element-wise merge of two command lines produces one neither
// side wrote. Documented in llm-backends.md, and pinned by
// TestOverridesReplaceListsWholesale.
func applyOverrides(base Profile, overrides map[string]any) (Profile, error) {
	raw, err := yaml.Marshal(base)
	if err != nil {
		return Profile{}, fmt.Errorf("encoding the built-in profile: %w", err)
	}
	var doc map[string]any
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return Profile{}, fmt.Errorf("re-reading the built-in profile: %w", err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	mergeInto(doc, overrides)

	out, err := yaml.Marshal(doc)
	if err != nil {
		return Profile{}, fmt.Errorf("encoding the merged profile: %w", err)
	}
	var merged Profile
	dec := yaml.NewDecoder(bytes.NewReader(out))
	dec.KnownFields(true)
	if err := dec.Decode(&merged); err != nil {
		return Profile{}, fmt.Errorf("%w — the fields are listed under "+
			"\"Profile fields\" in docs/concepts/llm-backends.md", err)
	}
	if err := merged.fillRefusals(); err != nil {
		return Profile{}, err
	}
	return merged, nil
}

// mergeInto merges src into dst, recursing only into maps.
func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		sub, isMap := v.(map[string]any)
		if !isMap {
			dst[k] = v
			continue
		}
		existing, ok := dst[k].(map[string]any)
		if !ok {
			dst[k] = v
			continue
		}
		mergeInto(existing, sub)
	}
}
