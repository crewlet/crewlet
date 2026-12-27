package config

import "slices"

// ownProviders is the provider whose models each vendor's own harness runs, where it
// runs one provider's: the ids it takes as its model argument.
var ownProviders = map[Harness]string{HarnessClaudeCode: "anthropic", HarnessCodex: "openai", HarnessGrok: "xai"}

// namingProviders is the harnesses that name their provider in the model, as
// `<provider>/<model>`.
var namingProviders = []Harness{HarnessOpenCode, HarnessPi}

// OwnProvider is the provider whose models n runs, or "" for a harness that runs no one
// provider's: its vendor's own names, or a provider the model or its sign-in picks.
func (n Harness) OwnProvider() string { return ownProviders[n] }

// NamesProvider reports whether an entry on n names its provider in its model, as
// `<provider>/<model>`.
func (n Harness) NamesProvider() bool { return slices.Contains(namingProviders, n) }
