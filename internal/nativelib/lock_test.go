package nativelib

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestMain dispatches the helper: a re-exec carrying the marker holds a lock
// and never runs the suite.
func TestMain(m *testing.M) {
	if dir := os.Getenv(holdLockEnv); dir != "" {
		os.Exit(runLockHolder(dir))
	}
	os.Exit(m.Run())
}

// holdLockEnv makes this test binary a holder of the lock on the directory it
// names, and tookMarker is what that holder prints once it has it.
const (
	holdLockEnv = "CREWLET_TEST_NATIVELIB_HOLD"
	tookMarker  = "TOOK-THE-LOCK"
)

// runLockHolder takes the lock on dir, says so, and keeps it until it is
// killed or, its parent gone, its stdin ends.
func runLockHolder(dir string) int {
	release, held := Lock(context.Background(), dir)
	if !held {
		return 1
	}
	defer release()
	fmt.Println(tookMarker)
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

// once is a context that has ended: a [Lock] under it asks one time and never
// waits.
func once(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// A KILLED HOLDER'S LOCK IS FREE, to the first ask of the next start. A store's
// rebuild is killed at its limits and an engine by its host, and a lock that
// outlived either would hold up every start on that host after it.
//
// Mutation: hold the lock as a directory (os.Mkdir), which nothing removes for
// a killed holder, and the next start is refused.
func TestAKilledHoldersLockIsFree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	holder := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") //nolint:gosec // os.Args[0] is this test binary
	holder.Env = append(os.Environ(), holdLockEnv+"="+dir)
	if _, err := holder.StdinPipe(); err != nil { // open until the holder is killed
		t.Fatal(err)
	}
	says, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(says).ReadString('\n'); strings.TrimSpace(line) != tookMarker {
		_ = holder.Process.Kill()
		_ = holder.Wait()
		t.Fatalf("the holder said %q (%v), never that it took the lock", line, err)
	}
	_, whileHeld := Lock(once(t), dir)
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait() // killed, as asked: gone once this returns

	if whileHeld {
		t.Fatal("a peer took the lock while its holder still had it")
	}
	release, held := Lock(once(t), dir)
	if !held {
		t.Fatal("a killed holder still held its lock")
	}
	release()
}

// A HELD LOCK IS WAITED FOR until its holder is done, so two starts on a cold
// cache are one that extracts and one that finds it extracted. In a bubble,
// since how long a peer waits is the clock's to say.
//
// Mutation: give up on a held lock at once.
func TestAHeldLockIsWaitedForUntilItsHolderIsDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		release, held := Lock(t.Context(), dir)
		if !held {
			t.Fatal("the first caller did not take the lock")
		}
		took := make(chan bool, 1)
		go func() {
			peer, held := Lock(t.Context(), dir)
			if held {
				peer()
			}
			took <- held
		}()
		time.Sleep(time.Minute)
		synctest.Wait()
		select {
		case held := <-took:
			t.Fatalf("a peer stopped waiting (held: %v) for a holder still at work", held)
		default:
		}
		release()
		if !<-took {
			t.Error("a peer gave up on a lock its holder had released")
		}
	})
}

// A WAIT ENDS WITH ITS CONTEXT, at once: a download called off while a peer
// holds the lock does not go on waiting for that peer.
//
// Mutation: wait for the context's deadline rather than its end.
func TestAWaitForTheLockEndsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		release, held := Lock(t.Context(), dir)
		if !held {
			t.Fatal("the first caller did not take the lock")
		}
		defer release()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		took := make(chan bool, 1)
		go func() {
			_, held := Lock(ctx, dir)
			took <- held
		}()
		synctest.Wait()
		calledOff := time.Now()
		cancel()
		if <-took {
			t.Error("a wait that was called off took a lock its holder still had")
		}
		if went := time.Since(calledOff); went != 0 {
			t.Errorf("a wait that was called off went on for %v", went)
		}
	})
}

// A LOCK THAT CANNOT BE TAKEN IS NOT WAITED FOR: no peer can hold one there,
// and the caller goes on unguarded rather than spend its bound first.
//
// Mutation: wait on every refusal, not on a held lock alone.
func TestALockThatCannotBeTakenIsNotWaitedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		notADirectory := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(notADirectory, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, held := Lock(ctx, notADirectory); held {
			t.Error("Lock claimed a lock it does not hold")
		}
		if ctx.Err() != nil {
			t.Error("a path that cannot hold a lock was waited on to the end")
		}
	})
}
