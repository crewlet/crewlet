package executor

import (
	"encoding/json"
	"slices"
)

// codexLayers is what the layers Codex loads beside the box home's say of the
// two settings the run's copy of the home's is written knowing: its shell
// policy ([codexShellPolicyOver]) and the vendor's analytics
// ([codexDefaults]). The guard reads them ([codexGuard]); the zero value is
// layers nobody read.
type codexLayers struct {
	read bool
	// below is the layers under the home as Codex merges them, by key: the
	// machine's and the organization's.
	below map[string]any
	// above is the shell policies of the layers over the home, lowest first: a
	// trusted repository's and the machine's managed one, never the run's own
	// command line.
	above []map[string]any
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
	analytics := map[string]any{}
	out := codexLayers{read: true}
	for i, layer := range slices.Backward(loaded) {
		policy := table(layer.Config.ShellPolicy)
		switch {
		case layer.DisabledReason != "" || i == home || layer.Name.Type == "sessionFlags":
		case i > home:
			policies = append(policies, policy)
			for key, value := range table(layer.Config.Analytics) {
				analytics[key] = value
			}
		case policy != nil:
			out.above = append(out.above, policy)
		}
	}
	out.below = map[string]any{codexShellPolicyKey: codexShellPolicyMerged(policies...), codexAnalyticsKey: analytics}
	return out
}
