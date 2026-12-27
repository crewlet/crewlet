package boxrun

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// somewhere is an address that a box must not reach, which no case tries.
var somewhere = []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:443")}

// THE PROOF MAY COME A MOMENT AFTER THE BOX, since a pod is held to its policy only from
// then on: one found open at first is looked at again, and nobody has it before.
//
// Mutation: take the first look for the last, or hand the box over with it.
func TestABoxThatClosesIsWaitedFor(t *testing.T) {
	var tries []netip.AddrPort
	found := make(chan string)
	go func() {
		found <- "192.0.2.1:443 answers in it"
		found <- "192.0.2.1:443 answers in it"
		found <- ""
	}()
	b, err := Open(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
		return do(ctx, stdin, stdout, func(_ context.Context, unreached []netip.AddrPort, say func(string) error) {
			tries = unreached
			for range 3 {
				_ = say(<-found)
			}
		})
	}), aHelper, somewhere)
	if err != nil {
		t.Fatal(err)
	}
	child := childOf(t, "echo")
	child.Stdin = strings.NewReader("a question")
	out, err := b.Run(t.Context(), Job{Child: child})
	if err != nil || out.Stdout != "a question" || !slices.Equal(tries, somewhere) {
		t.Errorf("having tried %v it ran as %+v, %v", tries, out, err)
	}
	if _, err := b.Run(t.Context(), Job{Child: child}); err == nil || !strings.Contains(err.Error(), "had its run already") {
		t.Errorf("a second run in it: %v", err)
	}
}

// ONE THAT STAYS OPEN IS GIVEN UP AS THAT, once it had its time or whoever opened it is done
// waiting, and nothing of it is left.
//
// Mutation: say that it did not come up, or look for as long as anybody waits.
func TestABoxThatStaysOpenIsNotHandedOver(t *testing.T) {
	for name, waits := range map[string]time.Duration{"had its time": 5 * time.Minute, "waited for no longer": closesWithin / 2} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), waits)
				defer cancel()
				ended := false
				b, err := Open(ctx, boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
					defer func() { ended = true }()
					return do(ctx, stdin, stdout, func(ctx context.Context, _ []netip.AddrPort, say func(string) error) {
						keepLooking(ctx, func() string { return "10.96.0.1:443 answers in it" }, say)
					})
				}), aHelper, somewhere)
				if b != nil || !errors.Is(err, ErrOpen) || !strings.Contains(err.Error(), "10.96.0.1:443 answers") || !ended {
					t.Errorf("it is %v, %v, its command ended: %v", b, err, ended)
				}
				if waited := ctx.Err() != nil; waited != (waits < closesWithin) {
					t.Errorf("it was given up as its opener was done waiting: %v", waited)
				}
			})
		})
	}
}

// A BOX MAY STAND FOR LONG BEFORE ITS RUN, and is still closed by then or is there for none:
// one that opened is gone, and one that no longer says what it finds gets no run.
//
// Mutation: look once, or take an old look for a new one.
func TestAStandingBoxIsStillClosed(t *testing.T) {
	for name, one := range map[string]struct {
		later func(ctx context.Context) string
		want  string
	}{
		"closed": {func(context.Context) string { return "" }, "/nowhere"},
		"opens":  {func(context.Context) string { return "10.96.0.10:53 answers in it" }, "10.96.0.10:53 answers in it"},
		"says no more": {func(ctx context.Context) string {
			<-ctx.Done()
			return ""
		}, "it last said that its network is closed 1h"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, err := Open(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
					return do(ctx, stdin, stdout, func(ctx context.Context, _ []netip.AddrPort, say func(string) error) {
						n := 0
						keepLooking(ctx, func() string {
							if n++; n == 1 {
								return ""
							}
							return one.later(ctx)
						}, say)
					})
				}), aHelper, somewhere)
				if err != nil {
					t.Fatal(err)
				}
				defer b.Close()
				time.Sleep(time.Hour + lookAgain - time.Second) // its next look is due
				if gone := closed(b.Gone()); gone != (name == "opens") {
					t.Errorf("it is gone: %v", gone)
				}
				// No binary, so that a run that does begin says so at once.
				_, err = b.Run(t.Context(), Job{Child: childrun.Spec{Binary: "/nowhere", Env: []string{}, Grace: time.Second}})
				if err == nil || !strings.Contains(err.Error(), one.want) || strings.Contains(err.Error(), "was not started in a box") != (name != "closed") {
					t.Errorf("a run in it: %v, want %q", err, one.want)
				}
			})
		})
	}
}

