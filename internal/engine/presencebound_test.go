package engine_test

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE PRESENCE LEASE AT ITS WORST FITS ITS BOUND, THAT WORST CASE ROUNDED UP.
//
// The store bounds presence (coord.MaxLeaseMetaBytes) and a refused one drops
// the node from its peers' count, so the bound is derived: seat.PresenceMeta
// with every input at its limit (every role, the longest broker kind,
// placement.MaxLabels labels at the key and value limits in the admitted
// characters the store's encoder spells longest, the held count, the room, a
// Gitlet budget and every status count at MaxInt, placement.MaxFailed failed
// seats, placement.MaxLacksBytes of what it lacks, every way a node may stand, the longest
// postures, the widest timestamp, a build cut to coord.MaxBuildBytes, one alarm mark for each
// kind that is about the node), held to it rounded up to the next KiB both ways.
// Mutations red: the bound at 4 KiB, HTML escaping, build uncut, MaxLabels up, MaxLacksBytes up.
func TestThePresenceLeaseAtItsWorstFitsItsBound(t *testing.T) {
	t.Parallel()
	keys := widestDistinct(t, "label key", placement.CheckLabelKey, placement.MaxLabelKeyBytes,
		placement.MaxLabels)
	values := widestDistinct(t, "label value", placement.CheckLabelValue,
		placement.MaxLabelValueBytes, 1)
	labels := make(map[string]string, placement.MaxLabels)
	for _, key := range keys {
		labels[key] = values[0]
	}

	profile := placement.NodeProfile{
		ID:     "node-a",
		Roles:  placement.Roles(placement.Vocabulary()...),
		Labels: labels,
		Broker: longest(t, placement.BrokerKinds()...),

		Held: math.MaxInt, Withdrawn: true, Closed: true, Starting: true, Failing: true,
		Room:   placement.Load{CPU: math.MaxInt64, Memory: math.MaxInt64},
		Failed: map[uuid.UUID]int{},
	}
	for i := range placement.MaxFailed {
		profile.Failed[uuid.UUID{byte(i)}] = math.MaxInt
	}
	// Names of 64 bytes each on the row, with their quotes and comma, so that they fill their room whole.
	var things placement.Needs
	for i := range placement.MaxLacksBytes/64 + 1 {
		things.Tools = append(things.Tools, placement.ProgramThing.Named(fmt.Sprintf("%053d", i)))
	}
	profile.Lacks = placement.Lacking([]placement.Seat{{Needs: things}}, func(placement.Thing) bool { return false })
	if len(profile.Lacks) != placement.MaxLacksBytes/64 {
		t.Fatalf("premise: the row says %d of the things its node lacks, want all it has room for", len(profile.Lacks))
	}
	widest := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	status := coord.NodeStatus{
		InFlight:            math.MaxInt64,
		Draining:            false, // "false" is the longer of the two
		Posture:             string(longest(t, configplane.Postures()...)),
		StartedAt:           widest,
		Build:               strings.Repeat(costliestByte(t), 16*coord.MaxBuildBytes),
		ParkedStateVersion:  math.MaxInt64,
		CaptureStampVersion: math.MaxInt64,
		AppliersReady:       math.MaxInt64,
		AppliersTotal:       math.MaxInt64,
		AdminPosture:        longest(t, iam.AdminPostures...),
		AlarmsEvaluated:     true,
	}
	// ONE ABOUT A MODEL OR A TOOL SERVER IS NEVER ON IT (statelog.Tracker.Marks).
	kinds := slices.DeleteFunc(statelog.Kinds(), func(k statelog.Kind) bool { return statelog.AboutOf(k) != "" })
	if len(kinds) == 0 {
		t.Fatal("the alarm table names no kind: the case would bound a status with no marks")
	}
	for _, kind := range kinds {
		// STANDING AND SETTLED is the widest a kind is said: one that has cleared
		// names no start.
		status.Alarms = append(status.Alarms, coord.AlarmMark{Kind: string(kind), Since: widest, Settled: true})
	}
	budget := int64(math.MaxInt64)
	meta := seat.PresenceMeta(profile, &budget, &status)

	worst, err := coord.LeaseMetaBytes(meta)
	if err != nil {
		t.Fatalf("measure the worst presence: %v", err)
	}
	t.Logf("the presence at its worst: %d bytes (%d labels, %d alarm kinds); the bound %d",
		worst, len(labels), len(kinds), coord.MaxLeaseMetaBytes)
	if worst > coord.MaxLeaseMetaBytes {
		t.Fatalf("the presence at its worst is %d bytes, past the %d a lease carries: a node "+
			"legal under Tier A would be refused its presence", worst, coord.MaxLeaseMetaBytes)
	}
	const kib = 1 << 10
	if want := (worst + kib - 1) / kib * kib; coord.MaxLeaseMetaBytes != want {
		t.Fatalf("coord.MaxLeaseMetaBytes is %d, and the presence at its worst, %d bytes, rounds "+
			"up to %d: derive the bound again", coord.MaxLeaseMetaBytes, worst, want)
	}

	// THE STORE TAKES IT, through the one rule every backend refuses a
	// Meta by: measured above as the store measures it, and so taken.
	store := memory.New()
	lease, _, err := store.TryAcquire(t.Context(), coord.NodeResource("node-a"), coord.AcquireOptions{
		Owner: "node-a:1", TTL: time.Minute, Ungated: true, Meta: meta})
	if err != nil || lease == nil {
		t.Fatalf("the store refused the presence at its worst: (%v, %v)", lease, err)
	}
}

