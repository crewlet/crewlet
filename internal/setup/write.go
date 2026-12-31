package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/secrets"
)

// Writing a submission: the document it leads to is checked, then the secret,
// then the pointer, then the epoch; any other order has a breaking window:
//   - SEALING UNCHECKED leaves a refused save's credential in the store.
//   - POINTER FIRST leaves the config naming a secret with nothing behind it:
//     the route answers 503 to every delivery, looking exactly like an attack.
//   - VALUE ONLY does nothing in a running process: a ${VAR} resolves from a
//     snapshot taken when the epoch was applied, so a later value is invisible
//     until something activates.
//
// So: check, value, pointer, publish. When the pointer needed no change (a rotation)
// the publish still happens, as a reload of the revision the submission read,
// or the new value never reaches the seats.

// Secrets is the sealed store this package writes credentials into.
//
// Declared here rather than imported, because this is all of it this package
// uses: the fleet store's own type has a rekey, a lister and a reader, and a
// setup route must never be able to read a value back.
type Secrets interface {
	Set(ctx context.Context, name, value string, by secrets.Author,
		source secrets.Source, now time.Time) error
}

// Config is the company document this package patches.
//
// It is the exported core of PATCH /config and of PUT /config/roles/{handle}, so a
// setup write merges, validates, seals and activates through exactly the code an
// operator driving those routes by hand goes through.
//
// BY IS WHO THE WRITE IS ATTRIBUTED TO, whole — [iam.ActorFor]'s author, kind
// and credential — because every revision and every seat record it produces
// keeps all three.
type Config interface {
	Apply(ctx context.Context, patch []byte, summary string, by iam.Actor,
		expect string) (revisionID string, epoch int64, err error)
	// Reload re-publishes the document unchanged, which is how a rotated
	// value reaches the running seats.
	//
	// EXPECT IS HELD TO ITS COMPARE-AND-SET, as Apply's is. A rotation
	// decided to write through the `${VAR}` the document it read holds, so
	// a reload of whatever the pointer names by the time it runs — a write in
	// between that put a literal in that slot, or pointed it at another
	// name — would republish a document that never reads the value just
	// sealed and answer that the rotation reached the seats.
	Reload(ctx context.Context, summary string, by iam.Actor, expect string) (
		revisionID string, epoch int64, err error)
	// StillStands reports whether the revision a conditional submission was
	// read at still says what the company is, and names the fleet's. Asked
	// BEFORE anything is sealed. Apply performs the same check, and has
	// to, because the document can move between here and there. But by
	// the time Apply refuses, the credential is already in the store
	// under a name nothing points at.
	StillStands(ctx context.Context, expect string) (active string, stands bool, err error)

	// Seat reads one seat's whole entity, as JSON, and SetSeat writes it
	// back under the same handle.
	//
	// A SEPARATE PATH FROM Apply, and it has to be: a merge patch replaces
	// an array wholesale, so patching `roles` to change one seat would
	// delete every other one. The entity route addresses a seat by its
	// handle, which is its identity rather than its position.
	Seat(ctx context.Context, handle string) ([]byte, error)
	SetSeat(ctx context.Context, handle string, body []byte, summary string,
		by iam.Actor, expect string) (revisionID string, epoch int64, err error)

	// Check and CheckSeat are the refusal that Apply and SetSeat would answer
	// the same write with, storing nothing: nil for one they would take. That is
	// who writes, where another system manages the document (ADR-0030), and what
	// is written, where it leaves the company invalid.
	//
	// Asked BEFORE anything is sealed, for the reason [Config.StillStands] is.
	// A submission that changes no pointer — a rotation — does not ask, because
	// it changes nothing in the document and ends in a Reload.
	Check(ctx context.Context, patch []byte, by iam.Actor, expect string) error
	CheckSeat(ctx context.Context, handle string, body []byte, by iam.Actor, expect string) error
}

// authorOf is a write's attribution as the secret store records an author.
func authorOf(by iam.Actor) secrets.Author {
	return secrets.Author{Name: by.Name, Kind: string(by.Kind),
		OperatorID: by.OperatorID}
}

