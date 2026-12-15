package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// WHY A KEPT HOME WENT OUTLIVES ITS CLAIM (ADR-0204). The claim is the home's
// record, so its deletion would leave the conversation's next turn nothing to
// read. The fleet's store holds one record per turn that left a home
// ([coord.KeptHomes]): written at the keep as a home gone by nobody's hand
// ([executorkeep.BoxGone]), and by whoever lets the home go with its reason,
// before the claim's delete, so a node that dies between the two leaves a
// reason beside a claim still kept, which the take reads first. A write that
// fails is logged and holds up nothing: that turn is told its home is gone.

// keptLossSweepEvery is how often the box meter's duty removes the records
// past [KeptBoxMaxAge]: an hour is under a hundredth of that age, and a pass
// lists every home the fleet kept in a week.
const keptLossSweepEvery = time.Hour

// KeptLoss is why the home turn left is not there for its next turn, "" where
// it left none here.
func (h *KubeHomes) KeptLoss(ctx context.Context, turn string) (executorkeep.BoxLoss, error) {
	kept, found, err := h.uses.KeptHome(ctx, turn)
	if err != nil || !found {
		return "", err
	}
	return executorkeep.BoxLoss(kept.Loss), nil
}

// noteKept records that turn left a home, gone by nobody's hand until a reason
// says otherwise: never over a reason a peer wrote since the claim's record.
func (s *kubeClaims) noteKept(ctx context.Context, turn string) {
	if _, err := s.boxes.uses.CreateKeptHome(ctx,
		coord.KeptHome{Turn: turn, Loss: string(executorkeep.BoxGone)}); err != nil {
		log.WarnContext(ctx, "kubernetes_home_loss_unrecorded", "turn_id", turn, "error", err.Error(),
			"detail", "a claim deleted outside the engine is told as a box that was not kept")
	}
}

// noteLoss records why the home turn left is not there for its next turn.
func (s *kubeClaims) noteLoss(ctx context.Context, turn string, loss executorkeep.BoxLoss) {
	if err := s.boxes.uses.PutKeptHome(ctx, coord.KeptHome{Turn: turn, Loss: string(loss)}); err != nil {
		log.WarnContext(ctx, "kubernetes_home_loss_unrecorded", "turn_id", turn, "reason", string(loss),
			"error", err.Error(), "detail", "its next turn is told the home is gone, not why")
	}
}

// sweepLosses removes every record [KeptBoxMaxAge] after its last write, on the
// register's own clock, once per [keptLossSweepEvery]: a conversation's next
// turn later than that is told its box was not kept.
func (h *KubeHomes) sweepLosses(ctx context.Context) error {
	h.sweepMu.Lock()
	defer h.sweepMu.Unlock()
	if !h.lossesSwept.IsZero() && time.Since(h.lossesSwept) < keptLossSweepEvery {
		return nil
	}
	records, err := h.uses.ListKeptHomes(ctx)
	if err != nil {
		return fmt.Errorf("sandbox: listing why kept homes went: %w", err)
	}
	now, err := coord.ReadStoreNow[coord.InPositions](ctx, h.uses)
	if err != nil {
		return fmt.Errorf("sandbox: reading the clock kept homes' losses are dated on: %w", err)
	}
	var failed []error
	for _, r := range records {
		if !r.StoredAt.StoodFor(now, KeptBoxMaxAge) {
			continue
		}
		if _, err := h.uses.DeleteKeptHome(ctx, r.Turn, r.Version); err != nil {
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("sandbox: removing aged records of kept homes: %w", errors.Join(failed...))
	}
	h.lossesSwept = time.Now()
	return nil
}

// keptHomeMemory keeps the records in this backend's memory, for a node with
// no fleet store, which runs no box: undated, so none is swept.
type keptHomeMemory struct {
	kubeMeterMemory

	losses map[string]coord.KeptHome
}

func (m *keptHomeMemory) StoreClock(context.Context, coord.BucketClock) (time.Time, error) {
	return time.Now(), nil
}

func (m *keptHomeMemory) KeptHome(_ context.Context, turn string) (coord.KeptHome, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.losses[turn]
	return h, ok, nil
}

func (m *keptHomeMemory) ListKeptHomes(context.Context) ([]coord.KeptHome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]coord.KeptHome, 0, len(m.losses))
	for _, turn := range slices.Sorted(maps.Keys(m.losses)) {
		out = append(out, m.losses[turn])
	}
	return out, nil
}

func (m *keptHomeMemory) CreateKeptHome(_ context.Context, h coord.KeptHome) (bool, error) {
	return m.writeKeptHome(h, true)
}

func (m *keptHomeMemory) PutKeptHome(_ context.Context, h coord.KeptHome) error {
	_, err := m.writeKeptHome(h, false)
	return err
}

func (m *keptHomeMemory) writeKeptHome(h coord.KeptHome, fresh bool) (bool, error) {
	if err := h.Validate(); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, held := m.losses[h.Turn]; held && fresh {
		return false, nil
	}
	if m.losses == nil {
		m.losses = map[string]coord.KeptHome{}
	}
	m.version++
	h.Version = m.version
	m.losses[h.Turn] = h
	return true, nil
}

func (m *keptHomeMemory) DeleteKeptHome(_ context.Context, turn string, version uint64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if held, ok := m.losses[turn]; !ok || version == 0 || held.Version != version {
		return false, nil
	}
	delete(m.losses, turn)
	return true, nil
}
