// Package fleetsecrets is the company's credential store on the coordination
// KV — the same rows every node reads, sealed under the fleet's own keys (internal/fleetkeys).
//
// # Why it is not internal/store's
//
// It was, and that was the last piece of company-wide state living somewhere
// only one node could see. `crewlet secrets set` reached exactly the
// node whose Tier A file it was pointed at; every peer kept what it booted
// with, and nothing failed until a seat landed on one of them and a vendor
// rejected a credential the operator believed they had rotated.
//
// Nor is there a node-local half any more. A command run while the engine is
// stopped reaches this store through the node's own broker, or the external
// one it dials (internal/engine's OpenFleetStore), rather than writing a
// table of the node's own for the engine to carry here at its next start: a
// command that read that table with the engine stopped read every value the
// fleet held as unset, and a provisioner takes unset as the signal to mint.
//
// The company CONFIG already travels this way — the activation plane writes a
// payload sealed with this very keyring into this very bucket family, and a
// company document may itself carry credentials inline — so the secret store
// being per node was an asymmetry rather than a safeguard.
//
// # This package owns the KEY; coordination owns the BYTES
//
// Every value is sealed here, before it is handed over, and opened here after
// it comes back. Coordination stores an envelope whose key it does not have,
// which is what makes a shared store safe to put credentials in: a peer that
// can read the bucket learns which names exist and when they changed, not
// what they are.
//
// The name is bound in as associated data ([secrets.AADForVar]), so an
// envelope moved to another row fails to open rather than silently
// impersonating a different secret.
//
// # Two views over one bucket: the operator's, and the engine's own
//
// The bucket also holds the ENGINE's key material — the identity estate's
// blind-index key, under `iam/` — under a path-shaped name no `${VAR}` can
// reach ([secrets.Reserved]). [Store] is the OPERATOR's
// view: it neither lists, snapshots, reads, writes nor deletes a reserved row,
// and says so by name ([secrets.ErrReservedName]). [Estate] is the engine's:
// it addresses reserved rows and nothing else. The one gesture that crosses is
// a REKEY, which re-seals every row under the active key because the keyring
// is one keyring — and reports the engine's rows as a count rather than by
// name ([Rekeyed]). The two once shared the environment-variable grammar,
// which made the engine's key listable, revealable, deletable and decrypted
// into every node's `${VAR}` snapshot on each apply. A rekey leaves each row's
// provenance as it found it: it re-seals a value it did not choose, and
// stamping the rotator over every row made every credential read as set by
// whoever rotated the keyring.
//
// # A write-only value is opened for the resolver alone
//
// [Store.All] opens a write-only row ([Store.SetWriteOnly]); [Store.Get] and
// [Store.Values] refuse it. Later writes of the name and a rekey keep the mark.
// [Store.Values] answers the names asked and only those, in one round trip,
// for the harness's batched read.
//
// # A plain put is right for a credential and wrong for a key
//
// An operator's rotation is last-write-wins by design. So is a write that may have
// to be taken back ([Store.Replace]), which goes by the row it replaces to put that
// back. The engine's own keys are not, and neither is a rekey: a key is minted with [Estate.Create], never
// over one that exists, so two minters keep one key, and the rekey re-seals every row at the version it
// read — because a plain write of what either read undoes whatever landed in
// between.
//
// A row the engine itself replaces, such as an MCP server's OAuth grant
// (`mcp/<server>/refresh`, rotated at each renewal), an integration's consent
// grant (`integration/<kind>/refresh`) or what a module's connection renews
// (`module/<connection>/<value>`), is read with its version ([Estate.Held]) and
// rewritten only at it ([Estate.Swap]); only the engine's view deletes it
// ([Estate.Delete]).
package fleetsecrets

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// Store is the fleet's secret values, sealed under one node's keyring, as the
// OPERATOR's surfaces address them.
type Store struct {
	fleet  coord.Secrets
	cipher secrets.Cipher
}

// New builds a store over a coordination backend and a keyring.
//
// A nil cipher is a store every sealing or opening method answers with
// [secrets.ErrNoKeyring] rather than by resolving to plaintext. No node
// builds one — every node holds a keyring — so it is a caller's mistake,
// refused where it would do harm.
func New(fleet coord.Secrets, cipher secrets.Cipher) *Store {
	if fleet == nil {
		return nil
	}
	return &Store{fleet: fleet, cipher: cipher}
}

// operatorName refuses a name that is the engine's own before anything reads,
// writes or deletes it.
func operatorName(name string) error {
	if secrets.Reserved(name) {
		return fmt.Errorf("%w: %s", secrets.ErrReservedName, name)
	}
	return nil
}

// namesNoRow reports whether name is past [secrets.MaxNameBytes], which no
// write stores a row under: a read or a delete of it answers absent without
// asking the store, whose key it could not be.
func namesNoRow(name string) bool { return len(name) > secrets.MaxNameBytes }

