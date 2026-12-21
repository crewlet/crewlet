package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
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

// A TAKE CLOSED MID-COPY READS ITS SPOOL NO FURTHER: a take keeping its media
// apart whose session holds one payload twice, closed while the second reading
// copies the repeat's member from the spool (each layout: a thread file's
// line, an export), returns from its close with no file of the spool past the
// one the read in flight began read to its end, all the room its spool held
// given back at once, and its large slot and take slot given back. A repeat's
// member goes to the digest and the meter alone, which never fail a write, so
// only the scrub's own stop ends its copy. Not parallel.
//
// Mutation: drop the spool's endingRead in scrubTar or scrubDocument, and its
// case copies on to the member's end, draining the spool's later files.
func TestATakeClosedMidCopyReadsItsSpoolNoFurther(t *testing.T) {
	payload := mediaPayload(7, 3584<<10)
	var squeezed bytes.Buffer
	zw, err := gzip.NewWriterLevel(&squeezed, unitSpoolGzipLevel)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = zw.Write([]byte(payload))
	_ = zw.Close()
	// THE DRAIN HELD is the first past the first payload's member, so the
	// copy is in the repeat's, which spans at least one drain more.
	held := squeezed.Len()/segmentBytes + 1
	if (held+1)*segmentBytes+256<<10 > 2*squeezed.Len() {
		t.Fatalf("the premise: a payload spooled in %d bytes leaves no drain past the one held", squeezed.Len())
	}
	const session = "ses_0123456789abcdef0123456789abcdef"
	export := `{"info":{"id":"` + session + `"},"messages":[{"parts":[{"type":"file","mime":"image/png",` +
		`"url":"data:image/png;base64,` + payload + `"},{"type":"file","mime":"image/png",` +
		`"url":"data:image/png;base64,` + payload + `"}]}]}`
	for _, c := range []struct {
		name    string
		runner  *Runner
		record  string
		archive []byte
	}{
		{"a thread file's line", NewClaudeCode(), "id " + ctSession + "\ncontinued no\nrelease 2.1.322 (Claude Code)\n",
			cntArchive(t, cntThread(cntUser("", "u1", `"the brief"`)), tarMember{h: tar.Header{
				Name: "projects/p/s/subagents/agent-a1.jsonl", Mode: 0o600, Typeflag: tar.TypeReg},
				body: claudeRead(payload, true) + "\n"})},
		{"an export", NewOpenCode(), "id " + session + "\ncontinued no\nrelease opencode v" + openCodeRelease() +
			"\n", gzipOf(t, export)},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			inABubble(t, func(t *testing.T) {
				box := sandbox.NewFakeSandbox("box-1")
				p := PathsFor(box)
				box.Put(p.SessionRecord(), c.record)
				box.Put(p.SessionCapture(), string(c.archive))
				spool := &heldSpool{at: held, reached: make(chan struct{}), release: make(chan struct{})}
				taken, err := c.runner.TakeSession(t.Context(), box, sandbox.SessionTake{MaxBytes: 32 << 20,
					MediaApart: true, KeepPaceMiB: 64, Spool: spool.of(dir)})
				if err != nil || taken.Body == nil {
					t.Fatalf("the take: %v", err)
				}
				reading := make(chan error, 1)
				go func() {
					_, err := io.Copy(io.Discard, taken.Body)
					reading <- err
				}()
				<-spool.reached
				closed := make(chan error, 1)
				go func() { closed <- taken.Body.Close() }()
				synctest.Wait()
				close(spool.release)
				<-closed
				<-reading
				spool.mu.Lock()
				after, used := spool.after, spool.used
				spool.mu.Unlock()
				if len(after) != 1 || used != 0 {
					t.Errorf("after the take's close the spool gave back %v, holding %d bytes still; want all it "+
						"held given back at once, none of its later files read to their end", after, used)
				}
				if large, takes := len(collectionLargeReads), len(sessionTakes); large != 0 || takes != 0 {
					t.Errorf("once the take was closed, %d large slots and %d take slots are held, want none",
						large, takes)
				}
			})
		})
	}
}

// heldSpool is a take's spool room that holds the second reading at its at-th
// give, as it drains a file of the spool: reached closed as it begins, until
// release is closed. used is what the room holds, after every give past the
// held one.
type heldSpool struct {
	at               int
	reached, release chan struct{}

	mu      sync.Mutex
	spooled bool
	drains  int
	used    int64
	after   []int64
}

// of is the room, spooling in dir.
func (h *heldSpool) of(dir string) sandbox.SessionSpool {
	return sandbox.SessionSpool{Dir: dir, Rebuild: rebuildAnywhere,
		Take: func(n int64) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.used += n
			return nil
		},
		Give: func(n int64) {
			h.mu.Lock()
			h.used -= n
			hold := false
			if h.spooled {
				h.drains++
				hold = h.drains == h.at
				if h.drains > h.at {
					h.after = append(h.after, n)
				}
			}
			h.mu.Unlock()
			if hold {
				close(h.reached)
				<-h.release
			}
		},
		Spooled: func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.spooled = true
		},
	}
}
