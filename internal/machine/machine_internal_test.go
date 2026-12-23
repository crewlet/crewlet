package machine

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// between is the reading a second look makes, elapsed after the first.
func between(t *testing.T, first, second look, elapsed time.Duration) Reading {
	t.Helper()
	r, _ := movedBetween(t, first, second, elapsed)
	return r
}

// movedBetween is [between] and the bytes moved in elapsed.
func movedBetween(t *testing.T, first, second look, elapsed time.Duration) (Reading, Since) {
	t.Helper()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	looks := []look{first, second}
	m := &Meter{dirs: func() []Dir { return nil }, uses: nothing, now: func() time.Time { return at },
		look: func([]Dir) (look, error) {
			next := looks[0]
			looks = looks[1:]
			return next, nil
		}}
	if _, _, err := m.Read(t.Context()); err != nil {
		t.Fatal(err)
	}
	at = at.Add(elapsed)
	r, moved, err := m.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return r, moved
}

// nothing is a Crewlet that says nothing of what it uses.
func nothing(context.Context) (Counted, error) { return Counted{}, nil }

// cores is a look at a machine of n processors whose time went where ticks say.
func cores(n float64, ticks cpuTicks) look {
	return look{stands: Reading{CPU: &CPU{Cores: n}}, ticks: &ticks}
}

// WHAT WAS NOT MEASURED IS LEFT OUT of a reading's JSON, never null: every
// reader of it, the dashboard included, tells a measured figure by its being
// there.
//
// Mutation: drop one figure's omitempty, and it is written as null.
func TestAReadingLeavesOutWhatWasNotMeasured(t *testing.T) {
	t.Parallel()
	for what, r := range map[string]Reading{"none of its parts": {}, "no more of each part than it must": {CPU: &CPU{},
		Memory: &Memory{}, Volumes: []Volume{{Holds: []Holding{HoldsTemp}}}, Pressure: &Pressure{}}} {
		written, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(written), "null") {
			t.Errorf("a reading of %s is written as %s, want what was not measured left out", what, written)
		}
	}
}

// THE FIRST READING HAS NO RATE, since the kernel's counts go back to boot: one
// taken from them would be the machine's life, drawn as this moment. What
// stands as read is there at once.
//
// Mutation: rate the first look against a zero one, and it reads the average
// since boot.
func TestTheFirstReadingHasNoRate(t *testing.T) {
	t.Parallel()
	l := cores(4, cpuTicks{busy: 900, idle: 100, split: true})
	l.stands.Volumes = []Volume{{Mount: "/", Holds: []Holding{HoldsStore}, Total: 10, Used: 4, Free: 6}}
	l.disks = map[string]traffic{"/": {of: "8:1", in: 1 << 40, out: 1 << 40}}
	l.links = map[string]traffic{"eth0": {of: "eth0", in: 1 << 40, out: 1 << 40}}
	l.waited = [3]*counter{{of: "cpu", ns: 1 << 40}, {of: "memory", ns: 1 << 40}, {of: "io", ns: 1 << 40}}
	m := &Meter{dirs: func() []Dir { return nil }, uses: nothing, now: time.Now,
		look: func([]Dir) (look, error) { return l, nil }}
	got, moved, err := m.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := Reading{At: got.At, CPU: &CPU{Cores: 4}, Volumes: l.stands.Volumes}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the first reading is %s, want %s: no rate, and what stands as read", text(t, got), text(t, want))
	}
	if moved.Network != nil || moved.Disks != nil {
		t.Errorf("the first reading moved %+v, want nothing: those bytes are the machine's life", moved)
	}
}

// THE MACHINE'S CPU IS WHERE ITS TIME WENT between two looks: busy as cores of
// all it has, and what it lost to disks and to its host as shares of the whole.
func TestTheMachinesCPUIsWhereItsTimeWent(t *testing.T) {
	t.Parallel()
	got := between(t, cores(8, cpuTicks{busy: 1000, idle: 1000, iowait: 1000, steal: 1000, split: true}),
		cores(8, cpuTicks{busy: 1500, idle: 1300, iowait: 1150, steal: 1050, split: true}), 15*time.Second)
	want := &CPU{Cores: 8, Used: new(4.0), IOWait: new(0.15), Steal: new(0.05)}
	if !reflect.DeepEqual(got.CPU, want) {
		t.Errorf("half of 8 cores busy read as %s, want %s", text(t, got.CPU), text(t, want))
	}
}