// Set seals a value and writes it for the whole fleet, recording its author
// and the credential beside them — see [secrets.Author] — and the write path
// it arrived by, which [secrets.CheckSource] holds to the paths' own words.
// The value is held to [secrets.MaxValueBytes], as every store holds it.
func (s *Store) Set(ctx context.Context, name, value string, by secrets.Author,
	source secrets.Source, now time.Time) error {

	if err := s.writable(name, value, by, source); err != nil {
		return err
	}
	return s.put(ctx, name, value, by, source, now, false)
}

// SetWriteOnly is [Store.Set] sealing a row marked write-only
// ([secrets.ErrWriteOnly]).
func (s *Store) SetWriteOnly(ctx context.Context, name, value string, by secrets.Author,
	source secrets.Source, now time.Time) error {

	if err := s.writable(name, value, by, source); err != nil {
		return err
	}
	return s.put(ctx, name, value, by, source, now, true)
}

// Create is [Store.Set] only where no value is stored under name, reporting
// whether it wrote: false is another writer's row, and never a failure. opID
// is the create-only request's operation key, stamped on the row so the same
// request retried can [Store.Reclaim] it.
//
// ONE STEP OF THE STORE'S, as [Estate.Create] is: a create-only write that
// read "none stored" and then put its value would seal over a value another
// writer stored between the two.
func (s *Store) Create(ctx context.Context, name, value string, by secrets.Author,
	source secrets.Source, now time.Time, opID string) (bool, error) {

	if err := errors.Join(s.writable(name, value, by, source), checkOpID(opID)); err != nil {
		return false, err
	}
	rec := provenance(name, by, source, now)
	rec.OpID = opID
	rec, err := s.seal(rec, value)
	if err != nil {
		return false, err
	}
	created, err := s.fleet.CreateSecret(ctx, rec)
	if err != nil {
		return false, fmt.Errorf("fleetsecrets: create %s: %w", displayName(name), err)
	}
	return created, nil
}

// OpOf is the operation key of the create that sealed name, when the row was
// sealed, and whether a row is stored at all. A row that another write left has
// none, or one that nobody was told ([Store.Replace]). It reads the row's
// provenance and never opens its value.
//
// THE SEAL'S TIME IS THE ENGINE'S, stamped as the row was written, never the
// key's: a caller mints its own key, and the instant a UUIDv7 carries is
// whatever the caller wrote into it.
func (s *Store) OpOf(ctx context.Context, name string) (string, time.Time, bool, error) {
	if err := operatorName(name); err != nil {
		return "", time.Time{}, false, err
	}
	if namesNoRow(name) {
		return "", time.Time{}, false, nil
	}
	rec, found, err := s.fleet.Secret(ctx, name)
	if err != nil {
		return "", time.Time{}, false, fmt.Errorf("fleetsecrets: read %s: %w", displayName(name), err)
	}
	return rec.OpID, rec.UpdatedAt, found, nil
}

// Reclaim re-seals name with value only while its row is still the one the
// create keyed opID sealed, at or after notBefore by the engine's own clock,
// at the version it read, reporting whether it wrote: false is a row another
// write has made since, or one sealed too long ago, which it leaves alone.
//
// THE RETRY OF A CREATE, and nothing else: it never reads the stored value,
// so the end state is the retried request's whatever the first attempt sent,
// and the answer says nothing about what was stored.
func (s *Store) Reclaim(ctx context.Context, name, value string, by secrets.Author,
	source secrets.Source, now time.Time, opID string, notBefore time.Time) (bool, error) {

	if opID == "" {
		return false, nil
	}
	if err := errors.Join(s.writable(name, value, by, source), checkOpID(opID)); err != nil {
		return false, err
	}
	held, found, err := s.fleet.Secret(ctx, name)
	if err != nil {
		return false, fmt.Errorf("fleetsecrets: read %s: %w", displayName(name), err)
	}
	if !found || held.OpID != opID || held.UpdatedAt.Before(notBefore) {
		return false, nil
	}
	rec := provenance(name, by, source, now)
	rec.OpID = opID
	rec.WriteOnly = held.WriteOnly
	if rec, err = s.seal(rec, value); err != nil {
		return false, err
	}
	wrote, err := s.fleet.UpdateSecret(ctx, rec, held.Version)
	if err != nil {
		return false, fmt.Errorf("fleetsecrets: re-seal %s: %w", displayName(name), err)
	}
	return wrote, nil
}

// Replace is [Store.Set] for a write that may have to be taken back. undo has the
// row it replaced stand again WHOLE, with who stored it and when, or none where
// there was none, and does so only while the row is still this write's: what
// somebody else has stored since is theirs, and leaving it is no error.
//
// undo comes back beside an error too wherever something may be written: an answer
// can be lost on its way.
func (s *Store) Replace(ctx context.Context, name, value string, by secrets.Author,
	source secrets.Source, now time.Time) (undo func(context.Context) error, err error) {

	if err := s.writable(name, value, by, source); err != nil {
		return nil, err
	}
	rec := provenance(name, by, source, now)
	rec.OpID = uuid.NewString()
	for range movedRowAttempts {
		was, held, err := s.fleet.Secret(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("fleetsecrets: read %s: %w", displayName(name), err)
		}
		rec.WriteOnly = was.WriteOnly
		if rec, err = s.seal(rec, value); err != nil {
			return nil, err
		}
		var wrote bool
		if held {
			wrote, err = s.fleet.UpdateSecret(ctx, rec, was.Version)
		} else {
			wrote, err = s.fleet.CreateSecret(ctx, rec)
		}
		unanswered := err != nil
		undo := func(ctx context.Context) error { return s.putBack(ctx, rec, was, held, unanswered) }
		if err != nil {
			return undo, fmt.Errorf("fleetsecrets: replace %s: %w", displayName(name), err)
		}
		if wrote {
			return undo, nil
		}
	}
	return nil, fmt.Errorf("fleetsecrets: %s was rewritten %d times while it was replaced; try again",
		displayName(name), movedRowAttempts)
}

