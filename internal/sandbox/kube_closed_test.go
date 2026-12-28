package sandbox_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A question's box, as the engine asks for one.
var aClosedPod = sandbox.ClosedSpec{Dirs: []string{"/work"}, FilesBytes: 64 << 20, MemoryBytes: 512 << 20}

// closedCommand is one that runs in a closed box: it says "up" once it does, then what it is
// told, and ends with its input.
type closedCommand struct {
	name string
	in   *io.PipeWriter
	out  *bufio.Reader
	over chan error
}

// runClosed has boxes run one, and returns once it is up.
func (f *kubeFixture) runClosed(ctx context.Context, t *testing.T, boxes *sandbox.KubeBoxes) *closedCommand {
	t.Helper()
	stdin, in := io.Pipe()
	out, stdout := io.Pipe()
	c := &closedCommand{in: in, out: bufio.NewReader(out), over: make(chan error, 1)}
	go func() {
		c.over <- boxes.RunClosed(ctx, aClosedPod, []string{"/bin/sh", "-c", `echo "$1"; exec cat`, "sh", "it's up"},
			stdin, stdout, io.Discard)
		_ = stdout.CloseWithError(io.ErrUnexpectedEOF)
	}()
	t.Cleanup(func() { _ = in.Close() })
	if said, err := c.out.ReadString('\n'); err != nil || said != "it's up\n" {
		t.Fatalf("the command said %q, %v (%v)", said, err, <-c.over)
	}
	pods := f.cluster.Pods()
	if len(pods) != 1 {
		t.Fatalf("the cluster holds %q", pods)
	}
	c.name = pods[0]
	return c
}

// A CLOSED BOX IN A POD IS ITS COMMAND'S ALONE, and gone with it: nobody's run or check, no
// credential, its files bounded and of its memory, no more asked for than a harness needs,
// and counted as what it is, for as long as it was there.
//
// Mutations, each red: label it a run's, leave a directory's size or its medium out, ask for
// what a seat's box does, mount a token, or leave the pod.
func TestAClosedPodIsItsCommandsAlone(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	c := f.runClosed(t.Context(), t, f.boxes)
	pod, _ := f.cluster.Pod(c.name)
	if want := map[string]string{"crewlet.ai/box-owner": "f1eet/node-1"}; pod.Labels["crewlet.ai/box-for"] != "question" ||
		pod.Labels["app.kubernetes.io/component"] != "box" || len(pod.Annotations) != len(want) ||
		pod.Annotations["crewlet.ai/box-owner"] != want["crewlet.ai/box-owner"] {
		t.Errorf("it is labelled %v and says %v", pod.Labels, pod.Annotations)
	}
	box := pod.Spec.Containers[0]
	for what, ok := range map[string]bool{
		"its place": pod.Spec.RuntimeClassName != nil && *pod.Spec.RuntimeClassName == "gvisor" &&
			pod.Spec.NodeSelector["pool"] == "boxes" && len(pod.Spec.Tolerations) == 1,
		"its deadline": *pod.Spec.ActiveDeadlineSeconds == 3600,
		"its token":    !*pod.Spec.AutomountServiceAccountToken,
		"its rights": *box.SecurityContext.ReadOnlyRootFilesystem && !*box.SecurityContext.AllowPrivilegeEscalation &&
			slices.Equal(box.SecurityContext.Capabilities.Drop, []corev1.Capability{"ALL"}),
		"its variables": len(box.Env)+len(box.EnvFrom) == 0,
		"its size": box.Resources.Requests.Cpu().MilliValue() == 250 && box.Resources.Requests.Memory().Value() == 512<<20 &&
			box.Resources.Limits.Cpu().MilliValue() == 2000 && box.Resources.Limits.Memory().Value() == 512<<20,
	} {
		if !ok {
			t.Errorf("%s is not a closed box's: %+v", what, pod.Spec)
		}
	}
	files := map[string]string{}
	for _, m := range box.VolumeMounts {
		i := slices.IndexFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == m.Name })
		if empty := pod.Spec.Volumes[i].EmptyDir; empty != nil {
			files[m.MountPath] = string(empty.Medium) + " " + empty.SizeLimit.String()
		}
	}
	for _, dir := range []string{"/tmp", "/work", sandbox.KubeBoxStateDir} {
		if files[dir] != "Memory 64Mi" {
			t.Errorf("%s is %q, want 64 MiB of memory", dir, files[dir])
		}
	}
	runs, err := f.boxes.RunBoxes(t.Context())
	checks, checksErr := f.boxes.CheckBoxes(t.Context())
	if len(runs)+len(checks) != 0 || errors.Join(err, checksErr) != nil {
		t.Errorf("it is among the runs' boxes %v or the checks' %v (%v, %v)", runs, checks, err, checksErr)
	}
	if got := f.says(t, f.boxes); got.Questions != 1 || got.Runs+got.Checks != 0 {
		t.Errorf("a pass says %s", told(t, got))
	}

	f.cluster.Advance(20 * time.Second)
	if _, err := io.WriteString(c.in, "asked\n"); err != nil {
		t.Fatal(err)
	}
	if said, err := c.out.ReadString('\n'); err != nil || said != "asked\n" {
		t.Errorf("told something, it said %q, %v", said, err)
	}
	_ = c.in.Close()
	if err := <-c.over; err != nil {
		t.Errorf("it ended %v", err)
	}
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("it left %q", pods)
	}
	if got := f.totals(t); got != (coord.BoxMeterFigures{BoxMS: 20_000}) {
		t.Errorf("it is counted as %+v, want its 20 seconds", got)
	}
}

