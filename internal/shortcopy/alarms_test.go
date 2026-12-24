package shortcopy

import (
	"cmp"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// alarmsOf is what member self's two alarms say of stream S at noon: that its copy is short,
// by the others' reports and its own, and that its broker stopped writing the stream. Those
// in away don't answer it, and those in off have switched their streams off.
func alarmsOf(t *testing.T, self string, copies map[string]streamCopy, away, off string, stopped bool, filling bool) string {
	t.Helper()
	r, own := newRecord(self), map[string]streamCopy{}
	stood := noon.Add(-time.Hour)
	leads := ""
	for member, c := range copies {
		if c.leads {
			leads = member
		}
	}
	for member, c := range copies {
		held := map[string]streamCopy{}
		if c.group != "" {
			c.member, c.copies, c.leader = member, 3, cmp.Or(c.leader, leads)
			held["S"] = c
		}
		switch {
		case member == self && strings.Contains(off, self):
		case member == self:
			own = held
		case strings.Contains(away, member):
			r.said[member] = report{at: stood, copies: held}
		default:
			r.said[member] = report{at: noon, copies: held, server: member, since: stood, stood: map[string]time.Time{"S": stood}}
		}
	}
	m := menderOf(r, t.TempDir())
	m.ends = before(250)
	if stopped {
		m.w.stopped = func() ([]stoppedwrites.Stop, error) {
			return []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "S"}}, nil
		}
	}
	if filling {
		r.filling["S"] = (&aside{Stream: "S", At: noon, Since: noon.Add(-time.Minute), Missing: 69, Member: "b"}).short()
	}
	for member, said := range r.said {
		if v := judge(own["S"], said.copies["S"]); v.missing > 0 {
			r.differs[pair{"S", member}] = difference{since: noon.Add(-time.Minute), last: noon, missing: v.missing}
		}
	}
	if off != "" {
		m.halts(own, noon.Add(-unledFor-relookEvery)) // Before they went off.
	}
	for _, member := range strings.Split(off, "") {
		if member != self {
			r.hearsOff(member, member, own, noon)
		}
	}
	if strings.Contains(off, self) {
		m.w.stopped = func() ([]stoppedwrites.Stop, error) { return []stoppedwrites.Stop{{Scope: stoppedwrites.Broker}}, nil }
	}
	m.halts(own, noon.Add(-unledFor))
	m.halts(own, noon)
	m.takeNext(t.Context(), own, nil, nil, noon)

	reading := statelog.Reading{}
	for _, s := range m.w.Short() {
		reading.ShortCopies++
		reading.ShortCopyStream, reading.ShortCopyMember, reading.ShortCopyMissing = s.Stream, s.Member, s.Missing
		reading.ShortCopyWhole, reading.ShortCopyRefill = s.Whole, s.Refill
		reading.ShortCopyHalted, reading.ShortCopyAway, reading.ShortCopyOff = s.Halted, s.Away, s.Off
		reading.ShortCopyFor = time.Minute
	}
	switch {
	case strings.Contains(off, self):
		reading.StoppedWrites, reading.StoppedWritesAll = 1, true
	case stopped:
		reading.StoppedWrites, reading.StoppedWritesStream, reading.StoppedWritesCopies = 1, "S", 3
	}
	var says []string
	for _, alarm := range statelog.Evaluate(reading) {
		if alarm.Kind == statelog.KindStreamCopyShort || alarm.Kind == statelog.KindStreamWritesStopped {
			says = append(says, alarm.Detail)
		}
	}
	return strings.Join(says, "\n")
}

