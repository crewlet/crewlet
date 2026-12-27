package boxrun

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A FILE IS THERE BEFORE WHOEVER PUT IT GOES ON, whole however long it is, and the next one
// of its name takes its place: a child that asked for one reads it as soon as it has its
// answer. One that cannot be written is said, and stops no other. Runs that follow one
// another have one way in.
//
// Mutation: go on once a file is on its way, write it where it is read, or leave the way in
// to a run that is over.
func TestAFileIsPutWhileTheChildRuns(t *testing.T) {
	t.Parallel()
	dir, long := t.TempDir(), strings.Repeat("a line of an answer\n", 3<<20/20)
	puts, at := &Puts{}, Address{Network: "unix", Address: filepath.Join(shortDir(t), "s")}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	engine := answering(t, func(conn *net.UnixConn) {
		for _, content := range []string{long, "short"} {
			if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
				t.Error(err)
				return
			}
			if err := puts.Put(t.Context(), filepath.Join(dir, "file", "below"), []byte("x")); err == nil ||
				!strings.Contains(err.Error(), "not a directory") {
				t.Errorf("a file below a file: %v", err)
			}
			if err := puts.Put(t.Context(), filepath.Join(dir, "answers", "one.json"), []byte(content)); err != nil {
				t.Errorf("Put: %v", err)
			}
			_, _ = conn.Write([]byte{1})
		}
	})
	child := childOf(t, "asks", callAt+"="+at.Address)
	child.Dir = dir
	for range 2 {
		out, err := openAndRun(t.Context(), aBox(""), aHelper, Job{Child: child, Puts: puts, Forward: []Forward{{At: at, To: engine}}})
		if err != nil || out.ExitCode != 0 {
			t.Fatalf("it ended as %+v, %v", out, err)
		}
		if out.Stdout != long+"short" {
			t.Errorf("the child read %d bytes, ending in %q, want the %d of the one and then the other", len(out.Stdout),
				out.Stdout[max(0, len(out.Stdout)-30):], len(long))
		}
	}
	if left := filesIn(t, filepath.Join(dir, "answers")); len(left) != 1 || left["one.json"] != "short" {
		t.Errorf("the directory holds %d files, want the last one put alone", len(left))
	}
	if err := puts.Put(t.Context(), filepath.Join(dir, "late"), nil); !errors.Is(err, ErrNoChild) {
		t.Errorf("a file for a run that is over: %v", err)
	}
}

// WHOEVER PUTS A FILE WAITS FOR NO RUN THAT IS NOT THERE: none that has not begun, none
// that never asks for it once the caller has gone, and none whose box went with the file.
//
// Mutation: tell nothing of a run's end to those who wait.
func TestAFileForNobodyIsSaid(t *testing.T) {
	t.Parallel()
	puts := &Puts{}
	if err := puts.Put(t.Context(), "/a/file", nil); !errors.Is(err, ErrNoChild) {
		t.Errorf("a file for a run that has not begun: %v", err)
	}
	became := make(chan error, 1)
	_, err := openAndRun(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
		b := newBoxEnd(stdin, stdout)
		if err := begin(ctx, b); err != nil {
			return err
		}
		gone, leave := context.WithCancel(ctx)
		leave()
		if err := puts.Put(gone, "/a/file", nil); !errors.Is(err, context.Canceled) {
			t.Errorf("a caller that has gone was answered %v", err)
		}
		if _, err := openAndRun(ctx, aBox(""), aHelper, Job{Child: childOf(t, "echo"), Puts: puts}); err == nil ||
			!strings.Contains(err.Error(), "another run has its files") {
			t.Errorf("a second run was given the files of the first: %v", err)
			return errors.New("two runs have one way in")
		}
		go func() { became <- puts.Put(context.WithoutCancel(ctx), "/a/file", []byte("content")) }()
		file, err := b.ask(ctx, http.MethodPost, pathPut, nil)
		if err != nil {
			return err
		}
		if said, err := io.ReadAll(file); err != nil || string(said) != "\"/a/file\"\ncontent" {
			t.Errorf("the box was given %q, %v", said, err)
		}
		return errors.New("the box died")
	}), aHelper, Job{Child: childOf(t, "echo"), Puts: puts})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	select {
	case err := <-became:
		if !errors.Is(err, ErrNoChild) {
			t.Errorf("a file that went with its box: %v", err)
		}
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Error("whoever put a file that went with its box is waiting still")
	}
}
