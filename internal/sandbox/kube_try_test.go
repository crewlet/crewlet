package sandbox_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// tryKube is a cluster in whose pods the suite's git is, and two addresses of this machine: one that
// takes connections, and one that refuses them.
func tryKube(t *testing.T) (f *kubeFixture, taken, shut netip.AddrPort) {
	t.Helper()
	f = newKube(t)
	f.cluster.Bin = filepath.Dir(gittest.Require(t))
	at := func() (net.Listener, netip.AddrPort) {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l, l.Addr().(*net.TCPAddr).AddrPort() //nolint:errcheck,forcetypeassert // what net has for "tcp4"
	}
	mail, taken := at()
	go func() {
		for {
			conn, err := mail.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	gone, shut := at()
	_ = gone.Close()
	return f, taken, shut
}

// A POD IS LOOKED AT BEFORE ANYTHING OF AN AGENT'S IS IN IT, from inside, and each pod once: whoever comes
// back to its box doesn't ask again. Each address is tried beside the others, and one that answers holds
// up nobody until the time for the others is over. One that is refused is gone, its error is the box's,
// and so is one for a check, which runs what agents wrote too.
//
// Mutations, each red: ask once the box is handed on, or not for a check; leave the pod of a box that is
// refused; have the script's clock hold the exec.
func TestAPodIsLookedAtBeforeAnAgentIsInIt(t *testing.T) {
	t.Parallel()
	f, taken, shut := tryKube(t)
	asked, refused := 0, errors.New("it may not be used")
	opts := f.options("f1eet/node-1", f.uses)
	var no error
	opts.Admit = func(ctx context.Context, box sandbox.Inside) error {
		asked++
		pods := f.cluster.Pods()
		if len(pods) != 1 {
			t.Fatalf("the cluster holds %q", pods)
		}
		if in, err := os.ReadDir(f.cluster.Home(pods[0])); len(in) > 0 {
			t.Errorf("before it was looked at the box has %v, %v", in, err)
		}
		// AN HOUR for each, so a try that waits for its clock never ends here.
		got, err := box.Try(ctx, []netip.AddrPort{taken, shut, taken}, time.Hour)
		if want := []sandbox.Reach{sandbox.Reached, sandbox.TurnedAway, sandbox.Reached}; err != nil || !slices.Equal(got, want) {
			t.Errorf("from the pod the addresses are %q, %v; want %q", got, err, want)
		}
		return no
	}
	boxes, err := sandbox.NewKubeBoxes(opts)
	if err != nil {
		t.Fatal(err)
	}
	box, err := boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-1"})
	if err != nil || asked != 1 {
		t.Fatalf("a box that may be used is %v, %v, after %d questions", box, err, asked)
	}
	if _, err := boxes.Connect(t.Context(), box.ID()); err != nil || asked != 1 {
		t.Errorf("its next command has %v, after %d questions", err, asked)
	}
	if err := boxes.Kill(t.Context(), box.ID()); err != nil {
		t.Fatal(err)
	}
	no = refused
	for what, spec := range map[string]sandbox.Spec{"a run": {TurnID: "turn-2"}, "a check": {Check: "attempt-1"}} {
		asked, spec.Placement = 0, sandbox.Kubernetes
		if box, err := boxes.Create(t.Context(), spec); box != nil || !errors.Is(err, refused) || asked != 1 {
			t.Errorf("%s in a box that may not be used has %v, %v, after %d questions", what, box, err, asked)
		}
		if left := f.cluster.Pods(); len(left) > 0 {
			t.Errorf("%s leaves %q", what, left)
		}
	}
}

// AN ADDRESS THAT NOBODY ANSWERS AT IS ONE THAT THE POD DOESN'T REACH: most rules drop what they keep in, so
// this is how nearly every pod looks. Git waits for an answer without end, and the script ends it. A pod
// that can try nothing is something else, and an error.
//
// Mutation, red: let the exec end with another status than the script's.
func TestAPodThatHearsNothingIsKeptIn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		git  string
		want sandbox.Reach
	}{
		"a git that waits":     {"#!/bin/sh\nexec sleep 600\n", sandbox.Unanswered},
		"a git that is broken": {"#!/bin/sh\nexit 1\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			f.cluster.Bin = t.TempDir()
			if err := os.WriteFile(filepath.Join(f.cluster.Bin, "git"), []byte(tc.git), 0o700); err != nil { //nolint:gosec // a program, which has to be one that runs
				t.Fatal(err)
			}
			boxes, err := sandbox.NewKubeBoxes(f.options("f1eet/node-1", f.uses))
			if err != nil {
				t.Fatal(err)
			}
			err = boxes.TryFromPod(t.Context(), "", func(ctx context.Context, in sandbox.Inside) error {
				got, err := in.Try(ctx, []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:25")}, time.Second)
				if err == nil && got[0] != tc.want {
					t.Errorf("from the pod the address is %q, want %q", got[0], tc.want)
				}
				return err
			})
			if (err != nil) != (tc.want == "") {
				t.Errorf("the look came to %v", err)
			}
		})
	}
}

