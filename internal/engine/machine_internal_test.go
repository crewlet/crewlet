package engine

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A NODE SAYS WHAT ITS MACHINE IS DOING, on its status record: nothing until its
// meter's first reading is whole, however long one takes, then that reading at once,
// and a new one the reconcile interval after each, until the meter is stopped.
//
// WHAT CREWLET USES IS THE CASE'S OWN FIGURE here, never this process's
// ([TestANodesMeterReadsItsOwnVolumesAndProcess] reads that): processes are counted
// again, after a sleep, where one ends meanwhile, as other cases' do, and
// [synctest.Wait] returns during a sleep.
//
// Mutation: leave Machine out of statusRecordRows' rows, wait before the first
// reading, or read once, and a case goes red.
func TestANodesStatusRecordCarriesWhatItsMachineIsDoing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		const takes, held = 5 * time.Second, 64 << 20
		e := &Engine{boot: &config.Bootstrap{Store: config.Store{Path: filepath.Join(dir, "crewlet.db")}}}
		e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
		defer func() { _, _ = e.mcp.StopAll(context.Background()) }()
		row := func() *machine.Reading { return e.statusRecordRows(t.Context()).Machine }
		began := time.Now()
		// Before any claim: one that fails with the meter running ends every case of the package.
		defer e.stopMachineMeter()
		e.measureWith(t.Context(), machine.NewMeter(e.machineDirs, func(context.Context) (machine.Counted, error) {
			time.Sleep(takes)
			return machine.Counted{Engine: &procgroup.Use{Memory: held}}, nil
		}))
		synctest.Wait()
		if got := row(); got != nil {
			t.Fatalf("a node whose first reading is not whole says %+v", got)
		}
		time.Sleep(takes)
		synctest.Wait()
		first := row()
		if first == nil || !first.At.Equal(began.Add(takes)) || first.CPU == nil || first.Memory == nil ||
			len(first.Volumes) == 0 || first.Crewlet == nil || first.Crewlet.Engine.Memory == nil ||
			*first.Crewlet.Engine.Memory != held {
			t.Fatalf("a node whose first reading took %s says %+v, want what its machine has and what it uses of it, "+
				"read at %s", takes, first, began.Add(takes))
		}
		time.Sleep(coord.ReconcileInterval + takes)
		synctest.Wait()
		second := row()
		if got := second.At.Sub(first.At); got != coord.ReconcileInterval+takes {
			t.Errorf("the reading after the first is %s later, want %s", got, coord.ReconcileInterval+takes)
		}
		e.stopMachineMeter()
		time.Sleep(3 * coord.ReconcileInterval)
		synctest.Wait()
		if last := row(); last != second {
			t.Errorf("a stopped meter read again: %+v after %+v", last, second)
		}
	})
}

// A NODE THAT STOPS WAITS FOR NO READING, however long its runtimes and its processes
// still have to answer: the context its meter reads with ends as the meter is stopped.
//
// Mutation: read with the context the meter was started with, and the stop never
// returns.
func TestAStoppedMeterEndsTheReadingInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{boot: &config.Bootstrap{}}
		reading := false
		e.measureWith(t.Context(), machine.NewMeter(func() []machine.Dir { return nil },
			func(ctx context.Context) (machine.Counted, error) {
				reading = true
				<-ctx.Done()
				return machine.Counted{}, ctx.Err()
			}))
		synctest.Wait()
		if !reading {
			t.Fatal("premise: a reading is in flight")
		}
		began := time.Now()
		e.stopMachineMeter()
		if took := time.Since(began); took != 0 {
			t.Errorf("the stop took %s of a reading that only its context ends", took)
		}
	})
}

// THE METER A NODE STARTS READS THE VOLUMES IT KEEPS THINGS ON, AND THIS PROCESS as
// what its engine uses. On the real clock, and on the next reading where the first
// could not tell what the processes had used.
//
// Mutation: start the meter with no directories, or with a count of nothing, and no
// reading has both.
func TestANodesMeterReadsItsOwnVolumesAndProcess(t *testing.T) {
	t.Parallel()
	e := &Engine{boot: &config.Bootstrap{Store: config.Store{Path: filepath.Join(t.TempDir(), "crewlet.db")}}}
	defer e.stopMachineMeter()
	e.startMachineMeter(t.Context())
	waitUntil(t, 2*time.Minute, "a reading of the node's volumes and of its own process", func() bool {
		r := e.machine.latest.Load()
		return r != nil && len(r.Volumes) > 0 && r.Crewlet != nil && r.Crewlet.Engine.Memory != nil
	})
}