// ONE SITUATION, ONE INSTRUCTION. Whatever keeps member a's short copy from being refilled, its
// alarm names the member and what to do about it, and that member's own alarm never asks for
// the opposite. Where the stream takes no writes meanwhile, a's alarm says so before all else.
func TestTheAlarmsOfTwoMembersNeverContradictEachOther(t *testing.T) {
	t.Parallel()
	const (
		// short is how a's alarm begins, and stopped the other one's.
		short   = "this node's broker holds fewer messages of 1 stream(s) than another member's: S lacks 69 that b holds, for 1m; "
		stopped = "this node's broker no longer writes its copy of stream S, one of 3: the stream goes on while most copies are written"
		still   = "'s copy has stood still since 2026-12-23T11:00:00Z: restart that member, once its volume is well"
		both    = `members "a" and "c" have short copies: restart member a, which is then filled at its start, and no other until its copy is whole`
		// stillOnly is the same of the only one that holds the stream whole.
		stillOnly = "'s copy has stood still since 2026-12-23T11:00:00Z: once its volume is well, stop that member, " +
			"copy its stream.store_dir, then start it"
		being = "being refilled since 2026-12-23T12:00:00Z"
		// allOff is how the alarm of one whose streams are off begins, and off what the others
		// say of it, or offOnly of the only one that holds the stream whole.
		allOff  = "this node's broker switched all its streams off: it writes and reads none of them"
		off     = " switched its streams off: restart that member, once its volume is well"
		offOnly = " switched its streams off: once its volume is well, stop that member, copy its stream.store_dir, then start it"
		// restart is what a stream says that nobody leads though all are there.
		restart = "stream S takes no writes: restart the member that raises stream_writes_stopped, once its volume is well; "
	)
	whole, lost, behind := held("", 266, 1, 266), held("", 197, 70, 266), held("", 200, 1, 200)
	left := with(whole, func(c *streamCopy) { c.members = []string{"b", "c"} })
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
			want: short + `held whole by "b" and "c"; ` + being, others: map[string]string{"c": stopped}},
		"the third stopped writing during the refill, and still names the leader the stream had": {
			b: left, c: with(left, func(c *streamCopy) { c.leader = "b" }), stopped: "c", filling: true,
			want: restart + short + `held whole by "b" and "c"; ` + being, others: map[string]string{"c": stopped}},
		"the former leader stopped writing during the refill": {b: left, c: left, stopped: "b", filling: true,
			want: restart + short + `held whole by "b" and "c"; ` + being, others: map[string]string{"b": stopped}},
		"the only whole one is away": {a: lost, b: whole, c: leader(lost), away: "b",
			want:   short + `held whole by "b"; not refilled: member b is stopped or can't be reached: copy its stream.store_dir, then start it`,
			others: map[string]string{"c": short + `held whole by "b"; not refilled: member b is stopped or can't be reached: copy its stream.store_dir, then start it`}},
		"the only whole one is away and nobody leads": {a: lost, b: whole, c: lost, away: "b",
			want: `stream S takes no writes while "b" can't be reached: copy its stream.store_dir, then start it; ` + short +
				`held whole by "b"; not refilled: member b is stopped or can't be reached: copy its stream.store_dir, then start it`,
			others: map[string]string{"c": `stream S takes no writes while "b" can't be reached: copy its stream.store_dir, then start it; ` + short +
				`held whole by "b"; not refilled: member b is stopped or can't be reached: copy its stream.store_dir, then start it`}},
		"the only whole one stopped writing": {a: lost, b: held("", 240, 1, 240), c: leader(lost), stopped: "b",
			want: strings.Replace(short, "69", "17", 1) + `held whole by "b"; not refilled: member b` + stillOnly,
			others: map[string]string{"b": stopped,
				"c": strings.Replace(short, "69", "17", 1) + `held whole by "b"; not refilled: member b` + stillOnly}},
		"the third's streams are off": {a: lost, b: leader(whole), c: whole, off: "c",
			want: short + `held whole by "b"; not refilled: member c's broker` + off, others: map[string]string{"c": allOff}},
		"the former leader's streams are off and the third leads": {a: lost, b: whole, c: leader(whole), off: "b",
			want: short + `held whole by "b" and "c"; not refilled: member b's broker` + off, others: map[string]string{"b": allOff}},
		"the third's streams are off while the copy is out": {b: left, c: left, off: "c", filling: true,
			want: `stream S takes no writes: the broker of "c"` + off + "; " + short + `held whole by "b"; ` + being, others: map[string]string{"c": allOff}},
		"the third is away and the former leader's streams are off": {a: lost, b: whole, c: whole, away: "c", off: "b",
			want: `stream S takes no writes while "c" can't be reached: start it; the broker of "b"` + off + "; " + short +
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
		if got := alarmsOf(t, "a", copies, c.away, c.off, c.stopped == "a", c.filling); got != c.want {
			t.Errorf("%s: member a says\n%s\nwant\n%s", name, got, c.want)
		}
		for _, member := range []string{"b", "c"} {
			if strings.Contains(c.away, member) {
				continue
			}
			if got := alarmsOf(t, member, copies, c.away, c.off, c.stopped == member, false); got != c.others[member] {
				t.Errorf("%s: member %s says\n%s\nwant\n%s", name, member, got, c.others[member])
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
			"copy its stream.store_dir before it starts"},
		statelog.KindStreamWritesStopped: {"even while another node raises stream_copy_short", "a refill under way included",
			"copy stream.store_dir while the node is stopped"},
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
