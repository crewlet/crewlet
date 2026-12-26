package authapi

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A PERSON CHANGES THEIR OWN PASSWORD.
//
// The CURRENT password is verified as a step-up's is. A person who HOLDS A
// SECOND FACTOR also presents its code ([Service.proveSecondFactor]): absent is
// asked for, wrong or spent is the one refusal, right is SPENT. That is the
// recent proof the change needs, so no step-up comes first; the code is asked
// because the change ends every other session, token and reset link.
// It is [authz.ActionCredentialProof], needing a PERSON PRESENT, so a machine
// token is refused; an exchanged Tier A session has no password. The password
// and a moved revocation epoch are ONE record ([iamdomain.Writer.SetPassword]);
// THIS browser gets a session proved now, or, where none can be opened after the
// change landed, the answer that it is changed ([Service.signedOutByChange]).

// passwordChange is what a change presents: Code is the second factor's,
// asked only of a person who holds one, exactly as a step-up asks it.
type passwordChange struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
	Code            string `json:"code"`
}

// passwordChanged is a change answered without a session: one this node has
// not applied yet, or none could be opened after.
type passwordChanged struct {
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// ownPasswordChanged is why a change ended this person's sessions: the
// reason its epoch move writes on every session it ends, the one THIS browser
// held among them.
const ownPasswordChanged = "changed their own password"

// ChangePassword is `POST /auth/password`.
func (s *Service) ChangePassword(w http.ResponseWriter, r *http.Request) {
	source := s.sourceOf(r)
	principal, resolution := iam.From(r.Context())
	switch resolution {
	case iam.Resolved:
	case iam.Unknown:
		auth.UnavailableIdentity(w, iam.Reason(r.Context()))
		return
	default:
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
		return
	}
	if principal.Kind != iam.KindPerson {
		httpjson.FailWith(w, http.StatusForbidden, httpjson.CodeForbidden,
			map[string]string{"detail": "Only people have passwords. Sign in " +
				"as the person whose password it is."})
		return
	}
	if !s.mayChangeOwnPassword(w, r, principal) {
		return
	}
	body, err := httpjson.ReadBody(w, r, MaxLoginBodyBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var in passwordChange
	if err = json.Unmarshal(body, &in); err != nil {
		httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeInvalidBody)
		return
	}
	// THE NEW ONE IS JUDGED FIRST: it is the caller's own to fix, told to
	// nobody else, and it costs no derivation to refuse.
	if err = credential.CheckStrength(in.NewPassword, s.passwordFloor()); err != nil {
		refuseWeak(w, err)
		return
	}
	// THE CURVE ON WHO THEY ARE SIGNED IN AS, which is the subject here —
	// the step-up's own, so a stolen cookie is not a way round the curve on
	// the password it would change.
	adm, ok := s.admit(w, r, credential.Attempt{
		Source: source, Subject: principal.Login}, types.FailPassword)
	if !ok {
		return
	}
	defer adm.ticket.Release()

	bounded, cancel := context.WithTimeout(r.Context(), signInBudget)
	defer cancel()
	who, err := s.directory.SignIn(r.Context(), principal.Login, "")
	held := who.Person
	adm.ticket.About(held.ID)
	if err != nil {
		log.WarnContext(r.Context(), "api_password_lookup_failed", "error", err)
		auth.UnavailableIdentity(w, err)
		return
	}
	if who.Elsewhere {
		r = r.WithContext(bounded)
	}
	attempt := authevents.Failure{Source: source, Method: types.FailPassword}
	// THE FIELD IS NAMED, in every arm alike: the caller is signed in as the
	// person whose password this is, so it discloses nothing — and the
	// sign-in's own sentence, about "sign-in details", left somebody
	// re-checking the new password on a form that is not a sign-in.
	refuse := func(why string) {
		s.refuseSignInWith(w, r, adm, attempt, why, map[string]string{
			"field": "current_password",
			"detail": "Your current password isn't right. Check it and try " +
				"again."})
	}
	if held.ID != principal.ID.String() || !stageAdmits(held.Stage) {
		if s.decoy(w, r, in.CurrentPassword) {
			refuse("password change: subject not active")
		}
		return
	}
	current, found := firstCredential(held.Credentials, iamdomain.MethodPassword)
	if !found {
		if s.decoy(w, r, in.CurrentPassword) {
			refuse("password change: no password credential")
		}
		return
	}
	stored, missing := s.ownPassword(r.Context(), held.ID, current)
	proved, _, err := s.hasher.Verify(r.Context(), stored, in.CurrentPassword)
	if err != nil {
		abandoned(w, r, err)
		return
	}
	if !proved && len(missing) > 0 {
		s.refuseUnchecked(w, r, adm, attempt, "password change: key missing", missing,
			ownUnchecked)
		return
	}
	if !proved {
		refuse("password change: password mismatch")
		return
	}
	// A SECOND FACTOR THE PERSON HOLDS IS PROVED TOO, on the step-up's own
	// path and in its own words: the password alone was a way to end every
	// other session the person held, and to lock them out, without the
	// authenticator a step-up from them would have asked for.
	var factor factorUse
	if holdsSecondFactor(held) {
		if in.Code == "" {
			// ASKED FOR, and released as neither a success nor a
			// failure — the step-up's reason: the password proved
			// itself, and counted a success it would clear the pair
			// between guesses at the code.
			httpjson.Fail(w, http.StatusUnauthorized,
				httpjson.CodeSecondFactorRequired)
			return
		}
		coded := attempt
		coded.Method = types.FailSecondFactor
		var factored bool
		if factor, factored = s.proveSecondFactor(w, r, adm, coded, who,
			in.Code); !factored {
			return
		}
	}
	replaced, ok := s.ownSession(w, r, held.ID)
	if !ok {
		return
	}
	how := signIn{
		adm: adm, method: types.SignInPassword, factor: factor.factor, stepUp: true,
		elsewhere: who.Elsewhere,
	}.replacing(replaced)
	// BEFORE THE PASSWORD IS STORED: whoever is told to try again still has the one
	// they typed, and the session they typed it in.
	if !s.sparedByNotices(w, r, held, how) {
		return
	}
	digest, hashed := s.hash(w, r, in.NewPassword, "password")
	if !hashed {
		return
	}
	fresh, sealed := s.sealPassword(w, r, held.ID, digest, "password")
	if !sealed {
		return
	}

	// A FRESH OPERATION PER CHANGE: a change asked again is a new one,
	// whose own snapshot reads what the first left — the verifier it
	// verified is gone if the first landed.
	opID := statelog.NewOpID(s.now(), "password-change")
	ended, err := s.account(who.Elsewhere, principal).ChangeOwnPassword(r.Context(), iamdomain.OwnPassword{
		PersonID: held.ID, Proved: current.ID,
		CredentialID: fresh.ID, Verifier: fresh.Verifier,
		OpID: opID, Reason: ownPasswordChanged,
	})
	changed := ended.Result
	switch {
	case s.refusedThere(w, r, "api_password_change_refused", opID, err):
		return
	case errors.Is(err, iamdomain.ErrPasswordMoved):
		s.clearSession(w)
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeStale,
			map[string]string{"detail": "Your password was changed somewhere " +
				"else, so you've been signed out. Sign in with the new one."})
		return
	case removed(err):
		s.proofOfRemoved(w, r)
		return
	case err != nil:
		writeFailed(w, r, "api_password_change_failed", opID, err)
		return
	case !landed(changed):
		unresolvedSaying(w, r, "api_password_change_unresolved", changed, passwordUnresolved)
		return
	}
	s.audit.Emit(r.Context(), types.IAMPasswordChanged{
		Person: held.ID, Login: held.Login, Remote: source,
	})
	log.InfoContext(r.Context(), "api_password_changed", "person", held.ID,
		"position", changed.Position.String())
	if changed.Outcome != statelog.OutcomeApplied {
		// DURABLE AND NOT HERE YET: a session opened now would be opened at
		// the epoch this change ended.
		s.signedOutByChange(w, adm)
		return
	}
	// PROVED HERE AND NOW, as a step-up's replacement is — see the file's
	// own doc.
	// THE NEW PASSWORD, which this record put in the proved one's place.
	how.proof = iamdomain.SessionProof{Password: fresh.ID, Factor: factor.credential}
	// THAT RECORD ENDED THE SESSION IT WAS ASKED THROUGH, with every other.
	how.ended = true
	if who.Elsewhere {
		how.after = changed.Position
	}
	answer, aside, opened := s.openAside(r, held, how)
	switch {
	case opened:
		maps.Copy(w.Header(), aside.Header())
		httpjson.Write(w, http.StatusOK, answer)
	case aside.status == http.StatusUnauthorized:
		aside.replay(w)
	default:
		s.signedOutByChange(w, adm)
	}
}

