package sandbox

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// GiveBack has the home the take that wrote read holds wait for another turn as back
// says, for a take whose error says nothing of the home. box
// is the taker's box, ended here, "" for none left. The claim goes to no owner
// before box's pod goes, or the collector deletes it with the pod. Under a
// context of its own, since the take's having ended is one of its causes.
//
// ONLY WHERE IT IS STILL THIS TAKE'S, judged at the version each write is made
// over: one another turn took, or another launch of the same turn, is left as it
// is ([KeptBox.asRead]), with no error. After an error the home stays taken:
// only its own turn, launched again, takes it, or the sweep deletes it as a
// claim left behind ([kubeClaimOrphanAge]).
func (h *KubeHomes) GiveBack(ctx context.Context, read, back KeptBox, box string) error {
	ctx = context.WithoutCancel(ctx)
	if box != "" {
		if _, err := h.disown(ctx, read.claim, box); err != nil && !errors.Is(err, errClaimMoved) {
			return kubeRefusal(ctx, "give the taken home's claim back to no owner", err)
		}
		if err := h.Kill(ctx, box); err != nil {
			log.WarnContext(ctx, "kubernetes_box_not_removed", "sandbox_id", box, "error", err.Error(),
				"detail", "its home is given back; the next launch in it ends the pod")
		}
	}
	err := h.waitsAgain(ctx, read.claim, func(r *KeptBox) bool {
		if !r.asRead(read) {
			return false
		}
		r.TakenBy, r.Handed, r.Cut = "", back.Handed, back.Cut
		return true
	})
	if errors.Is(err, errClaimMoved) {
		return nil
	}
	return err
}

// Return implements [KeptBoxes]: the claim, which no pod may own, is named for the box it
// was kept from again.
func (s *kubeClaims) Return(ctx context.Context, read, back KeptBox) error {
	err := s.boxes.waitsAgain(ctx, read.claim, func(r *KeptBox) bool {
		if !r.asRead(read) {
			return false
		}
		*r = back
		return true
	})
	if errors.Is(err, errClaimMoved) {
		return fmt.Errorf("%w: box %s", errNotTaken, read.Box)
	}
	return err
}

// waitsAgain writes the record of the claim named name, which no pod owns, as back leaves
// it, waiting, dated on the API server's clock ([KeptBox.TriedAt]). One back refuses, or a
// pod owns, is [errClaimMoved], left as it is.
func (k *KubeBoxes) waitsAgain(ctx context.Context, name string, back func(*KeptBox) bool) error {
	bounded, cancel := context.WithTimeout(ctx, kubeUndoWait)
	defer cancel()
	records, noted, landed := &kubeClaims{boxes: k}, false, false
	err := kubeAgain(bounded, func() error {
		at, err := k.api.dated(bounded, func(ctx context.Context) error {
			_, readErr := k.claims().Get(ctx, name, metav1.GetOptions{})
			return readErr
		})
		if err != nil {
			return err
		}
		_, err = k.rewriteClaim(bounded, name, func(c *corev1.PersistentVolumeClaim) error {
			r, ok := claimRecord(c)
			taken := r.TakenBy != ""
			if !ok || claimOwner(c) != "" || !back(&r) {
				landed = noted && ok && !taken
				if noted && taken { // TAKEN SINCE, not this write landed unanswered
					records.noteLoss(ctx, r.Turn, executorkeep.BoxTaken, true)
				}
				return errClaimMoved
			}
			if !noted {
				records.noteBack(ctx, r.Turn)
				noted = true
			}
			r.TriedAt = at
			c.Labels[kubeLabelKeptBox] = r.Box
			return setClaimRecord(c, r)
		})
		return err
	})
	switch {
	case landed:
		return nil
	case err != nil && !errors.Is(err, errClaimMoved):
		return kubeRefusal(bounded, "take the taker's name off the kept home's claim", err)
	}
	return err
}

// givingHome has end end pod, told why the home pod took goes. One no job started in, its
// engine having died in the launch, goes back to waiting instead ([KubeBoxes.unstartedHome]).
// EVERY END OF A BOX THAT IS NOT ITS TAKER'S OWN GOES
// THROUGH HERE. An error before end is a home not known to be either: the pod stays, for a
// later end to judge.
func (k *KubeBoxes) givingHome(ctx context.Context, pod *corev1.Pod, end func(executorkeep.BoxLoss) error) error {
	loss := executorkeep.BoxTaken
	home, back, err := k.unstartedHome(ctx, pod)
	switch {
	case err != nil:
		return err
	case back:
		_, err = k.disown(ctx, home.claim, pod.Name)
		if back = err == nil; err != nil && !errors.Is(err, errClaimMoved) {
			return kubeRefusal(ctx, "keep the home from its pod's end", err)
		}
	case home.waiting() && home.Turn == pod.Annotations[kubeAnnotateTook]:
		loss = "" // GIVEN BACK BEFORE, so this end says nothing of it
	}
	err = end(loss)
	if back {
		// AFTER THE POD'S END, which writes the home as taken; unwritten, the sweep's.
		waits := home
		waits.TakenBy = ""
		if backErr := (&kubeClaims{boxes: k}).Return(ctx, home, waits); !errors.Is(backErr, errNotTaken) {
			err = errors.Join(err, backErr)
		}
	}
	return err
}

// unstartedHome is the home pod's box took and started no job in, by its claim's record,
// false for none: its work is its conversation's next turn's, so it waits again, with what
// it was handed on the record for that take's scan and the launch counted. A launch whose
// engine died has nobody else to give it back. An error is a claim that was not read,
// which says neither.
func (k *KubeBoxes) unstartedHome(ctx context.Context, pod *corev1.Pod) (KeptBox, bool, error) {
	name := pod.Annotations[kubeAnnotateClaim]
	if name == "" || pod.Annotations[kubeAnnotateTook] == "" {
		return KeptBox{}, false, nil
	}
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	claim, err := k.claims().Get(bounded, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return KeptBox{}, false, nil
	case err != nil:
		return KeptBox{}, false, kubeRefusal(ctx, "read whose the box's home is", err)
	}
	r, ok := claimRecord(claim)
	return r, ok && r.unstarted() && claimOwner(claim) == pod.UID, nil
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