// A COUNT THE KERNEL LET FALL BACK COSTS ITS OWN SHARE ALONE: iowait does, and
// taken off the total it would be a count of 2^64 and no machine's figure.
//
// Mutation: subtract without the floor, and the used cores read as zero.
func TestACountThatFellBackIsNoTime(t *testing.T) {
	t.Parallel()
	got := between(t, cores(4, cpuTicks{busy: 100, idle: 100, iowait: 500, split: true}),
		cores(4, cpuTicks{busy: 200, idle: 200, iowait: 490, split: true}), 15*time.Second)
	want := &CPU{Cores: 4, Used: new(2.0), IOWait: new(0.0), Steal: new(0.0)}
	if !reflect.DeepEqual(got.CPU, want) {
		t.Errorf("a falling iowait read as %s, want %s", text(t, got.CPU), text(t, want))
	}
}

// PROCESSORS THE NODE IS MOVED OFF HAVE NO PART IN WHAT IT USES: two looks at
// other ones share no count to compare, and the reading after them has one again.
//
// Mutation: compare them, and a node moved onto busier processors reads as
// having used their whole life.
func TestTwoSetsOfProcessorsAreNotCompared(t *testing.T) {
	t.Parallel()
	was, is := cores(2, cpuTicks{of: "0-1", busy: 10, idle: 90}), cores(2, cpuTicks{of: "2-3", busy: 9000, idle: 1000})
	if got := between(t, was, is, 15*time.Second); got.CPU.Used != nil {
		t.Errorf("moved to other processors it used %v of them, want no figure", *got.CPU.Used)
	}
	after := cores(2, cpuTicks{of: "2-3", busy: 9100, idle: 1100})
	if got := between(t, is, after, 15*time.Second); got.CPU.Used == nil || *got.CPU.Used != 1 {
		t.Errorf("on them for a whole interval it read %s, want 1 of 2 used", text(t, got.CPU))
	}
}

// A CONTAINER'S CPU IS ITS OWN COUNT OVER THE TIME PASSED, in cores, whatever
// the machine around it does; and a count that began again, or that another
// group's took the place of, is no figure rather than a wrong one.
func TestAContainersCPUIsItsOwnCount(t *testing.T) {
	t.Parallel()
	spent := func(of string, ns uint64) look {
		return look{stands: Reading{CPU: &CPU{Cores: 1.5, Limited: true}}, spent: &counter{of: of, ns: ns}}
	}
	for name, tc := range map[string]struct {
		first, second look
		used          *float64
	}{
		"half its limit":         {spent("/a", 5e9), spent("/a", 5e9+7.5e9), new(0.75)},
		"more than it for a bit": {spent("/a", 0), spent("/a", 24e9), new(2.4)},
		"nothing":                {spent("/a", 7), spent("/a", 7), new(0.0)},
		"a count begun again":    {spent("/a", 5e9), spent("/a", 1e9), nil},
		"another group's count":  {spent("/a", 5e9), spent("/b", 6e9), nil},
		"no count before":        {cores(1.5, cpuTicks{busy: 9, idle: 9}), spent("/a", 6e9), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := between(t, tc.first, tc.second, 10*time.Second)
			want := &CPU{Cores: 1.5, Limited: true, Used: tc.used}
			if !reflect.DeepEqual(got.CPU, want) {
				t.Errorf("read as %s, want %s", text(t, got.CPU), text(t, want))
			}
		})
	}
}

