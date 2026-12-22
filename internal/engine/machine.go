package engine

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/gitlet/checkrun"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// EVERY NODE MEASURES THE MACHINE IT RUNS ON (internal/machine), whatever its
// roles: no other can read it. Its status record says the latest reading to the
// fleet ([Engine.statusRecordRows]), and its gauges say it to a collector.

// machineMeter is this node's meter: its loop, and what it last read.
type machineMeter struct {
	loop   *loop
	latest atomic.Pointer[machine.Reading]
}

// startMachineMeter measures the machine now, and then once every
// [coord.ReconcileInterval], the pace the fleet's state is read at: often
// enough to see a run start and end, and a write of one small row each time.
func (e *Engine) startMachineMeter(ctx context.Context) {
	e.measureWith(ctx, machine.NewMeter(e.machineDirs, e.machineUses))
}

// measureWith is [Engine.startMachineMeter] with a meter of the caller's.
func (e *Engine) measureWith(ctx context.Context, meter *machine.Meter) {
	unread := ""
	e.machine.loop = startLoop(ctx, sleep, func(ctx context.Context) time.Duration {
		unread = e.readMachine(ctx, meter, unread)
		return coord.ReconcileInterval
	})
}

// readMachine takes one reading, for the fleet and for a collector, and keeps what
// each run it finds over used. It answers what could not be read, unread being what
// the reading before could not.
func (e *Engine) readMachine(ctx context.Context, meter *machine.Meter, unread string) string {
	reading, since, err := meter.Read(ctx)
	e.machine.latest.Store(&reading)
	recordMachine(e.metrics, reading, since)
	e.keepRunUses(ctx, since.Over)
	return sayMachineUnread(ctx, unread, err)
}

// stopMachineMeter ends the meter, waiting out a reading in flight. Nil-safe.
func (e *Engine) stopMachineMeter() {
	if e.machine.loop != nil {
		e.machine.loop.stop()
	}
}

// sayMachineUnread logs what of the machine could not be read where that is not
// what said names, and answers what is now said: what fails one reading fails
// the next, and a line every reading would bury the rest of the log.
func sayMachineUnread(ctx context.Context, said string, err error) string {
	switch {
	case err == nil && said == "":
		return ""
	case err == nil:
		log.InfoContext(ctx, "machine_read_again", "was", said)
		return ""
	case err.Error() != said:
		log.WarnContext(ctx, "machine_unread", "error", err.Error(), "detail", "these figures of this "+
			"node's machine are shown as not measured until they read again; the others are not affected")
	}
	return err.Error()
}

// machineUses is what this process and the boxes on its machine have used of it.
func (e *Engine) machineUses(ctx context.Context) (machine.Counted, error) {
	return countedBy(ctx, e.sandboxManager(), cmp.Or(e.Company(), &Company{}).Org)
}

// countedBy is what this process and the boxes manager's cells made here have used
// of the machine, a run's box by the handle its seat has in seats and a check's by the
// check's name.
func countedBy(ctx context.Context, manager *sandbox.Manager, seats *org.Organization) (machine.Counted, error) {
	own, boxes, err := sandbox.MachineUse(ctx, manager)
	if boxes == nil {
		return machine.Counted{Engine: own}, err
	}
	out := machine.Counted{Engine: own, Boxes: make([]machine.CountedBox, len(boxes))}
	for i, b := range boxes {
		seat, _ := uuid.Parse(b.Seat) // A check's names none.
		out.Boxes[i] = machine.CountedBox{Made: b.Made, Use: b.Use, Kept: b.Kept, Box: machine.Box{ID: b.SandboxID,
			Agent: seats.AgentHandleByID(seat), TurnID: b.TurnID, Check: checkName(b.Check)}}
	}
	return out, err
}

// checkName is the name of the check whose attempt a box records, or the record as it
// stands where this build reads no attempt in it: a run's box records none.
func checkName(record string) string {
	attempt, err := checkrun.RecordedAttempt(record)
	if err != nil {
		return record
	}
	return attempt.Name
}

