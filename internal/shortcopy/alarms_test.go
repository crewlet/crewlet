package shortcopy

import (
	"cmp"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// alarmsOf is what member self's two alarms say of stream S at noon: that its copy is short,
// by the others' reports and its own, and that its broker stopped writing the stream. Those
// in away don't answer it, those in off have switched their streams off, and those in still no
// longer write the stream. Beside it, whose copies it finds lacking or standing still where it is
// to stop itself then ([record.lookAtOthers]).
//
// Every copy was compared an hour ago, when all were there and written.
func alarmsOf(t *testing.T, self string, copies map[string]streamCopy, away, off, still string, filling bool) (alarms, lacking string) {
	t.Helper()
	r, own := recordOf(self), map[string]streamCopy{}
	isStopped := strings.Contains(still, self)
	stood := noon.Add(-time.Hour)
	leads := peerID("")
	for member, c := range copies {
		if c.leads {
			leads = idOf(member)
		}
	}
	for name, c := range copies {
		member := idOf(name)
		held := map[string]streamCopy{}
		if c.group != "" {
			c.member, c.copies, c.leader = member, 3, cmp.Or(c.leader, leads)
			held["S"] = c
		}
		switch {
		case name == self && strings.Contains(off, self):
		case name == self:
			own = held
		default:
			r.said[member] = report{at: noon, copies: held, server: name, since: stood, stood: map[string]time.Time{"S": stood}}
		}
	}
	m := menderOf(r, t.TempDir())
	m.ends = before(250)
	if isStopped {
		m.w.stopped = func() ([]stoppedwrites.Stop, error) {
			return []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "S"}}, nil
		}
	}
	if filling {
		r.filling["S"] = (&aside{Stream: "S", At: noon, Since: noon.Add(-time.Minute), Missing: 69, Member: idOf("b"), dir: "/aside/S"}).short()
	}
	for member, said := range r.said {
		if v := judge(own["S"], said.copies["S"]); v.missing > 0 {
			r.differs[pair{"S", member}] = difference{since: noon.Add(-time.Minute), last: noon, missing: v.missing}
		}
	}
	for name := range copies {
		held := r.said[idOf(name)].copies
		if name == self {
			held = own
		}
		if c, holds := held["S"]; holds && strings.Contains(still, name) {
			held["S"] = stopped(c)
		}
	}
	// Each copy without a gap was whole when it ended there, and is weighed as it is since.
	r.full["S"] = map[peerID]fullness{}
	for member, said := range r.said {
		if c := said.copies["S"]; c.group != "" && c.msgs == c.last {
			r.full["S"][member] = copyWhole
		}
	}
	weighAll(r, own, noon)
	for _, member := range strings.Split(away, "") {
		if said, is := r.said[idOf(member)]; is {
			said.at = stood
			r.said[idOf(member)] = said
		}
	}
	for _, member := range strings.Split(off, "") {
		if member != self && member != "" {
			r.hearsOff(idOf(member), member, own, noon)
		}
	}
	if strings.Contains(off, self) {
		m.w.stopped = func() ([]stoppedwrites.Stop, error) { return []stoppedwrites.Stop{{Scope: stoppedwrites.Broker}}, nil }
	}
	m.halts(own, noon.Add(-unledFor))
	m.halts(own, noon)
	m.takeNext(t.Context(), own, nil, nil, noon)

	reading := statelog.Reading{}
	for _, s := range r.short(noon) {
		reading.ShortCopies++
		reading.ShortCopyStream, reading.ShortCopyMember, reading.ShortCopyMissing = s.Stream, s.Member, s.Missing
		reading.ShortCopyWhole, reading.ShortCopyAlike, reading.ShortCopyRefill = s.Whole, s.Alike, s.Refill
		reading.ShortCopyHalt = s.Halt
		reading.ShortCopyFor = time.Minute
	}
	switch {
	case strings.Contains(off, self):
		reading.StoppedWrites, reading.StoppedWritesAll = 1, true
	case isStopped:
		reading.StoppedWrites, reading.StoppedWritesStream, reading.StoppedWritesCopies = 1, "S", 3
	}
	var says []string
	for _, alarm := range statelog.Evaluate(reading) {
		if alarm.Kind == statelog.KindStreamCopyShort || alarm.Kind == statelog.KindStreamWritesStopped {
			says = append(says, alarm.Detail)
		}
	}
	c := comparison{found: map[pair]difference{}, seen: r.seenLacking(), whole: map[pair]bool{}}
	for _, now := range []time.Time{noon, noon.Add(lacksFor)} {
		r.lookAtOthers(&c, own, noon, now)
		if now.Equal(noon) {
			for _, p := range c.still {
				lacking += nameOf(p.member)
			}
		}
	}
	for p, d := range c.found {
		if d.lasts() || c.seen[p] {
			lacking += nameOf(p.member)
		}
	}
	return strings.Join(says, "\n"), lacking
}

