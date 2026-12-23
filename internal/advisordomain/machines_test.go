package advisordomain_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/store"
)

// busy is what a machine did in one reading that found busy thousandths of a
// processor in use, and nothing else.
func busy(thousandths int64) machine.Summary {
	return machine.Summary{Readings: 1, Cores: 8000, CPU: machine.Figure{1, thousandths, thousandths}}
}

// minuteOf is the one record of what each node's machine did in the minute from at.
func minuteOf(t *testing.T, at time.Time, did map[string]machine.Summary) advisordomain.Machines {
	t.Helper()
	records := advisordomain.MachinesOf(at, did)
	if len(records) != 1 {
		t.Fatalf("%d machines take %d records, want one", len(did), len(records))
	}
	return records[0]
}

// measure is that record as the engine writes it.
func measure(t *testing.T, at time.Time, did map[string]machine.Summary) []byte {
	t.Helper()
	m := minuteOf(t, at, did)
	return recordBy(t, advisordomain.MachinesSubject(m.Minute, m.Part), advisordomain.OpMeasure,
		"measure-"+at.Format(time.RFC3339), m, engine)
}

// machineRows is every row kept of a node's machine, the widest first: the span, where
// it starts, and the processors its readings found busy.
func machineRows(t *testing.T, read func(func(*sql.Tx) error) error, node string) []string {
	t.Helper()
	var out []string
	if err := read(func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(), `
			SELECT span, start, figures FROM advisor_machines WHERE node = ? ORDER BY span DESC, start`, node)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var span, start int64
			var figures string
			var did machine.Summary
			if err := rows.Scan(&span, &start, &figures); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(figures), &did); err != nil {
				return err
			}
			out = append(out, fmt.Sprintf("%s from %s: %v", time.Duration(span)*time.Second,
				store.DecodeTime(start).Format("2 15:04"), did.CPU))
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read %s's rows: %v", node, err)
	}
	return out
}

// machines is [machineRows] here.
func (e *estate) machines(node string) []string {
	e.t.Helper()
	return machineRows(e.t, func(fn func(*sql.Tx) error) error { return e.db.Read(e.t.Context(), fn) }, node)
}

