package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// What codex-end-work says on stdout, one word: nothing of the run's is left
// running, or a sub-agent of it still works.
const (
	workOver   = "over"
	workActive = "active"
)

// endWorkBound bounds codex-end-work: Codex ends a command by a kill, and one
// still listed long after is one it cannot end.
const endWorkBound = 30 * time.Second

// runCodexEndWork is -adapter codex-end-work, for a run whose server goes on
// past its last turn: it ends the commands the run on -thread-file left running,
// its sub-agents' too, over -socket. A SUB-AGENT STILL AT WORK IS NOT ENDED, since
// Codex hands an interrupted one's end to the run's agent in one more request
// (measured on 0.171.0): it says so, and the script stops the server, which ends
// both. Exit 1 where it cannot tell, saying why.
func runCodexEndWork(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	if f.socket == "" || f.threadFile == "" {
		fmt.Fprintln(stderr, "notehelper: codex-end-work takes -socket, the app-server's unix socket, and "+
			"-thread-file, the file holding the run's thread id")
		return exitUsage
	}
	said, err := func() (string, error) {
		bounded, cancel := context.WithTimeout(ctx, endWorkBound)
		defer cancel()
		thread, err := readThread(f.threadFile)
		if err != nil {
			return "", err
		}
		conn, err := dialSocket(bounded, f.socket, defaultPacing)
		if err != nil {
			return "", err
		}
		a, err := openHoldSession(bounded, conn, defaultPacing)
		if err != nil {
			return "", errors.Join(err, conn.Close())
		}
		defer a.close()
		return endWork(bounded, a, thread, defaultPacing)
	}()
	if err == nil {
		_, err = fmt.Fprintln(stdout, said)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: ending what the run left running: %v\n", err)
		return exitError
	}
	return exitDone
}

// endWork ends the commands of thread's run and says what is left, once a look
// finds none: Codex answers before it has ended them.
func endWork(ctx context.Context, a *appServer, thread string, p pacing) (string, error) {
	for wait := time.Duration(0); ; {
		threads, err := loadedThreads(ctx, a)
		if err != nil {
			return "", err
		}
		run := []string{thread}
		for id := range threads {
			if id == thread || !descends(id, thread, threads) {
				continue
			}
			if threads[id].Status.Type == "active" {
				return workActive, nil
			}
			run = append(run, id)
		}
		left := 0
		for _, id := range run {
			shells, err := backgroundTerminals(ctx, a, id)
			if err != nil {
				return "", err
			}
			if len(shells) == 0 {
				continue
			}
			left += len(shells)
			if _, err = a.call(ctx, "thread/backgroundTerminals/clean", map[string]any{"threadId": id}); err != nil {
				return "", fmt.Errorf("ending what thread %s left running: %w", id, err)
			}
		}
		if left == 0 {
			return workOver, nil
		}
		if wait = next(wait, p.waitFirst, p.waitMost); !sleep(ctx, wait) {
			return "", fmt.Errorf("%d commands still run: %w", left, ctx.Err())
		}
	}
}