// passwordUnresolved is what somebody is told whose change nobody can confirm. NEVER TO
// TRY AGAIN: had it landed, the password they would type as the current one is not.
const passwordUnresolved = "Couldn't confirm your password was changed. Sign in with the " +
	"new one. If that doesn't work, use the old one."

// signedOutByChange answers a password change that landed and opened no session:
// "try again" would ask for a password that is no longer theirs.
func (s *Service) signedOutByChange(w http.ResponseWriter, adm admission) {
	adm.ticket.Succeed()
	s.clearSession(w)
	httpjson.Write(w, http.StatusAccepted, passwordChanged{
		Status: "password_changed",
		Detail: "Password changed, and you've been signed out " +
			"everywhere. Sign in again with the new password.",
	})
}

// mayChangeOwnPassword refuses a request that may not change its own password:
// the proof verb's row, decided for the caller's own subject on the principal as
// this request proves it — the current password it presents, and the code where
// its person holds a second factor, are a proof taken now, so the verb's
// recency is met by the request itself, and what the row still decides is that
// a person is present.
func (s *Service) mayChangeOwnPassword(w http.ResponseWriter, r *http.Request,
	principal iam.Principal) bool {

	clock := s.signer.Clock()
	proving := principal
	// THE CEILING A PROOF TAKEN NOW EARNS ON THIS NODE, as the guard stamps
	// one from a session's proof: on the fleet's time, never honoured late.
	proving.ReauthAt = clock.Proved().Lapse(s.policy().StepUp)
	d := authz.Decide(r.Context(), proving, authz.ActionCredentialProof,
		authz.Object{Kind: authz.KindPerson, Owner: principal.ID.String()},
		authz.NoChart{}, clock)
	if d.Unknown() || !d.Allowed {
		authz.EnvelopeRefusal(w, r, authz.Policy{}, d)
		return false
	}
	return true
}

// refuseWeak answers a new password the deployment will not accept: 422, with
// the rule's own sentence — the caller is the person choosing it, and the
// remedy is theirs.
func refuseWeak(w http.ResponseWriter, err error) {
	httpjson.FailWith(w, http.StatusUnprocessableEntity, httpjson.CodeInvalid,
		map[string]string{"detail": err.Error()})
}