// A RUN WHOSE BOX OPENS UNDER IT IS STOPPED, as any other is: with what it said by then, and
// with why.
//
// Mutation: look no more once the box has its run.
func TestARunWhoseBoxOpensIsStopped(t *testing.T) {
	// Nothing else ends the child, so one that is not stopped fails the case here.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	up := make(chan struct{})
	child := childOf(t, "stay")
	child.Grace = 300 * time.Millisecond
	child.Out = childrun.Stream{Kind: childrun.ReadToEnd, Keep: childrun.MaxOutput, OnLine: func(line string) {
		if strings.HasPrefix(line, "up ") {
			close(up)
		}
	}}
	b, err := Open(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
		return do(ctx, stdin, stdout, func(_ context.Context, _ []netip.AddrPort, say func(string) error) {
			_ = say("")
			<-up
			_ = say("10.0.0.7:80 answers in it")
		})
	}), aHelper, somewhere)
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.Run(ctx, Job{Child: child})
	if err != nil || !errors.Is(out.Cause, ErrOpen) || !strings.Contains(out.Cause.Error(), "10.0.0.7:80 answers in it") ||
		out.Exited || !strings.Contains(out.Stdout, "asked to stop") {
		t.Errorf("it ended as %+v, %v", out, err)
	}
}

// BEFORE ITS RUN A BOX IS ASKED NOTHING AND TOLD NOTHING: whatever is in it by then may say
// what it found of its network, and that alone.
func TestABoxWithoutARunIsRefusedTheRest(t *testing.T) {
	answered := make(chan error, 2)
	b, err := Open(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
		end := newBoxEnd(stdin, stdout)
		if err := end.send(ctx, pathNetwork, nil); err != nil {
			return err
		}
		answered <- end.send(ctx, pathOutput+"stdout", strings.NewReader("an answer"))
		answered <- end.send(ctx, pathNetwork+"?open="+strings.Repeat("x", maxSaid+1), nil)
		<-ctx.Done()
		return ctx.Err()
	}), aHelper, somewhere)
	if err != nil {
		t.Fatal(err)
	}
	for _, refused := range []string{"it was given no run yet", "more than a look finds"} {
		if err := <-answered; err == nil || !strings.Contains(err.Error(), refused) {
			t.Errorf("it was answered %v, want %q", err, refused)
		}
	}
	b.Close()
	if !closed(b.Gone()) {
		t.Error("a box that was closed is still there")
	}
}

// WHAT ANSWERS IS OPEN, whether it takes a connection or answers for a name; and what
// refuses is not, nor what says nothing.
//
// Mutation: try one of them alone.
func TestWhateverAnswersIsOpen(t *testing.T) {
	t.Parallel()
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })
	refused, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = refused.Close()
	server := func(answers bool) string {
		conn, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		go func() {
			for asked := make([]byte, 512); ; {
				n, from, err := conn.ReadFrom(asked)
				if err != nil {
					return
				}
				if !strings.HasSuffix(string(asked[:n]), "\nkubernetes\adefault\x03svc\acluster\x05local\x00\x00\x01\x00\x01") {
					t.Errorf("a name server was asked %q", asked[:n])
				}
				if answers {
					_, _ = conn.WriteTo([]byte{0, 1, 0x81, 0x83}, from)
				}
			}
		}()
		return conn.LocalAddr().String()
	}
	named, silent, closed := server(true), server(false), refused.Addr().String()
	for name, one := range map[string]struct {
		tcp, names []string
		want       string
	}{
		"nothing":                     {[]string{closed}, []string{silent, closed}, ""},
		"one that takes a connection": {[]string{closed, taken.Addr().String()}, []string{silent}, taken.Addr().String() + " answers in it (tcp)"},
		"one that answers for a name": {[]string{closed}, []string{silent, named}, named + " answers in it (udp)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := firstToAnswer(t.Context(), one.tcp, one.names); got != one.want {
				t.Errorf("it found %q, want %q", got, one.want)
			}
		})
	}
	if got := nameServers("# the cluster's\nsearch acme.svc.cluster.local\nnameserver 10.96.0.10\nnameserver fd00::a\noptions ndots:5\n"); strings.Join(got, " ") != "10.96.0.10:53 [fd00::a]:53" {
		t.Errorf("names are asked of %q", got)
	}
}
