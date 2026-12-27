package emaildomain

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ObjectKind is what an object on the email log is. A kind this build has never heard of
// keeps its literal, so a newer peer's record is retained and not refused.
type ObjectKind string

const (
	// KindBook is the book of all emails: every email, every count and every address
	// nobody writes to first (package doc, "One subject").
	KindBook ObjectKind = "book"

	// KindEviction is a node's eviction from this log, or its readmission.
	KindEviction ObjectKind = "eviction"

	// KindGeneration is a reanchor's record, create-only at an expectation of zero.
	KindGeneration ObjectKind = "generation"

	// KindBarrier is the read index's payload-free append on one subject.
	KindBarrier ObjectKind = "barrier"

	// KindTrimmed is the trim's record that removes the anchors below a floor
	// ([statelog.TrimmedKind], ADR-0080).
	KindTrimmed ObjectKind = statelog.TrimmedKind
)

// ObjectKinds are every kind, and THE ORDER IS LOAD-BEARING: the conformance suite
// publishes the first three, twice each, in order.
var ObjectKinds = []ObjectKind{KindBook, KindEviction, KindGeneration, KindBarrier, KindTrimmed}

// Valid reports whether a kind off the wire is one this build knows.
func (k ObjectKind) Valid() bool { return slices.Contains(ObjectKinds, k) }

// Arbitrated reports whether writes on this kind carry a per-subject expectation: every
// kind but the barrier, which one subject serves for the whole log, and the trimmed
// record, whose identical copies each land.
func (k ObjectKind) Arbitrated() bool {
	return k.Valid() && k != KindBarrier && k != KindTrimmed
}

// InstallsGate reports a kind that must stop the applier where this build cannot read the
// record: the eviction alone.
func (k ObjectKind) InstallsGate() bool { return k == KindEviction }

// Subject is the object a record arbitrates over.
type Subject struct {
	Kind ObjectKind `json:"k"`
	ID   string     `json:"i,omitempty"`
}

// BookSubject is the one subject every email is decided on.
func BookSubject() Subject { return Subject{Kind: KindBook} }

// EvictionSubject names one node's standing in this log.
func EvictionSubject(nodeID string) Subject { return Subject{Kind: KindEviction, ID: nodeID} }

// GenerationSubject names one generation of the stream.
func GenerationSubject(gen uint32) Subject {
	return Subject{Kind: KindGeneration, ID: strconv.FormatUint(uint64(gen), 10)}
}

// BarrierSubject is the read index's one subject.
func BarrierSubject() Subject { return Subject{Kind: KindBarrier} }

// TrimmedSubject names the trimmed record whose floor is floor, in the framework's one
// spelling of it.
func TrimmedSubject(floor statelog.Position) Subject {
	return Subject{Kind: KindTrimmed, ID: statelog.TrimmedSubject(floor).ID}
}

// String renders the subject's own path.
func (s Subject) String() string {
	if s.ID == "" {
		return string(s.Kind)
	}
	return string(s.Kind) + "." + s.ID
}

// Wire is the full subject the record is published to.
func (s Subject) Wire() string { return topics.EmailLogSubject(string(s.Kind), s.ID) }

// framework is the subject as the framework names one.
func (s Subject) framework() statelog.Subject {
	return statelog.Subject{Kind: string(s.Kind), ID: s.ID}
}

// Validate refuses a subject that cannot address an object. A kind this build does not
// know is accepted here and refused where a record is written ([Encode]).
func (s Subject) Validate() error {
	switch {
	case s.Kind == "":
		return fmt.Errorf("emaildomain: a subject with no kind addresses the log's own prefix")
	case strings.ContainsAny(string(s.Kind), ". \t\r\n*>"):
		return fmt.Errorf("emaildomain: subject kind %q carries a separator or a wildcard", s.Kind)
	case s.ID == "" && s.Kind != KindBook && s.Kind != KindBarrier:
		return fmt.Errorf("emaildomain: a %s subject needs an id", s.Kind)
	case strings.ContainsAny(s.ID, " \t\r\n*>/"):
		return fmt.Errorf("emaildomain: subject id %q carries whitespace, a wildcard or a slash", s.ID)
	}
	return nil
}

// scopeOfAll is the one path of this domain: the book, whole. Every decision reads counts
// and rows of other emails than the one it is about, so nothing smaller would say what a
// record a node can't read leaves stale there.
const scopeOfAll = "em"

// DomainScope is the closure of every read and every write of the book.
func DomainScope() statelog.ScopeSet { return statelog.ScopeSet{Paths: []string{scopeOfAll}} }

// scope is what a record on this subject may write. It follows from the subject, so no
// record states it: a kind this build does not know may write anything.
func (s Subject) scope() statelog.ScopeSet {
	if s.Kind == KindBarrier || s.Kind == KindTrimmed {
		return statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}}
	}
	return DomainScope()
}
