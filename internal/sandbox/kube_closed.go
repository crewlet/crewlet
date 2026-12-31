package sandbox

import (
	"context"
	"io"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CLOSED BOX IN A POD is [Local.RunClosed]'s in the cluster: made for one command of the
// engine's own, and gone with it. It is the pod that an agent's box is but for whose it is,
// nobody's, so nothing comes back to it and nothing it used sizes a seat's.
//
// ITS NETWORK IS CLOSED BY A POLICY OF THE NAMESPACE'S, which selects it by what it is for, and
// NOT BY ANYTHING HERE. A pod is made with a network, some plugins apply a policy only a moment
// after it is up, and a namespace may have none. So the command finds out for itself, and is
// told nothing before (internal/providers/llm/harness/boxrun).

const (
	// kubeClosedHeld is the pipe that a closed box's command holds open while it runs.
	kubeClosedHeld = KubeBoxStateDir + "/held"

	// kubeClosedWait is how many seconds a closed box waits for its command: the engine
	// sends it as soon as it sees the pod ready, and none comes from one that is gone.
	kubeClosedWait = 60

	// kubeClosedCPU is what one asks for, in thousandths of a processor: a harness waits
	// for its model most of the time, and starts within a second on this much alone.
	kubeClosedCPU = 250
)

// kubeClosedMain is a closed box's own process, which ends with its command, or after wait
// seconds without one. SO AN ENGINE THAT IS GONE LEAVES A POD THAT ENDS, with no sweep of
// its own: the command's streams end with the engine, and it with them.
func kubeClosedMain(wait int) string {
	return "mkfifo " + kubeClosedHeld + " || exit 1\n" +
		"{ sleep " + strconv.Itoa(wait) + "; : > " + kubeClosedHeld + "; } < /dev/null > /dev/null 2>&1 &\n" +
		"exec cat " + kubeClosedHeld
}

// kubeClosedScript runs argv while it holds the pipe, which it keeps from argv: what that
// leaves running would hold the box. ITS LAST LINE KEEPS THE SHELL, which otherwise becomes
// argv and lets go of the pipe.
func kubeClosedScript(argv []string) string {
	words := make([]string, len(argv))
	for i, word := range argv {
		words[i] = shellword.Quote(word)
	}
	return "until [ -p " + kubeClosedHeld + " ]; do sleep 0.05 2> /dev/null || sleep 1; done\n" +
		"exec 9> " + kubeClosedHeld + "\n" +
		strings.Join(words, " ") + " 9>&-\n" +
		"exit $?"
}

// RunClosed runs argv in a closed box of its own from the backend's image, waiting for its pod
// for as long as ctx lets it, and returns once the pod is deleted. An error is a command that
// never ran or exited other than 0. ctx's end ends the box.
func (k *KubeBoxes) RunClosed(ctx context.Context, spec ClosedSpec, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := spec.check(argv); err != nil {
		return err
	}
	name, err := kubeBoxName()
	if err != nil {
		return err
	}
	return k.inOwnPod(ctx, k.closedPod(name, spec), func(_ *corev1.Pod, box *kubeBox) error {
		code, err := box.run(ctx, kubeClosedScript(argv), stdin, stdout, stderr)
		if err == nil && code != 0 {
			err = closedExit(code)
		}
		return err
	})
}

// inOwnPod makes pod, has use what it has to do in it once it is up, and returns once it is gone.
func (k *KubeBoxes) inOwnPod(ctx context.Context, pod *corev1.Pod, use func(ready *corev1.Pod, box *kubeBox) error) error {
	made, err := k.createPod(ctx, nil, pod)
	if err != nil {
		if kubeAway(err) {
			k.remove(context.WithoutCancel(ctx), pod.Name, "") // ITS ANSWER LOST, it may have landed
		}
		return k.createRefusal(ctx, err)
	}
	defer k.endClosed(context.WithoutCancel(ctx), pod.Name)
	ready, err := k.awaitReady(ctx, made, nil, nil)
	if err != nil {
		return err
	}
	return use(ready, k.boxOf(ready))
}

// MaxRun is how long any of its boxes may last, from when its pod starts.
func (k *KubeBoxes) MaxRun() time.Duration { return time.Duration(k.opts.MaxRunSeconds) * time.Second }

// endClosed deletes a closed box's pod, counted to its end as any box's is. ONE THAT STAYS is
// said and left: it has ended by itself, and the box meter removes it ([KubeEndedGrace]).
func (k *KubeBoxes) endClosed(ctx context.Context, name string) {
	ctx, cancel := context.WithTimeout(ctx, closedRemoval)
	defer cancel()
	if err := k.Kill(ctx, name); err != nil {
		log.WarnContext(ctx, "kubernetes_closed_box_left", "sandbox_id", name, "error", err.Error())
	}
}

// closedPod is the pod of a closed box named name: what spec bounds, in the shape of every box's.
// ITS FILES ARE ITS MEMORY, as in a container: a full one refuses the next write, where the
// machine's disk would have the whole pod evicted, and nothing of them is left on it.
func (k *KubeBoxes) closedPod(name string, spec ClosedSpec) *corev1.Pod {
	limits := KubeSize{CPUMillicores: k.opts.Ceiling.CPUMillicores,
		MemoryMiB: min(int(spec.MemoryBytes>>20), k.opts.Ceiling.MemoryMiB)}
	pod := kubePod{
		name: name, purpose: kubeForQuestion, annotations: map[string]string{},
		command: []string{"/bin/sh", "-c", kubeClosedMain(kubeClosedWait)}, dir: "/tmp",
		// NOTHING IN IT IS WORTH A LONGER GOODBYE.
		grace:    1,
		requests: KubeSize{CPUMillicores: min(kubeClosedCPU, limits.CPUMillicores), MemoryMiB: limits.MemoryMiB},
		limits:   limits,
	}
	pod.keepInMemory(spec.FilesBytes, append([]string{KubeBoxStateDir, "/tmp"}, spec.Dirs...)...)
	return k.podOf(pod)
}

// keepInMemory has what is written to each of dirs lie in the pod's memory, up to so many bytes in each.
func (p *kubePod) keepInMemory(bytes int64, dirs ...string) {
	for i, dir := range dirs {
		p.mount(corev1.Volume{Name: "files-" + strconv.Itoa(i), VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory,
				SizeLimit: resource.NewQuantity(bytes, resource.BinarySI)}}}, dir)
	}
}
