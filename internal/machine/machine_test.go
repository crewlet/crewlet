package machine_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodememory"
)

// THIS MACHINE READS, whichever platform the release runs on: every figure the
// platform has is there, within what the machine has, and none that ought to
// read is reported as failed. It is what says the kernel's files, or the calls
// macOS answers them by, still hold what this package reads. The processors counted
// before any reading are the ones the readings say.
//
// Mutations, each red: ask macOS for a figure by another number, or read another
// field of /proc/stat, and it is absent or past what the machine has; count the
// processors some other way.
func TestThisMachineReads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := machine.NewMeter(func() []machine.Dir { return []machine.Dir{{Holds: machine.HoldsTemp, Path: dir}} },
		func(context.Context) (machine.Counted, error) { return machine.Counted{}, nil })
	first, _, err := m.Read(t.Context())
	if err != nil {
		t.Fatalf("reading this machine: %v", err)
	}
	if first.CPU == nil || first.CPU.Used != nil {
		t.Fatalf("the first reading's processors are %+v, want them counted and no use of them yet", first.CPU)
	}
	// The kernel counts processor time in ticks of some milliseconds, so two
	// readings back to back may find none passed: read until one does.
	r := first
	for give := time.After(time.Minute); r.CPU == nil || r.CPU.Used == nil; { //fixedwait:liveness
		select {
		case <-give:
			t.Fatalf("a minute of readings gave no use of the processors: %+v", r.CPU)
		default:
		}
		if r, _, err = m.Read(t.Context()); err != nil {
			t.Fatalf("reading this machine again: %v", err)
		}
	}
	if r.CPU.Cores <= 0 || r.CPU.Cores > float64(runtime.NumCPU()) || *r.CPU.Used < 0 {
		t.Errorf("read %v cores of which %v used, on a machine that schedules this on %d", r.CPU.Cores, *r.CPU.Used,
			runtime.NumCPU())
	}
	if cores, err := machine.Cores(); err != nil || cores != r.CPU.Cores {
		t.Errorf("counted %v cores (%v) before a reading that says %v", cores, err, r.CPU.Cores)
	}
	if !r.CPU.Limited && (*r.CPU.Used > r.CPU.Cores || r.CPU.LoadAverage == nil) {
		t.Errorf("read %v of %v cores used and a load of %v", *r.CPU.Used, r.CPU.Cores, r.CPU.LoadAverage)
	}

	total, err := nodememory.Read()
	if err != nil {
		t.Fatal(err)
	}
	if mem := r.Memory; mem == nil || mem.Total != total.Bytes || mem.Limited == total.Machines() || mem.Used <= 0 ||
		mem.Used > mem.Total || mem.Used+mem.Available != mem.Total {
		t.Errorf("read its memory as %+v, want %d bytes from %s, some of them used", mem, total.Bytes, total.From)
	}

	if len(r.Volumes) != 1 {
		t.Fatalf("read the volumes %+v, want the one %s is on", r.Volumes, dir)
	}
	if v := r.Volumes[0]; !filepath.IsAbs(v.Mount) || v.Total <= 0 || v.Used < 0 || v.Used > v.Total || v.Free < 0 ||
		v.Free > v.Total-v.Used {
		t.Errorf("read the volume of %s as %+v", dir, v)
	}

	if s := r.System; s.Kernel == "" || s.Arch != runtime.GOARCH || s.BootedAt.IsZero() || s != first.System {
		t.Errorf("read the system as %+v and then as %+v, want one that says what it is and stays it", first.System, s)
	}
}

// A DIRECTORY NOT MADE YET IS ON THE VOLUME IT WILL BE MADE ON, read at the
// nearest above it that exists: what a node will keep there is counted against
// that volume before the first byte is written.
//
// Mutation: drop the walk, and the snapshots' directory before the first
// snapshot is an error.
func TestADirectoryNotMadeYetIsOnTheVolumeItWillBeMadeOn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	made, err := machine.StatVolume(dir)
	if err != nil {
		t.Fatal(err)
	}
	later, err := machine.StatVolume(filepath.Join(dir, "not", "made", "yet"))
	if err != nil {
		t.Fatalf("a directory not made yet could not be read: %v", err)
	}
	if later.Dev != made.Dev || later.FSID != made.FSID || later.Path != made.Path {
		t.Errorf("a directory not made yet reads as %+v, the one it will be made in as %+v", later, made)
	}
	// Anything but absence is an error: a file is no directory to look above.
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := machine.StatVolume(filepath.Join(file, "below")); err == nil {
		t.Errorf("a path through a file read as %+v, want an error", st)
	}
}

// A LINKED DIRECTORY IS THE ONE IT LEADS TO, whose mount is what is drawn: a
// data directory linked onto another disk is on that disk.
func TestALinkedDirectoryIsTheOneItLeadsTo(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if st, err := machine.StatVolume(link); err != nil || st.Path != dir {
		t.Errorf("%s, a link to %s, read at %q, %v", link, dir, st.Path, err)
	}
}