// held fails t where a node's rows are not want.
func (e *estate) held(label, node string, want ...string) {
	e.t.Helper()
	if got := e.machines(node); !slices.Equal(got, want) {
		e.t.Errorf("%s, %s has\n\t%s\nwant\n\t%s", label, node, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// WHAT A MACHINE DID ADDS UP IN A ROW OF EACH SPAN IT IS KEPT BY: a minute is in its own
// row, its five minutes' and its half hour's, and a machine that a minute has nothing of
// gains nothing by it.
//
// Mutations: write the minute's figures in place of the sum, or start every span's row
// at the minute, and the wider rows are wrong.
func TestWhatAMachineDidAddsUpInEverySpan(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	for i, did := range []map[string]machine.Summary{
		{"node-a": busy(1000)},
		{"node-a": busy(3000).Add(busy(5000)), "node-b": busy(500)},
		{"node-a": busy(2000)},
	} {
		at := t0.Add(time.Duration(i+3) * time.Minute)
		e.apply(measure(t, at, did), at.Add(time.Minute))
	}
	e.held("after three minutes", "node-a",
		"30m0s from 1 09:00: [4 11000 5000]",
		"5m0s from 1 09:00: [3 9000 5000]", "5m0s from 1 09:05: [1 2000 2000]",
		"1m0s from 1 09:03: [1 1000 1000]", "1m0s from 1 09:04: [2 8000 5000]", "1m0s from 1 09:05: [1 2000 2000]")
	e.held("after three minutes", "node-b",
		"30m0s from 1 09:00: [1 500 500]", "5m0s from 1 09:00: [1 500 500]", "1m0s from 1 09:04: [1 500 500]")
}

// A MINUTE DELIVERED AGAIN ADDS NOTHING, whichever of its rows are left: the widest says
// it is in, since the expiry alone removes that.
//
// Mutation: ask the minute's own row instead, or none, and the readings count twice.
func TestAMinuteOfTheMachinesDeliveredAgainAddsNothing(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	first := measure(t, t0, map[string]machine.Summary{"node-a": busy(1000)})
	e.apply(first, t0.Add(time.Minute))
	at := e.seq
	rows := []string{"30m0s from 1 09:00: [1 1000 1000]", "5m0s from 1 09:00: [1 1000 1000]", "1m0s from 1 09:00: [1 1000 1000]"}
	e.applyAt(at, first, t0.Add(time.Minute))
	e.held("delivered twice", "node-a", rows...)

	later := t0.Add(3 * time.Hour)
	e.apply(measure(t, later, map[string]machine.Summary{"node-a": busy(2000)}), later.Add(time.Minute))
	rows = []string{"30m0s from 1 09:00: [1 1000 1000]", "30m0s from 1 12:00: [1 2000 2000]",
		"5m0s from 1 09:00: [1 1000 1000]", "5m0s from 1 12:00: [1 2000 2000]", "1m0s from 1 12:00: [1 2000 2000]"}
	e.held("three hours on", "node-a", rows...)
	e.applyAt(at, first, t0.Add(time.Minute))
	e.held("delivered once its minute's row was dropped", "node-a", rows...)
}

// A MACHINE'S FINER ROWS GO AS IT GAINS NEW ONES, on the log's clock, a half hour's at a
// time: the minutes of one that ended two hours ago, the five minutes of one that ended
// eight days ago. One that has gone gains none, so it keeps what it was last doing by the
// minute until the retention takes it all.
//
// Mutations: cut on the record's own minute, and one written by a clock that is wrong
// clears a machine's rows; cut inside a half hour, and its first minute goes alone; cut
// every machine's rows, and the one that has gone loses its minutes; keep no expiry of
// this table, and it never goes.
func TestAMachinesFinerRowsGoAsItGainsNewOnes(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	both := map[string]machine.Summary{"node-a": busy(1000), "gone": busy(7000)}
	e.apply(measure(t, t0, both), t0.Add(time.Minute))
	last := []string{"30m0s from 1 09:00: [1 7000 7000]", "5m0s from 1 09:00: [1 7000 7000]", "1m0s from 1 09:00: [1 7000 7000]"}
	alone := map[string]machine.Summary{"node-a": busy(2000)}

	// The half hour ended two hours ago less a second, and then exactly.
	over := t0.Add(30*time.Minute + 2*time.Hour)
	e.apply(measure(t, t0.Add(30*time.Minute), alone), over.Add(-time.Second))
	if got := e.count(`SELECT COUNT(*) FROM advisor_machines WHERE node = 'node-a' AND span = 60`); got != 2 {
		t.Errorf("within two hours of its half hour's end %d rows of a minute, want both", got)
	}
	e.apply(measure(t, t0.Add(31*time.Minute), alone), over)
	e.held("two hours after its half hour's end", "node-a",
		"30m0s from 1 09:00: [1 1000 1000]", "30m0s from 1 09:30: [2 4000 2000]",
		"5m0s from 1 09:00: [1 1000 1000]", "5m0s from 1 09:30: [2 4000 2000]",
		"1m0s from 1 09:30: [1 2000 2000]", "1m0s from 1 09:31: [1 2000 2000]")
	e.held("two hours after its half hour's end", "gone", last...)

	// A clock years ahead writes a row of its own and takes none.
	wrong := t0.AddDate(3, 0, 0)
	e.apply(measure(t, wrong, alone), over.Add(29*time.Minute))
	if got := e.count(`SELECT COUNT(*) FROM advisor_machines WHERE node = 'node-a' AND span = 60`); got != 3 {
		t.Errorf("a minute written by a clock three years ahead left %d rows of a minute, want the three", got)
	}

	week := t0.Add(30*time.Minute + 8*24*time.Hour)
	e.apply(measure(t, week.Truncate(time.Minute), alone), week)
	if got := e.count(`SELECT COUNT(*) FROM advisor_machines WHERE node = 'node-a' AND span = 300 AND start = ?`,
		store.EncodeTime(t0)); got != 0 {
		t.Error("past eight days its first five minutes are still a row")
	}
	if got := e.count(`SELECT COUNT(*) FROM advisor_machines WHERE node = 'node-a' AND span = 1800 AND start = ?`,
		store.EncodeTime(t0)); got != 1 {
		t.Error("past eight days its first half hour is no row")
	}
	e.held("past eight days", "gone", last...)

	for _, c := range []struct {
		now  time.Time
		want []string
	}{
		{t0.Add(time.Minute).Add(30 * 24 * time.Hour), last},
		{t0.Add(time.Minute).Add(30*24*time.Hour + 24*time.Hour), nil},
	} {
		day, expiry := advisordomain.ExpiryFor(c.now)
		e.apply(recordBy(t, advisordomain.RetentionSubject(day), advisordomain.OpExpire, "expire-"+day.Format(time.DateOnly), expiry, engine), c.now)
		e.held("after the expiry at "+c.now.Format(time.RFC3339), "gone", c.want...)
	}
}

// A MINUTE OF THE MACHINES IS RECORDED ONCE: written again under its own operation it is
// the first's, under another it is refused, and either way its readings count once. What
// is over from a record is another part's, recorded beside it.
//
// Mutation: leave the row out of the writer's decision, and the second is applied.
func TestAMinuteOfTheMachinesIsRecordedOnce(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	m := minuteOf(t, writerClock, map[string]machine.Summary{"node-a": busy(1000), "node-b": busy(2000)})
	call := engineCall()
	first, err := n.writer.RecordMachines(t.Context(), call, m)
	if err != nil {
		t.Fatalf("record a minute: %v", err)
	}
	again, err := n.writer.RecordMachines(t.Context(), call, m)
	if err != nil || again.Position != first.Position {
		t.Errorf("the same operation again is at %v (%v), want the first's %v", again.Position, err, first.Position)
	}
	if _, err := n.writer.RecordMachines(t.Context(), engineCall(), m); !errors.Is(err, advisordomain.ErrExists) {
		t.Errorf("the minute under another operation: %v, want ErrExists", err)
	}
	rest := minuteOf(t, writerClock, map[string]machine.Summary{"node-c": busy(3000)})
	rest.Part = 1
	if _, err := n.writer.RecordMachines(t.Context(), engineCall(), rest); err != nil {
		t.Errorf("record the minute's second part: %v", err)
	}
	n.drain()
	for node, want := range map[string]string{"node-a": "[1 1000 1000]", "node-b": "[1 2000 2000]", "node-c": "[1 3000 3000]"} {
		rows := machineRows(t, func(fn func(*sql.Tx) error) error { return n.db.Read(t.Context(), fn) }, node)
		if len(rows) != 3 || !strings.HasSuffix(rows[0], want) || !strings.HasSuffix(rows[2], want) {
			t.Errorf("%s has %q, want three rows of %s", node, rows, want)
		}
	}
}

// widest is what a machine did at its most to say: as many volumes as a summary holds,
// their mounts taking up the rows of two readings, and every figure of a machine larger
// than any.
func widest() machine.Summary {
	const most = 1 << 50
	f := machine.Figure{4, most, most}
	use := machine.ShareSummary{Cores: f, Memory: f}
	boxes := machine.TogetherSummary{Count: f, ShareSummary: use}
	s := machine.Summary{Readings: 4, Cores: most, CPU: f, IOWait: f, Steal: f, Load: f, MemoryRoom: most, Memory: f,
		SwapRoom: most, Swap: f, In: f, Out: f, CPUWaited: f, MemoryWaited: f, IOWaited: f, Engine: use, Runs: boxes, Checks: boxes}
	for i := range machine.MaxSummaryVolumes {
		mount := fmt.Sprintf("/%02d", i)
		s.Volumes = append(s.Volumes, machine.VolumeSummary{Mount: mount + strings.Repeat("m",
			2*coord.MaxNodeStatusRowBytes/machine.MaxSummaryVolumes-len(mount)), Holds: slices.Sorted(slices.Values(machine.Holdings)),
			Room: most, Used: f, Read: f, Written: f})
	}
	return s
}

// A FLEET'S MACHINES TAKE AS MANY RECORDS AS THEY NEED, each one the log takes: every
// node is in one of them, whatever its machine has to say.
//
// Mutation: put them all in one record, or count no bytes, and the log refuses it.
func TestAFleetsMachinesTakeAsManyRecordsAsTheyNeed(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	did := map[string]machine.Summary{}
	for i := range 40 {
		did[fmt.Sprintf("node-%02d", i)] = widest()
	}
	records := advisordomain.MachinesOf(writerClock, did)
	if len(records) < 2 {
		t.Fatalf("forty of the widest machines are %d record, so nothing is split", len(records))
	}
	seen := map[string]bool{}
	for i, m := range records {
		if m.Part != i {
			t.Errorf("record %d is part %d", i, m.Part)
		}
		if _, err := n.writer.RecordMachines(t.Context(), engineCall(), m); err != nil {
			t.Fatalf("record part %d, of %d machines: %v", m.Part, len(m.Nodes), err)
		}
		for _, node := range m.Nodes {
			if seen[node.Node] {
				t.Errorf("%s is in two records", node.Node)
			}
			seen[node.Node] = true
		}
	}
	if len(seen) != len(did) {
		t.Errorf("%d machines are in the records, want %d", len(seen), len(did))
	}
	if got := advisordomain.MachinesOf(writerClock, nil); len(got) != 0 {
		t.Errorf("no machine is %d records, want none", len(got))
	}
}

// A WEEK OF FIFTY MACHINES FITS THE LOG AN UNSET FIELD ASKS FOR beside what the Advisor
// records at the reference company, about 6 MB a day: the log keeps seven days at the
// least, and one that cannot hold them refuses the Advisor's records too. What a minute
// takes of it is measured here, as config.DefaultAdvisorLogMaxBytes gives it.
//
// Mutation: ask for 128 MiB, and the week does not fit.
func TestAWeekOfFiftyMachinesFitsTheLog(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	figure := func(v int64) machine.Figure { return machine.Figure{4, 4 * v, 2 * v} }
	volume := func(mount string, holds ...machine.Holding) machine.VolumeSummary {
		return machine.VolumeSummary{Mount: mount, Holds: holds, Room: 512000, Used: figure(120220), Read: figure(501133),
			Written: figure(3201133)}
	}
	usual := machine.Summary{Readings: 4, Cores: 16000, CPU: figure(3120), IOWait: figure(12), Steal: figure(3),
		Load: figure(2810), MemoryRoom: 63512, Memory: figure(21874), In: figure(183422), Out: figure(92110),
		CPUWaited: figure(21), MemoryWaited: figure(2), IOWaited: figure(13),
		Engine: machine.ShareSummary{Cores: figure(412), Memory: figure(1822)},
		Runs: machine.TogetherSummary{Count: figure(3),
			ShareSummary: machine.ShareSummary{Cores: figure(2210), Memory: figure(7312)}},
		Checks: machine.TogetherSummary{Count: figure(1),
			ShareSummary: machine.ShareSummary{Cores: figure(310), Memory: figure(912)}},
		Volumes: []machine.VolumeSummary{volume("/", machine.HoldsBoxes, machine.HoldsTemp),
			volume("/data", machine.HoldsSnapshots, machine.HoldsStore, machine.HoldsStream)}}
	// WHAT THE LOG HOLDS ONCE a minute of so many machines is recorded.
	held := func(minute, nodes int) int64 {
		did := map[string]machine.Summary{}
		for i := range nodes {
			did[fmt.Sprintf("crewlet-%d", i)] = usual
		}
		if _, err := n.writer.RecordMachines(t.Context(), engineCall(),
			minuteOf(t, writerClock.Add(time.Duration(minute)*time.Minute), did)); err != nil {
			t.Fatalf("record a minute of %d machines: %v", nodes, err)
		}
		stats, err := n.log.Stats(t.Context())
		if err != nil {
			t.Fatalf("read what the log holds: %v", err)
		}
		return int64(stats.Bytes)
	}
	none := held(0, 1)
	one := held(1, 1) - none
	eleven := held(2, 11) - none - one
	const minutes = 24 * 60
	node := float64(eleven-one) / 10 * minutes
	fleet := float64(one)*minutes - node
	t.Logf("a day of minutes is %.2f MB and %.2f more for each machine", fleet/1e6, node/1e6)
	if node < 1.0e6 || node > 1.3e6 || fleet < 0.7e6 || fleet > 1.2e6 {
		t.Errorf("a day of minutes is %.2f MB and %.2f more for each machine, and the ceiling is reasoned from about 1 and "+
			"1.2: reason it again (config.DefaultAdvisorLogMaxBytes, docs/guides/deployment.md)", fleet/1e6, node/1e6)
	}
	const days, reserved = 7, 16
	week := days * (6e6 + fleet + 50*node)
	if room := float64(config.DefaultAdvisorLogMaxBytes - config.DefaultAdvisorLogMaxBytes/reserved); week > room {
		t.Errorf("a week of fifty machines and of the Advisor's records is %.0f MB, and the log takes %.0f", week/1e6, room/1e6)
	}
}

// A MINUTE NO ROWS COULD BE MADE OF IS REFUSED before it reaches the log, where every
// node would meet it: one whose spans do not make each other up, or whose widest rows
// would go before the expiry takes them, would add a redelivery twice.
//
// Mutation: drop a case from Machines.validate, and it is recorded.
func TestAMinuteOfTheMachinesNoRowsCouldBeMadeOfIsRefused(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	for name, edit := range map[string]func(m *advisordomain.Machines){
		"no minute":                      func(m *advisordomain.Machines) { m.Minute = time.Time{} },
		"a minute's middle":              func(m *advisordomain.Machines) { m.Minute = m.Minute.Add(time.Second) },
		"a part before the first":        func(m *advisordomain.Machines) { m.Part = -1 },
		"kept by nothing":                func(m *advisordomain.Machines) { m.Kept = nil },
		"the widest rows dropped":        func(m *advisordomain.Machines) { m.Kept[0].Keep = time.Hour },
		"no minutes among them":          func(m *advisordomain.Machines) { m.Kept = m.Kept[:2] },
		"a span no wider one is made of": func(m *advisordomain.Machines) { m.Kept[1].Span = 7 * time.Minute },
		"the spans the other way":        func(m *advisordomain.Machines) { m.Kept[0].Span, m.Kept[1].Span = m.Kept[1].Span, m.Kept[0].Span },
		"no machine":                     func(m *advisordomain.Machines) { m.Nodes = nil },
		"a machine twice":                func(m *advisordomain.Machines) { m.Nodes[1].Node = m.Nodes[0].Node },
		"machines out of order":          func(m *advisordomain.Machines) { slices.Reverse(m.Nodes) },
		"a machine of no node":           func(m *advisordomain.Machines) { m.Nodes[0].Node = "" },
		"a machine never read":           func(m *advisordomain.Machines) { m.Nodes[0].Did = machine.Summary{} },
	} {
		m := minuteOf(t, writerClock, map[string]machine.Summary{"node-a": busy(1000), "node-b": busy(2000)})
		edit(&m)
		if _, err := n.writer.RecordMachines(t.Context(), engineCall(), m); !errors.Is(err, advisordomain.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	whole := minuteOf(t, writerClock, map[string]machine.Summary{"node-a": busy(1000), "node-b": busy(2000)})
	if _, err := n.writer.RecordMachines(t.Context(), engineCall(), whole); err != nil {
		t.Errorf("the minute with nothing wrong: %v", err)
	}
}