// EVERY DIRECTORY A NODE KEEPS SOMETHING IN IS MEASURED, by what it keeps there,
// and none it does not: a store in memory is on no volume, a node without `data`
// takes no snapshots and no backups by itself, an external broker and a Kubernetes
// box fill disks of their own, and git's cache is there once Gitlet serves here.
//
// Mutation: drop a directory from machineDirs, or name one whatever the node
// does, and a case goes red.
func TestAMachinesVolumesAreWhereTheNodeKeepsThings(t *testing.T) {
	t.Parallel()
	all := func(edit func(b *config.Bootstrap)) *config.Bootstrap {
		b := &config.Bootstrap{Store: config.Store{Path: "/data/crewlet.db", ReplicatedPath: "/estate/replicated.db"},
			Stream: config.Stream{StoreDir: "/stream"}}
		b.Operate.CredentialSHA256, b.Operate.BackupDir = strings.Repeat("a", 64), "/backups"
		if edit != nil {
			edit(b)
		}
		return b
	}
	local := &config.SandboxProvider{Local: &config.LocalSandbox{StateDir: "/boxes"},
		DefaultRunIn: config.PlacementContainer}
	models := map[string]config.LLMProvider{"b": {StateDir: "/logins/b"}, "a": {StateDir: "/logins/a"}}
	company := func(catalogue *config.SandboxProvider) *config.Company {
		return &config.Company{Providers: config.Providers{LLM: models, Sandbox: catalogue}}
	}
	kept := func(rest ...string) []string {
		return append([]string{"store /data", "store /estate", "snapshots /data/snapshots",
			"backups /data/backups", "stream /stream", "backups /backups", "temp " + os.TempDir()}, rest...)
	}
	logins := []string{"harnesses /logins/a", "harnesses /logins/b"}
	for name, tc := range map[string]struct {
		boot    *config.Bootstrap
		roles   placement.RoleSet
		company *config.Company
		gitlet  bool
		want    []string
	}{
		"everything on one node": {boot: all(nil), company: company(local), gitlet: true,
			want: append([]string{"store /data", "store /estate", "snapshots /data/snapshots",
				"backups /data/backups", "stream /stream", "git_cache /data/git", "backups /backups",
				"temp " + os.TempDir(), "boxes /boxes"}, logins...)},
		"before a company is applied": {boot: all(nil), want: kept()},
		"no state directory is the default one": {boot: all(nil),
			company: company(&config.SandboxProvider{Local: &config.LocalSandbox{}, DefaultRunIn: config.PlacementDirect}),
			want:    kept(append([]string{"boxes " + sandbox.DefaultBoxRoot()}, logins...)...)},
		"boxes on Kubernetes": {boot: all(nil), company: company(&config.SandboxProvider{
			Kubernetes: &config.KubernetesSandbox{}, DefaultRunIn: config.PlacementKubernetes}), want: kept(logins...)},
		"the double's boxes": {boot: all(nil), company: company(&config.SandboxProvider{Fake: true,
			Local: &config.LocalSandbox{StateDir: "/boxes"}}), want: kept(logins...)},
		"a node running no agents": {boot: all(nil), roles: placement.Roles(placement.RoleData, placement.RoleWorkers),
			company: company(local), want: kept(logins...)},
		"a node holding no data": {boot: all(func(b *config.Bootstrap) { b.Stream.StoreDir = "" }),
			roles: placement.Roles(placement.RoleSeats), company: company(local),
			want: append([]string{"store /data", "backups /backups", "temp " + os.TempDir(), "boxes /boxes"}, logins...)},
		"a broker of its own, a store in memory": {boot: all(func(b *config.Bootstrap) {
			b.Stream.Type, b.Store.Path, b.Store.ReplicatedPath = config.StreamNATS, ":memory:", ":memory:estate"
			b.Store.SnapshotDir, b.Operate = "/snapshots", config.Operate{}
		}), want: []string{"snapshots /snapshots", "temp " + os.TempDir()}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{boot: tc.boot, profile: placement.NodeProfile{Roles: tc.roles}}
			if tc.roles == nil {
				e.profile.Roles = placement.DefaultRoles()
			}
			if tc.gitlet {
				e.native.Store(&native{gitletHost: &host.Server{}})
			}
			if tc.company != nil {
				e.epoch.current.Store(&Company{Config: tc.company})
			}
			var got []string
			for _, dir := range e.machineDirs() {
				got = append(got, string(dir.Holds)+" "+dir.Path)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("measured %q,\nwant %q", got, tc.want)
			}
		})
	}
}