// A VOLUME'S TRAFFIC IS ITS DISK'S BETWEEN TWO LOOKS, a second, and the bytes
// themselves. One on no disk of this machine has none, and so has one whose disk
// began its count again or was changed for another: never a rate of zero, which
// reads as a quiet disk. TWO VOLUMES OF ONE DISK each say its rate, and its bytes
// are counted once for a thing kept on both.
//
// Mutation: count each volume's bytes, and the boxes' disk read twice what it did.
func TestAVolumesTrafficIsItsDisks(t *testing.T) {
	t.Parallel()
	at := func(disks map[string]traffic) look {
		return look{disks: disks, stands: Reading{Volumes: []Volume{
			{Mount: "/quiet", Holds: []Holding{HoldsStore}},
			{Mount: "/busy", Holds: []Holding{HoldsBoxes, HoldsTemp}},
			{Mount: "/busy/quota", Holds: []Holding{HoldsHarnesses, HoldsBoxes}},
			{Mount: "/network"}, {Mount: "/began-again"}, {Mount: "/another-disk"}}}}
	}
	busy, later := traffic{of: "8:2", in: 1000, out: 2000}, traffic{of: "8:2", in: 41000, out: 2010}
	got, moved := movedBetween(t,
		at(map[string]traffic{"/quiet": {of: "8:1", in: 5, out: 5}, "/busy": busy, "/busy/quota": busy,
			"/began-again": {of: "8:3", in: 90, out: 90}, "/another-disk": {of: "8:4", in: 1, out: 1}}),
		at(map[string]traffic{"/quiet": {of: "8:1", in: 5, out: 5}, "/busy": later, "/busy/quota": later,
			"/began-again": {of: "8:3", in: 95, out: 10}, "/another-disk": {of: "8:5", in: 900, out: 900}}),
		10*time.Second)
	want := at(nil).stands.Volumes
	want[0].Read, want[0].Written = new(int64(0)), new(int64(0))
	for i := 1; i <= 2; i++ {
		want[i].Read, want[i].Written = new(int64(4000)), new(int64(1))
	}
	if !reflect.DeepEqual(got.Volumes, want) {
		t.Errorf("read %s, want %s", text(t, got.Volumes), text(t, want))
	}
	if want := []Disk{{Holds: []Holding{HoldsStore}},
		{Holds: []Holding{HoldsBoxes, HoldsTemp, HoldsHarnesses}, Bytes: Bytes{In: 40000, Out: 10}}}; !reflect.DeepEqual(
		moved.Disks, want) {
		t.Errorf("moved %+v, want %+v: every byte once, and no disk that has no count", moved.Disks, want)
	}
}

// THE NETWORK IS WHAT CROSSED THE INTERFACES BOTH LOOKS SAW: one that came
// between them would add everything it carried since it came up, and one whose
// count began again would take from the rest.
func TestTheNetworkIsWhatBothLooksSaw(t *testing.T) {
	t.Parallel()
	links := func(l map[string]traffic) look {
		for name, t := range l {
			t.of = name
			l[name] = t
		}
		return look{links: l}
	}
	got, moved := movedBetween(t,
		links(map[string]traffic{"eth0": {in: 100, out: 100}, "eth1": {in: 0, out: 50}, "gone": {in: 9, out: 9},
			"reset": {in: 1 << 30, out: 1 << 30}}),
		links(map[string]traffic{"eth0": {in: 1100, out: 300}, "eth1": {in: 500, out: 50}, "new": {in: 1 << 40, out: 1 << 40},
			"reset": {in: 7, out: 7}}), 10*time.Second)
	if want := (&Network{In: 150, Out: 20}); !reflect.DeepEqual(got.Network, want) {
		t.Errorf("read %+v, want %+v", got.Network, want)
	}
	if want := (Bytes{In: 1500, Out: 200}); moved.Network == nil || *moved.Network != want {
		t.Errorf("moved %+v, want %+v", moved.Network, want)
	}
	if none, moved := movedBetween(t, links(map[string]traffic{"a": {in: 1}}), links(map[string]traffic{"b": {in: 2}}),
		time.Second); none.Network != nil || moved.Network != nil {
		t.Errorf("two looks that share no interface read %+v, moved %+v, want no figure", none.Network, moved.Network)
	}
}

// PRESSURE IS THE SHARE OF THE TIME SOME WORK WAITED, never past all of it, and
// one this kernel keeps no count of is absent beside those it does.
func TestPressureIsTheShareOfTheTimeWorkWaited(t *testing.T) {
	t.Parallel()
	waited := func(cpu, io uint64) look {
		return look{waited: [3]*counter{{of: "cpu", ns: cpu}, nil, {of: "io", ns: io}}}
	}
	got := between(t, waited(1e9, 0), waited(3e9, 1e12), 10*time.Second)
	if want := (&Pressure{CPU: new(0.2), IO: new(1.0)}); !reflect.DeepEqual(got.Pressure, want) {
		t.Errorf("read %s, want %s", text(t, got.Pressure), text(t, want))
	}
	if none := between(t, look{}, look{}, time.Second); none.Pressure != nil {
		t.Errorf("a kernel that counts no waiting read %+v, want no figure", none.Pressure)
	}
}