// machineDirs is every directory this node keeps something in, by what that is:
// its own files' and, of the revision it runs, its boxes' and its harnesses',
// which an apply may move.
func (e *Engine) machineDirs() []machine.Dir {
	dirs := storeDirs(e.boot, e.profile.HoldsData())
	keeps := func(what machine.Holding, dir string) { dirs = append(dirs, machine.Dir{Holds: what, Path: dir}) }
	if dir := strings.TrimSpace(e.boot.Stream.StoreDir); dir != "" && e.boot.Stream.Type != config.StreamNATS {
		keeps(machine.HoldsStream, dir)
	}
	if _, serves := e.GitletHost(); serves {
		keeps(machine.HoldsGitCache, e.boot.Gitlet.CacheDirFor(e.boot.Store.Path))
	}
	if e.boot.Operate.Serves() {
		keeps(machine.HoldsBackups, e.boot.Operate.StagingDir())
	}
	keeps(machine.HoldsTemp, os.TempDir())
	c := e.Company()
	if c == nil {
		return dirs
	}
	if dir, makes := localBoxes(e.profile, c.Config); makes {
		keeps(machine.HoldsBoxes, dir)
	}
	for _, key := range slices.Sorted(maps.Keys(c.Config.Providers.LLM)) {
		entry := c.Config.Providers.LLM[key]
		// One with no directory to derive runs nothing, and says so itself.
		if dir, err := entry.ResolvedStateDir(key); err == nil {
			keeps(machine.HoldsHarnesses, dir)
		}
	}
	return dirs
}

// storeDirs is where a node of boot keeps its database files and, where it
// holds the company's data, its snapshots of them and its scheduled backups. A
// store in memory is on no volume.
func storeDirs(boot *config.Bootstrap, data bool) []machine.Dir {
	var dirs []machine.Dir
	files := []string{boot.Store.Path}
	if data {
		files = append(files, boot.Store.ReplicatedPath)
	}
	for _, file := range files {
		if file = strings.TrimSpace(file); file != "" && !strings.HasPrefix(file, ":memory:") {
			dirs = append(dirs, machine.Dir{Holds: machine.HoldsStore, Path: filepath.Dir(file)})
		}
	}
	if data {
		dirs = append(dirs, machine.Dir{Holds: machine.HoldsSnapshots, Path: boot.Store.SnapshotDirFor()})
		if boot.BacksUp() {
			dirs = append(dirs, machine.Dir{Holds: machine.HoldsBackups, Path: boot.Backup.DirFor(boot.Store)})
		}
	}
	return dirs
}

// localBoxes is the directory a node of profile makes c's boxes in, false where
// it makes none on its own machine: a seat's, or on a Gitlet node a check's. A
// Kubernetes one is a pod on a machine of its own, and the double makes none.
func localBoxes(profile placement.NodeProfile, c *config.Company) (dir string, makes bool) {
	catalogue := c.Providers.Sandbox
	if catalogue == nil || catalogue.Fake || catalogue.Local == nil {
		return "", false
	}
	if profile.RunsSeats() {
		for cell := range c.SeatPlacements() {
			makes = makes || cell != config.PlacementKubernetes
		}
	}
	if profile.Roles.Has(placement.RoleGitlet) && c.ChecksCell() == config.PlacementContainer {
		makes = true
	}
	return sandbox.BoxRoot(catalogue.Local.StateDir), makes
}

