package shortcopy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// madeAt is member's copy of a mailbox that was made at created, whose group is called group.
func madeAt(member, group string, created time.Time, msgs uint64) map[string]streamCopy {
	return copies(with(mail(member, msgs), func(c *streamCopy) { c.group, c.created = group, created }), member == "b")
}

// oldLook is what a look at the old one's copies was at.
var oldLook = versus{pair{"S", idOf("c")}, idOf("b")}

// foundShort is how a, whose copy of a mailbox made an hour before noon is ten letters short of b's, comes to know it, and when it does.
var foundShort = map[string]func(r *record) (now time.Time){
	"found by this run": func(r *record) (now time.Time) {
		made := noon.Add(-time.Hour)
		for now = noon; !now.After(noon.Add(lookEvery)); now = now.Add(relookEvery) { //fixedwait:stated the case gives both instants
			r.before = madeAt("a", "S-1", made, 980)
			r.look(r.before, madeAt("b", "S-1", made, 990), now)
		}
		r.closer[oldLook], r.rest[oldLook] = closeLook{began: now}, now.Add(lookEvery)
		return now
	},
	"noted by the last run": func(r *record) time.Time {
		r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Created: noon.Add(-time.Hour), Member: idOf("b"), Missing: 10, Since: noon}}, nil)
		return noon.Add(lookEvery)
	},
}

// A STREAM MADE ANEW UNDER ITS NAME HAS NOTHING OF THE OLD ONE'S, whether a look came between the two or the last run noted it: its
// copy here is whole, and is called short neither by what was found of the old one nor at the first look that differs.
//
// Mutation: go by the name alone; or by the last look alone, or by the note.
func TestAStreamMadeAnewHasNothingOfTheOldOnes(t *testing.T) {
	t.Parallel()
	for name, found := range foundShort {
		r := recordOf("a")
		now := found(r)
		if _, short := r.fullest("S"); !short {
			t.Fatalf("%s: the old stream's copy isn't short", name)
		}
		r.parts(pair{"S", idOf("b")}, r.self, now)
		r.strayed["S"], r.shorter[pair{"S", idOf("c")}] = now, difference{since: now, last: now}
		r.before = madeAt("a", "S-2", noon, 990)
		r.look(r.before, madeAt("b", "S-2", noon, 990), now)
		if member, short := r.fullest("S"); short || r.shortHere("S") || len(r.standing()) > 0 {
			t.Errorf("%s: the new one's whole copy is short of %s's: %+v", name, r.names[member], r.standing())
		}
		if r.met["S"] {
			t.Errorf("%s: its copy vouches by what the old one's met", name)
		}
		_, looks := r.closer[oldLook]
		if _, rests := r.rest[oldLook]; looks || rests || len(r.parted)+len(r.strayed)+len(r.shorter) > 0 {
			t.Errorf("%s: looks at the old one's copies are kept: %v, %v, %v, %v, %v", name, r.closer, r.rest, r.parted, r.strayed, r.shorter)
		}
		r.before = madeAt("a", "S-2", noon, 989)
		r.look(r.before, madeAt("b", "S-2", noon, 990), now.Add(relookEvery))
		if r.shortHere("S") || len(r.standing()) > 0 {
			t.Errorf("%s: the new one's copy is said to be short at the first look that differs: %+v", name, r.standing())
		}
	}
}

// A REFILL OF THE OLD STREAM DOESN'T HOLD UP ONE OF THE NEW, neither while the node runs nor at its start: the old blocks tell of the old
// one's files, and a try that failed was of its copy. Of the same stream both do, under its group's new name too, and at the member that
// took a restore in, which tells another time after its next start.
//
// Mutation: go by the stream's name in [refusal]; or in [mender.takeAnew].
func TestARefillOfTheOldStreamHoldsUpNoneOfTheNewOne(t *testing.T) {
	t.Parallel()
	now := time.Now()
	made := now.Add(-time.Hour)
	for name, tc := range map[string]struct {
		group   string
		created time.Time
		same    bool
	}{"made anew": {"S-2", now, false}, "nothing changed": {"S-1", made, true}, "a new name": {"S-2", made, true}, "took a restore in": {"S-1", now, true}} {
		of := func(c streamCopy) streamCopy {
			return with(c, func(c *streamCopy) { c.group, c.created, c.bytes = tc.group, tc.created, 1<<61 })
		}
		r, own := threeCopies(of(held("a", 197, 70, 266)), of(leader(held("b", 266, 1, 266))), of(held("c", 266, 1, 266)), now)
		m := menderOf(r, t.TempDir())
		m.ends = before(250)
		r.differs[pair{"S", idOf("b")}] = difference{since: now.Add(-lookEvery), last: now, missing: 69}
		says := func(what, why, held string) {
			t.Helper()
			if want := map[bool]string{true: held, false: "MiB free"}[tc.same]; !strings.Contains(why, want) {
				t.Errorf("%s, %s: %q, want %q", name, what, why, want)
			}
		}
		kept := []*aside{{Stream: "S", Group: "S-1", Created: made, Outcome: outcomeWhole, dir: "/kept/here"}}
		says("refilled days ago", m.takeAnew(t.Context(), Short{Stream: "S"}, own, kept, now), "/kept/here")
		_, why := known{Stream: "S"}.empty(t.TempDir(), kept, own["S"], 1<<61, now)
		says("refilled days ago, at a start", why, "/kept/here")
		m.tried["S"], r.held["S"] = try{at: now.Add(-time.Minute), group: "S-1", created: made}, "the last try failed: x"
		says("a minute after a try that failed", m.takeAnew(t.Context(), Short{Stream: "S"}, own, nil, now), "the last try failed: x")
	}
}