// Submission is one set of values for one integration.
type Submission struct {
	// Kind is the third-party app these values belong to.
	Kind integration.Kind

	// Values are keyed by [Requirement.Field]. A field the requirement
	// list does not name is refused rather than ignored: it is a typo or
	// a stale client, and writing it nowhere while answering 201 is the
	// worst of both.
	Values map[string]string

	// Seat scopes a per-seat submission. Empty is company-wide.
	Seat string

	// Summary is the audit sentence. The caller supplies the third-party app's
	// name and the verb; this package never puts a submitted VALUE in it,
	// because the summary is stored on the revision and rendered on a
	// screen.
	Summary string

	// By is who the revision, the seat record and the secret rows record:
	// the author, its kind and the credential the submission came through.
	By iam.Actor

	// Expect is the revision the requirement list was computed against.
	Expect string

	// Before runs once nothing refuses the submission any more, and before its
	// first value is sealed: what has to be kept of what the values replace. Its
	// error is the submission's, with nothing written. Nil for none.
	Before func(ctx context.Context) error
}

func (in Submission) before(ctx context.Context) error {
	if in.Before == nil {
		return nil
	}
	return in.Before(ctx)
}

// Result is what a submission produced.
//
// SECRETS IS SET ON EVERY RETURN AFTER THE FIRST SEAL, a failed one included:
// a patch or a reload refused, raced or unanswered, and a later seal that
// failed ([SealError]) all leave the values sealed before them in the fleet's
// store, which nothing may point at yet, and the names are the caller's only
// record of them. Empty on a refusal before anything was sealed.
type Result struct {
	RevisionID string   `json:"revision_id"`
	Epoch      int64    `json:"epoch"`
	Secrets    []string `json:"wrote_secrets"`
	// Reloaded reports that the document did not change and the epoch was
	// advanced anyway, so a rotated value reached the running seats.
	Reloaded bool `json:"reloaded"`
}

// SealError reports a credential the secret store did not take: the write of
// Name failed, and nothing after it — the document, the reload — was
// attempted.
//
// ITS OWN ERROR, because the fleet's secret store is a coordination write
// ([Secrets.Set] ends in one), so the same coord.ErrUnavailable a pointer read
// fails with arrives here meaning something else: not "the fleet's activation
// could not be read" but "this credential's write was not answered", which
// may still have landed. A caller answering the two alike told an operator
// the wrong thing failed. Named, never valued, like every error here; the
// names sealed before it are [Result.Secrets].
type SealError struct {
	// Name is the secret whose write failed.
	Name string
	Err  error
}

func (e *SealError) Error() string { return fmt.Sprintf("setup: seal %s: %v", e.Name, e.Err) }
func (e *SealError) Unwrap() error { return e.Err }

// Writer performs a submission against one company.
type Writer struct {
	Secrets Secrets
	Config  Config
	Now     func() time.Time
}