// ONE TRY THAT FAILS TAKES NOTHING FROM THE OTHERS: what a pod reaches is known, whatever became of the rest.
//
// Mutation, red: answer nothing beside an error.
func TestWhatIsReachedStandsBesideATryThatFails(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	f.cluster.Bin = t.TempDir()
	const git = "#!/bin/sh\ncase \"$2\" in *192.0.2.1:*) exit 1 ;; esac\necho 'packet: ls-remote> git-upload-pack' >&2\n"
	if err := os.WriteFile(filepath.Join(f.cluster.Bin, "git"), []byte(git), 0o700); err != nil { //nolint:gosec // a program, which has to be one that runs
		t.Fatal(err)
	}
	boxes, err := sandbox.NewKubeBoxes(f.options("f1eet/node-1", f.uses))
	if err != nil {
		t.Fatal(err)
	}
	if err := boxes.TryFromPod(t.Context(), "", func(ctx context.Context, in sandbox.Inside) error {
		got, err := in.Try(ctx, []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:25"), netip.MustParseAddrPort("192.0.2.2:25")}, time.Hour)
		if want := []sandbox.Reach{"", sandbox.Reached}; err == nil || errors.Is(err, sandbox.ErrNoGit) || !slices.Equal(got, want) {
			t.Errorf("from the pod the addresses are %q, %v; want %q and why the first can't be told", got, err, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// THE OPEN BOXES ARE THIS NODE'S OWN, OF AGENTS, for a run and for a check, and each can be asked as a new one
// is: another node asks its own, and nothing of an agent's is in a question's or a try's.
//
// Mutations, each red: leave out the checks; take every box there is, or one that isn't up.
func TestTheOpenBoxesCanBeAskedToo(t *testing.T) {
	t.Parallel()
	f, taken, _ := tryKube(t)
	cells := map[string]*sandbox.KubeBoxes{}
	for _, node := range []string{"node-1", "node-2"} {
		var err error
		if cells[node], err = sandbox.NewKubeBoxes(f.options("f1eet/"+node, f.uses)); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]bool{}
	for turn, node := range map[string]string{"turn-1": "node-1", "turn-2": "node-2"} {
		box, err := cells[node].Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: turn})
		if err != nil {
			t.Fatal(err)
		}
		want[box.ID()] = node == "node-1"
	}
	check, err := cells["node-1"].Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, Check: "attempt-1"})
	if err != nil {
		t.Fatal(err)
	}
	want[check.ID()] = true
	open, err := cells["node-1"].OpenBoxes(t.Context())
	if err != nil || len(open) != 2 {
		t.Fatalf("the open boxes are %+v, %v", open, err)
	}
	for _, box := range open {
		if got, err := box.Try(t.Context(), []netip.AddrPort{taken}, time.Hour); !want[box.ID] || err != nil || !slices.Equal(got, []sandbox.Reach{sandbox.Reached}) {
			t.Errorf("%s is one of them, and from it the address is %q, %v", box.ID, got, err)
		}
	}
	f.cluster.SetPod(check.ID(), func(p *corev1.Pod) { p.Status.Conditions = nil })
	if open, err := cells["node-1"].OpenBoxes(t.Context()); err != nil || len(open) != 1 || open[0].ID == check.ID() {
		t.Errorf("once one is no longer up they are %+v, %v", open, err)
	}
}

// A LOOK WITHOUT AN AGENT HAS A POD OF ITS OWN, under every rule that holds an agent's: by its labels, in its
// place, with its image. It is no run and no check, asks for little, ends by itself, and is gone afterwards,
// whatever came of the look.
//
// Mutations, each red: label it a question's, which another rule holds; leave it; have [KubeBoxesOptions.Admit]
// asked for it.
func TestALookHasAPodOfItsOwn(t *testing.T) {
	t.Parallel()
	f, taken, _ := tryKube(t)
	opts := f.options("f1eet/node-1", f.uses)
	opts.Admit = func(context.Context, sandbox.Inside) error { return errors.New("it was asked for") }
	boxes, err := sandbox.NewKubeBoxes(opts)
	if err != nil {
		t.Fatal(err)
	}
	why := errors.New("as found")
	err = boxes.TryFromPod(t.Context(), "worker-2", func(ctx context.Context, in sandbox.Inside) error {
		pods := f.cluster.Pods()
		if len(pods) != 1 {
			t.Fatalf("the cluster holds %q", pods)
		}
		pod, _ := f.cluster.Pod(pods[0])
		box := pod.Spec.Containers[0]
		if pod.Labels["crewlet.ai/box-for"] != "try" || pod.Labels["app.kubernetes.io/component"] != "box" ||
			pod.Labels["app.kubernetes.io/managed-by"] != "crewlet" || pod.Spec.NodeSelector["pool"] != "boxes" || box.Image != opts.Image {
			t.Errorf("it is labelled %v, on %v, with %s", pod.Labels, pod.Spec.NodeSelector, box.Image)
		}
		if cpu, memory := box.Resources.Limits.Cpu().MilliValue(), box.Resources.Limits.Memory().Value(); cpu > 500 || memory > 256<<20 || memory == 0 {
			t.Errorf("it may take %dm and %d bytes", cpu, memory)
		}
		if !slices.Equal(box.Command, []string{"sleep", "120"}) {
			t.Errorf("it runs %q, which has to end by itself", box.Command)
		}
		terms := pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
		if len(terms) != 1 || terms[0].MatchFields[0].Key != "metadata.name" || !slices.Equal(terms[0].MatchFields[0].Values, []string{"worker-2"}) {
			t.Errorf("it may run on %+v", terms)
		}
		for what, list := range map[string]func() (int, error){
			"runs":   func() (int, error) { l, err := boxes.RunBoxes(ctx); return len(l), err },
			"checks": func() (int, error) { l, err := boxes.CheckBoxes(ctx); return len(l), err },
		} {
			if n, err := list(); n != 0 || err != nil {
				t.Errorf("it is one of %d %s, %v", n, what, err)
			}
		}
		if got, err := in.Try(ctx, []netip.AddrPort{taken}, time.Hour); err != nil || !slices.Equal(got, []sandbox.Reach{sandbox.Reached}) {
			t.Errorf("from it the address is %q, %v", got, err)
		}
		return why
	})
	if !errors.Is(err, why) {
		t.Errorf("the look came to %v", err)
	}
	if left := f.cluster.Pods(); len(left) > 0 {
		t.Errorf("it leaves %q", left)
	}
}
