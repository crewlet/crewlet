package gitproc_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/nodememory"
)

// A POOL KNOWS THE MEMORY ITS LANES WERE SIZED BY: the node's own, positive
// and named, read at New when nothing gives a reader and again on demand; a
// reader the options give is asked instead, at New and again, so a suite's
// lanes and budgets never follow the machine it runs on and a case can lower
// a node's memory in place.
func TestAPoolKnowsTheMemoryItsLanesWereSizedBy(t *testing.T) {
	t.Parallel()
	node := fakePool(t, "exit 0", gitproc.Options{})
	if m := node.Memory(); m.Bytes <= 0 || m.From == "" || m.From == "declared" {
		t.Errorf("a pool given no memory sized its lanes by %+v, want the node's own, named", m)
	}
	again, err := node.ReadMemory()
	if err != nil || again.Bytes <= 0 || again.From == "" {
		t.Errorf("reading the node's memory again = %+v, %v; want the node's own", again, err)
	}

	var now atomic.Int64
	now.Store(3 << 30)
	given := fakePool(t, "exit 0", gitproc.Options{ReadMemory: func() (nodememory.Memory, error) {
		return nodememory.Memory{Bytes: now.Load(), From: "the case"}, nil
	}})
	if m := given.Memory(); m != (nodememory.Memory{Bytes: 3 << 30, From: "the case"}) {
		t.Errorf("a pool given 3 GiB sized its lanes by %+v, want the reader's", m)
	}
	now.Store(2 << 30)
	if m, err := given.ReadMemory(); err != nil || m.Bytes != 2<<30 {
		t.Errorf("a pool whose reader now says 2 GiB read its memory again as %+v, %v; want the reader's", m, err)
	}
}

// A MEMORY THAT CANNOT BE READ, OR READS AS NOTHING, REFUSES THE POOL, naming
// what could not be read and why it matters — never a lane guessed from
// nothing, which is the OOM the bound exists to prevent.
func TestAMemoryThatCannotBeReadRefusesThePool(t *testing.T) {
	t.Parallel()
	_, err := gitproc.ResolveMemory(func() (nodememory.Memory, error) {
		return nodememory.Memory{}, errors.New("reading /proc/meminfo: no such file")
	})
	if err == nil || !strings.Contains(err.Error(), "/proc/meminfo") || !strings.Contains(err.Error(), "transfer lane") {
		t.Fatalf("a node whose memory cannot be read = %v, want a refusal naming what and the lane it sizes", err)
	}
	if _, err := gitproc.ResolveMemory(nodememory.Fixed(0)); err == nil {
		t.Errorf("a memory read as nothing sized a pool")
	}
	if m, err := gitproc.ResolveMemory(nodememory.Fixed(1 << 30)); err != nil || m.Bytes != 1<<30 {
		t.Errorf("a figure the reader gives = %+v, %v; want it", m, err)
	}
}

