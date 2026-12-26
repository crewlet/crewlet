package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
)

// runClaudeInit prints the init event of the Claude Code stream at -stream, as it stands
// there, and nothing where no whole line is one yet: the run's script looks again as the
// stream grows.
func runClaudeInit(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	event, err := claudeInitEvent(f.stream)
	if err == nil && event != nil {
		_, err = stdout.Write(event)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: reading what Claude Code started with: %v\n", err)
		return exitError
	}
	return exitDone
}

// claudeInitEvent is the first whole line of the stream at file that is an init event, nil
// for none. BY WHAT THE LINE SAYS, NOT WHERE IT STANDS OR HOW IT OPENS: Claude Code writes
// what a SessionStart hook did before it (measured on 2.1.358), with that hook's own output
// inside those lines.
func claudeInitEvent(file string) (event []byte, err error) {
	stream := recordTail{path: file, bound: engineLineBytes}
	err = stream.read(func(line []byte) {
		if event != nil {
			return
		}
		said := members(line)
		if settingText(said["type"]) == "system" && settingText(said["subtype"]) == "init" {
			event = append([]byte(nil), line...)
		}
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return event, err
}