// EACH BOX ON A NODE'S MACHINE IS NAMED BY WHOSE IT IS: a run's by its seat's
// handle, or by its seat's id where the company holds no such seat any more, and a
// check's by the check's name, or by its record as it stands where this build reads
// no attempt in it. Each says when it was made, by which one's first reading has
// rates, and whether it is kept, by which what its run used is told. A node that makes
// no boxes has none, which is not one that could not say.
//
// Mutation: name a run by the seat its box records, or a check by its record, and the
// reader sees what only the engine reads; leave out when a box was made, or that one is
// kept, and the last loop finds it.
func TestABoxIsNamedByWhoseItIs(t *testing.T) {
	t.Parallel()
	seats := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "Analyst", DeclaredHandle: "dana"}}}
	dana, ok := seats.AgentIDFor(seats.Roles[0])
	if !ok {
		t.Fatal("premise: an agent seat")
	}
	local, err := sandbox.NewLocal(sandbox.LocalOptions{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: local},
		DefaultPlacement: sandbox.Direct, Runners: sandboxRunners(),
	})
	if err != nil {
		t.Fatal(err)
	}
	gone := uuid.New().String()
	attempt, err := json.Marshal(gitlet.CheckKey{RepoID: uuid.NewString(), OID: strings.Repeat("a", 40),
		Target: "refs/heads/main", Name: "lint", Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	want, kept := map[string]machine.Box{}, ""
	for _, made := range []struct {
		of sandbox.Spec
		as machine.Box
	}{
		{sandbox.Spec{TurnID: "t1", Seat: dana.String()}, machine.Box{Agent: "dana", TurnID: "t1"}},
		{sandbox.Spec{TurnID: "t2", Seat: gone}, machine.Box{Agent: gone, TurnID: "t2"}},
		{sandbox.Spec{TurnID: "kept", Seat: dana.String()}, machine.Box{Agent: "dana", TurnID: "kept"}},
		{sandbox.Spec{Check: string(attempt)}, machine.Box{Check: "lint"}},
		{sandbox.Spec{Check: "a later build's"}, machine.Box{Check: "a later build's"}},
	} {
		box, _, err := local.CreateProvisioned(t.Context(), made.of, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = local.Kill(context.WithoutCancel(t.Context()), box.ID()) })
		if made.of.TurnID == "kept" {
			if _, err := local.KeepBox(t.Context(), box.ID(), nil, nil); err != nil {
				t.Fatal(err)
			}
			kept = box.ID()
		}
		made.as.ID = box.ID()
		want[box.ID()] = made.as
	}
	uses, err := countedBy(t.Context(), manager, seats)
	if err != nil || uses.Engine == nil {
		t.Fatalf("read %+v, %v; want this process", uses, err)
	}
	_, boxes, err := sandbox.MachineUse(t.Context(), manager)
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]time.Time{}
	for _, b := range boxes {
		made[b.SandboxID] = b.Made
	}
	got := map[string]machine.Box{}
	for _, b := range uses.Boxes {
		got[b.ID] = b.Box
		if b.Made.IsZero() || !b.Made.Equal(made[b.ID]) {
			t.Errorf("box %s is said to be made at %s, want %s", b.ID, b.Made, made[b.ID])
		}
		if b.Kept != (b.ID == kept) {
			t.Errorf("turn %q's box is said to be kept: %v", b.TurnID, b.Kept)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("read the boxes %+v, want %+v", got, want)
	}
	if none, err := (&Engine{}).machineUses(t.Context()); err != nil || none.Engine == nil || none.Boxes == nil ||
		len(none.Boxes) != 0 {
		t.Errorf("a node that makes no boxes says %+v, %v; want its own process, and none", none, err)
	}
}