// putBack has was stand under rec's name again, or nothing where none was held, while the row
// there is still rec's: a rekey moves it and leaves it so.
//
// UNANSWERED, THE WRITE MAY STILL COME after a look that finds nothing of it. So it is settled
// first, by another one at the version that it named: the store decides what reaches it in
// order, and whichever comes second finds the row moved.
func (s *Store) putBack(ctx context.Context, rec, was coord.SecretRecord, held, unanswered bool) error {
	name := rec.Name
	if unanswered {
		var stands bool
		var err error
		if held {
			stands, err = s.fleet.UpdateSecret(ctx, was, was.Version)
		} else {
			_, err = s.fleet.CreateSecret(ctx, rec) // and gone again below
		}
		if err != nil {
			return fmt.Errorf("fleetsecrets: put back %s: %w", displayName(name), err)
		}
		if stands {
			return nil
		}
	}
	for range movedRowAttempts {
		row, found, err := s.fleet.Secret(ctx, name)
		if err != nil {
			return fmt.Errorf("fleetsecrets: read %s: %w", displayName(name), err)
		}
		if !found || row.OpID != rec.OpID {
			return nil
		}
		var done bool
		if held {
			done, err = s.fleet.UpdateSecret(ctx, was, row.Version)
		} else {
			done, err = s.fleet.DeleteSecretAt(ctx, name, row.Version)
		}
		if err != nil {
			return fmt.Errorf("fleetsecrets: put back %s: %w", displayName(name), err)
		}
		if done {
			return nil
		}
	}
	return fmt.Errorf("fleetsecrets: %s was rewritten %d times while it was put back; try again",
		displayName(name), movedRowAttempts)
}

// writable holds a write of an operator's secret to the store's rules.
func (s *Store) writable(name, value string, by secrets.Author, source secrets.Source) error {
	return s.checkWrite(operatorWriteName, name, value, by, source)
}

// checkWrite holds one write to the store's rules, before anything is sealed:
// a keyring to seal under, a name by nameRule, which is the view's own (an
// operator's or the engine's), an author the record keeps ([CheckAuthor]), a
// source a path stamps, and a value within [secrets.MaxValueBytes]. With a
// create's [checkOpID], every field the record keeps is bounded here (ADR-0175).
func (s *Store) checkWrite(nameRule func(string) error, name, value string,
	by secrets.Author, source secrets.Source) error {

	if s == nil || s.cipher == nil {
		return secrets.ErrNoKeyring
	}
	if err := nameRule(name); err != nil {
		return err
	}
	if err := CheckAuthor(by); err != nil {
		return err
	}
	if err := secrets.CheckSource(source); err != nil {
		return err
	}
	return secrets.CheckValue(value)
}

// ErrInvalidAuthor reports a write naming an author no record keeps.
var ErrInvalidAuthor = errors.New("fleetsecrets: a secret's author is a login of an actor kind")

// CheckAuthor holds who a write names to the widths a record keeps, each of
// which coord.MaxSecretRecordBytes counts: the author and the credential at
// most a login's [iam.MaxLogin] bytes, and the kind one of [iam.ActorKinds].
// Every principal fits; a host's $USER need not, and `crewlet secrets set`
// names the variable when it does not.
func CheckAuthor(by secrets.Author) error {
	if len(by.Name) > iam.MaxLogin {
		return fmt.Errorf("%w: the author's name is %d bytes, and a record keeps at most %d",
			ErrInvalidAuthor, len(by.Name), iam.MaxLogin)
	}
	if len(by.OperatorID) > iam.MaxLogin {
		return fmt.Errorf("%w: the credential it names is %d bytes, and a record keeps at most %d",
			ErrInvalidAuthor, len(by.OperatorID), iam.MaxLogin)
	}
	if !iam.ActorKind(by.Kind).Valid() {
		return fmt.Errorf("%w: %q is not one of %s", ErrInvalidAuthor,
			textcut.Within(by.Kind, iam.MaxLogin), words.Or(iam.ActorKinds))
	}
	return nil
}

// checkOpID holds a create's operation id to [statelog.MaxCallerOpIDBytes],
// the bound every surface that mints one or takes one back holds it to.
func checkOpID(opID string) error {
	if len(opID) > statelog.MaxCallerOpIDBytes {
		return fmt.Errorf("fleetsecrets: an operation id of %d bytes, and a record keeps at most %d",
			len(opID), statelog.MaxCallerOpIDBytes)
	}
	return nil
}

