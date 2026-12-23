package executor

import (
	"encoding/json"
	"maps"
	"slices"
)

// codexLayers is what the layers Codex loads beside the box home's say of what
// the run's copy of the home's is written knowing: its shell policy
// ([codexShellPolicyOver]) and the settings Crewlet has a default for
// ([codexDefaults]). The guard reads them ([codexGuard]); the zero value is
// layers nobody read.
type codexLayers struct {
	// read is whether every layer was read: what is below may be known where the
	// organization's could not be.
	read bool
	// below is the layers under the home as Codex merges them, by key: the
	// machine's and the organization's.
	below map[string]any
	// above is the shell policies of the layers over the home, lowest first: a
	// trusted repository's and the machine's managed one, never the run's own
	// command line.
	above []map[string]any
	// remembers is whether Crewlet turns Codex's memory on where nobody answers
	// ([codexRemembers]).
	remembers bool
}

// shellPolicy is the policy of the layers under the home.
func (l codexLayers) shellPolicy() map[string]any {
	policy, _ := l.below[codexShellPolicyKey].(map[string]any)
	return policy
}

// commandPolicy is the policy the model's commands start under, but for the
// run's own entries: home's among every layer Codex loads.
func (l codexLayers) commandPolicy(home string) codexCommandPolicy {
	return codexCommandPolicyOf(codexShellPolicyMerged(append([]map[string]any{l.shellPolicy(),
		codexHomeShellPolicy(home)}, l.above...)...))
}

// layers is the [codexLayers] of a `config/read` answer, whose layers come
// highest first, the guard's own home standing where the box's does. Codex
// leaves its packaged defaults out of the answer.
func (r codexConfigRead) layers() codexLayers {
	if r.Result == nil {
		return codexLayers{}
	}
	loaded := r.Result.Layers
	home := slices.IndexFunc(loaded, func(l codexConfigLayer) bool { return l.Name.Type == "user" })
	if home < 0 {
		return codexLayers{}
	}
	table := func(raw json.RawMessage) map[string]any {
		var out map[string]any
		if json.Unmarshal(raw, &out) != nil {
			return nil
		}
		return out
	}
	var policies []map[string]any
	analytics, features := map[string]any{}, map[string]any{}
	out := codexLayers{read: true}
	for i, layer := range slices.Backward(loaded) {
		policy := table(layer.Config.ShellPolicy)
		switch {
		case layer.DisabledReason != "" || i == home || layer.Name.Type == "sessionFlags":
		case i > home:
			policies = append(policies, policy)
			maps.Copy(analytics, table(layer.Config.Analytics))
			for name, value := range layer.Config.Features {
				features[name] = value
			}
		case policy != nil:
			out.above = append(out.above, policy)
		}
	}
	out.below = map[string]any{codexShellPolicyKey: codexShellPolicyMerged(policies...), codexAnalyticsKey: analytics,
		codexFeaturesKey: features}
	return out
}

// codexOrganizationLayer is the kind Codex 0.171.0 gives a layer of the
// settings an organization manages for a login, which it ranks under the home's
// and over the machine's (measured).
const codexOrganizationLayer = "enterpriseManaged"

// withOrganization is r with the organization's layers of managed, the answer
// under the box's own home, where Codex ranks them, and what they settle
// settled. ONLY THOSE LAYERS: another run sharing the home may have its own
// configuration standing there.
func (r codexConfigRead) withOrganization(managed codexConfigRead) codexConfigRead {
	if r.Result == nil || managed.Result == nil {
		return r
	}
	home := slices.IndexFunc(r.Result.Layers, func(l codexConfigLayer) bool { return l.Name.Type == "user" })
	var theirs []codexConfigLayer
	for _, layer := range managed.Result.Layers {
		if layer.Name.Type == codexOrganizationLayer {
			theirs = append(theirs, layer)
		}
	}
	if home < 0 || len(theirs) == 0 {
		return r
	}
	result := *r.Result
	result.Layers = slices.Insert(slices.Clone(result.Layers), home+1, theirs...)
	// settle has set take what the organization says of a setting, where no
	// layer above says anything.
	settle := func(of func(codexSettled) json.RawMessage, set func(json.RawMessage)) {
		for _, layer := range result.Layers[:home+1+len(theirs)] {
			if v := of(layer.Config.codexSettled); layer.DisabledReason == "" && len(v) > 0 && string(v) != "null" {
				if layer.Name.Type == codexOrganizationLayer {
					set(v)
				}
				return
			}
		}
	}
	settle(func(c codexSettled) json.RawMessage { return c.DocLimit }, func(v json.RawMessage) { result.Config.DocLimit = v })
	var memories map[string]json.RawMessage
	if json.Unmarshal(result.Config.Memories, &memories) != nil || memories == nil { // another shape is Codex's to refuse
		memories = map[string]json.RawMessage{}
	}
	for _, key := range []string{codexMemoryVersionKey, codexMemoryDualKey} {
		settle(func(c codexSettled) json.RawMessage { return codexMemoryKey(c.Memories, key) },
			func(v json.RawMessage) {
				memories[key] = v
				result.Config.Memories, _ = json.Marshal(memories) // raw values Codex sent
			})
	}
	features := maps.Clone(result.Config.Features)
	if features == nil {
		features = map[string]json.RawMessage{}
	}
	for _, name := range codexHookFeatures {
		settle(func(c codexSettled) json.RawMessage { return c.Features[name] }, func(v json.RawMessage) { features[name] = v })
	}
	result.Config.Features = features
	r.Result = &result
	return r
}

// file is where a layer beside the home's is set, for a person to find it.
func (l codexConfigLayer) file() string {
	switch {
	case l.Name.DotCodexFolder != "":
		return l.Name.DotCodexFolder + "/config.toml"
	case l.Name.File != "":
		return l.Name.File
	case l.Name.Type == codexOrganizationLayer:
		return "the configuration the organization of the box's Codex login manages"
	}
	return "Codex's " + l.Name.Type + " configuration"
}
