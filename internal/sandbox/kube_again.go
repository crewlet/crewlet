package sandbox

import (
	"context"
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crewlet/crewlet/internal/backoff"
)

// kubeAgainBase and kubeAgainCeiling space the calls of a start that asks an
// API server which is away again: the first soon after a dropped connection, and
// a server that takes a minute to restart asked every ten seconds, so a start
// goes on within that of its return.
const (
	kubeAgainBase    = 500 * time.Millisecond
	kubeAgainCeiling = 10 * time.Second
)

// kubeUndoWait bounds the undo of a taken home's claim: one call that hangs to
// its budget, and one that answers.
const kubeUndoWait = 2 * kubeCallBudget

// kubeAway reports whether err is the Kubernetes API not answering, or
// answering that it is busy, as [kubeRefusal] classes it: what the same call may
// get past a little later. A refusal of the engine's right, or of what it wrote,
// is not one, nor is a name already taken, or a claim another launch changed.
func kubeAway(err error) bool {
	if err == nil || errors.Is(err, errClaimMoved) || apierrors.IsAlreadyExists(err) {
		return false
	}
	var status apierrors.APIStatus
	return !errors.As(err, &status) || kubeBusy(status)
}

// kubeBackOff waits before a start's next call to an API server away for tries
// calls, false once ctx ends first.
func kubeBackOff(ctx context.Context, tries int) bool {
	pause := time.NewTimer(backoff.Jitter(backoff.Doubling(tries, kubeAgainBase, kubeAgainCeiling), 0.2))
	defer pause.Stop()
	select {
	case <-pause.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// kubeAgain makes call until the API server answers it or ctx ends, and answers
// its last error.
func kubeAgain(ctx context.Context, call func() error) error {
	for tries := 1; ; tries++ {
		if err := call(); !kubeAway(err) || !kubeBackOff(ctx, tries) {
			return err
		}
	}
}

// asking bounds the calls that give home, being taken, to its start's pod: the
// take's wait over all of them and over every start made on it
// ([kubeHome.ownBy]), so the pod owns the claim before a sweep would delete it as
// nobody's ([kubeClaimOrphanAge]). Any other start's calls each have their own
// budget alone.
func (k *KubeBoxes) asking(ctx context.Context, home *kubeHome) (context.Context, context.CancelFunc) {
	if !home.taking() {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, home.ownBy)
}

// ask makes one call of a start, again while the API server is away where the
// start takes a kept home ([kubeAgain]): failing it would cost the conversation
// its work. A new box has nothing to lose, and its launch is retried.
func (h *kubeHome) ask(ctx context.Context, call func() error) error {
	if !h.taking() {
		return call()
	}
	return kubeAgain(ctx, call)
}

// unmet is err, a step's own, or [claimUnreachable] where the API server was
// still away as the take's wait, ctx, ran out.
func (h *kubeHome) unmet(ctx context.Context, err error) error {
	why, _ := WhyOf(err)
	if !h.taking() || why != WhyProviderUnavailable || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return err
	}
	return claimUnreachable{err}
}

// createPod creates pod, for a start on home. EACH TRY AFTER THE FIRST LOOKS FOR
// IT, by the name this start alone drew: a create whose answer was lost may have
// landed, and the next would be refused, for its name or for the quota the first
// one fills.
func (k *KubeBoxes) createPod(ctx context.Context, home *kubeHome, pod *corev1.Pod) (*corev1.Pod, error) {
	var made *corev1.Pod
	tried := false
	err := home.ask(ctx, func() error {
		bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
		defer cancel()
		var err error
		if tried {
			made, err = k.pods().Get(bounded, pod.Name, metav1.GetOptions{})
			if !apierrors.IsNotFound(err) {
				return err
			}
		}
		tried = true
		made, err = k.pods().Create(bounded, pod, metav1.CreateOptions{})
		return err
	})
	return made, err
}

// createSecret creates secret, for a start on home. One there on a later try is
// the first's, whose answer was lost: it is named for the start's own pod.
func (k *KubeBoxes) createSecret(ctx context.Context, home *kubeHome, secret *corev1.Secret) error {
	tried := false
	return home.ask(ctx, func() error {
		bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
		defer cancel()
		_, err := k.api.Core.CoreV1().Secrets(k.opts.Namespace).Create(bounded, secret, metav1.CreateOptions{})
		if tried && apierrors.IsAlreadyExists(err) {
			return nil
		}
		tried = true
		return err
	})
}