// A NODE KEEPS WHAT RUNS BESIDE GITLET BEFORE IT SIZES ITS TRANSFERS: the
// default lane is the one a node of the memory Options.Reserve leaves would
// run, the reserve is asked of the memory read (the machine's, where the
// options give none) and of the read lane's width and logged on
// code_git_ready, and a reserve that takes the memory leaves the one transfer
// a node needs to serve a clone. An operator's gitlet.max_transfers is kept as
// written, and a negative reserve refused.
//
// Mutations, each red: size the default lane by the whole memory; ask the
// reserve of the options' memory rather than the memory read, or of no read
// slots; log no reserve.
func TestANodeKeepsItsReserveBeforeSizingItsTransfers(t *testing.T) {
	t.Parallel()
	const pools = int64(1216) << 20
	for _, tc := range []struct {
		name               string
		cores              int
		memory, reserve    int64
		maxTransfers, want int
	}{
		{"two GiB a core, no reserve", 2, 4 << 30, 0, 0, 8},
		{"two GiB a core beside the pools", 2, 4 << 30, pools, 0, 5},
		{"the reserve on top of two GiB a core", 2, 4<<30 + pools, pools, 0, 8},
		{"one core of two GiB beside the pools", 1, 2 << 30, pools, 0, 1},
		{"a reserve past the memory", 2, 1 << 30, pools, 0, 1},
		{"an operator's lane", 2, 2 << 30, pools, 7, 7},
		{"the machine's memory beside the pools", 2, 0, pools, 0, -1},
	} {
		var asked int64
		asksReads := -1
		var logs logBuffer
		o := gitproc.Options{MaxProcesses: tc.cores, MaxTransfers: tc.maxTransfers, Logger: logs.logger()}
		if tc.memory > 0 {
			o.ReadMemory = nodememory.Fixed(tc.memory)
		}
		if tc.reserve > 0 {
			o.Reserve = func(memory int64, reads int) int64 { asked, asksReads = memory, reads; return tc.reserve }
		}
		p := fakePool(t, "exit 0", o)
		if got := p.Slots(gitproc.ClassTransfer); tc.want >= 0 && got != tc.want {
			t.Errorf("%s: %d transfers, want %d", tc.name, got, tc.want)
		}
		if p.Reserved() != tc.reserve {
			t.Errorf("%s: the pool kept %d bytes beside Gitlet, want %d", tc.name, p.Reserved(), tc.reserve)
		}
		if read := p.Memory().Bytes; tc.reserve > 0 && (asked != read || read <= 0) {
			t.Errorf("%s: the reserve was asked of %d bytes, want the memory read, %d", tc.name, asked, read)
		}
		if tc.reserve > 0 && asksReads != p.Slots(gitproc.ClassRead) {
			t.Errorf("%s: the reserve was asked of %d read slots, want the lane's %d", tc.name, asksReads,
				p.Slots(gitproc.ClassRead))
		}
		if logs.lines("code_git_ready", fmt.Sprintf(" reserved=%d ", tc.reserve)) != 1 {
			t.Errorf("%s: code_git_ready does not log reserved=%d: %s", tc.name, tc.reserve, logs.String())
		}
	}
	o := gitproc.Options{Path: gittest.Fake(t, fakeVersion, "exit 0"), Home: filepath.Join(t.TempDir(), "home"),
		ReadMemory: nodememory.Fixed(2 << 30), Reserve: func(int64, int) int64 { return -1 }}
	if _, err := gitproc.New(t.Context(), o); err == nil || !strings.Contains(err.Error(), "Options.Reserve") {
		t.Errorf("New with a negative reserve = %v, want a refusal naming Options.Reserve", err)
	}
}

// AN UNSET PROCESS COUNT IS CAPPED BY THE NODE'S MEMORY: one a core, but no
// more than the memory holds with their read lane (through Options.Reserve)
// and their transfers beside Options.Background, and at least one, so a node
// of many cores and little memory boots at the slots its memory holds rather
// than refusing for its cores. code_git_ready says which bound it. On 8 GiB
// keeping 1 000 MiB and 128 MiB a slot, beside 375 MiB of background: 51
// slots and their one transfer hold 8 127 MiB, 52 would take 8 255. A count
// set by hand is kept as written, and ProcessesHeld names the most at or
// below it that would fit.
//
// Mutations, each red: size an unset count by the cores alone; leave the
// background out of the fit; log no bound.
func TestAnUnsetProcessCountIsCappedByTheNodesMemory(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	reserve := func(_ int64, reads int) int64 { return 1000*mib + int64(reads)*gitproc.ReadMemory }
	for _, tc := range []struct {
		name             string
		cores, processes int
		memory           int64
		read, held       int
		by               string
	}{
		{"64 cores on 8 GiB", 64, 0, 8 << 30, 51, 51, "memory"},
		{"four cores on 8 GiB", 4, 0, 8 << 30, 4, 4, "cores"},
		{"one core on 1 GiB", 1, 0, 1 << 30, 1, 0, "memory"},
		{"64 set by hand on 8 GiB", 4, 64, 8 << 30, 64, 51, "gitlet.max_processes"},
	} {
		var logs logBuffer
		p := fakePool(t, "exit 0", gitproc.Options{Cores: tc.cores, MaxProcesses: tc.processes,
			ReadMemory: nodememory.Fixed(tc.memory), Reserve: reserve, Background: 375 * mib,
			Logger: logs.logger()})
		if got, held := p.Slots(gitproc.ClassRead), p.ProcessesHeld(); got != tc.read || held != tc.held {
			t.Errorf("%s: %d read slots holding %d, want %d holding %d", tc.name, got, held, tc.read, tc.held)
		}
		if logs.lines("code_git_ready", " read_slots_by="+tc.by+" ", fmt.Sprintf(" cores=%d ", tc.cores),
			fmt.Sprintf(" processes_held=%d ", tc.held)) != 1 {
			t.Errorf("%s: code_git_ready does not say read_slots_by=%s, cores=%d and processes_held=%d: %s",
				tc.name, tc.by, tc.cores, tc.held, logs.String())
		}
	}
	for _, o := range []gitproc.Options{{Cores: -1}, {Background: -1}} {
		o.Path, o.Home = gittest.Fake(t, fakeVersion, "exit 0"), filepath.Join(t.TempDir(), "home")
		if _, err := gitproc.New(t.Context(), o); err == nil {
			t.Errorf("New(%+v) took a negative figure", o)
		}
	}
}
