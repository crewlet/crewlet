package sandbox

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
)

// AnswerErrorMax bounds the failure a job's answer is kept with on its row
// ([AnswerVerdict.Error]): its opening, where a failure's sentence says what
// happened, and a share of the row's budget (rowbytes.go). The whole of it went
// to the turn the answer resumed.
const AnswerErrorMax = 512

// AnswerVerdict is how a run's job ended, as the read of its turn's answer
// judged it while the harness's passes ran: THE LAUNCH'S VERDICT, whatever the
// passes did after, which the launch's record states ([collectedRecord]). A
// failure's error and kind are the record's ([launchFailure]).
type AnswerVerdict struct {
	Success   bool   `json:"success,omitempty"`
	Error     string `json:"error,omitempty"`
	ErrorKind string `json:"error_kind,omitempty"`

	// Report is the digest of the report the turn was answered with
	// ([reportDigest]): the row has no room for its text, so the record takes the
	// text its box holds at OVER only where it is that report.
	Report string `json:"report"`
}

// reportElsewhere is the record's note for a launch whose report its passes'
// collection did not find as its turn was answered with it.
const reportElsewhere = "Its report is left out: its turn was answered with it before the harness's own passes, " +
	"and its box no longer held it as it was once they ended."

// verdictOf is what the answer's read of run found, for its row. result is held
// to the record's bounds already ([fitText]).
func verdictOf(run PendingRun, result Result) AnswerVerdict {
	v := AnswerVerdict{Success: result.Success, Report: reportDigest(result.Text)}
	if !result.Success {
		why, kind := launchFailure(run, result)
		v.Error, v.ErrorKind = boundReason(why, AnswerErrorMax), kind
	}
	return v
}

// reportDigest is a report's digest, of its text as the launch's record would
// carry it.
func reportDigest(text string) string {
	sum := sha256.Sum256([]byte(redact.Secrets(text)))
	return hex.EncodeToString(sum[:])
}

// answerVerdict is the verdict the run's job was answered with while its passes
// ran, nil where no read made one.
func (r PendingRun) answerVerdict() *AnswerVerdict {
	if p := r.JobPasses(); p != nil {
		return p.Verdict
	}
	return nil
}

// record writes v onto its launch's record: how it ended, and its report only
// where rec holds the one the turn was answered with.
func (v AnswerVerdict) record(rec *types.ExecutorCollected) {
	rec.Failed, rec.Error, rec.ErrorKind = !v.Success, v.Error, v.ErrorKind
	if reportDigest(rec.Response) != v.Report {
		rec.Response, rec.Notes = "", reportElsewhere
	}
}