// TWO DIRECTORIES OF ONE DEVICE ARE ONE VOLUME holding both, in the order they
// are first named, and a filesystem of no blocks is no volume.
//
// Mutation: tell volumes apart by their directories, and one disk is drawn
// once for each thing kept on it, its space counted as often.
func TestDirectoriesOfOneDeviceAreOneVolume(t *testing.T) {
	t.Parallel()
	dirs := []Dir{{HoldsStore, "/srv/data"}, {HoldsBoxes, "/boxes"}, {HoldsStream, "/srv/stream"},
		{HoldsStore, "/srv/data"}, {HoldsTemp, "/proc"}, {HoldsBackups, "/unread"}}
	read := map[string]VolumeStat{
		"/srv/data":   {Path: "/srv/data", Dev: 1, Block: 4096, Blocks: 100, Free: 40, Available: 30 * 4096},
		"/srv/stream": {Path: "/srv/stream", Dev: 1, Block: 4096, Blocks: 100, Free: 40, Available: 30 * 4096},
		"/boxes":      {Path: "/boxes", Dev: 2, Block: 1, Blocks: 10, Free: 10, Available: 10},
		"/proc":       {Path: "/proc", Dev: 3, Block: 4096},
	}
	got := volumesOf(dirs, read, func(st VolumeStat) (string, string) { return "on " + st.Path, "" })
	want := []Volume{{Mount: "on /srv/data", Holds: []Holding{HoldsStore, HoldsStream}, Total: 409600, Used: 245760,
		Free: 122880}, {Mount: "on /boxes", Holds: []Holding{HoldsBoxes}, Total: 10, Free: 10}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, want %+v", got, want)
	}
}

func volumesOf(dirs []Dir, read map[string]VolumeStat, where func(VolumeStat) (mount, disk string)) []Volume {
	var out []Volume
	for _, v := range byVolume(dirs, read, where) {
		out = append(out, v.Volume)
	}
	return out
}

// ONE DISK WHOSE FILESYSTEM GIVES EACH PART A DEVICE NUMBER IS ONE VOLUME
// (btrfs's subvolumes); two mounted from no disk are told apart by their numbers,
// though both say they are from nothing.
//
// Mutation: go by the number alone, and a laptop's one disk is listed for its
// root and again for its home, each with all of the room.
func TestTheSubvolumesOfOneDiskAreOneVolume(t *testing.T) {
	t.Parallel()
	dirs := []Dir{{HoldsStore, "/home/me/data"}, {HoldsTemp, "/tmp"}, {HoldsBoxes, "/run/a"}, {HoldsBackups, "/run/b"}}
	part := func(path string, dev uint64) VolumeStat {
		return VolumeStat{Path: path, Dev: dev, Block: 1, Blocks: 100, Free: 60, Available: 60}
	}
	read := map[string]VolumeStat{"/home/me/data": part("/home/me/data", 41), "/tmp": part("/tmp", 40),
		"/run/a": part("/run/a", 50), "/run/b": part("/run/b", 51)}
	from := map[string][2]string{"/home/me/data": {"/home", "nvme0n1p2"}, "/tmp": {"/", "nvme0n1p2"},
		"/run/a": {"/run/a", ""}, "/run/b": {"/run/b", ""}}
	got := volumesOf(dirs, read, func(st VolumeStat) (string, string) { return from[st.Path][0], from[st.Path][1] })
	want := []Volume{{Mount: "/home", Holds: []Holding{HoldsStore, HoldsTemp}, Total: 100, Used: 40, Free: 60},
		{Mount: "/run/a", Holds: []Holding{HoldsBoxes}, Total: 100, Used: 40, Free: 60},
		{Mount: "/run/b", Holds: []Holding{HoldsBackups}, Total: 100, Used: 40, Free: 60}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, want %+v", got, want)
	}
}