// Write applies a submission: the document it leads to is checked, then come the
// secrets, then the config, then publish.
//
// A WRITE OF SOMEBODY ELSE'S BETWEEN THE CHECK AND OURS still refuses it with the
// secrets sealed, and so does a store that stops answering there. They stay, and
// [Result.Secrets] names them.
//
// The requirements carry what the document holds today ([Requirement.Stored]), by
// which a secret one mints a new pointer, writes through the one there or refuses a
// literal. So [Submission.Expect], the revision they were read from, holds every
// write to the document, the patch and the reload alike.
func (w Writer) Write(ctx context.Context, reqs []Requirement, in Submission) (Result, error) {
	if w.Config == nil {
		return Result{}, fmt.Errorf("setup: Writer.Config is nil, so there is no " +
			"config surface to write the submission through")
	}
	// THE STALE-BASE CHECK COMES FIRST, before a single value is sealed.
	// A caller working from a page it read a minute ago would otherwise
	// end the request refused AND with a credential in the store that
	// nothing points at, which somebody then has to find and remove.
	if in.Expect != "" {
		active, stands, err := w.Config.StillStands(ctx, in.Expect)
		if err != nil {
			return Result{}, err
		}
		if !stands {
			return Result{}, &ErrStaleBase{Base: in.Expect, Current: active}
		}
	}

	byField := map[string]Requirement{}
	for _, r := range reqs {
		byField[r.Field] = r
	}

	// A PER-SEAT SUBMISSION IS A DIFFERENT WRITE, and it is decided here
	// rather than per field: every requirement in one submission belongs
	// to the same seat or to none, because the screen collects one seat's
	// form at a time.
	if in.Seat != "" {
		seatValues, err := normalise(reqs, in.Values)
		if err != nil {
			return Result{}, err
		}
		in.Values = seatValues
		return w.writeSeat(ctx, reqs, in)
	}

	// TRIMMED FIRST, once, before anything is written. A value arrives from
	// a paste as often as from typing, and a leading or trailing space is
	// invisible in a form and fatal at the vendor: an address with one
	// authenticates as nobody, and a URL with one is a host that does not
	// resolve. See [normalise].
	normalised, badValue := normalise(reqs, in.Values)
	if badValue != nil {
		return Result{}, badValue
	}
	in.Values = normalised

	// The patch is built BEFORE anything is written, so a submission naming
	// a field this third-party app does not have is refused having changed
	// nothing.
	patch := map[string]any{}
	type pending struct {
		name  string
		value string
	}
	var secretsToWrite []pending
	for field, value := range in.Values {
		r, ok := byField[field]
		if !ok {
			return Result{}, fmt.Errorf(
				"setup: %s has no field %q; the requirement list names %s",
				in.Kind, field, strings.Join(fields(reqs), ", "))
		}
		if r.Kind != KindSecret {
			if err := setPath(patch, r.ConfigPath, typed(r, value)); err != nil {
				return Result{}, err
			}
			continue
		}
		// A SUBMITTED `${VAR}` IS A POINTER, NOT A CREDENTIAL. An
		// operator who keeps a credential in the sealed store and names
		// it here is doing the thing this whole package exists to make
		// possible, and sealing the reference AS a value would store the
		// literal text "${NAME}" under the field's own name and point the
		// config at that: a credential whose value is the spelling of
		// another credential, refused by the vendor with no clue why.
		//
		// It needs no secret store, which is why it is decided before that
		// check: naming an entry is not writing one.
		if ref, isRef := envref.Whole(strings.TrimSpace(value)); isRef {
			if err := setPath(patch, r.ConfigPath, "${"+ref+"}"); err != nil {
				return Result{}, err
			}
			continue
		}
		if w.Secrets == nil {
			return Result{}, fmt.Errorf(
				"setup: %s is a credential and Writer.Secrets is nil, so there is "+
					"nothing to seal it with", r.ConfigPath)
		}
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		name, writePointer, err := PointerFor(in.Kind, r, r.Stored)
		if err != nil {
			return Result{}, err
		}
		secretsToWrite = append(secretsToWrite, pending{name: name, value: value})
		if writePointer {
			if err := setPath(patch, r.ConfigPath, "${"+name+"}"); err != nil {
				return Result{}, err
			}
		}
	}

	if len(patch) == 0 && len(secretsToWrite) == 0 {
		return Result{}, fmt.Errorf("setup: the submission carried no values")
	}
	if len(patch) > 0 {
		stateBlock(patch, in.Kind)
	}

	// THE PATCH IS ENCODED BEFORE ANY VALUE IS SEALED, beside every other
	// refusal that needs nothing written, so no return after the first seal
	// can leave out the names sealed ([Result]): an encode placed after the
	// seal loop was the one return there that dropped them.
	var body []byte
	if len(patch) > 0 {
		var err error
		if body, err = json.Marshal(patch); err != nil {
			return Result{}, fmt.Errorf("setup: encode the patch: %w", err)
		}
		// A CHANGE TO THE DOCUMENT IS CHECKED BEFORE ANY VALUE IS SEALED. A
		// rotation (no pointer to write) changes nothing in it and is not asked.
		if err = w.Config.Check(ctx, body, in.By, in.Expect); err != nil {
			return Result{}, err
		}
	}
	if err := in.before(ctx); err != nil {
		return Result{}, err
	}

	// VALUE FIRST. See the note at the top of this file: the other order
	// leaves the config naming a secret with nothing behind it, and the
	// route it guards refusing every delivery for the length of the window.
	now := w.now()
	written := []string{}
	for _, p := range secretsToWrite {
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := w.Secrets.Set(ctx, p.name, p.value, authorOf(in.By), secrets.SourceSetup, now); err != nil {
			// Named, never valued. The name is a fact an operator needs;
			// the value is the one thing that must not reach a log or a
			// response body. And the ones sealed before it ride along:
			// they are in the store whatever this one did.
			return Result{Secrets: written}, &SealError{Name: p.name, Err: err}
		}
		written = append(written, p.name)
	}

	if len(patch) == 0 {
		// NOTHING TO PATCH, and still something to do: the pointer was
		// already correct and only the value changed, which a running
		// process cannot see until an activation refreshes its snapshot.
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		id, epoch, err := w.Config.Reload(ctx, in.Summary, in.By, in.Expect)
		if err != nil {
			// THE VALUES ARE SEALED AND STAY, as on a failed patch: a
			// rotation whose reload raced, went unanswered or could not
			// read the pointer has still overwritten the value under its
			// name, and the company reads it at its next activation.
			return Result{Secrets: written}, err
		}
		return Result{RevisionID: id, Epoch: epoch, Secrets: written, Reloaded: true}, nil
	}

	id, epoch, err := w.Config.Apply(ctx, body, in.Summary, in.By, in.Expect)
	if err != nil {
		// THE SECRETS STAY. A value sealed under a name nothing points at
		// yet is inert and harmless, and deleting it here would be a
		// second write on the path where one has already failed. The
		// caller re-submits, the write is idempotent by name, and
		// `crewlet secrets` lists anything genuinely orphaned.
		return Result{Secrets: written}, err
	}
	return Result{RevisionID: id, Epoch: epoch, Secrets: written}, nil
}