// A CLOSED BOX THAT RAN NOTHING SAYS WHY, and leaves no pod: a command's own exit, a cluster
// with no room, an answer that was lost, a box with no bound, one that the kernel ended.
//
// Mutation: take an exit for an answer, or leave the pod whose create was not answered.
func TestAClosedPodThatFailedSaysWhy(t *testing.T) {
	t.Parallel()
	run := func(f *kubeFixture, spec sandbox.ClosedSpec, script string) error {
		return f.boxes.RunClosed(t.Context(), spec, []string{"/bin/sh", "-c", script}, strings.NewReader(""), io.Discard, io.Discard)
	}
	for name, one := range map[string]struct {
		with func(f *kubeFixture)
		spec sandbox.ClosedSpec
		run  string
		want string
		is   error
	}{
		"its command's exit": {spec: aClosedPod, run: "exit 7", want: "exit status 7"},
		"no room":            {with: func(f *kubeFixture) { f.cluster.SetQuota(0) }, spec: aClosedPod, want: kubeNamespace, is: sandbox.ErrNoRoom},
		"an answer lost":     {with: func(f *kubeFixture) { f.cluster.Fail("create", "pods", 1, true) }, spec: aClosedPod, want: "create the box's pod"},
		"no bound":           {spec: sandbox.ClosedSpec{FilesBytes: 1 << 20}, want: "a bound on its files and its memory"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			if one.with != nil {
				one.with(f)
			}
			err := run(f, one.spec, one.run)
			if err == nil || !strings.Contains(err.Error(), one.want) || one.is != nil && !errors.Is(err, one.is) {
				t.Errorf("it ended %v, want %q", err, one.want)
			}
			if pods := f.cluster.Pods(); len(pods) != 0 {
				t.Errorf("it left %q", pods)
			}
		})
	}
	t.Run("out of memory", func(t *testing.T) {
		t.Parallel()
		f := newKube(t)
		c := f.runClosed(t.Context(), t, f.boxes)
		f.cluster.End(c.name, corev1.PodFailed, "OOMKilled")
		if err := <-c.over; err == nil || !strings.Contains(err.Error(), "its limit of 512 MiB of memory") {
			t.Errorf("it ended %v", err)
		}
	})
}

// A CLOSED BOX ENDS WITH WHOEVER WAITS FOR IT, up or not yet.
//
// Mutation: wait for a pod for as long as one may take, whatever the caller does.
func TestAClosedPodEndsWithItsCaller(t *testing.T) {
	t.Parallel()
	for name, up := range map[string]bool{"while it runs": true, "before its pod is ready": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			over := make(chan error, 1)
			if up {
				over = f.runClosed(ctx, t, f.boxes).over
				stop()
			} else {
				f.start = func(corev1.Pod) { stop() }
				over <- f.boxes.RunClosed(ctx, aClosedPod, []string{"cat"}, strings.NewReader(""), io.Discard, io.Discard)
			}
			if err := <-over; !errors.Is(err, context.Canceled) {
				t.Errorf("it ended %v", err)
			}
			if pods := f.cluster.Pods(); len(pods) != 0 {
				t.Errorf("it left %q", pods)
			}
		})
	}
}

// A CLOSED BOX WHOSE ENGINE IS GONE ENDS BY ITSELF, with the input that ended with it, so its
// pod holds no quota and the box meter removes it, whichever node that runs on.
//
// Mutation: have its own process sleep out its deadline.
func TestAClosedPodWithoutItsEngineEnds(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	c := f.runClosed(t.Context(), t, f.boxes)
	f.cluster.Fail("get", "pods", 1, false) // its engine never gets to delete it
	_ = c.in.Close()
	if err := <-c.over; err != nil {
		t.Errorf("it ended %v", err)
	}
	kubePoll(t, func() bool {
		pod, held := f.cluster.Pod(c.name)
		return held && pod.Status.Phase == corev1.PodSucceeded
	}, "its pod runs on")
	f.cluster.Advance(sandbox.KubeEndedGrace + time.Minute)
	meter(t, f.engineOf(t, "f1eet/node-2", f.uses))
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("the box meter left %q", pods)
	}
}