// operatorWriteName is the name rule of an operator's write: not one of the
// engine's own names, and one the ${VAR} grammar can reference.
func operatorWriteName(name string) error {
	if err := operatorName(name); err != nil {
		return err
	}
	return secrets.CheckName(name)
}

// put seals and writes a value, marked write-only when writeOnly says so or the
// row it replaces is. A race with the read exposes nothing: the put replaces
// the value whole.
func (s *Store) put(ctx context.Context, name, value string, by secrets.Author,
	source secrets.Source, now time.Time, writeOnly bool) error {

	if !writeOnly {
		held, found, err := s.fleet.Secret(ctx, name)
		if err != nil {
			return fmt.Errorf("fleetsecrets: read %s: %w", displayName(name), err)
		}
		writeOnly = found && held.WriteOnly
	}
	rec := provenance(name, by, source, now)
	rec.WriteOnly = writeOnly
	rec, err := s.seal(rec, value)
	if err != nil {
		return err
	}
	return s.fleet.PutSecret(ctx, rec)
}

// provenance is a row's name and who is writing it, before anything is
// sealed: the author, what sort of author, the credential beside them, the
// write path it arrived by and when.
func provenance(name string, by secrets.Author, source secrets.Source,
	now time.Time) coord.SecretRecord {

	return coord.SecretRecord{
		Name: name, UpdatedAt: now.UTC(), UpdatedBy: by.Name,
		UpdatedByKind: by.Kind, OperatorID: by.OperatorID, Source: string(source),
	}
}

// seal is value sealed into rec, under rec's own name and with the key id
// denormalised beside it — the row every write hands coordination, with its
// provenance as rec states it. A write names who is writing it; a rekey keeps
// the provenance the row already carries.
func (s *Store) seal(rec coord.SecretRecord, value string) (coord.SecretRecord, error) {
	sealed, err := s.cipher.Encrypt(value, secrets.AADForVar(rec.Name))
	if err != nil {
		return coord.SecretRecord{}, fmt.Errorf("fleetsecrets: seal %s: %w",
			displayName(rec.Name), err)
	}
	keyID, ok := secrets.EnvelopeKeyID(sealed)
	if !ok {
		return coord.SecretRecord{}, fmt.Errorf("fleetsecrets: seal %s: the "+
			"cipher produced no key id", displayName(rec.Name))
	}
	rec.Value, rec.KeyID = sealed, keyID
	return rec, nil
}

// Get unseals one value; a write-only row is refused, unopened.
//
// The error says WHICH failure it was and never carries the value or the
// envelope: a decrypt error that echoed its input would put ciphertext into a
// log that a keyring might later open.
func (s *Store) Get(ctx context.Context, name string) (string, error) {
	return s.value(ctx, name, true)
}

// Resolve unseals what `${name}` stands for now, a write-only row's value too, which resolving is what that is for: [Store.All]
// for one name, for whoever can't wait for the next snapshot. Nobody is shown what it answers.
func (s *Store) Resolve(ctx context.Context, name string) (string, error) {
	return s.value(ctx, name, false)
}

// value opens the operator's row called name.
func (s *Store) value(ctx context.Context, name string, refuseWriteOnly bool) (string, error) {
	if s == nil || s.cipher == nil {
		return "", secrets.ErrNoKeyring
	}
	if err := operatorName(name); err != nil {
		return "", err
	}
	if namesNoRow(name) {
		return "", fmt.Errorf("%w: a name of %d bytes", secrets.ErrNotFound, len(name))
	}
	return s.get(ctx, name, refuseWriteOnly)
}

// get opens one row the caller's view may read, refusing a write-only row
// when refuseWriteOnly is set.
func (s *Store) get(ctx context.Context, name string, refuseWriteOnly bool) (string, error) {
	rec, found, err := s.fleet.Secret(ctx, name)
	if err != nil {
		return "", fmt.Errorf("fleetsecrets: read %s: %w", name, err)
	}
	if !found {
		return "", fmt.Errorf("%w: %s", secrets.ErrNotFound, name)
	}
	if refuseWriteOnly && rec.WriteOnly {
		return "", fmt.Errorf("%w: %s", secrets.ErrWriteOnly, name)
	}
	value, err := s.cipher.Decrypt(rec.Value, secrets.AADForVar(name))
	if err != nil {
		return "", fmt.Errorf("fleetsecrets: open %s: %w", name, err)
	}
	return value, nil
}

// Snapshot is every operator value unsealed, by name, beside its row's
// metadata (when the store wrote it and who did, never the envelope): what a
// node resolves ${VAR} from, and what it says of each value it resolves (a
// credential's expiry, its alarm and Settings › Models & Fleets alike), read in one
// pass.
type Snapshot struct {
	Values  map[string]string
	Records map[string]secrets.Record
}