// A CHECK'S BOX IS A GITLET NODE'S, on a node running no agents too, where the
// company's checks run in a container.
func TestAGitletNodesChecksAreBoxesOnItsMachine(t *testing.T) {
	t.Parallel()
	c := &config.Company{Code: config.Code{Backend: config.CodeGitlet}, Providers: config.Providers{
		Sandbox: &config.SandboxProvider{Local: &config.LocalSandbox{StateDir: "/boxes", Image: "box"},
			DefaultRunIn: config.PlacementContainer}}}
	for role, want := range map[placement.NodeRole]bool{placement.RoleGitlet: true, placement.RoleIngress: false} {
		if dir, makes := localBoxes(placement.NodeProfile{Roles: placement.Roles(role)}, c); makes != want ||
			dir != "/boxes" {
			t.Errorf("a node of role %s makes boxes: %v, in %s; want %v in /boxes", role, makes, dir, want)
		}
	}
}

// machineSeries is every `crewlet.node` series rec holds ([seriesUnder]).
func machineSeries(rec *metrics.Recorder) map[string]float64 {
	return seriesUnder(rec, "crewlet.node.")
}

// seriesUnder is every series rec holds under prefix, by the rest of its name and
// its attributes: a gauge's value, a counter's total.
func seriesUnder(rec *metrics.Recorder, prefix string) map[string]float64 {
	out := map[string]float64{}
	for _, s := range rec.Read() {
		name, under := strings.CutPrefix(s.Name, prefix)
		if !under {
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(s.Attrs)) {
			name += " " + s.Attrs[key]
		}
		out[name] = s.Value + float64(s.Total)
	}
	return out
}

