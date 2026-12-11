package sandbox

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/crewlet/crewlet/internal/objstore/s3obj"
)

// WHAT A SEAL AND A RESTORE HOLD of the engine's heap, and how many run at
// once: the figures the node's memory lines count for them
// (internal/sandbox/executor's NodeWork.MemoryPools, internal/nodebudget's
// "The sealed boxes"), each measured by the live-bytes test named at it.

// SealsAtOnce is how many kept boxes a node seals at once
// ([Coordinator.runSealer]), held to it by [Coordinator.holdSeal].
//
// ONE: a seal holds a 2-core node's cores for minutes (a real Go box's
// 3.65 GB home in about 200 s, one run; a synthetic home at the bound in a
// median 29 s; ADR-0204), and a second at once would only halve each's pace
// while the node's own runs wait on the same cores. A box waiting its turn has
// left the budget already, so the queue costs disk, never a kept box's room.
const SealsAtOnce = 1

// SealHeldBytes is the most one seal holds of the engine's heap: its upload's
// part buffers at full width (s3obj.TransferBufferBytes), since a box is
// sealed only to a bucket, and its own codec beside them, tar, gzip at level
// 1, the stream sealer and the copies between, [sealCodecBytes].
const SealHeldBytes = s3obj.TransferBufferBytes + sealCodecBytes

// sealCodecBytes is what a seal holds past its part buffers: 2.0 MiB
// measured at full width (TestASealHoldsAtMostItsFigure, its 34.0 MiB less
// the parts; gzip's window and tables, tar, the copies, the sealer's chunk),
// rounded up to whole MiB with half again to spare for a home of other
// shapes.
const sealCodecBytes = 3 << 20

// RestoreHeldBytes is the most one restore holds of the engine's heap: its
// read's part buffers at full width (s3obj.TransferBufferBytes) and its own
// codec beside them, [restoreCodecBytes].
const RestoreHeldBytes = s3obj.TransferBufferBytes + restoreCodecBytes

// restoreCodecBytes is what a restore holds past its part buffers: 0.9 MiB
// measured at full width over the test's home (TestARestoreHoldsAtMostItsFigure),
// 2.5 MiB over a home of many small files, whose headers and writes it holds
// more of; rounded up to whole MiB with room, as [sealCodecBytes] is.
const restoreCodecBytes = 3 << 20

// RestoresAtMost is the most sealed boxes a node running turns turns at once
// restores at once, and what bounds it ("turns" or "cores"): its turns, at most
// GOMAXPROCS, at least one. A restore is CPU work, a core each (inflating,
// authenticating and writing the home back), so restores past the cores add
// memory, not pace; and a node launches at most its turns at once. The node's
// memory may bound it lower (internal/nodebudget's Lines.Restores), which is
// the figure [CoordinatorOptions.Restores] holds a node to.
func RestoresAtMost(turns int) (int, string) {
	if cores := runtime.GOMAXPROCS(0); cores < turns {
		return max(1, cores), "cores"
	}
	return max(1, turns), "turns"
}

// RestoreWait is the longest a launch waits for one of the node's restores
// to free before it starts in a new box, told so
// ([executorkeep.BoxRestoreBusy]).
//
// FOUR MINUTES: the slowest restore at the bound measured (a synthetic home
// of 1,278 MiB sealed on a 2-core VM, a median 45 s, one run 3 min 59 s;
// docs/concepts/code-sandbox.md, "What it costs"), so a launch next in line
// waits out the restore ahead of it even at its slowest. One further back
// would wait several, and a new box's setup, which starts at once, is then
// the better bet.
const RestoreWait = 4 * time.Minute

// errRestoresBusy is a launch's wait for a restore ending at [RestoreWait].
var errRestoresBusy = errors.New("sandbox: every restore this node runs at once was busy past the wait")

// holdSeal waits for one of the node's [SealsAtOnce] seals under ctx, and
// answers its release.
func (c *Coordinator) holdSeal(ctx context.Context) (func(), error) {
	select {
	case c.kept.seals <- struct{}{}:
		return func() { <-c.kept.seals }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// holdRestore waits for one of the node's restores
// ([CoordinatorOptions.Restores]) under ctx, at most [RestoreWait], and
// answers its release; errRestoresBusy where the wait ran out.
func (c *Coordinator) holdRestore(ctx context.Context) (func(), error) {
	slots := c.kept.restores()
	wait, cancel := context.WithTimeoutCause(ctx, RestoreWait, errRestoresBusy)
	defer cancel()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-wait.Done():
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, context.Cause(wait)
	}
}