// writeSeat is the per-seat half: the same ordering, through the entity route.
//
// The order is the same and for the same reasons: the credential is sealed
// first, then the seat's own document is given a `${VAR}` pointing at it, then
// the epoch advances. What differs is only the address, because a seat is
// addressed by its handle and a merge patch cannot reach one.
func (w Writer) writeSeat(ctx context.Context, reqs []Requirement, in Submission) (Result, error) {
	byField := map[string]Requirement{}
	for _, r := range reqs {
		byField[r.Field] = r
	}
	entity, err := w.Config.Seat(ctx, in.Seat)
	if err != nil {
		return Result{}, err
	}
	var seat map[string]any
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := json.Unmarshal(entity, &seat); err != nil {
		return Result{}, fmt.Errorf("setup: read seat %s: %w", in.Seat, err)
	}

	changed := false
	type pending struct{ name, value string }
	var secretsToWrite []pending
	for field, value := range in.Values {
		r, ok := byField[field]
		if !ok {
			return Result{}, fmt.Errorf(
				"setup: %s has no field %q; the requirement list names %s",
				in.Kind, field, strings.Join(fields(reqs), ", "))
		}
		if r.Kind != KindSecret {
			// ONLY WHAT DIFFERS CHANGES THE DOCUMENT, so a form that says again
			// what stands there, with one new credential, is a rotation.
			next := typed(r, value)
			if stands(seat, r.ConfigPath, next) {
				continue
			}
			//nolint:govet // shadow: scoped to this block; see .golangci.yml
			if err := setPath(seat, r.ConfigPath, next); err != nil {
				return Result{}, err
			}
			changed = true
			continue
		}
		// A SUBMITTED `${VAR}` IS A POINTER, NOT A CREDENTIAL. An
		// operator who keeps a credential in the sealed store and names
		// it here is doing the thing this whole package exists to make
		// possible, and sealing the reference AS a value would store the
		// literal text "${NAME}" under the field's own name and point the
		// config at that: a credential whose value is the spelling of
		// another credential, refused by the vendor with no clue why.
		//
		// It needs no secret store, which is why it is decided before that
		// check: naming an entry is not writing one.
		if ref, isRef := envref.Whole(strings.TrimSpace(value)); isRef {
			//nolint:govet // shadow: scoped to this block; see .golangci.yml
			if err := setPath(seat, r.ConfigPath, "${"+ref+"}"); err != nil {
				return Result{}, err
			}
			changed = true
			continue
		}
		if w.Secrets == nil {
			return Result{}, fmt.Errorf(
				"setup: %s is a credential and Writer.Secrets is nil, so there is "+
					"nothing to seal it with", r.ConfigPath)
		}
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		name, writePointer, err := PointerFor(in.Kind, r, r.Stored)
		if err != nil {
			return Result{}, err
		}
		secretsToWrite = append(secretsToWrite, pending{name: name, value: value})
		if writePointer {
			if err := setPath(seat, r.ConfigPath, "${"+name+"}"); err != nil {
				return Result{}, err
			}
			changed = true
		}
	}

	if len(in.Values) == 0 {
		return Result{}, fmt.Errorf("setup: the submission carried no values")
	}
	if changed {
		turnOn(seat, reqs, in.Values)
	}

	// ENCODED AND CHECKED BEFORE ANY VALUE IS SEALED, as the company-wide half
	// is, and for its reasons.
	var body []byte
	if changed {
		if body, err = json.Marshal(seat); err != nil {
			return Result{}, fmt.Errorf("setup: encode seat %s: %w", in.Seat, err)
		}
		if refused := w.Config.CheckSeat(ctx, in.Seat, body, in.By, in.Expect); refused != nil {
			return Result{}, refused
		}
	}
	if err = in.before(ctx); err != nil {
		return Result{}, err
	}

	now := w.now()
	written := []string{}
	for _, p := range secretsToWrite {
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := w.Secrets.Set(ctx, p.name, p.value, authorOf(in.By), secrets.SourceSetup, now); err != nil {
			return Result{Secrets: written}, &SealError{Name: p.name, Err: err}
		}
		written = append(written, p.name)
	}

	if !changed {
		// The document says it already and at most a value rotated, which a
		// running process cannot see until an activation refreshes its
		// snapshot.
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		id, epoch, err := w.Config.Reload(ctx, in.Summary, in.By, in.Expect)
		if err != nil {
			return Result{Secrets: written}, err
		}
		return Result{RevisionID: id, Epoch: epoch, Secrets: written, Reloaded: true}, nil
	}

	id, epoch, err := w.Config.SetSeat(ctx, in.Seat, body, in.Summary, in.By, in.Expect)
	if err != nil {
		return Result{Secrets: written}, err
	}
	return Result{RevisionID: id, Epoch: epoch, Secrets: written}, nil
}

