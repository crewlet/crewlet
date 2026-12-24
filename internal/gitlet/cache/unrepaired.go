package cache

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"time"
)

// DAMAGE THE CACHE DID NOT END IS SAID, NOT ONLY LOGGED. What a git process, a
// round or a scrub meets is repaired at once (rebuild.go, report.go); a repair
// that ended nothing is held off for up to RebuildBackoffCap, and asked again
// only by the next git that fails, though what stopped it (a store that was
// down, a full disk) may have ended minutes later. So an incarnation keeps why
// it stands damaged (incarnation.unrepaired), and [Cache.DamagedCopies] answers it
// to the code_copy_damaged alarm and to whoever has it repaired at once.

// Unrepaired is why a copy this node knows is damaged was not repaired: a
// closed set ([UnrepairedReasons], [Unrepaired.Valid]).
type Unrepaired string

const (
	// UnrepairedStoreUnread is an object store that could not be read for a
	// pack ([ErrStoreRead]).
	UnrepairedStoreUnread Unrepaired = "store_unread"
	// UnrepairedPackMissing is an object store that no longer holds a pack the
	// repository's rows name ([ErrPackMissing]).
	UnrepairedPackMissing Unrepaired = "pack_missing"
	// UnrepairedPackDamaged is a pack damaged in the object store as well
	// ([ErrPackMissing].Damaged, [ErrCorruptPack]).
	UnrepairedPackDamaged Unrepaired = "pack_damaged"
	// UnrepairedRebuilt is a copy built again whose damage that did not end.
	UnrepairedRebuilt Unrepaired = "rebuilt"
	// UnrepairedChecked is what a check found that was asked to repair nothing.
	UnrepairedChecked Unrepaired = "checked"
	// UnrepairedNoMemory is a node that gives its background work too little
	// memory for the check an asked repair begins with ([ErrNoMemory]).
	UnrepairedNoMemory Unrepaired = "no_memory"
	// UnrepairedFailed is a repair that failed for another reason, which the
	// node's log has.
	UnrepairedFailed Unrepaired = "failed"
)

// UnrepairedReasons is every [Unrepaired].
var UnrepairedReasons = []Unrepaired{UnrepairedStoreUnread, UnrepairedPackMissing, UnrepairedPackDamaged,
	UnrepairedRebuilt, UnrepairedChecked, UnrepairedNoMemory, UnrepairedFailed}

// Valid reports whether u is one of [UnrepairedReasons].
func (u Unrepaired) Valid() bool { return slices.Contains(UnrepairedReasons, u) }

// Said is u as a clause about the copy, for the alarm that names it.
func (u Unrepaired) Said() string {
	switch u {
	case UnrepairedStoreUnread:
		return "the object store could not be read"
	case UnrepairedPackMissing:
		return "the object store no longer holds a pack it needs"
	case UnrepairedPackDamaged:
		return "a pack it needs is damaged in the object store too"
	case UnrepairedRebuilt:
		return "building it again did not end it"
	case UnrepairedChecked:
		return "a check found it and was not asked to repair it"
	case UnrepairedNoMemory:
		return "this server has too little memory to check it"
	}
	return "its repair failed, and this server's log says why"
}

// unrepairedBy is why a repair that failed with err left its copy damaged.
func unrepairedBy(err error) Unrepaired {
	var missing *ErrPackMissing
	var corrupt *ErrCorruptPack
	switch {
	case errors.As(err, &missing) && !missing.Damaged:
		return UnrepairedPackMissing
	case missing != nil, errors.As(err, &corrupt):
		return UnrepairedPackDamaged
	case errors.Is(err, ErrStoreRead):
		return UnrepairedStoreUnread
	}
	return UnrepairedFailed
}

// unrepaired is why an incarnation stands damaged and when that was found, a
// time.Now() reading compared on the monotonic clock with repairWrite. The
// zero value is a copy nothing is known against.
type unrepaired struct {
	why   Unrepaired
	found time.Time
}

// leaveDamaged records that inc stands damaged, a repair of it having ended
// for why; e.mu is held. The last one tried is the one told, since it is what
// stops the repair now.
func leaveDamaged(inc *incarnation, why Unrepaired) {
	inc.unrepaired = unrepaired{why: why, found: time.Now()}
}

// uncheckable records a check of inc refused with err: where inc stands damaged
// and the node's memory refused it, the memory is what stops its repair now. Of
// a copy that is whole the memory says nothing.
func uncheckable(e *entry, inc *incarnation, err error) {
	if !errors.Is(err, ErrNoMemory) {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if standsDamaged(inc) != "" {
		leaveDamaged(inc, UnrepairedNoMemory)
	}
}

// standsDamaged is why inc stands damaged, "" where nothing this process knows
// says that it does; e.mu is held. What was found before the last repair
// written into inc may be of what that repair replaced, as a failure is
// (predates), and stands no longer: git's next failure in it, or the next
// check, says so again. A pack whose download to install it again failed
// stands until it is installed, whatever else was repaired meanwhile.
func standsDamaged(inc *incarnation) Unrepaired {
	if inc.unrepaired.why != "" && !predates(inc, inc.unrepaired.found) {
		return inc.unrepaired.why
	}
	if packs := slices.Sorted(maps.Keys(inc.repair.fetchFailed)); len(packs) > 0 {
		return unrepairedBy(inc.repair.fetchFailed[packs[0]].err)
	}
	return ""
}

// DamagedCopy is a copy this node holds, knows is damaged and has not repaired.
type DamagedCopy struct {
	// Repo is the repository's id, and Name its name as the copy last read it.
	Repo, Name string
	Why        Unrepaired
	// Repairing is a rebuild of it that is running, or queued behind the round
	// that is.
	Repairing bool
}

// DamagedCopies is every such copy, by name. It reads the entries alone, never
// the disk or a row, so an alarm may ask it at every evaluation.
func (c *Cache) DamagedCopies() []DamagedCopy {
	c.mu.Lock()
	entries := slices.Collect(maps.Values(c.entries))
	c.mu.Unlock()
	var out []DamagedCopy
	for _, e := range entries {
		if d, damaged := damagedCopy(e); damaged {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b DamagedCopy) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Repo, b.Repo))
	})
	return out
}

// DamagedCopy is this node's copy of repoID where it is one of
// [Cache.DamagedCopies], and false where it is not.
func (c *Cache) DamagedCopy(repoID string) (DamagedCopy, bool) {
	c.mu.Lock()
	e := c.entries[repoID]
	c.mu.Unlock()
	if e == nil {
		return DamagedCopy{}, false
	}
	return damagedCopy(e)
}

// damagedCopy is e's copy where it stands damaged, and false where it does not.
func damagedCopy(e *entry) (DamagedCopy, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	inc := e.current
	if e.dead || inc == nil {
		return DamagedCopy{}, false
	}
	why := standsDamaged(inc)
	if why == "" {
		return DamagedCopy{}, false
	}
	return DamagedCopy{Repo: e.id, Name: cmp.Or(inc.repo.Name, e.id), Why: why, Repairing: rebuilding(e, inc) != nil}, true
}
