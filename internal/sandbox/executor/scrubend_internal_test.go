package executor

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A TAKE CLOSED MID-SCRUB READS ITS ARCHIVE NO FURTHER: a take whose archive
// ends in compressible text (a text file; a thread file's line and a document,
// each read both ways after a unit that is no JSON), closed while a stream of
// the box serves a read past the archive's middle, returns from its close with
// the box read no further than that read, the stream's later bytes unread, no
// text closed after it (a close decides what a redaction still holds), and its
// large slot and take slot given back. The box's stream serves on after its
// close, so only the scrub's own stop ends its reads. Not parallel.
//
// Mutation: drop plainBound's check, and the scrub reads the box on; close a
// text on any of the three readings' errors, and a text closes after it.
func TestATakeClosedMidScrubReadsItsArchiveNoFurther(t *testing.T) {
	words := func(sep string) string {
		var b strings.Builder
		for i := 0; b.Len() < 2<<20; i++ {
			fmt.Fprintf(&b, "lorem ipsum dolor %07d sit amet%s", i, sep)
		}
		return b.String()
	}
	file := func(name, body string) tarMember {
		return tarMember{h: tar.Header{Name: name, Mode: 0o600, Typeflag: tar.TypeReg}, body: body}
	}
	for _, c := range []struct {
		name    string
		members []tarMember
	}{
		{"a text file", []tarMember{file("projects/p/s/tool-results/out.txt", words("\n"))}},
		{"a thread file's line", []tarMember{file("projects/p/s/subagents/agent-a1.jsonl",
			"not a record\n"+words("; ")+"\n")}},
		{"a document", []tarMember{file("projects/p/s/tool-results/a.json", "not a document"),
			file("projects/p/s/tool-results/b.json", words("; "))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			archive := cntArchive(t, cntThread(cntUser("", "u1", `"the brief"`)), c.members...)
			var ended atomic.Bool
			var closedAfter atomic.Int64
			textClosed = func() {
				if ended.Load() {
					closedAfter.Add(1)
				}
			}
			defer func() { textClosed = nil }()
			inABubble(t, func(t *testing.T) {
				box := sandbox.NewFakeSandbox("box-1")
				capture := PathsFor(box).SessionCapture()
				held := &heldStream{at: int64(len(archive)) / 2, reached: make(chan struct{}),
					release: make(chan struct{})}
				box.Streams = func(p string, r io.Reader) io.Reader {
					if p != capture {
						return r
					}
					return &heldRead{r: r, of: held}
				}
				taken, err := takeOf(t.Context(), box, archive)
				if err != nil || taken.Body == nil {
					t.Fatalf("the take: %v", err)
				}
				reading := make(chan error, 1)
				go func() {
					_, err := io.Copy(io.Discard, taken.Body)
					reading <- err
				}()
				<-held.reached
				if n := len(collectionLargeReads); n != 1 {
					t.Fatalf("mid-scrub of a member past the base, %d large slots are held, want one", n)
				}
				closed := make(chan error, 1)
				go func() { closed <- taken.Body.Close() }()
				synctest.Wait()
				ended.Store(true)
				close(held.release)
				<-closed
				<-reading
				if after := held.reads.Load() - held.heldAt.Load(); after != 0 {
					t.Errorf("after the take's close the scrub read the box %d more times, want none past the "+
						"read in flight", after)
				}
				if served := held.heldServed.Load(); served >= int64(len(archive)) {
					t.Errorf("the stream held served %d bytes of a %d-byte archive, want its later bytes unread",
						served, len(archive))
				}
				if n := closedAfter.Load(); n != 0 {
					t.Errorf("%d texts were closed after the take's close, want none", n)
				}
				if large, takes := len(collectionLargeReads), len(sessionTakes); large != 0 || takes != 0 {
					t.Errorf("once the take was closed, %d large slots and %d take slots are held, want none",
						large, takes)
				}
			})
		})
	}
}

// takeOf is a take of box, whose capture is archive, of ctSession's session,
// written by Claude Code 2.1.322.
func takeOf(ctx context.Context, box *sandbox.FakeSandbox, archive []byte) (sandbox.TakenSession, error) {
	p := PathsFor(box)
	box.Put(p.SessionRecord(), "id "+ctSession+"\ncontinued no\nrelease 2.1.322 (Claude Code)\n")
	box.Put(p.SessionCapture(), string(archive))
	return NewClaudeCode().TakeSession(ctx, box, sandbox.SessionTake{MaxBytes: 32 << 20,
		Spool: unboundSpool(os.TempDir())})
}

// heldStream is what a box's streams of one file serve: the first read that
// begins once its stream has served at bytes is held, reached closed as it
// begins, until release is closed. reads counts every stream's reads, heldAt
// is the held one's, heldServed what its stream served in all.
type heldStream struct {
	at                        int64
	reached, release          chan struct{}
	reads, heldAt, heldServed atomic.Int64
}

// heldRead is one stream of a [heldStream]'s file, served bytes so far.
type heldRead struct {
	r      io.Reader
	of     *heldStream
	served int64
	held   bool
}

func (h *heldRead) Read(p []byte) (int, error) {
	s := h.of
	n := s.reads.Add(1)
	if s.heldAt.Load() == 0 && h.served >= s.at {
		s.heldAt.Store(n)
		h.held = true
		close(s.reached)
		<-s.release
	}
	k, err := h.r.Read(p)
	h.served += int64(k)
	if h.held {
		s.heldServed.Store(h.served)
	}
	return k, err
}
