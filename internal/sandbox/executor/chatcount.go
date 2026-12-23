package executor

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/jsonscan"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT A CONTINUATION'S FIRST REQUEST CARRIES, of a harness whose session is
// one file of lines, Qwen Code's chat file or Copilot CLI's journal: read off
// the one a capture's archive holds, or a job's box at its collection, a line
// at a time (qwencount.go, copilotcount.go). An upper bound of the figure the
// harness compares with its point before the brief, judged in the box the
// launch gets (qwenpoint.go, copilotpoint.go).

// errChatArchive is an archive that holds no one chat file the meter reads.
var errChatArchive = errors.New("executor: the archive holds no one chat file")

// errChatLine is a chat file line whose text outside its media runs past
// [codexRolloutLineMaxBytes], which no count reads past: its media are passed
// ([lineWalk.passImages]).
var errChatLine = errors.New("executor: a chat file line is past the bound a count reads")

// chatMemberLines walks the one regular member of the gzipped tar r that
// member names into c under large ([chatFileLines]); errChatArchive where the
// archive holds none of it or more than one.
func chatMemberLines(ctx context.Context, r io.Reader, member func(string) bool, c chatCounter,
	large *passBudget) error {

	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("%w: %w", errNotGzip, err)
	}
	tr := tar.NewReader(zr)
	read := false
	for {
		h, err := tr.Next()
		switch {
		case errors.Is(err, io.EOF) && read:
			return nil
		case errors.Is(err, io.EOF):
			return errChatArchive
		case err != nil:
			return fmt.Errorf("%w: %w", errNotTar, err)
		}
		if !member(h.Name) {
			continue
		}
		if read || h.Typeflag != tar.TypeReg {
			return errChatArchive
		}
		read = true
		if err := chatFileLines(ctx, tr, c, large); err != nil {
			return err
		}
	}
}

// chatFileLines walks r, one chat file, into c a line at a time on the notes
// walk ([lineWalk.setupNotes]), holding no line: a blank line passed over, a
// torn last one too but where its harness takes it up ([chatCounter.keepsTorn]),
// and one past [codexRolloutLineMaxBytes] failing the read, as the whole-line
// read took each ([codexLines]). ONCE C KEEPS MORE THAN ITS BASE it holds
// large's slot to the walk's end, waiting within ctx ([errLargeWait] where the
// wait ends), as a collection's pass keeping a thread's records does
// ([walkThread]).
func chatFileLines(ctx context.Context, r io.Reader, c chatCounter, large *passBudget) (err error) {
	held := false
	defer func() {
		if held {
			large.drop()
		}
	}()
	var w lineWalk
	w.setupNotes(bufio.NewReaderSize(r, lineChunkBytes), codexWalkBound)
	w.passImages()
	w.src.tee = c.tee(&w.trim)
	for n := 1; ; n++ {
		c.start()
		line, err := w.noteLine(ctx, func() error { return c.record(&w) })
		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			return fmt.Errorf("executor: reading chat file line %d: %w", n, err)
		case line.none, line.torn && (!c.keepsTorn() || !line.object && !line.past):
			return nil
		case line.past:
			return fmt.Errorf("%w: line %d", errChatLine, n)
		case !line.blank:
			c.line(line.object)
			if !held && c.pastBase() {
				if err := large.hold(ctx); err != nil {
					return err
				}
				held = true
			}
		}
		if line.ended {
			return nil
		}
	}
}

// chatCounter is a harness's count of its chat file, a line at a time on the
// walk ([chatFileLines]; [qwenCounting], [copilotCounting]): under marks, with
// taken bytes a take's scrub took out of the file put back where its rules
// read a size ([meterReading.unscrubbed]), 0 for a file as its box holds it.
type chatCounter interface {
	// tee is what the walk writes each line's bytes to, trim among them.
	tee(trim *lineTrim) io.Writer
	// start starts the record the next line holds.
	start()
	// record reads the line's record, its opening brace current, holding
	// what it reads until the line ends.
	record(w *lineWalk) error
	// line takes the line just read, no blank one: object says it is one
	// JSON object, read whole.
	line(object bool)
	// keepsTorn reports whether a resume takes up a last line that lacks its
	// break alone, one JSON object all the same, where a gate cuts any torn one
	// away ([tornCut]).
	keepsTorn() bool
	// pastBase reports whether the count keeps more than a read at its base
	// may hold ([meterBaseHeldBytes], [baseTierReadBytes]).
	pastBase() bool
	count(marks countMarks, taken int64) *sandbox.ResumedCount
}

