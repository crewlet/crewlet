package iamdomain

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/statelog"
)

// The fields a second factor's credential carries in [Credential.Extra]: an
// authenticator's last accepted step, and the hashes of the recovery codes not
// used yet.
const (
	extraLastStep  = "last_step"
	extraVerifiers = "verifiers"
)

// TOTPCredential is an authenticator's credential around a seed ALREADY SEALED
// under this id ([Sealer.SealCredential]). The enrolment's own code is spent
// with it: step is the last one accepted.
func TOTPCredential(id, sealedSeed string, step int64) Credential {
	return Credential{V: DocumentVersion, ID: id, Method: MethodTOTP, Verifier: sealedSeed}.
		carrying(extraLastStep, step)
}

// RecoveryCredential is a person's set of recovery codes, by their hashes.
func RecoveryCredential(id string, verifiers []string) Credential {
	return Credential{V: DocumentVersion, ID: id, Method: MethodRecovery}.
		carrying(extraVerifiers, verifiers)
}

// LastStep is the last authenticator step accepted, or zero for none yet: a
// code cannot have been used again if none has been used.
func (c Credential) LastStep() int64 {
	var step int64
	if json.Unmarshal(c.Extra[extraLastStep], &step) != nil {
		return 0
	}
	return step
}

// RecoveryVerifiers are the hashes of the recovery codes not used yet.
func (c Credential) RecoveryVerifiers() []string {
	var out []string
	if json.Unmarshal(c.Extra[extraVerifiers], &out) != nil {
		return nil
	}
	return out
}

// carrying is c with one carried field replaced, on a copy of its map, so the
// row a decide read is never written through.
func (c Credential) carrying(key string, value any) Credential {
	raw, err := json.Marshal(value)
	if err != nil {
		return c
	}
	extra := maps.Clone(c.Extra)
	if extra == nil {
		extra = map[string]json.RawMessage{}
	}
	extra[key] = raw
	c.Extra = extra
	return c
}

// ErrFactorSpent refuses a second factor that checked out and was used by the
// time its use was recorded: one code presented twice at once.
var ErrFactorSpent = errors.New("iamdomain: this second factor was already spent")

// FactorSpend is one second factor that checked out, to be recorded as used.
type FactorSpend struct {
	PersonID string

	// Credential is the id of the credential the code matched, and Step the
	// authenticator step it was for or Verifier the recovery code's own hash.
	Credential string
	Step       int64
	Verifier   string

	// OpID is this use's alone: two uses under one would be one in the ledger.
	OpID   string
	Reason string

	// After is what the rows the code was checked on were current through, which
	// the judging snapshot waits for, or zero for this node's own.
	After statelog.Position
}

// FactorSpent is what recording a use answers. Remaining is how many recovery
// codes are left, and describes the record only on a result that is this call's
// own ([statelog.Result.Collapsed]).
type FactorSpent struct {
	Result    statelog.Result
	Remaining int
}

// SpendSecondFactor records a second factor as used, so it proves nobody again:
// a single use exists only once it is WRITTEN.
//
// JUDGED IN THE RECORD'S SNAPSHOT, where nothing is published for a code it
// holds as used or a credential gone since ([ErrFactorSpent]), nor for a person
// who may no longer act ([ErrProofOver]). The verdict is the last run's.
func (w *Writer) SpendSecondFactor(ctx context.Context, in FactorSpend) (FactorSpent, error) {
	if in.PersonID == "" || in.Credential == "" || in.OpID == "" ||
		(in.Step > 0) == (in.Verifier != "") {
		return FactorSpent{}, errors.New("iamdomain: recording a second factor as used " +
			"needs its person, its credential, an operation id, and the step or the " +
			"recovery code that was used")
	}
	var spent FactorSpent
	result, err := w.rewriteCredentials(ctx, in.PersonID, in.OpID, in.Reason, in.After,
		func(person Person) (held []Credential, err error) {
			held, spent.Remaining, err = in.Of(person)
			return held, err
		})
	spent.Result = result
	return spent, err
}

// Of is person's credentials with in recorded as used and how many recovery
// codes that leaves, or the refusal: [Writer.SpendSecondFactor]'s verdict.
func (in FactorSpend) Of(person Person) ([]Credential, int, error) {
	if !person.Stage.MayAct() {
		return nil, 0, ErrProofOver
	}
	held := slices.Clone(person.Credentials)
	at := slices.IndexFunc(held, func(c Credential) bool {
		return c.ID == in.Credential && c.RevokedAt.IsZero()
	})
	if at < 0 {
		return nil, 0, ErrFactorSpent
	}
	used, left, ok := held[at].spend(in)
	if !ok {
		return nil, 0, ErrFactorSpent
	}
	held[at] = used
	return held, left, nil
}

// spend is c with in recorded as used and how many recovery codes that leaves,
// or false where c holds it as used already.
func (c Credential) spend(in FactorSpend) (Credential, int, bool) {
	switch c.Method {
	case MethodTOTP:
		return c.carrying(extraLastStep, in.Step), 0, in.Step > c.LastStep()
	case MethodRecovery:
		left := c.RecoveryVerifiers()
		at := slices.Index(left, in.Verifier)
		if at < 0 {
			return c, 0, false
		}
		left = slices.Delete(left, at, at+1)
		return c.carrying(extraVerifiers, left), len(left), true
	}
	return c, 0, false
}