// A DIRECTORY HELD TO A QUOTA IS A VOLUME OF ITS OWN, by its own path whichever
// is named first, since what can be written there is not what the disk has left;
// and so are two held to as much each, where nothing says what the whole has. A
// filesystem whose size moves between two reads, as one sharing a pool does, is
// still one.
//
// Mutation: go by the device alone, and boxes held to 50 of 1000 read as having
// the whole disk's room; by the size too, and full boxes hide the logins' room; by
// the room and not the size, and a full disk is as small as the boxes' quota.
func TestADirectoryHeldToAQuotaIsAVolumeOfItsOwn(t *testing.T) {
	t.Parallel()
	of := func(path string, blocks, free uint64) VolumeStat {
		return VolumeStat{Path: path, Dev: 7, Block: 1, Blocks: blocks, Free: free, Available: int64(free)}
	}
	read := map[string]VolumeStat{"/data/boxes": of("/data/boxes", 50_000, 1000), "/data/db": of("/data/db", 1_000_000, 700_000),
		"/data/backups": of("/data/backups", 1_000_100, 700_100), "/data/logins": of("/data/logins", 10_000, 10_000)}
	dirs := []Dir{{HoldsBoxes, "/data/boxes"}, {HoldsStore, "/data/db"}, {HoldsBackups, "/data/backups"},
		{HoldsHarnesses, "/data/logins"}}
	got := volumesOf(dirs, read, func(VolumeStat) (string, string) { return "/data", "sda1" })
	want := []Volume{{Mount: "/data/boxes", Holds: []Holding{HoldsBoxes}, Total: 50_000, Used: 49_000, Free: 1000},
		{Mount: "/data", Holds: []Holding{HoldsStore, HoldsBackups}, Total: 1_000_000, Used: 300_000, Free: 700_000},
		{Mount: "/data/logins", Holds: []Holding{HoldsHarnesses}, Total: 10_000, Free: 10_000}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, want %+v", got, want)
	}

	read["/data/logins"] = of("/data/logins", 50_000, 45_000)
	got = volumesOf([]Dir{dirs[0], dirs[3]}, read, func(VolumeStat) (string, string) { return "/data", "sda1" })
	want = []Volume{{Mount: "/data/boxes", Holds: []Holding{HoldsBoxes}, Total: 50_000, Used: 49_000, Free: 1000},
		{Mount: "/data/logins", Holds: []Holding{HoldsHarnesses}, Total: 50_000, Used: 5000, Free: 45_000}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("two held to as much each read %+v, want %+v", got, want)
	}

	read["/data/db"] = of("/data/db", 1_000_000, 1000)
	got = volumesOf(dirs[:2], read, func(VolumeStat) (string, string) { return "/data", "sda1" })
	want = []Volume{{Mount: "/data/boxes", Holds: []Holding{HoldsBoxes}, Total: 50_000, Used: 49_000, Free: 1000},
		{Mount: "/data", Holds: []Holding{HoldsStore}, Total: 1_000_000, Used: 999_000, Free: 1000}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a disk with as little left as the boxes' quota read %+v, want %+v", got, want)
	}
}

// A MOUNT THAT NEVER ANSWERS COSTS ITS OWN FIGURE AND ONE GOROUTINE: the others
// are read, the reading ends, no reading after it asks again or waits, and the
// volume reads again once its server is back.
//
// Mutation: ask whatever is held, and every reading leaves another goroutine
// behind; wait for the answer, and the meter never reads again.
func TestAMountThatNeverAnswersCostsItsOwnFigureAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		back := make(chan struct{})
		var mu sync.Mutex
		asked := map[string]int{}
		v := newVolumes(func(dir string) (VolumeStat, error) {
			mu.Lock()
			asked[dir]++
			mu.Unlock()
			if dir == "/gone" {
				<-back
			}
			return VolumeStat{Path: dir, Blocks: 1}, nil
		})
		dirs := []Dir{{HoldsBackups, "/gone"}, {HoldsStore, "/here"}, {HoldsSnapshots, "/here"}, {HoldsTemp, "/gone"}}
		for range 3 {
			got, err := v.read(dirs)
			if want := []string{"/here"}; !slices.Equal(slices.Sorted(maps.Keys(got)), want) {
				t.Errorf("read the volumes of %v, want %v", slices.Sorted(maps.Keys(got)), want)
			}
			if err == nil || strings.Count(err.Error(), "/gone") != 1 {
				t.Errorf("the mount that does not answer is reported as %v, want named once", err)
			}
		}
		mu.Lock()
		if want := map[string]int{"/gone": 1, "/here": 3}; !maps.Equal(asked, want) {
			t.Errorf("three readings asked %v, want %v", asked, want)
		}
		mu.Unlock()
		close(back)
		synctest.Wait()
		if got, err := v.read(dirs); err != nil || len(got) != 2 {
			t.Errorf("with its server back it read %v, %v; want both", got, err)
		}
	})
}

// ONE VOLUME THAT CANNOT BE READ IS NAMED AND COSTS NO OTHER.
func TestAVolumeThatFailsIsNamedAndCostsNoOther(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused")
	v := newVolumes(func(dir string) (VolumeStat, error) {
		if dir == "/no" {
			return VolumeStat{}, refused
		}
		return VolumeStat{Path: dir, Blocks: 1}, nil
	})
	got, err := v.read([]Dir{{HoldsStore, "/no"}, {HoldsTemp, "/yes"}})
	if !errors.Is(err, refused) || len(got) != 1 || got["/yes"].Path != "/yes" {
		t.Errorf("read %v, %v; want /yes alone and why /no was not", got, err)
	}
}

// text is v as the record carries it, which a failure can be read off where a
// struct of pointers cannot.
func text(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
