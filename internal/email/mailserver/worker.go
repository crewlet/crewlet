package mailserver

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"syscall"

	"github.com/crewlet/crewlet/internal/walled"
)

// WorkerCommand is the command of this binary that every process of this package runs as:
// `crewlet email-worker`. One name for the binary's dispatch, what a [Server] starts, and a
// test's binary ([DispatchIfWorker]).
const WorkerCommand = "email-worker"

// RunWorker is the whole of such a process: args are what stands behind [WorkerCommand]. It
// goes behind its walls and does what the engine that started it sends it.
func RunWorker(args []string) error { return walled.Run(WorkerCommand, args, work) }

// DispatchIfWorker runs this process as one of this package's where it was started as that,
// and ends it. For test binaries that stand in for the engine's.
func DispatchIfWorker() {
	if len(os.Args) < 2 || os.Args[1] != WorkerCommand {
		return
	}
	if err := RunWorker(os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		syscall.Exit(1)
	}
	// Not os.Exit, which under the race detector waits a second first.
	syscall.Exit(0)
}

// work is what a process does ([walled.Job]): one order, and then nothing more. NOTHING THAT
// FAILS HERE IS SAID, since the engine sees the process end without an answer.
func work(ctx context.Context, ch *walled.Channel, conn *net.TCPConn) {
	var do order
	if ch.Receive(ctx, &do) != nil {
		return
	}
	switch do.Job {
	case JobProof:
		prove(ctx, ch, do)
	case JobReading:
		read(ctx, ch, do)
	case JobDeliver:
		deliver(ctx, ch, conn, do.Visit)
	case JobTalk:
		talks(ctx, ch, conn, do.Caller)
	}
}

// whole is the email that comes next, of size bytes.
func whole(ctx context.Context, ch *walled.Channel, size int64) ([]byte, error) {
	email := bytes.NewBuffer(make([]byte, 0, size))
	_, err := ch.ReceiveStream(ctx, email, size)
	return email.Bytes(), err
}
