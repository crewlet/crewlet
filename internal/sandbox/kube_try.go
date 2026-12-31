package sandbox

import (
	"context"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crewlet/crewlet/internal/shellword"
)

// WHAT A BOX IN THE CLUSTER REACHES IS FOUND OUT FROM INSIDE IT, before anything of an agent's is there.
// What keeps a box from an address is a rule of the namespace's (NetworkPolicy), which the API
// server takes from anybody, though the cluster's network plugin may not carry it out, or only on
// some machines, or a moment after the pod is up. A container's network is its machine's, so one
// try there says it of all ([Local.TryAddress]); here each pod is asked for itself, once.

// Inside is a box in the cluster as it is from inside.
type Inside struct {
	// ID is its name, and On the machine of the cluster that it is on.
	ID, On string
	// Try is how far it comes with each of to, all of them tried at once, for so long at most. WHAT THE
	// OTHERS CAME TO STANDS BESIDE AN ERROR, which is only of those that have "" for an answer.
	Try func(ctx context.Context, to []netip.AddrPort, within time.Duration) ([]Reach, error)
}

// Admit is asked of a box before it is used. Its error is why it may not be.
type Admit func(ctx context.Context, box Inside) error

// kubeTryScript is [tryScript] in a pod that goes on afterwards: an exec lasts as long as anything holds its
// output, and what is left must not end a process that has the same number by then.
const kubeTryScript = `git ls-remote "$1" & try=$!; { sleep "$2"; kill "$try"; } > /dev/null 2>&1 & late=$!
wait "$try"; said=$?; kill "$late" 2> /dev/null; exit "$said"`

// inside is b for whoever has to admit it.
func (b *kubeBox) inside(pod *corev1.Pod) Inside {
	return Inside{ID: b.id, On: pod.Spec.NodeName, Try: b.tries}
}

// OpenBoxes is every box of this node's for a run or a check that is up, for whoever didn't ask it before
// its agent was in it. THAT ONE IS THERE BY NOW and could answer in its box's place, so it is no proof
// against one that lies.
func (k *KubeBoxes) OpenBoxes(ctx context.Context) ([]Inside, error) {
	var out []Inside
	for _, purpose := range []string{kubeForRun, kubeForCheck} {
		pods, err := k.list(ctx, purpose)
		if err != nil {
			return nil, err
		}
		for i := range pods {
			if podReady(&pods[i]) {
				out = append(out, k.boxOf(&pods[i]).inside(&pods[i]))
			}
		}
	}
	return out, nil
}

// tries is [Inside.Try], each an exec of its own.
func (b *kubeBox) tries(ctx context.Context, to []netip.AddrPort, within time.Duration) ([]Reach, error) {
	ctx, cancel := context.WithTimeout(ctx, within+tryStarts)
	defer cancel()
	out, errs := make([]Reach, len(to)), make([]error, len(to))
	var all sync.WaitGroup
	for i, at := range to {
		all.Go(func() {
			var stdout, stderr capture
			code, err := b.run(ctx, kubeTry(at, within), nil, &stdout, &stderr)
			if err == nil {
				out[i], err = reachOf(ExecResult{ExitCode: code, Stderr: stderr.String()})
			}
			errs[i] = err
		})
	}
	all.Wait()
	return out, errors.Join(errs...)
}

// kubeTry is the script that tries one address, with nothing of the box's in its way ([tryEnv]). IT ENDS THE
// EXEC WITH ITS OWN STATUS, which is all that tells silence from a try that failed: the frame has a
// command of its own behind each script ([frameEnd]), which always ends well.
func kubeTry(at netip.AddrPort, within time.Duration) string {
	return "cd /tmp && exec env " + strings.Join(tryEnv, " ") + " sh -c " + shellword.Quote(kubeTryScript) + " try " +
		shellword.Quote("git://"+at.String()+"/x") + " " + strconv.Itoa(max(1, int(within/time.Second))) + " < /dev/null"
}

// TryFromPod has admit look from a pod of its own, which is made as an agent's is in all that has to do
// with its network, and returns once that is gone. It is on the machine called on, or where the cluster
// puts it where that is "". An error is admit's, or that there was no pod: [ErrUnplaced] where no
// machine took it in the time that an agent's has.
func (k *KubeBoxes) TryFromPod(ctx context.Context, on string, admit Admit) error {
	name, err := kubeBoxName()
	if err != nil {
		return err
	}
	pod := k.tryPod(name)
	if on != "" {
		pod.Spec.Affinity = onlyOn(on)
	}
	return k.inOwnPod(ctx, pod, func(ready *corev1.Pod, box *kubeBox) error { return admit(ctx, box.inside(ready)) })
}

// onlyOn has a pod run on the machine called name or nowhere. The scheduler still has its say, unlike
// with a pod that names its machine itself, which a full one kills.
func onlyOn(name string) *corev1.Affinity {
	return &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
		NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{{
			Key: metav1.ObjectNameField, Operator: corev1.NodeSelectorOpIn, Values: []string{name}}}}}}}}
}

const (
	// kubeTryLasts is how many seconds the pod of a try lasts by itself, for an engine that is gone
	// before it has taken it away: what its tries take, over again.
	kubeTryLasts = 120

	// kubeTryMemory is what it may have, in MiB: git's few and a shell's, ten times over.
	kubeTryMemory = 128
)

// tryPod is the pod of a try named name. ITS LABEL SAYS WHAT IT IS FOR, which is no question, so every
// rule that holds an agent's box holds it.
func (k *KubeBoxes) tryPod(name string) *corev1.Pod {
	size := KubeSize{CPUMillicores: min(kubeClosedCPU, k.opts.Ceiling.CPUMillicores), MemoryMiB: min(kubeTryMemory, k.opts.Ceiling.MemoryMiB)}
	pod := kubePod{
		name: name, purpose: kubeForTry, annotations: map[string]string{},
		command: []string{"sleep", strconv.Itoa(kubeTryLasts)}, dir: "/tmp", grace: 1, requests: size, limits: size,
	}
	pod.keepInMemory(1<<20, KubeBoxStateDir, "/tmp")
	return k.podOf(pod)
}
