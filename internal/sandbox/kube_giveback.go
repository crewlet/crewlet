package sandbox

import (
	"context"
	"errors"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/retry"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// GiveBack has kept's home, which the turn kept.TakenBy took, wait for another
// turn as its keep left it, for a take that ended on an error saying nothing of
// the home. box is the taker's box, ended here, "" for none left. In this order:
// the claim to no owner, or the collector deletes it with the box's pod; the
// pod; why the home is not there, gone by nobody's hand again; and the taker's
// name off the record. Under a context of its own, since the take's having
// ended is one of its causes.
//
// ONLY WHERE IT IS STILL THIS TAKE'S, judged at the version each write is made
// over: a home another turn took, or one the pod of another launch of the same
// turn owns, is left as it is, with no error. An error leaves the home named as
// taken: no other turn takes it, its own turn launched again does, and the sweep
// deletes it as a claim left behind ([kubeClaimOrphanAge]).
func (h *KubeHomes) GiveBack(ctx context.Context, kept KeptBox, box string) error {
	ctx = context.WithoutCancel(ctx)
	if box != "" {
		if _, err := h.disown(ctx, kept.claim, box); err != nil && !errors.Is(err, errClaimMoved) {
			return kubeRefusal(ctx, "give the taken home's claim back to no owner", err)
		}
		if err := h.Kill(ctx, box); err != nil {
			log.WarnContext(ctx, "kubernetes_box_not_removed", "sandbox_id", box, "error", err.Error(),
				"detail", "its home is given back; the next launch in it ends the pod")
		}
	}
	bounded, cancel := context.WithTimeout(ctx, kubeUndoWait)
	defer cancel()
	records, noted := &kubeClaims{boxes: h.KubeBoxes}, false
	err := kubeAgain(bounded, func() error {
		_, err := h.rewriteClaim(bounded, kept.claim, func(c *corev1.PersistentVolumeClaim) error {
			r, ok := claimRecord(c)
			if !ok || r.Turn != kept.Turn || r.TakenBy != kept.TakenBy || claimOwner(c) != "" {
				if noted && r.TakenBy != "" { // TAKEN SINCE, not this write landed unanswered
					records.noteLoss(ctx, kept.Turn, executorkeep.BoxTaken, true)
				}
				return errClaimMoved
			}
			if !noted {
				records.noteBack(ctx, kept.Turn)
				noted = true
			}
			r.TakenBy = ""
			c.Labels[kubeLabelKeptBox] = r.Box
			return setClaimRecord(c, r)
		})
		return err
	})
	if err != nil && !errors.Is(err, errClaimMoved) {
		return kubeRefusal(bounded, "take the taker's name off the kept home's claim", err)
	}
	return nil
}

// disown gives the claim named name, a taken home's, back to no owner where
// box's pod owns it, and names it for the box it was kept from again; one
// another pod owns, or none, is [errClaimMoved]. Asked again within
// [kubeUndoWait]: until it is written, the pod's end takes the home with it.
func (k *KubeBoxes) disown(ctx context.Context, name, box string) (*corev1.PersistentVolumeClaim, error) {
	bounded, cancel := context.WithTimeout(ctx, kubeUndoWait)
	defer cancel()
	var updated *corev1.PersistentVolumeClaim
	err := kubeAgain(bounded, func() (err error) {
		updated, err = k.rewriteClaim(bounded, name, func(c *corev1.PersistentVolumeClaim) error {
			if len(c.OwnerReferences) == 0 || c.OwnerReferences[0].Name != box {
				return errClaimMoved
			}
			c.OwnerReferences = nil
			if r, ok := claimRecord(c); ok {
				c.Labels[kubeLabelKeptBox] = r.Box
			}
			return nil
		})
		return err
	})
	return updated, err
}

// noteBack records that the home turn left waits again: gone by nobody's hand
// until a reason says otherwise, as its keep did ([kubeClaims.noteKept]), over
// the taken its take wrote. Unwritten, a home that goes later by another reason
// than a take is told as taken.
func (s *kubeClaims) noteBack(ctx context.Context, turn string) {
	if err := s.writeLoss(ctx, kubeCallBudget, retry.DefaultBackoff, turn, executorkeep.BoxGone,
		func(held executorkeep.BoxLoss) bool { return held == executorkeep.BoxTaken }); err != nil {
		log.WarnContext(ctx, "kubernetes_home_loss_unrecorded", "turn_id", turn, "error", err.Error(),
			"detail", "the home given back is recorded as taken still")
	}
}
