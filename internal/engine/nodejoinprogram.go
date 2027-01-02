package engine

import (
	"context"
	"fmt"
	"io"
	"runtime"

	"github.com/crewlet/crewlet/internal/nodeprogram"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A NEW SERVER GETS CREWLET FROM THE COMPANY ITSELF, through the script that the line on it runs ([nodeprogram.Programs]): the program that the
// node runs which answers it. A node that can give none gives a line for a machine that has Crewlet already.

// programsOfThisNode opens what this node has for another machine of its kind: its own program, and the note helpers that an agent's box needs on
// every server.
func programsOfThisNode() (*nodeprogram.Programs, error) {
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("a server is a Linux machine, and this node runs on %s", runtime.GOOS)
	}
	helpers, err := executor.NoteHelpers()
	if err != nil {
		return nil, err
	}
	return nodeprogram.Open(nodeprogram.Self, helpers...)
}

// Script is what the line of a code runs on the new machine.
func (j *NodeJoins) Script() (string, error) {
	programs, err := j.e.joinPrograms()
	if err != nil {
		return "", fmt.Errorf("%w: %w", nodeprogram.ErrNone, err)
	}
	return programs.Script(j.e.boot.API.ExternalURL), nil
}

// Program is the program whose sum is sum, and its size, FOR A MACHINE THAT HAS A CODE: the company hands programs to nobody else. An id is enough
// to ask by, since whoever has one was given the line.
func (j *NodeJoins) Program(ctx context.Context, id, sum string) (io.Reader, int64, error) {
	programs, err := j.e.joinPrograms()
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", nodeprogram.ErrNone, err)
	}
	ctx, cancel := context.WithTimeout(ctx, nodeJoinWait)
	defer cancel()
	if _, err := j.read(ctx, id); err != nil {
		return nil, 0, err
	}
	return programs.Program(sum)
}