// All unseals every OPERATOR value, for the resolver's [Snapshot].
//
// ONE ROUND TRIP: ${VAR} expansion happens per role, provider and MCP server,
// so the engine resolves from a snapshot, not the store on every read.
// THE ENGINE'S ROWS ARE NOT OPENED (no reference can name one; decrypting the
// blind-index key into each resolver was all exposure); write-only rows are,
// since resolving `${VAR}` is what they are for.
//
// It FAILS CLOSED on the first row it cannot open: a partial snapshot would
// let missing names resolve silently from the environment, the stale-.env
// shadowing this exists to prevent. Every node goes by the same keys, so a row
// that doesn't open is under one that this node hasn't, a boot failure to read.
func (s *Store) All(ctx context.Context) (Snapshot, error) {
	if s == nil || s.cipher == nil {
		return Snapshot{}, secrets.ErrNoKeyring
	}
	rows, err := s.fleet.SecretValues(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("fleetsecrets: read the secrets: %w", err)
	}
	out := Snapshot{Values: make(map[string]string, len(rows)), Records: make(map[string]secrets.Record, len(rows))}
	for _, row := range rows {
		if secrets.Reserved(row.Name) {
			continue
		}
		value, err := s.cipher.Decrypt(row.Value, secrets.AADForVar(row.Name))
		if err != nil {
			// The NAME, never the envelope: an error that echoed its
			// input would put ciphertext into a log that a keyring
			// might later open.
			return Snapshot{}, fmt.Errorf("fleetsecrets: open %s: %w", row.Name, err)
		}
		out.Values[row.Name], out.Records[row.Name] = value, record(row)
	}
	return out, nil
}

// Values unseals the operator values held under the names asked for, and no
// other: a name nothing holds is simply absent from the answer.
//
// It serves a reader needing SEVERAL values at once, such as a CLI run
// resolving one document's `${VAR}` references (POST /secrets/reveal, or the
// CLI's fleetBackend with the engine stopped), handing over only those asked.
// A RESERVED NAME IS REFUSED before anything is read, as [Store.Get] refuses
// one: no reference can name an engine row. A write-only row asked for refuses
// the whole read ([WriteOnlyError]). It FAILS CLOSED on a requested row it
// cannot open, for [Store.All]'s reason, and opens only what was asked, so an
// unreadable row nobody named cannot fail the read.
func (s *Store) Values(ctx context.Context, names []string) (map[string]string, error) {
	if s == nil || s.cipher == nil {
		return nil, secrets.ErrNoKeyring
	}
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		if err := operatorName(name); err != nil {
			return nil, err
		}
		wanted[name] = true
	}
	out := make(map[string]string, len(wanted))
	if len(wanted) == 0 {
		return out, nil
	}
	// ONE LISTING rather than a read per name, which is [Store.All]'s round
	// trip: the rows a company document names are a handful of a bucket that
	// is itself small, and the values are opened only for the names asked.
	rows, err := s.fleet.SecretValues(ctx)
	if err != nil {
		return nil, fmt.Errorf("fleetsecrets: read the secrets: %w", err)
	}
	var writeOnly []string
	for _, row := range rows {
		if wanted[row.Name] && row.WriteOnly {
			writeOnly = append(writeOnly, row.Name)
		}
	}
	if len(writeOnly) > 0 {
		return nil, &WriteOnlyError{Names: writeOnly}
	}
	for _, row := range rows {
		if !wanted[row.Name] {
			continue
		}
		value, err := s.cipher.Decrypt(row.Value, secrets.AADForVar(row.Name))
		if err != nil {
			return nil, fmt.Errorf("fleetsecrets: open %s: %w", row.Name, err)
		}
		out[row.Name] = value
	}
	return out, nil
}

// WriteOnlyError names, sorted, the write-only rows a read asked for. It is a
// [secrets.ErrWriteOnly].
type WriteOnlyError struct{ Names []string }

func (e *WriteOnlyError) Error() string {
	return secrets.ErrWriteOnly.Error() + ": " + strings.Join(e.Names, ", ")
}

func (e *WriteOnlyError) Unwrap() error { return secrets.ErrWriteOnly }

// Inventory is what the store holds, read in one pass and opening nothing:
// the operator's rows' metadata, sorted by name, and the engine's own rows
// counted per keyring key, naming none.
type Inventory struct {
	Records []secrets.Record
	Engine  secrets.EngineKeys

	// Active names the key that a row is sealed under from now on. Empty on a store without a keyring.
	Active string
}

