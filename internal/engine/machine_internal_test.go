package engine

import (
	"context"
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

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A NODE SAYS WHAT ITS MACHINE IS DOING, on its status record: nothing before
// its meter has read, then a reading at once, and a new one, rates and all,
// each time the reconcile interval has passed, until the meter is stopped.
//
// Mutation: leave Machine out of statusRecordRows' rows, wait before the first
// reading, or read once, and a case goes red.
func TestANodesStatusRecordCarriesWhatItsMachineIsDoing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{boot: &config.Bootstrap{Store: config.Store{Path: filepath.Join(dir, "crewlet.db")}}}
		e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
		defer func() { _, _ = e.mcp.StopAll(context.Background()) }()
		row := func() *machine.Reading { return e.statusRecordRows(t.Context()).Machine }
		if got := row(); got != nil {
			t.Fatalf("a node that has read nothing says %+v", got)
		}
		began := time.Now()
		e.startMachineMeter(t.Context())
		synctest.Wait()
		first := row()
		if first == nil || !first.At.Equal(began.Truncate(time.Millisecond)) || first.CPU == nil || first.Memory == nil ||
			len(first.Volumes) == 0 {
			t.Fatalf("a node just started says %+v, want what its machine has, read at %s", first, began)
		}
		time.Sleep(coord.ReconcileInterval)
		synctest.Wait()
		second := row()
		if got := second.At.Sub(first.At); got != coord.ReconcileInterval {
			t.Errorf("the reading after the first is %s later, want %s", got, coord.ReconcileInterval)
		}
		e.stopMachineMeter()
		time.Sleep(3 * coord.ReconcileInterval)
		synctest.Wait()
		if last := row(); last != second {
			t.Errorf("a stopped meter read again: %+v after %+v", last, second)
		}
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

// machineSeries is every `crewlet.node` series rec holds, by its name and
// attributes: a gauge's value, a counter's total.
func machineSeries(rec *metrics.Recorder) map[string]float64 {
	out := map[string]float64{}
	for _, s := range rec.Read() {
		if !strings.HasPrefix(s.Name, "crewlet.node.") {
			continue
		}
		name := strings.TrimPrefix(s.Name, "crewlet.node.")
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
	}
	moved := machine.Moved{Network: &machine.Bytes{In: 11, Out: 12},
		Disks: []machine.Disk{{Holds: whole.Volumes[0].Holds, Bytes: machine.Bytes{In: 5, Out: 6}},
			{Holds: whole.Volumes[1].Holds, Bytes: machine.Bytes{In: 50, Out: 60}}}}
	recordMachine(rec, whole, moved)
	want := map[string]float64{"cpu.cores": 8, "cpu.used": 2.5, "cpu.iowait": 0.25, "cpu.steal": 0.125,
		"load_average 1m": 1, "load_average 5m": 2, "load_average 15m": 3,
		"memory.total_bytes": 100, "memory.used_bytes": 60, "memory.available_bytes": 40,
		"swap.total_bytes": 10, "swap.used_bytes": 0,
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

	recordMachine(rec, machine.Reading{}, machine.Moved{Network: &machine.Bytes{In: 1}})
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
		said = sayMachineUnread(t.Context(), said, err)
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