// turnOn states `enabled: true` on every seat integration block a submission
// wrote into that does not already say whether the seat is on.
//
// A PERSON CONNECTING ONE AGENT'S APP IS TURNING THAT AGENT ON THERE: it is
// the explicit opt-in D9 asks for, and every seat block must state `enabled`,
// so a connect that wrote the credential and left the block silent would be
// refused as a document. A block that already says either way keeps it: a
// connect never turns back on an agent somebody turned off.
func turnOn(seat map[string]any, reqs []Requirement, values map[string]string) {
	for _, r := range reqs {
		if _, submitted := values[r.Field]; !submitted {
			continue
		}
		parts := strings.Split(r.ConfigPath, ".")
		if len(parts) < 3 || parts[0] != "integrations" {
			continue
		}
		integrations, _ := seat["integrations"].(map[string]any)
		block, _ := integrations[parts[1]].(map[string]any)
		if block == nil {
			continue
		}
		if _, stated := block["enabled"]; !stated {
			block["enabled"] = true
		}
	}
}

// stands reports whether a seat's document holds value at path already.
func stands(seat map[string]any, path string, value any) bool {
	var node any = seat
	for _, segment := range strings.Split(path, ".") {
		block, _ := node.(map[string]any)
		held, ok := block[segment]
		if !ok {
			return false
		}
		node = held
	}
	// AS JSON, since one is read from it and the other is a Go value.
	held, err := json.Marshal(node)
	next, bad := json.Marshal(value)
	return err == nil && bad == nil && bytes.Equal(held, next)
}

func (w Writer) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now().UTC()
}

// fields names every field a requirement list declares, for a refusal that
// tells the caller what it could have sent.
func fields(reqs []Requirement) []string {
	out := make([]string, 0, len(reqs))
	for _, r := range reqs {
		out = append(out, r.Field)
	}
	return out
}

