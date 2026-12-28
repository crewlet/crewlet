package sandbox

import (
	"context"
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// WHY A KEPT HOME WENT OUTLIVES ITS CLAIM (ADR-0204). The claim is the home's
// record, so its deletion would leave the conversation's next turn nothing to
// read. The fleet's store holds one record per turn that left a home
// ([coord.KeptHomes]): written once the keep is on its claim, as a home gone by
// nobody's hand ([executorkeep.BoxGone]), and by whoever lets the home go with
// its reason, before the claim's delete, so a node that dies between the two
// leaves a reason beside a claim still kept, which the take reads first. A
// write that fails is logged and undoes nothing.

// A TAKEN HOME'S CLAIM SAYS SO WHILE ITS BOX LIVES, its record naming the taker,
// and goes with the box's pod where nothing keeps it. So `taken` is written at
// the take and again by whatever ends the box ([KubeBoxes.noteTook]), off the
// pod, which names the turn: a store down at the take, or a taker's node that
// restarted, still leaves it. `gone` stays only where the store refused every
// one of these writes, or the take's alone and the pod was then deleted outside
// the engine.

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
	if err := s.writeLoss(ctx, kubeCallBudget, retry.DefaultBackoff, turn, executorkeep.BoxGone,
		func(executorkeep.BoxLoss) bool { return false }); err != nil {
		log.WarnContext(ctx, "kubernetes_home_loss_unrecorded", "turn_id", turn, "error", err.Error(),
			"detail", "a claim deleted outside the engine is counted as a box that was not kept")
	}
}

// noteLoss records why the home turn left is not there for its next turn.
// TAKEN IS FINAL but for the turn that took it, whose own reason (storage no
// node reached, a last setup not known) says more and nothing replaces, or which
// gives the home back ([kubeClaims.noteBack]): a watch or an eviction that
// judged the claim before the take writes over neither.
func (s *kubeClaims) noteLoss(ctx context.Context, turn string, loss executorkeep.BoxLoss, byTaker bool) {
	s.noteLossOver(ctx, kubeCallBudget, retry.DefaultBackoff, turn, loss, byTaker)
}

// kubeTookRetry is how often a taker's end writes its home's record while the
// store refuses it, and kubeTookBudget how long it goes on: past one election
// of the store's leader ([jsprovision.Election]), which the take's own write
// would hold its launch to outlast, and two seconds for the write to reach the
// leader elected. Under half of [discardGrace], so the delete after it keeps
// the longer part of a teardown's time.
const (
	kubeTookRetry  = time.Second
	kubeTookBudget = jsprovision.Election + 2*time.Second
)

// noteTook records, as pod's box is torn down, why the home it took went: taken,
// or loss where its taker let it go for a reason of its own. The claim that
// said it was taken goes with the pod. The taker's own reason, once written,
// stays.
func (k *KubeBoxes) noteTook(ctx context.Context, pod *corev1.Pod, loss executorkeep.BoxLoss) {
	if turn := pod.Annotations[kubeAnnotateTook]; turn != "" && loss != "" {
		(&kubeClaims{boxes: k}).noteEnd(ctx, turn, loss)
	}
}

// noteEnd is [kubeClaims.noteLoss] of the home turn left, by the turn that took
// it as its box or its take ends: the last write of it, so it outwaits an
// election of the store's leader ([kubeTookBudget]). At most half of what ctx
// has left, so a store that is away delays the delete after it and never costs
// it.
func (s *kubeClaims) noteEnd(ctx context.Context, turn string, loss executorkeep.BoxLoss) {
	within := kubeTookBudget
	if deadline, ok := ctx.Deadline(); ok {
		within = min(within, time.Until(deadline)/2)
	}
	s.noteLossOver(ctx, within,
		wait.Backoff{Duration: s.boxes.homeWaits.took, Steps: int(kubeTookBudget / kubeTookRetry)},
		turn, loss, true)
}

// noteLossOver is [kubeClaims.noteLoss] tried as tries says, within within.
func (s *kubeClaims) noteLossOver(ctx context.Context, within time.Duration, tries wait.Backoff, turn string,
	loss executorkeep.BoxLoss, byTaker bool) {

	err := s.writeLoss(ctx, within, tries, turn, loss, func(held executorkeep.BoxLoss) bool {
		switch held {
		case executorkeep.BoxClaimUnreachable, executorkeep.BoxSetupUnknown, executorkeep.BoxUnstartable:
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
// All but a taker's end ([kubeClaims.noteEnd]) are four tries over a third of a
// second ([retry.DefaultBackoff]), within one API call's budget: they outlast
// the few writers of one record (its keep, its taker, the watches that judged
// it) and a connection's blip, not an outage, which would hold a launch and
// which the taker's end makes good. The wait between two ends with within too,
// as [retry.OnError]'s would not.
func (s *kubeClaims) writeLoss(ctx context.Context, within time.Duration, tries wait.Backoff, turn string,
	loss executorkeep.BoxLoss, replaces func(held executorkeep.BoxLoss) bool) error {

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), within)
	defer cancel()
	var refused error
	err := wait.ExponentialBackoffWithContext(ctx, tries, func(ctx context.Context) (bool, error) {
		refused = s.tryLoss(ctx, turn, loss, replaces)
		return refused == nil, nil
	})
	if err != nil && refused != nil {
		return refused // WHY THE LAST TRY FAILED, not that the tries ran out
	}
	return err
}

// tryLoss is one try of [kubeClaims.writeLoss].
func (s *kubeClaims) tryLoss(ctx context.Context, turn string, loss executorkeep.BoxLoss,
	replaces func(held executorkeep.BoxLoss) bool) error {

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
