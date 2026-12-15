package sandbox

import (
	"context"
	"errors"

	"k8s.io/client-go/util/retry"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// WHY A KEPT HOME WENT OUTLIVES ITS CLAIM (ADR-0204). The claim is the home's
// record, so its deletion would leave the conversation's next turn nothing to
// read. The fleet's store holds one record per turn that left a home
// ([coord.KeptHomes]): written once the keep is on its claim, as a home gone by
// nobody's hand ([executorkeep.BoxGone]), and by whoever lets the home go with
// its reason, before the claim's delete, so a node that dies between the two
// leaves a reason beside a claim still kept, which the take reads first. A
// write that fails is logged and holds up nothing.

// errLossRaced is a record another writer wrote since it was read.
var errLossRaced = errors.New("sandbox: another node wrote why the kept home went first")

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
// says otherwise. Called once the claim holds the keep, so a keep that failed
// leaves none; by then a peer may have taken the home or let it go, and what it
// wrote stays. Unwritten, the keep stands: only a claim deleted outside the
// engine is then counted as not kept, every reason writing its own record.
func (s *kubeClaims) noteKept(ctx context.Context, turn string) {
	if err := s.writeLoss(ctx, turn, executorkeep.BoxGone, func(executorkeep.BoxLoss) bool { return false }); err != nil {
		log.WarnContext(ctx, "kubernetes_home_loss_unrecorded", "turn_id", turn, "error", err.Error(),
			"detail", "a claim deleted outside the engine is counted as a box that was not kept")
	}
}

// noteLoss records why the home turn left is not there for its next turn.
// TAKEN IS FINAL but for the turn that took it, whose own reason (storage no
// node reached) says more and nothing replaces: a watch or an eviction that
// judged the claim before the take writes over neither.
func (s *kubeClaims) noteLoss(ctx context.Context, turn string, loss executorkeep.BoxLoss, byTaker bool) {
	err := s.writeLoss(ctx, turn, loss, func(held executorkeep.BoxLoss) bool {
		switch held {
		case executorkeep.BoxClaimUnreachable:
			return false
		case executorkeep.BoxTaken:
			return byTaker
		}
		return true
	})
	if err != nil {
		log.WarnContext(ctx, "kubernetes_home_loss_unrecorded", "turn_id", turn, "reason", string(loss),
			"error", err.Error(), "detail", "its next turn is told what the record said before")
	}
}

// writeLoss writes loss as turn's record where it has none, or over what it
// holds where replaces says so, at the version read and judged again as read
// afresh. Not ctx's to cancel: a take or a drop has changed the claim by then.
// Four tries over a third of a second ([retry.DefaultBackoff]), within one API
// call's budget: they outlast the few writers of one record (its keep, its
// taker, the watches that judged it) and a connection's blip, not an outage,
// which the taker's next write of it makes good ([kubeClaims.Keep]).
func (s *kubeClaims) writeLoss(ctx context.Context, turn string, loss executorkeep.BoxLoss,
	replaces func(held executorkeep.BoxLoss) bool) error {

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), kubeCallBudget)
	defer cancel()
	return retry.OnError(retry.DefaultBackoff, func(error) bool { return ctx.Err() == nil }, func() error {
		held, found, err := s.boxes.uses.KeptHome(ctx, turn)
		if err != nil {
			return err
		}
		var wrote bool
		next := coord.KeptHome{Turn: turn, Loss: string(loss), Version: held.Version}
		switch {
		case !found:
			wrote, err = s.boxes.uses.CreateKeptHome(ctx, next)
		case held.Loss == next.Loss || !replaces(executorkeep.BoxLoss(held.Loss)):
			return nil
		default:
			wrote, err = s.boxes.uses.UpdateKeptHome(ctx, next)
		}
		if err == nil && !wrote {
			err = errLossRaced
		}
		return err
	})
}

// keptHomeMemory keeps the records in this backend's memory, for a node with
// no fleet store, which runs no box.
type keptHomeMemory struct {
	kubeMeterMemory

	losses map[string]coord.KeptHome
}

func (m *keptHomeMemory) KeptHome(_ context.Context, turn string) (coord.KeptHome, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.losses[turn]
	return h, ok, nil
}

func (m *keptHomeMemory) CreateKeptHome(ctx context.Context, h coord.KeptHome) (bool, error) {
	h.Version = 0
	return m.UpdateKeptHome(ctx, h)
}

func (m *keptHomeMemory) UpdateKeptHome(_ context.Context, h coord.KeptHome) (bool, error) {
	if err := h.Validate(); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.losses[h.Turn].Version != h.Version {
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
