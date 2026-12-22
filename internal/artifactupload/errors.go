package artifactupload

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts/canvasformat"
	"github.com/crewlet/crewlet/internal/artifacts/mediatype"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// The sentinels. Each is a fact a surface answers differently, which is why
// they are separate. Every refusal of the domain's writer
// (internal/artifactsdomain) passes through unchanged beside them.
var (
	// ErrInvalid reports a request this package refuses, naming the field
	// and what to change (400 or 422).
	ErrInvalid = errors.New("artifactupload: invalid")

	// ErrMediaType reports a file whose type an artifact may not publish
	// (415 `media_type_refused`).
	ErrMediaType = errors.New("artifactupload: the file's type is not one an artifact may publish")

	// ErrUploadNotFound reports an upload this principal never began, or one
	// whose record is gone: another principal's upload answers exactly this,
	// so an upload id is no oracle (404 `upload_not_found`).
	ErrUploadNotFound = errors.New("artifactupload: no such upload")

	// ErrUploadExpired reports an upload past its transfer window: begin
	// another (410 `upload_expired`).
	ErrUploadExpired = errors.New("artifactupload: the upload's window has closed; begin another upload")

	// ErrUploadConsumed reports an upload a finalize has claimed or used,
	// or a file already transferred: a name is put once (409
	// `upload_consumed`).
	ErrUploadConsumed = errors.New("artifactupload: the upload is already used")

	// ErrFinalizeLapsed reports a keyed publish whose claim on its upload
	// lapsed before it wrote the version: its renewals went unanswered past
	// the window the last confirmed one certified, or the store said another
	// run holds it. No version was written and everything is kept for the
	// retry ([run.fail]). It is the coordination store's unavailability, a
	// condition a retry clears (503 `unavailable`).
	ErrFinalizeLapsed = fmt.Errorf("artifactupload: this publish's claim on its upload lapsed before it "+
		"wrote the version, unconfirmed by the coordination store; send it again under the same "+
		"operation key: %w", coord.ErrUnavailable)

	// ErrStillRunning reports a publish whose record another run holds
	// while it runs: an earlier attempt of the same operation, or a publish
	// about to claim its upload. That run's answer decides this one, so the
	// request is sent again, unchanged, once it has ([StillRunning], 409
	// `still_running`). An outcome not yet known, never a refusal: the
	// earlier attempt may still publish.
	ErrStillRunning = errors.New("artifactupload: an earlier attempt of this publish, or a publish " +
		"claiming its upload, has yet to answer; send this request again, unchanged, once it has")

	// ErrKeyReused reports an upload another request under the same
	// operation key claimed: a key names one publish, so another publish goes
	// under a new key (409 `upload_consumed`, reason `key_reused`).
	ErrKeyReused = fmt.Errorf("%w by another request under this operation key; a key "+
		"names one publish, so send another publish under a new key", ErrUploadConsumed)

	// ErrCapabilityUnknown reports a capability this build does not serve
	// (422 `capability_unknown`).
	ErrCapabilityUnknown = errors.New("artifactupload: the capability is not one this build serves")

	// ErrContractUnknown reports a publish naming a runtime contract this
	// build does not serve (422 `contract_unknown`): another request lands.
	ErrContractUnknown = errors.New("artifactupload: the runtime contract is not one this build serves")

	// ErrRuntimeMissing reports a page whose runtime this engine's binary
	// does not hold, whatever the publish named: an engine built without its
	// runtime, or a node older than the artifact's contract (409
	// `artifact_runtime_missing`). No other request lands until an operator
	// acts.
	ErrRuntimeMissing = errors.New("artifactupload: the page can't be published here")

	// ErrCredential reports a credential shape in what an agent publishes
	// (422 `credential_refused`): never silently redacted, which would
	// ship a broken page.
	ErrCredential = errors.New("artifactupload: the content carries a credential")
)

// Sentence is a refusal of the publish pipeline, as a person and a model read
// it: the sentence, without the package names and the class words a Go error
// carries in front of it — this package's, those of the packages a publish
// passes through (a media type, the policy linter, an edit, a vendored file, a
// format's reader and its starter), and the domain's writer's
// ([artifactsdomain.Sentence]), since every refusal of that writer passes
// through here unchanged.
//
// THE ONE FUNCTION EVERY SURFACE WORDS AN ARTIFACT'S REFUSAL BY: the tools
// and the artifacts API each kept a list of package names to strip, which knew
// no class word, so a refusal read "publish_artifact refused that: invalid:
// kind …".
func Sentence(err error) string {
	text := artifactsdomain.Sentence(err)
	for _, cut := range sentenceCuts {
		text = strings.ReplaceAll(text, cut, "")
	}
	return text
}

// sentenceCuts are what [Sentence] removes beyond the domain's own, the class
// words before the package names they open with. A media type's refusal is
// two classes deep (this package's [ErrMediaType] over the table's
// [mediatype.ErrRefused], each saying the type isn't one an artifact may
// publish) above a sentence that says it a third time with the file and the
// extensions to use, so both class texts go and the sentence is told once.
var sentenceCuts = []string{
	ErrMediaType.Error() + ": ", mediatype.ErrRefused.Error() + ": ",
	ErrInvalid.Error() + ": ", canvasformat.ErrInvalid.Error() + ": ",
	"artifactupload: ", "mediatype: ", "lint: ", "edits: ", "vendor: ",
	"slideformat: ", "canvasformat: ", "dashspec: ", "docindex: ",
}