// chatMeter is the take's meter of a chat archive r: c's count of the one
// chat file member names, by the rules of measured ([countChat]), under
// the take's large, and its count again with what the take's scrub took out
// ([meterReading.recount]).
func chatMeter(ctx context.Context, c chatCounter, r io.Reader, member func(string) bool,
	release, measured string, large *passBudget) (meterReading, error) {

	marks, err := countChat(release, measured, func() error { return chatMemberLines(ctx, r, member, c, large) })
	return meterReading{count: c.count(marks, 0), recount: &chatRecount{c: c, marks: marks}}, err
}

// chatRecount is a chat file's count, to be taken again with what a take's
// scrub took out ([meterReading.unscrubbed]): its counter, and its marks.
type chatRecount struct {
	c     chatCounter
	marks countMarks
}

// countChat walks a chat file into its counter with walk and is the marks of
// its count, by the rules of measured, the one release they were read in, or
// release itself for a counter that reads a file by its figures alone
// ([copilotCounting]): [sandbox.CountRelease] for a chat file another release
// wrote, [sandbox.CountUnread] with walk's error where it did not read every
// line (ctx's end among them).
func countChat(release, measured string, walk func() error) (countMarks, error) {
	var marks countMarks
	if release != measured {
		marks = marks.with(sandbox.CountRelease)
	}
	if err := walk(); err != nil {
		return marks.with(sandbox.CountUnread), err
	}
	return marks, nil
}

// chatCopyCount is what a job's harness counts the copy of its session its box
// holds at, read at the job's collection ([sandbox.MainThreadAsk.Count]) by
// the rules the take's meter counts a capture by: the chat file file names (""
// for none, [sandbox.CountUnread]) read whole within the read's wait. A box
// whose job continues it in place resumes that file, unscrubbed, so a relaunch
// continuing the copy, or a capture of it taken whole, is judged by this count
// ([sandbox.LaunchRecord.ResumedCount]); a release but measured counts
// nothing, nor does a file written to while it was read ([unchangedRecord]).
// err is why it did not read the file to its end, which leaves a summary c
// reads on the same walk unread ([summaryRead.failedBy]). large is the read's
// pass budget, whose large slot the count and the summary's words share
// ([summaryClaim]).
func chatCopyCount(ctx context.Context, box sandbox.Sandbox, file string, c chatCounter,
	release, measured string, large *passBudget) (count *sandbox.ResumedCount, err error) {

	if release != measured {
		return &sandbox.ResumedCount{Mark: sandbox.CountRelease},
			fmt.Errorf("the job ran release %q, and this build reads %s alone", release, measured)
	}
	if file == "" {
		return &sandbox.ResumedCount{Mark: sandbox.CountUnread}, errChatFile
	}
	r, err := box.OpenFile(ctx, file)
	if err != nil {
		return &sandbox.ResumedCount{Mark: sandbox.CountUnread}, err
	}
	defer func() { _ = r.Close() }()
	marks, err := countChat(release, measured, func() error { return chatFileLines(ctx, r, c, large) })
	if err = unchangedRecord(r, "the session's chat file", err); err != nil {
		marks = marks.with(sandbox.CountUnread)
	}
	return c.count(marks, 0), err
}

// errChatFile is a session no one chat file in its box names.
var errChatFile = errors.New("no one chat file in the box names the session")

// twice marks bit in seen, a reader's set of the members it read of one
// object, and reports whether it was set: A KEY WRITTEN TWICE leaves a
// count unread, since its whole-line decode merged an object written twice
// where the walk keeps the last, and no harness writes one.
func twice(seen *uint16, bit uint16) bool {
	again := *seen&bit != 0
	*seen |= bit
	return again
}

// byteTally counts the bytes a tee writes it.
type byteTally int64

func (t *byteTally) Write(p []byte) (int, error) {
	*t += byteTally(len(p))
	return len(p), nil
}

// sizedValue walks the value k begins with read, nil to pass it over, and is
// its size as written, as the whole-line decode held it raw: a container's
// from its opening token to its closing one; any other value's teed, which
// none may be while the value is read.
func (w *lineWalk) sizedValue(k jsonscan.Kind, read func() error) (int64, error) {
	if read == nil {
		read = func() error { return w.skip(k) }
	}
	if k == jsonscan.ObjectStart || k == jsonscan.ArrayStart {
		start := w.scan.Offset()
		if err := read(); err != nil {
			return 0, err
		}
		return w.scan.Offset() + 1 - start, nil
	}
	var n byteTally
	if err := w.scan.Tee(&n); err != nil {
		return 0, err
	}
	err := w.skip(k)
	return int64(n), err
}