// normalise trims every submitted value, and refuses an interior space in
// the kinds that cannot hold one.
//
// TRIMMED RATHER THAN REFUSED at the edges, because a trailing space is a
// paste artifact with one obvious intent, and refusing it would send an
// operator back to a form to delete a character they cannot see. An INTERIOR
// space is different: nothing sensible produces one, so it is a wrong value
// rather than an untidy one, and accepting it would store an address no
// third-party app answers to. A pasted key's line breaks are written back
// ([Shape.Canonical]) before it is judged, so what is sealed is what passed.
func normalise(reqs []Requirement, values map[string]string) (map[string]string, error) {
	byField := map[string]Requirement{}
	for _, r := range reqs {
		byField[r.Field] = r
	}
	out := make(map[string]string, len(values))
	for field, value := range values {
		trimmed := strings.TrimSpace(value)
		if r, ok := byField[field]; ok {
			trimmed = r.Shape.Canonical(trimmed)
			if refused := r.Refusal(trimmed); refused != nil {
				return nil, refused
			}
		}
		out[field] = trimmed
	}
	return out, nil
}

// ValueError is a submitted value its field refuses, before anything is
// written: the field, where it lands in the document, and the sentence saying
// what is wrong, which never holds a credential.
type ValueError struct {
	Field      string
	ConfigPath string
	Problem    string
}

func (e *ValueError) Error() string { return "setup: " + e.ConfigPath + ": " + e.Problem }

// Refusal is value refused by this field's own rule ([Requirement.ValueProblem]),
// or nil for a value it takes. Saving and the Test button both ask it, so the
// two refuse the same values in the same words.
func (r Requirement) Refusal(value string) *ValueError {
	if problem := r.ValueProblem(value); problem != "" {
		return &ValueError{Field: r.Field, ConfigPath: r.ConfigPath, Problem: problem}
	}
	return nil
}

// typed turns a submitted string into the JSON value its kind is.
//
// Every kind but one is a string in the document. A toggle is a boolean, and
// the strict reader refuses "true" for a bool field, so a patch carrying the
// string would be rejected on every submission.
func typed(r Requirement, value string) any {
	if r.Kind != KindToggle {
		return r.Shape.Value(value)
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "yes", "on", "1":
		return true
	default:
		return false
	}
}

// stateBlock has a patch name the app's own block. An app is connected by its
// block, and its form may write to another alone (a chat's asks when an agent
// shows that it is working, which is the chat's). In a merge patch the empty
// object makes a missing block and changes nothing of one that is there.
func stateBlock(patch map[string]any, kind integration.Kind) {
	apps, _ := patch["integrations"].(map[string]any)
	if apps == nil {
		apps = map[string]any{}
		patch["integrations"] = apps
	}
	if _, stated := apps[string(kind)]; !stated {
		apps[string(kind)] = map[string]any{}
	}
}

// setPath writes a value into a nested map from a dotted config path.
//
// Merge-patch shaped: `integrations.desk.triage` becomes
// {"integrations":{"desk":{"triage":"..."}}}, so two fields of one
// third-party app merge into one object rather than the second replacing the
// first.
//
// A list position is REFUSED rather than guessed at. The grammar has one
// (`roles[2].llm`), and a merge patch cannot address a list element at all:
// merging an array replaces it wholesale, so a patch built this way would
// silently delete every other seat. A per-seat write addresses its seat
// through the entity routes instead.
func setPath(into map[string]any, path string, value any) error {
	if path == "" {
		return fmt.Errorf("setup: a requirement declares no config path")
	}
	if strings.ContainsAny(path, "[]") {
		return fmt.Errorf(
			"setup: %s addresses a list position, which a merge patch cannot "+
				"reach without replacing the whole list", path)
	}
	segments := strings.Split(path, ".")
	node := into
	for _, segment := range segments[:len(segments)-1] {
		next, ok := node[segment].(map[string]any)
		if !ok {
			next = map[string]any{}
			node[segment] = next
		}
		node = next
	}
	node[segments[len(segments)-1]] = value
	return nil
}
