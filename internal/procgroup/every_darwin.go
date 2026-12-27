package procgroup

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"
)

// XNU tells a process of its own user's others alone: none of another user's is listed here, and [Hides] says so. What
// one read and wrote, and what its threads wait for, are not read.

func allSpent(ctx context.Context) ([]Spent, error) {
	seen, err := everyOwn(ctx, func(Process, rusageV1) (Seen, error) { return Seen{}, nil })
	out := make([]Spent, 0, len(seen))
	for _, s := range seen {
		out = append(out, s.Spent)
	}
	return out, err
}

func all(ctx context.Context, mark string) ([]Seen, error) {
	user, until := strconv.Itoa(os.Geteuid()), time.Now().Add(execWait)
	seen, err := everyOwn(ctx, func(p Process, held rusageV1) (Seen, error) {
		began, err := strconv.ParseInt(string(p.Start), 10, 64)
		if err != nil {
			return Seen{}, fmt.Errorf("procgroup: %q is not when a process started: %w", p.Start, err)
		}
		return Seen{Program: p.Program, User: user, Began: time.UnixMicro(began),
			Held: int64(held.footprint)}, nil //nolint:gosec // bytes of memory
	})
	for i := range seen {
		seen[i].Mark = valueIn(environment(seen[i].PID, until), mark)
	}
	return seen, err
}

// everyOwn is each of this user's processes as told has it, what it has had set beside. One that has exited is told of
// no more, and neither is one that the system doesn't count for this process.
func everyOwn(ctx context.Context, told func(Process, rusageV1) (Seen, error)) ([]Seen, error) {
	u, err := usageCalls()
	if err != nil {
		return nil, err
	}
	procs, err := table()
	if err != nil {
		return nil, err
	}
	ticks := func(n uint64) time.Duration { return counted(n, uint64(u.numer), uint64(u.denom)) }
	out := make([]Seen, 0, len(procs))
	for pid, p := range procs {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("procgroup: reading the machine's processes: %w", err)
		}
		had, there, err := u.read(pid)
		if err != nil || !there {
			continue
		}
		s, err := told(p, had)
		if err != nil {
			return nil, err
		}
		s.Spent = Spent{Running: Running{PID: pid, Start: p.Start}, Parent: p.Parent, At: time.Now(),
			CPU: ticks(had.user + had.system), Waited: ticks(had.childUser + had.childSystem)}
		out = append(out, s)
	}
	return out, nil
}

func unshown() (Unshown, error) { return Unshown{OtherUsers: true}, nil }