// ONE SITUATION, ONE INSTRUCTION. Whatever keeps member a's short copy from being refilled, its
// alarm names the member and what to do about it, and that member's own alarm never asks for
// the opposite. Where the stream takes no writes meanwhile, a's alarm says so before all else.
//
// And a member that an alarm calls whole, to be left alone, finds the copy that raises it
// lacking where it is to stop itself. Not that of one whose copy is out for a refill: it is
// none of the group's then, and the majority without it holds the others (internal/engine).
//
// Mutation: forget what was seen before ([record.seenLacking]).
func TestTheAlarmsOfTwoMembersNeverContradictEachOther(t *testing.T) {
	t.Parallel()
	const (
		// short is how a's alarm begins, and stopped the other one's.
		short   = "this node's broker holds fewer messages of 1 stream(s) than another member's: S lacks 69 that b holds, for 1m; "
		stopped = "this node's broker no longer writes its copy of stream S, one of 3: the stream goes on while most copies are written" +
			"; it writes again only once this node is restarted, with its volume well"
		still = "'s broker no longer writes its copy: restart that member, once its volume is well"
		both  = `members "a" and "c" have short copies: restart member a, which is then filled at its start, and no other until its copy is whole`
		// stillOnly is the same of the only one that holds the stream whole.
		stillOnly = "'s broker no longer writes its copy: copy its stream.store_dir while it runs, " +
			"then, once its volume is well, restart that member with crewlet fleet restart, which says when to force it"
		being = "being refilled since 2026-12-23T12:00:00Z; its old blocks are in /aside/S"
		// allOff is how the alarm of one whose streams are off begins, and off what the others
		// say of it, or offOnly of the only one that holds the stream whole.
		allOff = "this node's broker switched all its streams off: it writes and reads none of them" +
			"; it writes again only once this node is restarted, with its volume well"
		off     = " switched its streams off: restart that member, once its volume is well"
		offOnly = " switched its streams off: copy its stream.store_dir while it runs, " +
			"then, once its volume is well, restart that member with crewlet fleet restart, which says when to force it"
		// halts is what a stream says that nobody leads though all are there.
		halts = "stream S takes no writes: the broker of %q no longer writes its copy: restart that member, once its volume is well; "
	)
	whole, lost, behind := held("", 266, 1, 266), held("", 197, 70, 266), held("", 200, 1, 200)
	left := with(whole, func(c *streamCopy) { c.members = ids("b", "c") })
	for name, c := range map[string]struct {
		a, b, c streamCopy
		// away don't answer, off have switched all their streams off, and stopped can't
		// write the stream any more.
		away, off, stopped string
		filling            bool
		// want is what a's alarm says, and others the one of whoever else raises one.
		want   string
		others map[string]string
	}{
		"the third is away": {a: lost, b: leader(whole), c: whole, away: "c",
			want: short + `held whole by "b" and "c"; not refilled: member c is stopped or can't be reached: start it`},
		"the leader is away and the third leads": {a: lost, b: whole, c: leader(whole), away: "b",
			want: short + `held whole by "b" and "c"; not refilled: member b is stopped or can't be reached: start it`},
		"the leader is away and nobody leads": {a: lost, b: whole, c: whole, away: "b",
			want: `stream S takes no writes while "b" can't be reached: start it; ` + short +
				`held whole by "b" and "c"; not refilled: member b is stopped or can't be reached: start it`},
		"the leader leads on, but can't be reached from here": {a: lost, b: leader(whole), c: whole, away: "b",
			want: short + `held whole by "b" and "c"; not refilled: member b is stopped or can't be reached: start it`},
		"nobody can be reached from here": {a: lost, b: whole, c: whole, away: "bc",
			want: short + `held whole by "b" and "c"; not refilled: member b is stopped or can't be reached: start it`},
		"the third is away while the copy is out": {b: left, c: left, away: "c", filling: true,
			want: `stream S takes no writes while "c" can't be reached: start it; ` + short + `held whole by "b" and "c"; ` + being},
		"the former leader is away while the copy is out": {b: left, c: left, away: "b", filling: true,
			want: `stream S takes no writes while "b" can't be reached: start it; ` + short + `held whole by "b" and "c"; ` + being},
		"the third is away and the stream goes on": {a: with(behind, func(c *streamCopy) { c.last = 266 }), b: leader(whole), c: whole, away: "c", filling: true,
			want: short + `held whole by "b" and "c"; ` + being},
		"the third stopped writing": {a: lost, b: leader(whole), c: behind, stopped: "c",
			want: short + `held whole by "b"; not refilled: member c` + still, others: map[string]string{"c": stopped}},
		"the former leader stopped writing": {a: lost, b: behind, c: leader(whole), stopped: "b",
			want: strings.Replace(short, "that b holds", "that c holds", 1) + `held whole by "c"; not refilled: member b` + still, others: map[string]string{"b": stopped}},
		"the third stopped writing during the refill": {b: leader(left), c: left, stopped: "c", filling: true,
			want: short + `held whole by "b"; ` + being, others: map[string]string{"c": stopped}},
		"the third stopped writing during the refill, and still names the leader the stream had": {
			b: left, c: with(left, func(c *streamCopy) { c.leader = idOf("b") }), stopped: "c", filling: true,
			want: fmt.Sprintf(halts, "c") + short + `held whole by "b"; ` + being, others: map[string]string{"c": stopped}},
		"the former leader stopped writing during the refill": {b: left, c: left, stopped: "b", filling: true,
			want: fmt.Sprintf(halts, "b") + short + `held whole by "c"; ` + being, others: map[string]string{"b": stopped}},
		"the only whole one is away": {a: lost, b: whole, c: leader(lost), away: "b",
			want:   short + `held whole by "b"; not refilled: member b is stopped or can't be reached: copy its stream.store_dir, then start it`,
			others: map[string]string{"c": short + `held whole by "b"; not refilled: member b is stopped or can't be reached: copy its stream.store_dir, then start it`}},
		"the only whole one is away and nobody leads": {a: lost, b: whole, c: lost, away: "b",
			want: `stream S takes no writes while "b" can't be reached: copy its stream.store_dir, then start it; ` + short +
				`held whole by "b"; not refilled: member b is stopped or can't be reached: copy its stream.store_dir, then start it`,
			others: map[string]string{"c": `stream S takes no writes while "b" can't be reached: copy its stream.store_dir, then start it; ` + short +
				`held whole by "b"; not refilled: member b is stopped or can't be reached: copy its stream.store_dir, then start it`}},
		"the only whole one stopped writing": {a: lost, b: held("", 240, 1, 240), c: leader(lost), stopped: "b",
			want: strings.Replace(short, "69", "17", 1) + `not refilled: member b` + stillOnly,
			others: map[string]string{"b": stopped,
				"c": strings.Replace(short, "69", "17", 1) + `not refilled: member b` + stillOnly}},
		"the third's streams are off": {a: lost, b: leader(whole), c: whole, off: "c",
			want: short + `held whole by "b"; not refilled: member c's broker` + off, others: map[string]string{"c": allOff}},
		"the former leader's streams are off and the third leads": {a: lost, b: whole, c: leader(whole), off: "b",
			want: short + `held whole by "b" and "c"; not refilled: member b's broker` + off, others: map[string]string{"b": allOff}},
		"the third's streams are off while the copy is out": {b: left, c: left, off: "c", filling: true,
			want: `stream S takes no writes: the broker of "c"` + off + "; " + short + `held whole by "b"; ` + being, others: map[string]string{"c": allOff}},
		"the third is away and the former leader's streams are off": {a: lost, b: whole, c: whole, away: "c", off: "b",
			want: `stream S takes no writes while "c" can't be reached: copy its stream.store_dir, then start it; the broker of "b"` + off + "; " + short +
				`held whole by "b" and "c"; not refilled: member b's broker` + off, others: map[string]string{"b": allOff}},
		"the only whole one's streams are off": {a: lost, b: whole, c: leader(lost), off: "b",
			want:   short + `held whole by "b"; not refilled: member b's broker` + offOnly,
			others: map[string]string{"b": allOff, "c": short + `held whole by "b"; not refilled: member b's broker` + offOnly}},
		"the only whole one's streams are off and nobody leads": {a: lost, b: whole, c: lost, off: "b",
			want: `stream S takes no writes: the broker of "b"` + offOnly + "; " + short + `held whole by "b"; not refilled: member b's broker` + offOnly,
			others: map[string]string{"b": allOff,
				"c": `stream S takes no writes: the broker of "b"` + offOnly + "; " + short + `held whole by "b"; not refilled: member b's broker` + offOnly}},
		"the third is short too": {a: lost, b: leader(whole), c: lost,
			want:   short + `held whole by "b"; not refilled: ` + both,
			others: map[string]string{"c": short + `held whole by "b"; not refilled: ` + both}},
		"the third is short too, and stopped writing": {a: lost, b: leader(whole), c: held("", 131, 70, 200), stopped: "c",
			want: short + `held whole by "b"; not refilled: member c` + still,
			others: map[string]string{"c": short + `held whole by "b"; not refilled: this node's broker has stopped writing ` +
				"(stream_writes_stopped): restart this node once its volume is well\n" + stopped}},
		"this one stopped writing": {a: lost, b: leader(whole), c: whole, stopped: "a",
			want: short + `held whole by "b" and "c"; not refilled: this node's broker has stopped writing ` +
				"(stream_writes_stopped): restart this node once its volume is well\n" + stopped},
	} {
		copies := map[string]streamCopy{"a": c.a, "b": c.b, "c": c.c}
		says, lacking := map[string]string{}, map[string]string{}
		if says["a"], _ = alarmsOf(t, "a", copies, c.away, c.off, c.stopped, c.filling); says["a"] != c.want {
			t.Errorf("%s: member a says\n%s\nwant\n%s", name, says["a"], c.want)
		}
		for _, member := range []string{"b", "c"} {
			if strings.Contains(c.away, member) {
				continue
			}
			if says[member], lacking[member] = alarmsOf(t, member, copies, c.away, c.off, c.stopped, false); says[member] != c.others[member] {
				t.Errorf("%s: member %s says\n%s\nwant\n%s", name, member, says[member], c.others[member])
			}
		}
		for short, alarm := range says {
			_, whole, _ := strings.Cut(alarm, "held whole by ")
			whole, _, _ = strings.Cut(whole, ";")
			for member, lacks := range lacking {
				if short == "a" && c.filling || strings.Contains(c.off, member) || !strings.Contains(whole, `"`+member+`"`) {
					continue
				}
				if !strings.Contains(lacks, short) {
					t.Errorf("%s: member %s calls %s whole, which would stop and finds only %q lacking", name, short, member, lacks)
				}
			}
		}
	}
}

