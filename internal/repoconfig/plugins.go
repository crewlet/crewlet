package repoconfig

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// MaxPluginRoots is the most folders of plugins a trust covers beside its harness's
// [Roots], and MaxPluginRootBytes the most bytes their paths take together as JSON
// writes them: a trust's record names each, and has some two kilobytes for them within
// what the coordination store takes of one (coordtest's widest record holds both). A
// repository with more plugins keeps them in one folder, which then counts once.
const (
	MaxPluginRoots     = 16
	MaxPluginRootBytes = 1 << 10
)

// PluginRoots reports whether a checkout may hold folders of plugins of its own that h
// loads from where they lie, which its config names and a digest then covers beside
// [Roots]. Claude Code alone, for a marketplace that is a folder (measured on 2.1.358).
func (h Harness) PluginRoots() bool { return h == ClaudeCode }

// AllRoots is every root a digest of h's config covers in a checkout whose config names
// the folders plugins: [Roots] and then those, sorted, one below another left out, so no
// file lies under two. It refuses folders where h has none, a path that is no clean one
// below the checkout, and more than a trust's record names.
func AllRoots(h Harness, plugins ...string) ([]string, error) {
	fixed := Roots(h)
	if fixed == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownHarness, h)
	}
	if len(plugins) == 0 {
		return fixed, nil
	}
	if !h.PluginRoots() {
		return nil, fmt.Errorf("%w: %s loads no folder of plugins from a checkout, as %q", ErrManifest, h, plugins[0])
	}
	sorted := slices.Compact(slices.Sorted(slices.Values(plugins)))
	size := 0
	for _, p := range sorted {
		if err := cleanPath(p); err != nil {
			return nil, err
		}
		written, _ := json.Marshal(p) // a string always marshals
		size += len(written)
	}
	if len(sorted) > MaxPluginRoots || size > MaxPluginRootBytes {
		return nil, fmt.Errorf("%w: it names %d folders of plugins in %d bytes, past the %d in %d a trust covers: keep them "+
			"in one folder, which counts once", ErrTooLarge, len(sorted), size, MaxPluginRoots, MaxPluginRootBytes)
	}
	below := func(p string) bool {
		return slices.ContainsFunc(sorted, func(o string) bool { return strings.HasPrefix(p, o+"/") })
	}
	folders := slices.DeleteFunc(slices.Clone(sorted), func(p string) bool { return UnderRoots(fixed, p) || below(p) })
	return append(slices.DeleteFunc(slices.Clone(fixed), below), folders...), nil
}
