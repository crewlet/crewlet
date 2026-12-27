// Package native runs a module's program as an ordinary process, for whoever is writing
// it: they start it with the tools of its own language, and it reads the same lines and
// gets the same answers as in an engine (internal/module/host/protocol).
//
// NOTHING HOLDS SUCH A PROCESS. It reads its user's files, opens connections, and has no
// cap on its time or memory, all of which an engine's host takes from a program
// (internal/module/host). So this is a development tool's and never the engine's, which
// this package's own test holds internal/engine to.
//
// It is also the more lenient of the two. Nobody sees from outside how far a process has
// read: one that reads where nothing is owed to it waits until its run's context ends,
// and one that answers with a result still in the pipe gets away with it. An engine ends
// both.
package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// grace is how long a process has to end once its input did: time to write what a
// development tool keeps, such as a profile.
const grace = 2 * time.Second

// Run starts cmd, asks it one question over its standard input and output, and returns
// its answer. The rest of cmd is the caller's: its folder, its environment, and where
// its standard error goes. A run without an answer is a [protocol.Failed], a
// [protocol.Broken], ctx's own error, or how the process ended.
func Run(ctx context.Context, cmd *exec.Cmd, question json.RawMessage, calls protocol.Calls) (json.RawMessage, error) {
	more := make(chan struct{}, 1)
	talk, err := protocol.Begin(question, calls, func() {
		select {
		case more <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return nil, err
	}
	defer talk.End()
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// What a process it started keeps open does not keep this waiting.
	cmd.WaitDelay = grace
	if err = cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting the module's program: %w", err)
	}
	end := func() { _ = cmd.Process.Kill() }
	stop := context.AfterFunc(ctx, end)
	defer stop()
	over := make(chan struct{})
	var writing sync.WaitGroup
	writing.Go(func() { write(in, talk, more, over) })

	answer, err := hear(ctx, out, talk)
	close(over)
	late := time.AfterFunc(grace, end)
	status := cmd.Wait()
	late.Stop()
	writing.Wait()
	switch {
	case answer != nil:
		return answer, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case !errors.Is(err, io.EOF):
		return nil, err
	case status == nil:
		return nil, errors.New("the module's program ended without an answer")
	}
	return nil, fmt.Errorf("the module's program ended without an answer: %w", status)
}

// write hands the process each line as there is one, until the run is over, and then
// ends its input.
func write(in io.WriteCloser, talk *protocol.Talk, more, over <-chan struct{}) {
	defer func() { _ = in.Close() }()
	for {
		for line := talk.Say(protocol.MaxLine); line != nil; line = talk.Say(protocol.MaxLine) {
			if _, err := in.Write(line); err != nil {
				return // it reads no more, and its output says why
			}
		}
		select {
		case <-more:
		case <-over:
			return
		}
	}
}

// hear hands talk what the process writes, until that is an answer or an error.
func hear(ctx context.Context, out io.Reader, talk *protocol.Talk) (json.RawMessage, error) {
	buf := make([]byte, protocol.PieceBytes)
	for {
		n, err := out.Read(buf)
		if answer, heard := talk.Hear(ctx, buf[:n]); answer != nil || heard != nil {
			return answer, heard
		}
		if err != nil {
			return nil, err
		}
	}
}