// recordMachine says a reading by this node's gauges, and by its counters the
// bytes moved since the one before.
func recordMachine(rec *metrics.Recorder, r machine.Reading, moved machine.Since) {
	g := machineGauges{rec}

	cpu := cmp.Or(r.CPU, &machine.CPU{})
	g.say(metrics.NodeCPUCores, whenMeasured(r.CPU != nil, cpu.Cores), nil)
	g.say(metrics.NodeCPUUsed, cpu.Used, nil)
	g.say(metrics.NodeCPUIOWait, cpu.IOWait, nil)
	g.say(metrics.NodeCPUSteal, cpu.Steal, nil)
	load := cmp.Or(cpu.LoadAverage, &[3]float64{})
	for i, window := range []string{"1m", "5m", "15m"} {
		g.say(metrics.NodeLoadAverage, whenMeasured(cpu.LoadAverage != nil, load[i]), metrics.Attrs{"window": window})
	}

	memory := cmp.Or(r.Memory, &machine.Memory{})
	g.sayBytes(metrics.NodeMemoryTotal, whenMeasured(r.Memory != nil, memory.Total), nil)
	g.sayBytes(metrics.NodeMemoryUsed, whenMeasured(r.Memory != nil, memory.Used), nil)
	g.sayBytes(metrics.NodeMemoryAvailable, whenMeasured(r.Memory != nil, memory.Available), nil)
	g.sayBytes(metrics.NodeSwapTotal, memory.SwapTotal, nil)
	g.sayBytes(metrics.NodeSwapUsed, memory.SwapUsed, nil)

	own := cmp.Or(r.Crewlet, &machine.Crewlet{})
	for of, share := range map[string]machine.Share{"engine": own.Engine,
		"runs":   cmp.Or(own.Runs, &machine.Together{}).Share,
		"checks": cmp.Or(own.Checks, &machine.Together{}).Share} {
		g.say(metrics.NodeOwnCPUUsed, share.Cores, metrics.Attrs{"of": of})
		g.sayBytes(metrics.NodeOwnMemoryUsed, share.Memory, metrics.Attrs{"of": of})
	}

	waited := cmp.Or(r.Pressure, &machine.Pressure{})
	g.say(metrics.NodePressure, waited.CPU, metrics.Attrs{"resource": "cpu"})
	g.say(metrics.NodePressure, waited.Memory, metrics.Attrs{"resource": "memory"})
	g.say(metrics.NodePressure, waited.IO, metrics.Attrs{"resource": "io"})

	for _, what := range machine.Holdings {
		on, kept := fullest(r.Volumes, what)
		attrs := metrics.Attrs{"holds": string(what)}
		g.sayBytes(metrics.NodeVolumeTotal, whenMeasured(kept, on.Total), attrs)
		g.sayBytes(metrics.NodeVolumeUsed, whenMeasured(kept, on.Used), attrs)
		g.sayBytes(metrics.NodeVolumeFree, whenMeasured(kept, on.Free), attrs)
	}
	for _, disk := range moved.Disks {
		for _, what := range disk.Holds {
			rec.Add(metrics.NodeVolumeRead, disk.In, metrics.Attrs{"holds": string(what)})
			rec.Add(metrics.NodeVolumeWritten, disk.Out, metrics.Attrs{"holds": string(what)})
		}
	}
	if moved.Network != nil {
		rec.Add(metrics.NodeNetworkIn, moved.Network.In, nil)
		rec.Add(metrics.NodeNetworkOut, moved.Network.Out, nil)
	}
}

// machineGauges says figures of the machine by their gauges. One not measured
// (nil) is WITHDRAWN rather than left at its last value, which would go on
// being exported as this reading's.
type machineGauges struct{ rec *metrics.Recorder }

func (g machineGauges) say(name string, v *float64, attrs metrics.Attrs) {
	if v == nil {
		g.rec.Unset(name, attrs)
		return
	}
	g.rec.Set(name, *v, attrs)
}

func (g machineGauges) sayBytes(name string, v *int64, attrs metrics.Attrs) {
	if v == nil {
		g.say(name, nil, attrs)
		return
	}
	g.say(name, new(float64(*v)), attrs)
}

// whenMeasured is v where it was measured, and nil where it was not.
func whenMeasured[T any](was bool, v T) *T {
	if !was {
		return nil
	}
	return &v
}

// fullest is the volume keeping what with the least of it left, false where
// none does: a thing kept on several is in trouble at the first to fill.
func fullest(volumes []machine.Volume, what machine.Holding) (on machine.Volume, kept bool) {
	left := func(v machine.Volume) float64 { return float64(v.Free) / float64(max(v.Used+v.Free, 1)) }
	for _, v := range volumes {
		if slices.Contains(v.Holds, what) && (!kept || left(v) < left(on)) {
			on, kept = v, true
		}
	}
	return on, kept
}