// UploadMismatch is a file whose stored bytes are not the ones its upload
// declared (422 `upload_mismatch`): its object is left for the collector, and
// the path is uploaded again in a new upload.
type UploadMismatch struct {
	Path   string
	Reason string
}

func (e *UploadMismatch) Error() string {
	return fmt.Sprintf("artifactupload: %q is not the bytes its upload declared: %s; upload it again",
		e.Path, e.Reason)
}

// StoreFull is a file the object store had no room for (507 `store_full`,
// [objstore.Full]): nothing of the file was stored, and the same upload or
// publish is refused the same until an operator makes the room the store
// named, Remedy.
//
// A REFUSAL, NOT A FAILURE: a publish refused for it gives back what it staged
// and its reservation, as every refusal does, rather than hold them for a
// retry that would meet the same full bucket — and its sentence names the
// room, never "try again". Err is the store's own answer, whose words name its
// bucket: reachable for the log, and kept out of the sentence.
type StoreFull struct {
	Path   string
	Remedy string
	Err    error
}

func (e *StoreFull) Error() string {
	return fmt.Sprintf("artifactupload: %q was not stored: the object store has no room left for it, "+
		"and the same upload is refused the same until %s", e.Path, e.Remedy)
}

// Unwrap is the store's answer, so errors.Is meets [objstore.ErrFull].
func (e *StoreFull) Unwrap() error { return e.Err }

// OtherBuildRecord is an upload, or a publish's reservation, recorded by a
// build of another record format, which this build neither reads nor runs
// ([recordVersion]): in a rolling upgrade, a publish of it is answered 503
// `unavailable`, since a retry finishes it on a node running the build that
// wrote it, or, once no node runs that build, finds the upload expired.
type OtherBuildRecord struct {
	Upload string
	Format int
	Reads  int
}

func (e *OtherBuildRecord) Error() string {
	return fmt.Sprintf("artifactupload: upload %s was recorded by a build of another format (%d; this "+
		"build reads %d): send the request again, and it finishes on a node running the build that "+
		"wrote it, or, once none does, the upload expires and is begun again", e.Upload, e.Format, e.Reads)
}

// UploadMissing is a publish naming files whose bytes have not arrived (409
// `upload_missing`): transfer them, then publish again.
type UploadMissing struct {
	Paths []string
}

func (e *UploadMissing) Error() string {
	return fmt.Sprintf("artifactupload: the bytes of %s have not arrived; transfer them, then "+
		"publish again", strings.Join(e.Paths, ", "))
}

// UploadsOutstanding is an intent the reservation budget refuses (429
// `uploads_outstanding`): Scope is whose budget (`principal` or `company`),
// Limit and Held the figure in bytes or, when Uploads is set, in uploads,
// Until when the earliest hold in that scope lapses on its own, and RetryAfter
// the most time before it does on the fleet's time it is judged on, so a
// retry never lands while it still holds (Deadline.Until).
type UploadsOutstanding struct {
	Scope      string
	Limit      int64
	Held       int64
	Uploads    bool
	Until      fleettime.Deadline
	RetryAfter time.Duration
}

func (e *UploadsOutstanding) Error() string {
	unit := "bytes"
	if e.Uploads {
		unit = "uploads"
	}
	return fmt.Sprintf("artifactupload: the %s already holds %d of its %d %s reserved by uploads "+
		"no publish has finished; finish or abandon them (the earliest is released at %s)",
		e.Scope, e.Held, e.Limit, unit, e.Until.Shown().UTC().Format(time.RFC3339))
}

// StillRunning is [ErrStillRunning] for one record, with the wait before the
// request is sent again (409 `still_running`, its Retry-After).
type StillRunning struct {
	Record string
	// RetryAfter is one renewal interval of the holder's finalize lease
	// ([Service.stillRunning]).
	RetryAfter time.Duration
}

func (e *StillRunning) Error() string {
	return fmt.Sprintf("%v (record %s)", ErrStillRunning, e.Record)
}

// Unwrap is [ErrStillRunning], so errors.Is meets it.
func (e *StillRunning) Unwrap() error { return ErrStillRunning }

// TurnQuota is an agent's publish past a per-turn guardrail (`turn_quota`):
// the turn has done all it should, and the model is told to stop and report.
type TurnQuota struct {
	// What is the guardrail: `publishes`, `publishes_on_artifact` or
	// `bytes`.
	What  string
	Limit int64
	Used  int64
}

func (e *TurnQuota) Error() string {
	return fmt.Sprintf("artifactupload: this turn has used %d of its %d %s; stop publishing and "+
		"report what was done", e.Used, e.Limit, strings.ReplaceAll(e.What, "_", " "))
}

// ContentRefused is a file whose bytes are not what its type promises (422
// `content_refused`): text that is not UTF-8, or binary bytes that do not begin
// as their type's do, which is how a polyglot passes for a benign file.
type ContentRefused struct {
	Path   string
	Reason string
}

func (e *ContentRefused) Error() string {
	return fmt.Sprintf("artifactupload: %q: %s", e.Path, e.Reason)
}
