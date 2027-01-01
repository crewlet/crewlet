package procgroup

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// inspect reads the process's kinfo_proc through sysctl kern.proc.pid.
//
// The start time is p_starttime, the wall-clock instant XNU stamped at fork.
// It is stored in the process record, so it does not move when the clock is
// stepped, and being absolute it cannot repeat across reboots as a tick count
// can. The token is its microseconds.
//
// A pid with no process answers the sysctl with an empty buffer, which the
// x/sys wrapper reports as EIO (the length is not a kinfo_proc's). Nothing
// else produces EIO (the kernel returns nothing or the whole record), so it
// is read as "no such process", not a failure. A zombie keeps its record, and
// its p_stat says so.
func inspect(pid int) (Process, bool, error) {
	kinfo, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if errors.Is(err, unix.EIO) {
		return Process{}, false, nil
	}
	if err != nil {
		return Process{}, false, err
	}
	return processOf(kinfo), true, nil
}

// processOf is the kernel's record as this package reads it.
func processOf(kinfo *unix.KinfoProc) Process {
	started := kinfo.Proc.P_starttime
	micros := started.Sec*1_000_000 + int64(started.Usec)
	return Process{
		Start:  StartTime(strconv.FormatInt(micros, 10)),
		Parent: int(kinfo.Eproc.Ppid),
		Group:  int(kinfo.Eproc.Pgid),
		Zombie: kinfo.Proc.P_stat == sZomb,

		Program: unix.ByteSliceToString(kinfo.Proc.P_comm[:]),
	}
}

// bootID is this boot's identifier, which the kernel draws as it starts, read
// once. NOT kern.boottime, which moves when the clock is stepped.
var bootID = sync.OnceValues(func() (string, error) {
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", fmt.Errorf("reading the kernel's boot session: %w", err)
	}
	return id, nil
})

// groupLiving reports whether any member of process group pgid can still run,
// reading the group's members through sysctl kern.proc.pgrp.
//
// The same kinfo_proc record [inspect] reads, so "a zombie" means one thing in
// this package on this platform. The kernel filters by group itself and lists
// every user's processes, so there is no record here the engine may not read.
// The group id is compared again anyway: the answer licenses keeping or
// dropping a job's state, and a record that is not the group's must not
// decide it. An empty listing is a group with no members at all, which the
// wrapper reports as a nil slice rather than an error.
func groupLiving(pgid int) (bool, error) {
	members, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return false, fmt.Errorf("sysctl kern.proc.pgrp for group %d: %w", pgid, err)
	}
	for i := range members {
		if int(members[i].Eproc.Pgid) == pgid && members[i].Proc.P_stat != sZomb {
			return true, nil
		}
	}
	return false, nil
}

// groupCPU has no reading on XNU: kinfo_proc's tick counts are never filled
// in, a process's CPU is kept where only libproc's proc_pid_rusage reads it,
// x/sys/unix wraps no call that reaches it, and the engine builds without
// cgo. So a group's figure is the leader's own usage at its reap, and a caller
// says so rather than reading a zero as a group that spent nothing.
func groupCPU(int) (time.Duration, error) {
	return 0, fmt.Errorf("procgroup: a process group's CPU is not read on darwin: %w", errors.ErrUnsupported)
}

// sZomb is XNU's SZOMB process state (sys/proc.h): exited and awaiting a
// wait from its parent. x/sys/unix does not export the proc states.
const sZomb = 5