// A STREAM THAT IS THE SAME ONE FORGETS NO SHORT COPY. Its group gets a new name where one of two copies is alone for a moment while
// the other is refilled, and whoever crashed as its copy went comes back into that group with its old blocks. And the member that
// took a restore in tells another time after its next start. What this run found of the OTHERS' copies goes with the old group,
// and what the last one noted of them stands until the next look.
//
// Mutation: tell a stream made anew by its group alone, or by the time alone; or keep how full the others were in the old group.
func TestTheSameStreamForgetsNoShortCopy(t *testing.T) {
	t.Parallel()
	made := noon.Add(-time.Hour)
	for name, found := range foundShort {
		for _, now := range []struct {
			what, group string
			created     time.Time
		}{{"its group has a new name", "S-2", made}, {"it tells another time", "S-1", noon}} {
			r := recordOf("a")
			at := found(r)
			_, looked := r.own["S"]
			r.full["S"] = map[peerID]fullness{idOf("c"): copyLacking}
			r.before = madeAt("a", now.group, now.created, 980)
			r.look(r.before, madeAt("b", now.group, now.created, 990), at)
			if s := r.standing()["S"]; s.member != idOf("b") || s.Missing != 10 || !s.Since.Equal(noon) {
				t.Errorf("%s, %s: the copy is as short as before, and is told as %+v, want it since noon", name, now.what, s)
			}
			if got, goes := r.full["S"][idOf("c")], looked && now.group == "S-2"; (got == copyLacking) == goes {
				t.Errorf("%s, %s: c's copy is said to be %q", name, now.what, got)
			}
		}
	}
}

// WHEN A STREAM WAS MADE IS NOTED WITH ITS SHORT COPY, by the looks, by a clean stop and with the blocks that are set aside, and a
// start hands on what a stop noted.
//
// Mutation: leave it out of any of them.
func TestWhenAStreamWasMadeIsNoted(t *testing.T) {
	t.Parallel()
	storeDir, _, _ := stoppedCopyOf(t)
	r, made := recordOf("a"), noon.Add(-time.Hour)
	foundShort["found by this run"](r)
	k := r.remembers()["S"]
	if !k.Created.Equal(made) || !k.aside(storeDir, noon).known().Created.Equal(made) {
		t.Errorf("noted as made at %v, and set aside as made at %v, want %v", k.Created, k.aside(storeDir, noon).known().Created, made)
	}
	other := k
	if other.Created = noon; k.tells(other) {
		t.Error("a note of the stream made anew tells the same")
	}
	mine := with(held("a", 197, 70, 266), func(c *streamCopy) { c.copies, c.leader, c.created = 3, idOf("b"), made })
	w := &Watch{ns: ownCopy{&mine}, stopped: writesAll, storeDir: storeDir, record: recordOf("a")}
	if err := w.LeaveList()(); err != nil {
		t.Fatal(err)
	}
	k.Created = time.Time{}
	if err := writeKnown(storeDir, map[string]known{"S": k}); err != nil {
		t.Fatal(err)
	}
	BeforeStart(t.Context(), storeDir, "a", func(context.Context) (*nats.Conn, func(), error) { return nil, nil, errors.New("no route") })
	if left, err := readKnown(storeDir); err != nil || !left["S"].Created.Equal(made) {
		t.Errorf("the start knows it as %+v (%v), want it made at %v", left["S"], err, made)
	}
}
