package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"
)

// errKubeUnopened is an exec the API server did not open in time. IT IS NO ANSWER, as
// any exec's error is ([KubeBoxes.lost]): never that the box refused.
var errKubeUnopened = errors.New("sandbox: the Kubernetes API did not open the exec")

// kubeOpening is how far an exec's opening is: waited on until the API server has upgraded
// the connection, which the stream's first use of its stdin or its output tells. OPENED OR
// GIVEN UP, whichever comes first, and never both: the command rides stdin, so one whose
// exec was given up is handed to nobody, however late the API server opens it.
type kubeOpening struct {
	state  atomic.Int32
	opened chan struct{}
}

const (
	kubeOpeningWaits int32 = iota
	kubeOpeningDone
	kubeOpeningGivenUp
)

// use marks the exec opened, and reports whether it may be used.
func (o *kubeOpening) use() bool {
	if o.state.CompareAndSwap(kubeOpeningWaits, kubeOpeningDone) {
		close(o.opened)
	}
	return o.state.Load() == kubeOpeningDone
}

// giveUp reports whether the exec was given up before it opened.
func (o *kubeOpening) giveUp() bool {
	return o.state.CompareAndSwap(kubeOpeningWaits, kubeOpeningGivenUp)
}

// kubeStdin and kubeOutput are an exec's streams, each use of which tells that it opened.
type kubeStdin struct {
	o *kubeOpening
	r io.Reader
}

func (s kubeStdin) Read(p []byte) (int, error) {
	if !s.o.use() {
		return 0, errKubeUnopened
	}
	return s.r.Read(p)
}

type kubeOutput struct {
	o *kubeOpening
	w io.Writer
}

func (s kubeOutput) Write(p []byte) (int, error) {
	if !s.o.use() {
		return 0, errKubeUnopened
	}
	return s.w.Write(p)
}

// kubeDialing is an exec's context with the deadline of its OPENING. client-go's dialer
// sets no limit of its own on the API server's answer to the upgrade: it gives the
// connection the context's deadline, which it lifts once that answer is there, and looks
// at no cancel meanwhile. Done stays the exec's own, so one that opened runs on past it.
type kubeDialing struct {
	context.Context
	by time.Time
}

func (d kubeDialing) Deadline() (time.Time, bool) { return d.by, true }

// streamOpened is stream, an exec's, with its opening bounded by within and nothing after it:
// what it runs may take as long as ctx lets it, and an API server that goes silent under it
// is found by client-go's ping, unanswered for a minute. A ctx that ends frees an opening
// at once; what is left of it ends by within.
func streamOpened(ctx context.Context, within time.Duration, stdin io.Reader, stdout, stderr io.Writer,
	stream func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) error) error {
	o := &kubeOpening{opened: make(chan struct{})}
	dialing := kubeDialing{Context: ctx, by: time.Now().Add(within)}
	ended := make(chan error, 1)
	go func() { ended <- stream(dialing, kubeStdin{o, stdin}, kubeOutput{o, stdout}, kubeOutput{o, stderr}) }()
	select {
	case err := <-ended:
		var late net.Error
		if o.giveUp() && errors.As(err, &late) && late.Timeout() {
			return fmt.Errorf("%w within %s: %w", errKubeUnopened, within, err)
		}
		return err
	case <-ctx.Done():
		if o.giveUp() {
			return ctx.Err()
		}
	case <-o.opened:
	}
	return <-ended
}