// longest is the value among values whose text the store's encoder spells
// longest.
func longest[S ~string](t *testing.T, values ...S) S {
	t.Helper()
	var out S
	best := -1
	for _, v := range values {
		if n := encodedLen(t, string(v)); n > best {
			out, best = v, n
		}
	}
	return out
}

// costliestByte is the one byte the store's encoder spells longest, for a
// field held to a byte count and no grammar: a control byte, spelled \u00XX.
func costliestByte(t *testing.T) string {
	t.Helper()
	var out string
	best := -1
	for b := range 256 {
		s := string([]byte{byte(b)})
		if n := encodedLen(t, s); n > best {
			out, best = s, n
		}
	}
	return out
}

// widestDistinct is n distinct strings of at most size bytes, each one the
// grammar check admits, whose encoding by the store is as long as any such
// string's can be.
//
// The widest string is built by length class: for each UTF-8 length of a
// character, the characters check admits whose encoding is longest; then the
// mix of classes filling size bytes whose encoding is longest. Distinct
// strings at that width differ only in which of a class's tied characters
// each position holds, so it fails rather than settle for a narrower set
// when the ties cannot tell n strings apart.
func widestDistinct(t *testing.T, what string, check func(string) error, size, n int) []string {
	t.Helper()
	var cost [utf8.UTFMax + 1]int
	var ties [utf8.UTFMax + 1][]rune
	for _, rc := range admittedAlone(t, check) {
		l := utf8.RuneLen(rc.r)
		switch {
		case rc.cost > cost[l]:
			cost[l], ties[l] = rc.cost, []rune{rc.r}
		case rc.cost == cost[l]:
			ties[l] = append(ties[l], rc.r)
		}
	}
	// best[b] is the longest encoding b bytes of admitted characters take,
	// and pick[b] the length class of its first character.
	best := make([]int, size+1)
	pick := make([]int, size+1)
	for b := 1; b <= size; b++ {
		best[b] = best[b-1] // a byte left unused
		for l := 1; l <= utf8.UTFMax && l <= b; l++ {
			if len(ties[l]) > 0 && best[b-l]+cost[l] > best[b] {
				best[b], pick[b] = best[b-l]+cost[l], l
			}
		}
	}
	var classes []int
	for b := size; b > 0; {
		if pick[b] == 0 {
			b--
			continue
		}
		classes = append(classes, pick[b])
		b -= pick[b]
	}
	out := make([]string, 0, n)
	seen := map[string]bool{}
	for i := 0; len(out) < n; i++ {
		var s strings.Builder
		rest := i
		for _, l := range classes {
			s.WriteRune(ties[l][rest%len(ties[l])])
			rest /= len(ties[l])
		}
		if rest > 0 {
			t.Fatalf("the widest %s admits only %d distinct strings, and the case needs %d",
				what, len(out), n)
		}
		v := s.String()
		if seen[v] {
			continue
		}
		if err := check(v); err != nil {
			t.Fatalf("the widest %s %q is refused by its own grammar: %v", what, v, err)
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// runeCost is a character and how many bytes the store's encoder spells it in.
type runeCost struct {
	r    rune
	cost int
}

// admittedAlone is every character check admits alone, in order, with its
// encoded length. Alone, a character is also the string's edges, so one only
// an interior admits is not counted: the widest string is then made of
// characters every position admits. The 1.1M code points are read in one
// slice per CPU, since every one is checked and encoded on its own.
func admittedAlone(t *testing.T, check func(string) error) []runeCost {
	t.Helper()
	parts := runtime.GOMAXPROCS(0)
	found := make([][]runeCost, parts)
	errs := make([]error, parts)
	var wg sync.WaitGroup
	for part := range parts {
		wg.Go(func() {
			for r := rune(part); r <= utf8.MaxRune; r += rune(parts) {
				s := string(r)
				if !utf8.ValidRune(r) || check(s) != nil {
					continue
				}
				c, err := encodedLenOf(s)
				if err != nil {
					errs[part] = err
					return
				}
				found[part] = append(found[part], runeCost{r: r, cost: c})
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	out := slices.Concat(found...)
	slices.SortFunc(out, func(a, b runeCost) int { return cmp.Compare(a.r, b.r) })
	return out
}

// encodedLen is how many bytes the store's encoder spells s in, quotes aside.
func encodedLen(t *testing.T, s string) int {
	t.Helper()
	n, err := encodedLenOf(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// encodedLenOf is [encodedLen], answering an error rather than failing a test.
func encodedLenOf(s string) (int, error) {
	raw, err := coord.EncodeLeaseRecord(s)
	if err != nil {
		return 0, fmt.Errorf("encode %q: %w", s, err)
	}
	return len(raw) - 2, nil
}
