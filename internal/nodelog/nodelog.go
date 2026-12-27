// Package nodelog is the copy a node keeps of its own log, and the reading of it: one of the
// questions that a node answers about itself (ADR-3876).
//
// # Why a copy
//
// Whoever looks into a node, a person or a model, has its figures and its alarms, and next asks
// what it logged. Where that goes is up to whoever runs the node: a terminal, the journal, a
// container platform, a file, a collector. Each is read in its own way, most of them with an
// account on the machine, and none by the engine. So every node keeps one copy, always, in one
// place and one shape, and a question to the node is answered from it.
//
// ON DISK, NOT IN MEMORY: the lines before a crash are the ones somebody wants, and what stands in
// for an engine that failed answers with them, though that one failed at the disk being full.
//
// NO SETTING TURNS IT OFF OR MAKES IT LARGER. It takes a small, bounded part of the disk that the
// store is on, and holds less than what lies there already. Whoever wants more history has the log
// itself.
//
// # What is in it
//
// Every line at info and above ([logging.SetKept]), whatever `logging.level` is. Such a line says
// what happened and never what the company wrote, and every line is redacted before any
// destination sees it, so who may read how the nodes are may read this. A node that logs at debug
// says more than that elsewhere, and not here.
//
// # How it is read
//
// By time, the newest line first, and never by the place in a file, which moves with every
// rotation: a page ends where the next one's window does ([Answer.Next]). With the lines goes how
// many of each name the whole window holds, since one fault can write thousands of one and a
// reader wants to know what there is before it reads any.
//
// ONE READ AT A TIME: each goes through all that is kept of its window, on the disk that the store
// is on.
package nodelog

import (
	"errors"
	"io"
	"strings"

	"github.com/crewlet/crewlet/internal/logging"
)

// suffix is what the log's name adds to the store's: two nodes may share a directory, never a store.
const suffix = ".log"

// fileMB times one more than backups is what the log takes of the disk at most: 64 MB, some hundred
// and fifty thousand lines. EIGHT SMALL FILES RATHER THAN TWO LARGE ONES, since a rotation drops the
// oldest whole: seven eighths of it are there at any time.
const (
	fileMB  = 8
	backups = 7
)

// ErrNotKept is a node that keeps no log of its own.
var ErrNotKept = errors.New("nodelog: this node keeps no copy of its log")

// Log is one node's.
type Log struct {
	file *logging.File
	// reading is had by the one read there is at a time.
	reading chan struct{}
}

// Open is the log of the node whose store is at store, for what the node logs from now on. report is
// told where it can't be written. It is nil for a store in memory, which has nothing beside it.
//
// FOR THE ONE PROCESS THAT KEEPS THE NODE (internal/nodestart): two would rotate it away under each
// other.
func Open(store string, report io.Writer) *Log {
	if store == "" || strings.HasPrefix(store, ":memory:") {
		return nil
	}
	return &Log{file: logging.OpenKept(store+suffix, fileMB, backups, report), reading: make(chan struct{}, 1)}
}

// Write keeps one line, as [logging.SetKept] writes it.
func (l *Log) Write(line []byte) (int, error) { return l.file.Write(line) }

// Close ends the writing, once nothing logs to it any more.
func (l *Log) Close() error { return l.file.Close() }
