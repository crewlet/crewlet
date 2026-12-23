package sandbox

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// A KUBERNETES BOX ASKS FOR WHAT ITS SEAT'S BOXES USED (ADR-0194). The box
// meter raises each box's peaks from the resource metrics API's samples
// ([KubeBoxes.charge]); the box's peaks are kept for its seat once it ends
// ([KubeBoxes.retire]), and the seat's next box requests,
// for each of CPU and memory, the most any of its last boxes used, grown by a
// margin, rounded up to a step and held within [default_size, ceiling]. The
// limit stays the ceiling. A check, which belongs to no seat, asks the default.

// KubeUses is where what each seat's last boxes used is kept, and what every
// box and box home used is counted: the fleet's coordination store
// ([coord.BoxUses], [coord.BoxMeters], [coord.BoxHomeMeters]), so every node
// asks the same size and each box and home is counted once; and why each kept
// home went ([coord.KeptHomes]).
type KubeUses interface {
	SeatUses
	coord.BoxMeters
	coord.BoxHomeMeters
	KeptHome(ctx context.Context, turn string) (coord.KeptHome, bool, error)
	CreateKeptHome(ctx context.Context, h coord.KeptHome) (bool, error)
	UpdateKeptHome(ctx context.Context, h coord.KeptHome) (bool, error)
}

const (
	// kubeUseMargin is the percentage a box asks above the most its seat's
	// boxes used: the Vertical Pod Autoscaler's own default margin.
	kubeUseMargin = 15
	// kubeCPUStep and kubeMemoryStep are what a learned request is rounded up
	// to, so a seat's request moves in steps a person reads at a glance and
	// does not change with every box.
	kubeCPUStep    = 100
	kubeMemoryStep = 128
	// kubeUngrantedFor is how long a seat whose learned size the cluster did
	// not grant starts at the default: it pays the refusal or the start budget
	// once an hour rather than on every box, and a cluster that freed room is
	// asked again within the hour.
	kubeUngrantedFor = time.Hour
)

// kubeSize is the size a seat's next box asks for, from its kept uses at now.
func kubeSize(uses []coord.BoxUse, now time.Time, floor, ceiling KubeSize) KubeSize {
	used, _ := SeatUse(uses, now)
	return kubeSizeFor(used, floor, ceiling)
}

// kubeSizeFor is the size a seat's next box asks for whose last boxes used used at most.
func kubeSizeFor(used coord.BoxUse, floor, ceiling KubeSize) KubeSize {
	return KubeSize{
		CPUMillicores: kubeGrown(used.CPUMillicores, kubeCPUStep, floor.CPUMillicores, ceiling.CPUMillicores),
		MemoryMiB:     kubeGrown(used.MemoryMiB, kubeMemoryStep, floor.MemoryMiB, ceiling.MemoryMiB),
	}
}

// kubeGrown is used grown by the margin and rounded up to step, within
// [floor, ceiling]; floor where nothing was used.
func kubeGrown(used int64, step, floor, ceiling int) int {
	if used <= 0 {
		return floor
	}
	used = min(used, int64(ceiling))
	need := (used*(100+kubeUseMargin) + 99) / 100
	need = (need + int64(step) - 1) / int64(step) * int64(step)
	return int(min(max(need, int64(floor)), int64(ceiling)))
}

// sizeFor is what seat's next box asks for; the default for no seat, for a
// seat whose learned size was lately not granted, and where the store does
// not answer, which costs the box its learned size only.
func (k *KubeBoxes) sizeFor(ctx context.Context, seat uuid.UUID) KubeSize {
	if seat == uuid.Nil || k.ungrantedLately(seat) {
		return k.opts.DefaultSize
	}
	kept, found, err := k.uses.SeatBoxUse(ctx, seat)
	if err != nil {
		log.WarnContext(ctx, "kubernetes_box_size_unread", "seat", seat.String(), "error", err.Error(),
			"detail", "the box asks for the default size")
	}
	if err != nil || !found {
		return k.opts.DefaultSize
	}
	return kubeSize(kept.Boxes, time.Now(), k.opts.DefaultSize, k.opts.Ceiling)
}

// noteUngranted starts seat's boxes at the default for [kubeUngrantedFor].
func (k *KubeBoxes) noteUngranted(seat uuid.UUID) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.ungranted == nil {
		k.ungranted = map[uuid.UUID]time.Time{}
	}
	k.ungranted[seat] = time.Now()
}

// ungrantedLately reports whether seat's learned size was not granted within
// [kubeUngrantedFor], and drops a note older than that.
func (k *KubeBoxes) ungrantedLately(seat uuid.UUID) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	at, ok := k.ungranted[seat]
	if ok && time.Since(at) >= kubeUngrantedFor {
		delete(k.ungranted, seat)
		return false
	}
	return ok
}

// keepUse keeps what an ended box of seat used for the seat's next boxes. A
// box nothing was read of keeps the seat's last size.
func (k *KubeBoxes) keepUse(ctx context.Context, seat uuid.UUID, used coord.BoxUse) {
	if seat == uuid.Nil || (used.CPUMillicores == 0 && used.MemoryMiB == 0) {
		return
	}
	if err := k.appendUse(ctx, seat, used); err != nil {
		log.WarnContext(ctx, "kubernetes_box_use_unkept", "seat", seat.String(), "error", err.Error(),
			"detail", "the seat's next box asks for its last size")
	}
}

// appendUse adds used to seat's record, under the seat's lock.
func (k *KubeBoxes) appendUse(ctx context.Context, seat uuid.UUID, used coord.BoxUse) error {
	unlock, held := k.lockSeat(ctx, seat)
	if !held {
		return ctx.Err()
	}
	defer unlock()
	return KeepSeatUse(ctx, k.uses, seat, used, RunSpent{})
}

// lockSeat holds seat's record for one keep, so two boxes of the seat ending
// on this node at once both count; false where ctx ended first.
func (k *KubeBoxes) lockSeat(ctx context.Context, seat uuid.UUID) (unlock func(), held bool) {
	k.mu.Lock()
	if k.keeping == nil {
		k.keeping = map[uuid.UUID]chan struct{}{}
	}
	lock, ok := k.keeping[seat]
	if !ok {
		lock = make(chan struct{}, 1)
		k.keeping[seat] = lock
	}
	k.mu.Unlock()
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, true
	case <-ctx.Done():
		return nil, false
	}
}

// kubeUseMemory keeps the uses in this backend's memory, for a node with no
// coordination store, which runs no box (a validation build, a suite).
type kubeUseMemory struct {
	keptHomeMemory

	mu   sync.Mutex
	uses map[uuid.UUID]coord.SeatBoxUse
}

func (m *kubeUseMemory) SeatBoxUse(_ context.Context, seat uuid.UUID) (coord.SeatBoxUse, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.uses[seat]
	u.Boxes = slices.Clone(u.Boxes)
	return u, ok, nil
}

func (m *kubeUseMemory) PutSeatBoxUse(_ context.Context, u coord.SeatBoxUse) error {
	if err := u.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u.Boxes = slices.Clone(u.Boxes)
	m.uses[u.Seat] = u
	return nil
}
