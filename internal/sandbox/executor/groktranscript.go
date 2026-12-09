package executor

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// transcript reads a Grok Build archive ([grokArchiveFormat]): each session's
// record, `<session>.jsonl` at the archive's top, a message a line in the
// shape the helper exports (Cursor's ConversationHistory, as Grok Build 2.0
// runs Cursor's harness underneath), read as a Cursor record is
// ([cursorReading]): the first its main thread and each subagent's, after it,
// a thread named by its session. Any other member, a session's store among
// them, is passed unread. Every record's lines count against
// [TranscriptBounds.ReadLines].
func (Grok) transcript(ctx context.Context, b *transcriptBuilder, archive io.Reader) error {
	tr := tar.NewReader(archive)
	b.handed.r = tr
	r := newCursorReading(b, bufio.NewReaderSize(&b.handed, lineChunkBytes))
	main := ""
	for {
		h, err := tr.Next()
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("%w: %w", errNotTar, err)
		}
		session, ok := grokRecordMember(h.Name)
		if !ok {
			continue
		}
		if main == "" {
			main = session
		}
		b.thread = ""
		if session != main {
			b.thread = session
		}
		if h.Typeflag != tar.TypeReg {
			if err := b.unread("a transcript of the harness's record is not a plain file in the archive, " +
				"and was not read"); err != nil {
				return err
			}
			continue
		}
		r.framed = 0
		r.lines.Reset(&b.handed)
		if err := r.member(ctx); err != nil {
			return err
		}
	}
}

// grokRecordMember is the session whose record an archive's member named name
// is, `<session>.jsonl` at the archive's top, and false for any other member.
func grokRecordMember(name string) (string, bool) {
	clean := path.Clean(name)
	session, ok := strings.CutSuffix(clean, ".jsonl")
	if !ok || session == "" || strings.ContainsAny(session, "/.") {
		return "", false
	}
	return session, true
}

// grokQueryOpen opens the tags Grok wraps a person's prompt in, which the
// helper takes off ([grok_helper.mjs]): the longest prefix a join keeps.
const grokQueryOpen = "<user_query>\n"