// A READING IS WHOLE IN THE METRICS, every instrument of the catalogue's node
// group in its unit; and a gauge the next reading has no figure for is
// WITHDRAWN rather than exported at its last value, while what a counter
// counted stands. A thing kept on two volumes says the fuller one's size, and
// both disks' traffic.
//
// Mutation: skip a figure not measured rather than unset it, and a gauge of the
// first reading is still there after the second; or take the last volume.
func TestTheMetricsSayAMachinesReadingAndWithdrawWhatItLacks(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	whole := machine.Reading{
		CPU: &machine.CPU{Cores: 8, Used: new(2.5), IOWait: new(0.25), Steal: new(0.125),
			LoadAverage: &[3]float64{1, 2, 3}},
		Memory: &machine.Memory{Total: 100, Used: 60, Available: 40, SwapTotal: new(int64(10)), SwapUsed: new(int64(0))},
		Volumes: []machine.Volume{
			{Mount: "/", Holds: []machine.Holding{machine.HoldsStore, machine.HoldsTemp}, Total: 1000, Used: 900, Free: 100},
			{Mount: "/logins", Holds: []machine.Holding{machine.HoldsHarnesses, machine.HoldsStore}, Total: 10, Used: 4, Free: 6},
			{Mount: "/net", Holds: []machine.Holding{machine.HoldsBackups}, Total: 7, Used: 7},
		},
		Pressure: &machine.Pressure{CPU: new(0.5), Memory: new(0.0), IO: new(0.75)},
		Crewlet: &machine.Crewlet{Engine: machine.Share{Cores: new(0.25), Memory: new(int64(20))},
			Runs:   &machine.Together{Count: 3, Share: machine.Share{Cores: new(1.5), Memory: new(int64(30))}},
			Checks: &machine.Together{Share: machine.Share{Cores: new(0.0), Memory: new(int64(0))}}},
	}
	moved := machine.Since{Network: &machine.Bytes{In: 11, Out: 12},
		Disks: []machine.Disk{{Holds: whole.Volumes[0].Holds, Bytes: machine.Bytes{In: 5, Out: 6}},
			{Holds: whole.Volumes[1].Holds, Bytes: machine.Bytes{In: 50, Out: 60}}}}
	recordMachine(rec, whole, moved)
	want := map[string]float64{"cpu.cores": 8, "cpu.used": 2.5, "cpu.iowait": 0.25, "cpu.steal": 0.125,
		"load_average 1m": 1, "load_average 5m": 2, "load_average 15m": 3,
		"memory.total_bytes": 100, "memory.used_bytes": 60, "memory.available_bytes": 40,
		"swap.total_bytes": 10, "swap.used_bytes": 0,
		"own.cpu.used engine": 0.25, "own.cpu.used runs": 1.5, "own.cpu.used checks": 0,
		"own.memory.used_bytes engine": 20, "own.memory.used_bytes runs": 30, "own.memory.used_bytes checks": 0,
		"pressure cpu": 0.5, "pressure memory": 0, "pressure io": 0.75,
		"volume.total_bytes store": 1000, "volume.used_bytes store": 900, "volume.free_bytes store": 100,
		"volume.total_bytes temp": 1000, "volume.used_bytes temp": 900, "volume.free_bytes temp": 100,
		"volume.total_bytes harnesses": 10, "volume.used_bytes harnesses": 4, "volume.free_bytes harnesses": 6,
		"volume.total_bytes backups": 7, "volume.used_bytes backups": 7, "volume.free_bytes backups": 0,
		"volume.read_bytes store": 55, "volume.written_bytes store": 66,
		"volume.read_bytes temp": 5, "volume.written_bytes temp": 6,
		"volume.read_bytes harnesses": 50, "volume.written_bytes harnesses": 60,
		"network.in_bytes": 11, "network.out_bytes": 12}
	got := machineSeries(rec)
	if !maps.Equal(got, want) {
		t.Errorf("a whole reading is exported as %v,\nwant %v", got, want)
	}
	for _, inst := range metrics.Catalogue() {
		name, node := strings.CutPrefix(inst.Name, "crewlet.node.")
		said := slices.ContainsFunc(slices.Collect(maps.Keys(got)), func(series string) bool {
			return series == name || strings.HasPrefix(series, name+" ")
		})
		if node && !said {
			t.Errorf("%s is declared and a whole reading does not say it", inst.Name)
		}
	}

	recordMachine(rec, machine.Reading{}, machine.Since{Network: &machine.Bytes{In: 1}})
	stands := map[string]float64{"network.in_bytes": 12, "network.out_bytes": 12}
	for series, v := range want {
		if strings.HasPrefix(series, "volume.read_bytes") || strings.HasPrefix(series, "volume.written_bytes") {
			stands[series] = v
		}
	}
	if got := machineSeries(rec); !reflect.DeepEqual(got, stands) {
		t.Errorf("after a reading of nothing the series are %v,\nwant only what was counted: %v", got, stands)
	}
}

// WHAT CANNOT BE READ IS SAID ONCE, when it begins, changes or ends: a mount
// whose server is gone fails every reading for as long as it is gone.
//
// Mutation: log every failed reading, and the second one writes a line.
//
// NOT PARALLEL: it reads the process's log.
func TestAFigureThatCannotBeReadIsLoggedWhenThatChanges(t *testing.T) {
	logs := captureLogs(t)
	gone, both := errors.New("/backups did not answer"), errors.New("/backups did not answer\n/data refused")
	said := ""
	var got []string
	for _, err := range []error{nil, gone, gone, both, both, nil, nil, gone} {
		before := len(logs.records(t))
		said = sayFailing(t.Context(), said, err, "machine_unread", "machine_read_again", "a figure is missing")
		line := "-"
		for _, r := range logs.records(t)[before:] {
			line = r["msg"].(string)
		}
		got = append(got, line)
	}
	want := []string{"-", "machine_unread", "-", "machine_unread", "-", "machine_read_again", "-", "machine_unread"}
	if !slices.Equal(got, want) {
		t.Errorf("eight readings logged %v, want %v", got, want)
	}
}
