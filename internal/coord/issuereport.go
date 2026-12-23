package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// AN ISSUE REPORT is the company's record of one engine defect, and of how far
// a report of it got (ADR-0101): one record per fingerprint, the current value only.
//
// Fleet-wide, because "at most once per fingerprint per seven days" is a
// promise about the company and every node detects on its own: a claim is a
// compare-and-set the broker arbitrates, so of the nodes that detect one
// defect, one sends. [IssueReport.Validate] holds its strings to shapes that
// carry no words and its payload to [MaxIssueReportPayloadBytes], so it holds
// nothing of the company's. Replaced rather than aged, it lives in the
// positions register ([PositionKey]).

// IssueReportStatus is how far a report got.
type IssueReportStatus string

const (
	// IssueReportSending is a node holding the claim and sending.
	IssueReportSending IssueReportStatus = "sending"
	// IssueReportFiled is the relay having opened an issue for it.
	IssueReportFiled IssueReportStatus = "filed"
	// IssueReportDuplicate is the relay having found the issue already open.
	IssueReportDuplicate IssueReportStatus = "duplicate"
	// IssueReportFailed is the relay never having accepted it.
	IssueReportFailed IssueReportStatus = "failed"
	// IssueReportHeld is a report kept in this record and never sent: a defect
	// an outside party could raise at will, for a person to report privately.
	IssueReportHeld IssueReportStatus = "held"
	// IssueReportUnsent is a report this company does not send, so the record is
	// all there is of it: its setting is off, or the build may send none.
	IssueReportUnsent IssueReportStatus = "unsent"
)

// Valid reports whether the status is one this build names.
func (s IssueReportStatus) Valid() bool {
	switch s {
	case IssueReportSending, IssueReportFiled, IssueReportDuplicate, IssueReportFailed, IssueReportHeld,
		IssueReportUnsent:
		return true
	}
	return false
}

// IssueReport is one fingerprint's record.
type IssueReport struct {
	// Fingerprint is the report's identity, 64 lowercase hex digits.
	Fingerprint string `json:"fingerprint"`
	// Class is the catalogue id it was detected under.
	Class string `json:"class"`
	// Status is how far the latest report of it got.
	Status IssueReportStatus `json:"status"`
	// FirstAt is when a node first claimed this fingerprint, kept across every
	// later claim.
	FirstAt time.Time `json:"first_at"`
	// ClaimedAt is when the latest report of it was claimed, on the claiming
	// node's clock: shown, never compared.
	ClaimedAt time.Time `json:"claimed_at"`
	// StoredAt is the instant the store took the record's newest write, on
	// the register's clock ([Stored]): the claim or the settle, the only two
	// writes of a record, which every hold is counted from, so a new writer
	// would move the window. Filled by every read, never written.
	StoredAt Stored[InPositions] `json:"-"`
	// Issue is the address the relay answered, "" where it answered none.
	Issue string `json:"issue,omitempty"`
	// Payload is the exact report sent, bytes as they went out.
	Payload json.RawMessage `json:"payload,omitempty"`
	// Version is the store's version of the record as it was read. Opaque,
	// as [ModelRetry.Version] is. Not on the wire.
	Version uint64 `json:"-"`
}

// MaxIssueReportPayloadBytes is the most a report's body may hold: the relay
// refuses anything past 8 KiB, so nothing larger was ever sent.
const MaxIssueReportPayloadBytes = 8 << 10

// MaxIssueReportAddressBytes bounds the address kept for a report. An issue's
// address is well under this; the relay's word is held to it all the same.
const MaxIssueReportAddressBytes = 256

// MaxCatalogueClassBytes bounds the catalogue id an issue report or an
// insight record names: dotted words a few dozen bytes long.
const MaxCatalogueClassBytes = 128

// The shapes a report's fingerprint and class are held to, compiled at first
// use for the insight records' reason: a bounded repeat compiles to a program
// holding every count, which no push's hook should pay for.
var (
	issueFingerprintShape = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{64}$`) })
	issueClassShape       = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	})
)

// Validate refuses a record that is not the shape this file promises, which is
// what keeps a mistaken caller's words out of the fleet's store.
func (r IssueReport) Validate() error {
	switch {
	case !issueFingerprintShape().MatchString(r.Fingerprint):
		return fmt.Errorf("coord: an issue report's fingerprint must be 64 lowercase hex digits")
	case len(r.Class) > MaxCatalogueClassBytes || !issueClassShape().MatchString(r.Class):
		return fmt.Errorf("coord: an issue report's class must be a catalogue id")
	case !r.Status.Valid():
		return fmt.Errorf("coord: an issue report's status %q is not one this build names", r.Status)
	case r.FirstAt.IsZero() || r.ClaimedAt.IsZero():
		return fmt.Errorf("coord: an issue report needs when it was first claimed and its claim's instant")
	case len(r.Issue) > MaxIssueReportAddressBytes:
		return fmt.Errorf("coord: an issue report's address is past %d bytes", MaxIssueReportAddressBytes)
	case encodedJSON(r.Payload) > MaxIssueReportPayloadBytes:
		return fmt.Errorf("coord: an issue report's payload is past %d bytes", MaxIssueReportPayloadBytes)
	}
	return nil
}

// IssueReportClass is the key class of these records in the positions register.
const IssueReportClass = "issue_report"

// IssueReportKey is a fingerprint's record's key.
func IssueReportKey(fingerprint string) string {
	return DocumentKey(IssueReportClass, fingerprint)
}

// IssueReportFingerprintOf recovers the fingerprint from a key of this class,
// reporting false for a key of another class or one this grammar did not write.
func IssueReportFingerprintOf(key string) (string, bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 2 || segments[0] != IssueReportClass || segments[1] == "" {
		return "", false
	}
	return segments[1], true
}

// IssueReports is the fleet's record of the engine defects it found.
//
// Every read RAISES rather than answering empty when the store cannot be read:
// "never reported" and "could not read" are two facts, and a claim that took
// the second for the first would send twice.
type IssueReports interface {
	// IssueReport reads one fingerprint's record.
	IssueReport(ctx context.Context, fingerprint string) (IssueReport, bool, error)

	// ListIssueReports returns every record, ordered by fingerprint.
	ListIssueReports(ctx context.Context) ([]IssueReport, error)

	// ClaimIssueReport writes want as the fingerprint's record where it holds
	// none, or where open says the record it holds may be replaced, and
	// reports whether this caller did. A lost race is read again and asked of
	// open again, so of any number of callers one wins. Whoever does not win
	// is handed the record that held them off.
	ClaimIssueReport(ctx context.Context, want IssueReport, open func(held IssueReport) bool) (IssueReport, bool, error)

	// SettleIssueReport writes r at r.Version, reporting whether that version
	// still held. A settle that lost is a send another node took over after
	// this one's lease ran out, and its record stands.
	SettleIssueReport(ctx context.Context, r IssueReport) (IssueReport, bool, error)

	// DeleteIssueReport removes a fingerprint's record at a version, reporting
	// whether that version still held.
	DeleteIssueReport(ctx context.Context, fingerprint string, version uint64) (bool, error)
}
