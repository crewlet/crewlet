package coord

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// WHAT A NODE'S BUILD READS ON A LOG is which versioned fields a record may
// carry and still be applied there, at a key of its own per log and node. Why it
// is written when it is, and why no record is never an answer, is
// internal/statelog's package doc ("Retention rests on the ENVELOPE").
//
// NO AGE, NO REMOVAL AND NO LISTING: who counts is the log's counted set, never
// which records exist, so a reader asks for those nodes' records by key. A
// listing would answer every node id that ever ran, and grow with each.

// MaxReadFieldBytes and MaxReadFieldsBytes bound one record: one field's name, and
// the names of one log's fields together ([ReadFieldsBytes]). A log's table is held
// to them by its suite (statelog.RecordFields.Check).
//
// BYTES AND NOT A COUNT, since a reader waits for the bytes, and the names have 19 on
// average. 64 OF THE LONGEST is well past the longest table, and what a reader has
// room for: a record at its widest is about 3.4 KiB, 0.16 s across a link at the
// slowest pace allowed, 30 s a mebibyte, so reading the widest fleet's for one log
// ([WidestFleet] nodes) crosses one in 2.6 s. The media gate makes those reads beside
// its others in 28.7 s of its 30 (sandbox.MediaReadersRoom), and half as many bytes
// again would take one more. Computed, never timed, from the widest records.
const (
	MaxReadFieldBytes  = 48
	MaxReadFieldsBytes = 64 * (MaxReadFieldBytes + nameMarks)
)

// nameMarks is what a record holds beside each name: its quotes and a comma.
const nameMarks = len(`"",`)

// ReadFieldsBytes is what names take in a record.
func ReadFieldsBytes(names []string) int {
	size := 0
	for _, name := range names {
		size += len(name) + nameMarks
	}
	return size
}

// RecordReads is one node's record for one log.
type RecordReads struct {
	// Log is the log's domain name and NodeID the node, together the key.
	Log    string `json:"log"`
	NodeID string `json:"node_id"`

	// Fields names every versioned field the node's build reads on the log,
	// sorted: EMPTY where its records have gained none, never nil.
	Fields []string `json:"fields"`

	// At is when the node wrote it, by its own clock.
	At time.Time `json:"at"`
}

// Validate reports why a record cannot be written.
func (r RecordReads) Validate() error {
	if err := r.Answers(); err != nil {
		return err
	}
	switch {
	case r.Log == "" || !plainWithin(r.Log, MaxDomainNameBytes):
		return fmt.Errorf("coord: a record of what a node reads needs its log's name: "+
			"at most %d plain bytes", MaxDomainNameBytes)
	case r.NodeID == "" || !plainWithin(r.NodeID, MaxNodeIDBytes):
		return fmt.Errorf("coord: a record of what a node reads needs the node id it is "+
			"keyed by: at most %d plain bytes", MaxNodeIDBytes)
	case ReadFieldsBytes(r.Fields) > MaxReadFieldsBytes:
		return fmt.Errorf("coord: node %s's record for %s names %d fields in %d bytes and holds at most %d",
			r.NodeID, r.Log, len(r.Fields), ReadFieldsBytes(r.Fields), MaxReadFieldsBytes)
	}
	for i, name := range r.Fields {
		if name == "" || !plainWithin(name, MaxReadFieldBytes) {
			return fmt.Errorf("coord: node %s's record for %s names the field %q, which is not "+
				"at most %d plain bytes", r.NodeID, r.Log, name, MaxReadFieldBytes)
		}
		if i > 0 && r.Fields[i-1] >= name {
			return fmt.Errorf("coord: node %s's record for %s does not name its fields once "+
				"each, in order: %q after %q", r.NodeID, r.Log, name, r.Fields[i-1])
		}
	}
	return nil
}

// Answers reports why a record, whichever build wrote it, says nothing: it names
// no fields at all, or no log or node to say it of. This build's bounds are no
// part of it, for a later build may have raised them.
func (r RecordReads) Answers() error {
	switch {
	case r.Log == "" || r.NodeID == "":
		return fmt.Errorf("coord: a record of what a node reads names its log (%q) and its "+
			"node (%q)", r.Log, r.NodeID)
	case r.Fields == nil:
		return fmt.Errorf("coord: node %s's record for %s says nothing of which fields it "+
			"reads: a build whose records have gained none says an empty list", r.NodeID, r.Log)
	}
	return nil
}

// Says reports whether the record names exactly fields, in order.
func (r RecordReads) Says(fields []string) bool { return slices.Equal(r.Fields, fields) }

// RecordReadsClass is the key class a node's record for a log is filed under in
// the positions register.
const RecordReadsClass = "record_reads"

// RecordReadsKey is one node's record for one log.
func RecordReadsKey(log, nodeID string) string {
	return DocumentKey(RecordReadsClass, log, nodeID)
}

// RecordReadsRegister is the fleet's record of which fields each node's build
// reads on each log.
type RecordReadsRegister interface {
	// PutRecordReads writes this node's record for one log, replacing it. A
	// plain write: only the node writes its own keys.
	PutRecordReads(ctx context.Context, r RecordReads) error

	// RecordReadsOf reads one node's record for one log, false where there is
	// none.
	RecordReadsOf(ctx context.Context, log, nodeID string) (RecordReads, bool, error)
}
