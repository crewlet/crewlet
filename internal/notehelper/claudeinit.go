package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/crewlet/crewlet/internal/claudesettings"
)

// runClaudeInit prints the init event of the Claude Code stream at -stream, as it stands
// there, and nothing where no whole line is one yet: the run's script looks again as the
// stream grows, until the exit status is [exitNothing], for a stream that will have none.
func runClaudeInit(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	event, past, err := claudeInitEvent(f.stream)
	if err == nil && event != nil {
		_, err = stdout.Write(event)
	}
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "notehelper: reading what Claude Code started with: %v\n", err)
		return exitError
	case past:
		return exitNothing
	}
	return exitDone
}

// claudeInitEvent is the first whole line of the stream at file that is an init event, nil
// for none, and whether the stream is past where one stands: Claude Code asks its model
// nothing before it, so behind a line of an answer or a result none comes. BY WHAT THE LINE
// SAYS, NOT WHERE IT STANDS OR HOW IT OPENS: Claude Code writes what a SessionStart hook did
// before it (measured on 2.1.358), with that hook's own output inside those lines.
func claudeInitEvent(file string) (event []byte, past bool, err error) {
	stream := recordTail{path: file, bound: engineLineBytes}
	err = stream.read(func(line []byte) {
		if event != nil || past {
			return
		}
		said := claudesettings.Members(line)
		switch claudesettings.Text(said["type"]) {
		case "system":
			if claudesettings.Text(said["subtype"]) == "init" {
				event = append([]byte(nil), line...)
			}
		case "assistant", "result":
			past = true
		}
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return event, past, err
}