// What the two alarms tell to do holds for both at once: the one that has other members left
// alone excepts the restart that the other one asks for, and neither waits for a refill to
// end: one that member holds up can't.
func TestTheRestOfTheFleetIsLeftAloneButForTheOneThatStoppedWriting(t *testing.T) {
	t.Parallel()
	remedies := map[statelog.Kind]string{}
	for _, alarm := range statelog.Evaluate(statelog.Reading{ShortCopies: 1, StoppedWrites: 1}) {
		remedies[alarm.Kind] = alarm.Remedy
	}
	for kind, parts := range map[statelog.Kind][]string{
		statelog.KindStreamCopyShort: {"no other member until this alarm is gone, with three exceptions", "start one that is stopped",
			"restart one that raises stream_writes_stopped, once its volume is well", "restart the one that both alarms name",
			"copy its stream.store_dir before it starts", "To be able to read it afterwards", "can't be put back"},
		statelog.KindStreamWritesStopped: {"even while another node raises stream_copy_short", "a refill under way included",
			"copy it while the node runs"},
	} {
		for _, part := range parts {
			if !strings.Contains(remedies[kind], part) {
				t.Errorf("%s says nothing of %q: %s", kind, part, remedies[kind])
			}
		}
		if strings.Contains(remedies[kind], "no refill") {
			t.Errorf("%s has the restart wait until no refill is under way: %s", kind, remedies[kind])
		}
	}
}
