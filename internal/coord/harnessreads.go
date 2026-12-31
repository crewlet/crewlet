package coord

import "slices"

// HarnessReads is which harness memory that waits a node can open: what its
// status record says of the keys on its ring and the records its build reads
// ([NodeStatusRecord.HarnessReads]). A NIL ONE IS A NODE NOT SAYING, an older
// build's or one that has not written its record yet, and may open anything.
type HarnessReads struct {
	// Version is the newest [HarnessPendingHead.V] the node's build reads.
	Version int
	// Keys is the id of every key on the node's ring, in order. IDS ALONE, as
	// every envelope states its own in the clear.
	Keys []string
}

// MaxHarnessReadsKeyBytes bounds the ids a node's row says, together, as JSON
// writes them: 273 keys of the fleet's own, each named by twelve digits, which
// are renewed every ninety days (internal/fleetkeys). A NODE PAST IT SAYS NOTHING
// rather than less: a key left out would read as one it lacks.
const MaxHarnessReadsKeyBytes = 4 << 10

// MayOpen reports whether the node may open h: false only where it says that it
// reads no record of h's version, or lacks a key h is sealed under.
func (r *HarnessReads) MayOpen(h HarnessPendingHead) bool {
	if r == nil {
		return true
	}
	return h.V <= r.Version && !slices.ContainsFunc(h.Keys, func(id string) bool { return !slices.Contains(r.Keys, id) })
}

// meta is r as the node's own row carries it, nil where it says nothing.
func (r *HarnessReads) meta() map[string]any {
	if r == nil || r.Version < 1 {
		return nil
	}
	size, keys := 0, make([]string, 0, len(r.Keys))
	for _, id := range r.Keys {
		size += jsonTextBytes(id) + len(`"",`)
		keys = append(keys, id)
	}
	if size > MaxHarnessReadsKeyBytes {
		return nil
	}
	slices.Sort(keys)
	return map[string]any{"version": r.Version, "keys": keys}
}

// harnessReadsFromMeta is what a row says, nil for one that says it in a shape
// this build does not read whole.
func harnessReadsFromMeta(v any) *HarnessReads {
	row, _ := v.(map[string]any)
	version := intFromMeta(row["version"])
	raw, ok := row["keys"].([]any)
	if version < 1 || !ok {
		return nil
	}
	r := &HarnessReads{Version: version, Keys: make([]string, 0, len(raw))}
	for _, k := range raw {
		id, ok := k.(string)
		if !ok || id == "" {
			return nil
		}
		r.Keys = append(r.Keys, id)
	}
	return r
}