// Inventory reads the store's metadata once ([Inventory]). ONE PASS for a
// reader that answers both halves, as GET /secrets does on every reconcile
// of crewlet-operator's sync: each pass carries every sealed value across
// the node's link.
//
// NO VALUES, ever, and NO KEYRING NEEDED: this is what an operator reads to
// answer "is X set", so a node that cannot decrypt can still say what exists,
// and what it counts of the engine's rows is whether a rotation moved them,
// which the key id beside each envelope answers.
func (s *Store) Inventory(ctx context.Context) (Inventory, error) {
	if s == nil {
		return Inventory{}, secrets.ErrNoKeyring
	}
	rows, err := s.fleet.SecretValues(ctx)
	if err != nil {
		return Inventory{}, fmt.Errorf("fleetsecrets: list the secrets: %w", err)
	}
	out := Inventory{Records: make([]secrets.Record, 0, len(rows))}
	if s.cipher != nil {
		out.Active = s.cipher.ActiveKeyID()
	}
	for _, row := range rows {
		if secrets.Reserved(row.Name) {
			if out.Engine.ByKey == nil {
				out.Engine.ByKey = map[string]int{}
			}
			out.Engine.Total++
			out.Engine.ByKey[row.KeyID]++
			continue
		}
		// The envelope is dropped on the way out rather than left for a
		// caller to be careful with. A listing is printed, and the one
		// thing that must never reach a terminal is the ciphertext.
		out.Records = append(out.Records, record(row))
	}
	slices.SortFunc(out.Records, func(a, b secrets.Record) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

// List reports what the operator has stored, without opening anything: the
// records of [Store.Inventory], for a reader that needs no engine count.
func (s *Store) List(ctx context.Context) ([]secrets.Record, error) {
	held, err := s.Inventory(ctx)
	return held.Records, err
}

// Describe reports one row's metadata without opening it.
//
// NO KEYRING NEEDED, which is the point: "is X set, and when did it last
// change" is the question asked overwhelmingly more often than "what is X",
// and answering it must not require the ability to decrypt — nor put a
// plaintext credential one typo away from the caller that asked.
func (s *Store) Describe(ctx context.Context, name string) (secrets.Record, bool, error) {
	if s == nil {
		return secrets.Record{}, false, secrets.ErrNoKeyring
	}
	if err := operatorName(name); err != nil {
		return secrets.Record{}, false, err
	}
	if namesNoRow(name) {
		return secrets.Record{}, false, nil
	}
	rec, found, err := s.fleet.Secret(ctx, name)
	if err != nil {
		return secrets.Record{}, false, fmt.Errorf("fleetsecrets: read %s: %w", name, err)
	}
	if !found {
		return secrets.Record{}, false, nil
	}
	return record(rec), true, nil
}

// Unset removes a value, reporting whether it was there.
func (s *Store) Unset(ctx context.Context, name string) (bool, error) {
	if s == nil {
		return false, secrets.ErrNoKeyring
	}
	if err := operatorName(name); err != nil {
		return false, err
	}
	if namesNoRow(name) {
		return false, nil
	}
	return s.unset(ctx, name)
}

// unset deletes one row, once the caller's view has established it may.
func (s *Store) unset(ctx context.Context, name string) (bool, error) {
	removed, err := s.fleet.DeleteSecret(ctx, name)
	if err != nil {
		return false, fmt.Errorf("fleetsecrets: unset %s: %w", name, err)
	}
	return removed, nil
}

// UnsetWhile removes every value of the operator's that match names, for as
// long as still says so, and answers its error once it doesn't: a teardown
// deletes what a connection had sealed, and what another connection of that
// name has sealed since is not its to delete. A nil still asks nobody.
func (s *Store) UnsetWhile(ctx context.Context, still func(context.Context) error, match func(name string) bool) error {
	if s == nil {
		return secrets.ErrNoKeyring
	}
	return s.deleteWhile(ctx, still, func(name string) bool { return !secrets.Reserved(name) && match(name) })
}

// deleteWhile deletes the rows that match names. THE VERSIONS ARE READ BEFORE
// still IS ASKED, and each row goes only at the version read: whatever is
// sealed once still would have said no has another. One that moved although it
// says yes is read again, so none is left behind.
func (s *Store) deleteWhile(ctx context.Context, still func(context.Context) error, match func(name string) bool) error {
	for {
		rows, err := s.fleet.SecretValues(ctx)
		if err != nil {
			return fmt.Errorf("fleetsecrets: read what is to be deleted: %w", err)
		}
		rows = slices.DeleteFunc(rows, func(row coord.SecretRecord) bool { return !match(row.Name) })
		if still != nil {
			if err := still(ctx); err != nil {
				return err
			}
		}
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			if _, err := s.fleet.DeleteSecretAt(ctx, row.Name, row.Version); err != nil {
				return fmt.Errorf("fleetsecrets: unset %s: %w", displayName(row.Name), err)
			}
		}
	}
}

// Rekeyed is what one rekey moved.
type Rekeyed struct {
	// Under names the key that it moved them to.
	Under string

	// Moved names the OPERATOR's rows re-sealed onto the active key.
	Moved []string

	// EngineKeys is how many of the engine's own rows were, named by
	// nobody for [secrets.EngineKeys]' reason.
	EngineKeys int
}

// Rekey re-seals every row under the active key — the operator's AND the
// engine's, because the keyring is one. NOT ALL THAT IT SEALS: the identity
// estate's log-derived personal values the node re-seals beside this pass
// (iamdomain's `Writer.Reseal`).
//
// A row already under it is left alone. THE PROVENANCE AND WRITE-ONLY MARK ARE
// KEPT: stamping the rekeyer would make every credential read as set by
// whoever rotated, the loss [secrets.Author] exists to prevent.
//
// ONE THAT STAYS KEEPS NO OTHER FROM MOVING: a row under a key that was lost
// never opens again. The error names each that stayed, beside what moved. A
// store that doesn't answer ends the pass.
func (s *Store) Rekey(ctx context.Context) (Rekeyed, error) {
	if s == nil || s.cipher == nil {
		return Rekeyed{}, secrets.ErrNoKeyring
	}
	out := Rekeyed{Under: s.cipher.ActiveKeyID()}
	rows, err := s.fleet.SecretValues(ctx)
	if err != nil {
		return out, fmt.Errorf("fleetsecrets: read the secrets: %w", err)
	}
	var errs []error
	for _, row := range rows {
		moved, stays, err := s.rekeyRow(ctx, row, out.Under)
		if err != nil {
			errs = append(errs, err)
			break
		}
		switch {
		case stays != nil:
			errs = append(errs, stays)
		case !moved:
		case secrets.Reserved(row.Name):
			out.EngineKeys++
		default:
			out.Moved = append(out.Moved, row.Name)
		}
	}
	slices.Sort(out.Moved)
	return out, errors.Join(errs...)
}

// movedRowAttempts bounds how many times a rekey re-reads a row a concurrent
// write moved between its read and its write.
//
// THREE, because the writers a row can meet are few and each lands once: an
// operator rotating or deleting it, or another rekey moving it. Two re-reads cover any of them
// landing between each read and write; a row still moving after that is being
// rewritten in a loop, which is worth an error naming it rather than a write
// that spins on it.
const movedRowAttempts = 3

// rekeyRow re-seals one row under the active key, reporting whether it moved
// it, and why it stays where that is the row's own fault; err is the store's.
//
// AT THE VERSION IT READ, and judged again when that lost. The pass reads every
// row first and writes each afterwards, and a plain put of the value it READ
// undoes whatever landed in between: an operator's rotation is reverted to the
// credential it replaced, and a credential an operator deleted comes back. So a
// row that moved is read again and judged on what it holds now (a writer on the
// active key already has nothing to move), and a row that went is left gone.
func (s *Store) rekeyRow(ctx context.Context, row coord.SecretRecord,
	activeKeyID string) (moved bool, stays, err error) {

	for attempt := 1; ; attempt++ {
		if row.KeyID == activeKeyID {
			return false, nil, nil
		}
		value, shut := s.cipher.Decrypt(row.Value, secrets.AADForVar(row.Name))
		if shut != nil {
			// An engine row is NAMED by its owner rather than in full, for the
			// listing's reason.
			return false, fmt.Errorf("fleetsecrets: open %s for rekey: %w",
				displayName(row.Name), shut), nil
		}
		resealed, err := s.seal(row, value)
		if err != nil {
			return false, nil, err
		}
		wrote, err := s.fleet.UpdateSecret(ctx, resealed, row.Version)
		if err != nil {
			return false, nil, fmt.Errorf("fleetsecrets: re-seal %s: %w",
				displayName(row.Name), err)
		}
		if wrote {
			return true, nil, nil
		}
		if attempt == movedRowAttempts {
			return false, fmt.Errorf("fleetsecrets: %s was rewritten %d times "+
				"while the rekey moved it; run the rekey again", displayName(row.Name),
				movedRowAttempts), nil
		}
		current, found, err := s.fleet.Secret(ctx, row.Name)
		if err != nil {
			return false, nil, fmt.Errorf("fleetsecrets: re-read %s for rekey: %w",
				displayName(row.Name), err)
		}
		if !found {
			return false, nil, nil
		}
		row = current
	}
}

// displayName is a row's name as an operator surface may print it: the whole
// name for the operator's own, and the owner alone for the engine's.
func displayName(name string) string {
	if !secrets.Reserved(name) {
		return name
	}
	owner, _, _ := strings.Cut(name, "/")
	return "one of the engine's own " + owner + " keys"
}

// record is a row's metadata, with the envelope dropped.
func record(row coord.SecretRecord) secrets.Record {
	return secrets.Record{
		Name: row.Name, KeyID: row.KeyID, UpdatedAt: row.UpdatedAt,
		UpdatedBy: row.UpdatedBy, UpdatedByKind: row.UpdatedByKind,
		OperatorID: row.OperatorID, Source: secrets.Source(row.Source),
		Version: row.Version, WriteOnly: row.WriteOnly,
	}
}

// Estate is the ENGINE's view of the same bucket: its own key material, under
// names in [secrets.CheckEstateName]'s grammar, and nothing else.
//
// It exists so that the one party that may address a reserved row does so
// through a type no operator surface is handed. Every method refuses a name
// outside the engine's namespace, so an estate caller cannot reach an
// operator's credential either.
type Estate struct{ store *Store }

// Estate is this store's engine view.
func (s *Store) Estate() *Estate {
	if s == nil {
		return nil
	}
	return &Estate{store: s}
}

// Get opens one of the engine's own rows.
func (e *Estate) Get(ctx context.Context, name string) (string, error) {
	if e == nil || e.store.cipher == nil {
		return "", secrets.ErrNoKeyring
	}
	if err := secrets.CheckEstateName(name); err != nil {
		return "", err
	}
	return e.store.get(ctx, name, false)
}

// Create seals and writes one of the engine's own rows only where no row is
// stored under its name, reporting whether it wrote. False is somebody else's
// row — a concurrent writer of the same name — and never a failure.
//
// THE ONE WAY A KEY IS WRITTEN. A plain put of a fresh key over one that
// exists breaks nothing at once and makes every value already derived under
// the old key unmatchable; a read-then-put that found none races the next
// minter to the same outcome. Only the store can decide "none is there" and
// "write mine" as one step.
func (e *Estate) Create(ctx context.Context, name, value string, by secrets.Author,
	source secrets.Source, now time.Time) (bool, error) {

	if e == nil {
		return false, secrets.ErrNoKeyring
	}
	if err := e.store.checkWrite(secrets.CheckEstateName, name, value, by, source); err != nil {
		return false, err
	}
	rec, err := e.store.seal(provenance(name, by, source, now), value)
	if err != nil {
		return false, err
	}
	created, err := e.store.fleet.CreateSecret(ctx, rec)
	if err != nil {
		return false, fmt.Errorf("fleetsecrets: create %s: %w", displayName(name), err)
	}
	return created, nil
}

// Held is one of the engine's own rows as [Estate.Held] opens it: its value,
// and the store's version of the row it was read at, which [Estate.Swap]
// writes over.
type Held struct {
	Value   string
	Version uint64
}

// Held opens one of the engine's own rows with the version it was read at,
// reporting false, and no error, where no row is stored under name.
//
// FOR A ROW THE ENGINE REPLACES, which a key is not: an MCP server's OAuth
// grant is renewed at its vendor and rewritten each time, and the rewrite is
// only safe at the version the renewal began from ([Estate.Swap]).
func (e *Estate) Held(ctx context.Context, name string) (Held, bool, error) {
	if e == nil || e.store.cipher == nil {
		return Held{}, false, secrets.ErrNoKeyring
	}
	if err := secrets.CheckEstateName(name); err != nil {
		return Held{}, false, err
	}
	rec, found, err := e.store.fleet.Secret(ctx, name)
	if err != nil {
		return Held{}, false, fmt.Errorf("fleetsecrets: read %s: %w", displayName(name), err)
	}
	if !found {
		return Held{}, false, nil
	}
	value, err := e.store.cipher.Decrypt(rec.Value, secrets.AADForVar(name))
	if err != nil {
		return Held{}, false, fmt.Errorf("fleetsecrets: open %s: %w", displayName(name), err)
	}
	return Held{Value: value, Version: rec.Version}, true, nil
}

// Swap seals value over one of the engine's own rows only while the row is
// still at version, reporting whether it wrote. False is a LOST RACE (the row
// moved or went away since the caller read it, [Estate.Held]), never a
// failure, and the caller re-reads before deciding anything again.
//
// THE ONE REWRITE OF A ROW THE ENGINE REPLACES. A plain put of a renewed
// grant over one another node renewed meanwhile would keep the token the
// vendor has already retired and lose the one it issued.
func (e *Estate) Swap(ctx context.Context, name, value string, version uint64, by secrets.Author,
	source secrets.Source, now time.Time) (bool, error) {

	if e == nil {
		return false, secrets.ErrNoKeyring
	}
	if err := e.store.checkWrite(secrets.CheckEstateName, name, value, by, source); err != nil {
		return false, err
	}
	rec, err := e.store.seal(provenance(name, by, source, now), value)
	if err != nil {
		return false, err
	}
	wrote, err := e.store.fleet.UpdateSecret(ctx, rec, version)
	if err != nil {
		return false, fmt.Errorf("fleetsecrets: re-seal %s: %w", displayName(name), err)
	}
	return wrote, nil
}

// DeleteAt removes one of the engine's own rows where it is still at version,
// what [Estate.Held] read, reporting whether it was. Only the engine's view
// deletes an engine row: the operator's [Store.Unset] refuses every reserved name.
func (e *Estate) DeleteAt(ctx context.Context, name string, version uint64) (bool, error) {
	if e == nil {
		return false, secrets.ErrNoKeyring
	}
	if err := secrets.CheckEstateName(name); err != nil {
		return false, err
	}
	removed, err := e.store.fleet.DeleteSecretAt(ctx, name, version)
	if err != nil {
		return false, fmt.Errorf("fleetsecrets: delete %s: %w", displayName(name), err)
	}
	return removed, nil
}

// DeleteWhile is [Store.UnsetWhile] for the engine's own rows of one owner
// ([secrets.CheckEstateName]).
func (e *Estate) DeleteWhile(ctx context.Context, owner string, still func(context.Context) error,
	match func(name string) bool) error {

	if e == nil {
		return secrets.ErrNoKeyring
	}
	under := owner + "/"
	if !secrets.Reserved(under) {
		return fmt.Errorf("%w: %q is none of the engine's own owners", secrets.ErrInvalidName, owner)
	}
	return e.store.deleteWhile(ctx, still, func(name string) bool { return strings.HasPrefix(name, under) && match(name) })
}
