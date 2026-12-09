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

// transcript reads a Cursor archive ([cursorArchiveFormat]): its conversation,
// a message a line in the shape Grok Build's record takes ([grokReading]), as
// the session's entries. Any other member is passed
// unread.
func (CursorAgent) transcript(ctx context.Context, b *transcriptBuilder, archive io.Reader) error {
	tr := tar.NewReader(archive)
	b.handed.r = tr
	r := newGrokReading(b, bufio.NewReaderSize(&b.handed, lineChunkBytes))
	for {
		h, err := tr.Next()
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("%w: %w", errNotTar, err)
		}
		if !cursorHistoryMember(h.Name) {
			continue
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

// cursorHistoryMember reports whether an archive's member named name is a
// session's conversation: `cursor-history/<session>.jsonl`.
func cursorHistoryMember(name string) bool {
	parts := strings.Split(path.Clean(name), "/")
	return len(parts) == 2 && parts[0] == cursorArchiveDir && strings.HasSuffix(parts[1], ".jsonl") &&
		parts[1] != ".jsonl"
}
