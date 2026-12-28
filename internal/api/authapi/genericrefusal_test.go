package authapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// armsDirectory answers each login a sign-in arm is about: somebody who does
// not exist, somebody who cannot act, somebody who holds no password, a
// reservation, a directory this node cannot read — a person whose password is
// rightPassword, for the arm that presents another and the control that
// presents it — and a person who holds rightPassword AND a second factor, an
// authenticator app and a recovery set, for the arms that get past the first
// factor and fail at the second.
type armsDirectory struct {
	stubDirectory
	verifier string

	// foreignKeys are keys somebody's password is sealed under that this
	// node's keyring lacks.
	foreignKeys []string

	// factors are the second factors each person who holds any holds
	// beside their password, by person id.
	factors map[string][]iamdomain.Credential
}

// rightPassword is the one password the arms' people hold.
const rightPassword = "the-one-right-passphrase"

func (d armsDirectory) PersonByLogin(_ context.Context, login string) (
	iamdomain.Sighting, error) {

	password := func(person string) []iamdomain.Credential {
		id := "cred-" + login
		return []iamdomain.Credential{{V: iamdomain.DocumentVersion, ID: id,
			Method:   iamdomain.MethodPassword,
			Verifier: sealedPassword(person, id, d.verifier)}}
	}
	switch login {
	case "broken.store":
		return iamdomain.Sighting{}, errors.New("the replicated estate is not open")
	case "sam.suspended":
		return iamdomain.Sighting{ID: "p-sam", Kind: iam.KindPerson,
			Stage: iam.StageSuspended, Login: login, Credentials: password("p-sam")}, nil
	case "no.password":
		return iamdomain.Sighting{ID: "p-nopass", Kind: iam.KindPerson,
			Stage: iam.StageActive, Login: login,
			Credentials: []iamdomain.Credential{{V: iamdomain.DocumentVersion,
				ID: "pat-1", Method: iamdomain.MethodToken}}}, nil
	case "dana.sre":
		return iamdomain.Sighting{ID: "p-dana", Kind: iam.KindPerson,
			Stage: iam.StageActive, Login: login, Credentials: password("p-dana")}, nil
	case "lost.key":
		return iamdomain.Sighting{ID: "p-lost", Kind: iam.KindPerson,
			Stage: iam.StageActive, Login: login,
			Credentials: []iamdomain.Credential{{V: iamdomain.DocumentVersion,
				ID: "cred-lost", Method: iamdomain.MethodPassword,
				Verifier: sealedUnderLostKey("p-lost", "cred-lost",
					iamdomain.FieldPassword, d.verifier)}}}, nil
	case "tess.factor", "tris.factor":
		id := factorPerson
		if login == "tris.factor" {
			id = recoveryPerson
		}
		return iamdomain.Sighting{ID: id, Kind: iam.KindPerson,
			Stage: iam.StageActive, Login: login,
			Credentials: append(password(id), d.factors[id]...)}, nil
	}
	return iamdomain.Sighting{}, nil
}

// factorPerson is the id of the arms' person who holds a second factor — the
// id her seed is sealed to — and recoveryPerson another who holds the same
// kinds: two people, because a second factor's failures climb a curve keyed on
// the PERSON, and two arms at one person would be one arm's refusal and the
// next one's wait.
const (
	factorPerson   = "p-tess"
	recoveryPerson = "p-tris"
)

// wrongAppCode is six digits that are not the app code for totpSeed at clock,
// nor at either step the drift tolerance also accepts.
func wrongAppCode(t *testing.T) string {
	t.Helper()
	return wrongAppCodeAt(t, clock)
}

// wrongAppCodeAt is [wrongAppCode] at another instant, for a case whose
// surface's clock has moved.
func wrongAppCodeAt(t *testing.T, at time.Time) string {
	t.Helper()
	step := credential.TOTPStep(at)
	accepted := map[string]bool{}
	for _, at := range []int64{step - 1, step, step + 1} {
		code, err := credential.TOTPCode(totpSeed, at)
		if err != nil {
			t.Fatal(err)
		}
		accepted[code] = true
	}
	for _, candidate := range []string{"000000", "111111", "222222"} {
		if !accepted[candidate] {
			return candidate
		}
	}
	t.Fatal("every candidate is a code the app accepts at this instant")
	return ""
}

// SignIn finds nobody by an address: that arm is somebody who does not exist,
// looked up the way an address is. The keys are the company's, whoever is asked
// about.
func (d armsDirectory) SignIn(ctx context.Context, login, _ string) (iamdomain.SignIn, error) {
	found := iamdomain.SignIn{PasswordKeys: append([]string{"k1"}, d.foreignKeys...)}
	if login == "" {
		return found, nil
	}
	var err error
	found.Person, err = d.PersonByLogin(ctx, login)
	return found, err
}

// ONE GENERIC REFUSAL FOR EVERY LOGIN ARM.
//
// A sign-in surface must not be a roster: whatever went wrong (unknown login or
// address, suspended, no or wrong password, unreadable directory, wrong app
// code, spent recovery code) the caller gets ONE status and ONE body, byte for
// byte, and one failed attempt on the trail. The last two leave
// by the second-factor check's own path, so they are held here. The derivation
// each arm spends is [TestEverySignInArmWaitsForTheVerifyCap]'s. The control is
// the right password, NOT refused, or every arm would pass on a surface that
// refused everything. Mutation: answer any one arm with another code — the second-factor refusal
// given a code of its own included — and its row goes red.
func TestOneGenericRefusalForEveryLoginArm(t *testing.T) {
	t.Parallel()
	hasher := credential.NewHasher(cheap, 1)
	verifier, err := hasher.Hash(t.Context(), rightPassword)
	if err != nil {
		t.Fatal(err)
	}
	// TESS'S SECOND FACTORS: an app, and a recovery set from which one code
	// is already spent — gone from the set, as a sign-in that used it
	// leaves it.
	codes, verifiers, err := credential.NewRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	spentRecovery := codes[0]
	remaining, _ := json.Marshal(verifiers[1:])
	factors := map[string][]iamdomain.Credential{}
	for _, person := range []string{factorPerson, recoveryPerson} {
		factors[person] = []iamdomain.Credential{
			{V: iamdomain.DocumentVersion, ID: person + "-app", Method: iamdomain.MethodTOTP,
				Verifier: sealedSeed(t, person, person+"-app", totpSeed)},
			{V: iamdomain.DocumentVersion, ID: person + "-codes", Method: iamdomain.MethodRecovery,
				Extra: map[string]json.RawMessage{"verifiers": remaining}},
		}
	}
	audit := &recordingAudit{}
	b := bootstrapFor(t)
	mux := http.NewServeMux()
	buildWith(t, b, func(o *authapi.Options) {
		o.Throttle = credential.NewThrottle(credential.ThrottleDeps{
			Now:   func() time.Time { return clock },
			Sleep: func(context.Context, time.Duration) {},
		})
		o.Hasher = hasher
		o.Directory = armsDirectory{verifier: verifier, factors: factors}
		o.Audit = audit
	}).Routes(mux)

	signIn := func(source int, login, password, code string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{
			"login": login, "password": password, "code": code,
		})
		r := httptest.NewRequest(http.MethodPost, "/auth/login",
			strings.NewReader(string(body)))
		// A SOURCE PER ARM, and a person per second-factor arm, so no
		// two arms share a curve — a pair's or a person's — and none is
		// the one a curve turned away: that refusal is deliberately
		// specific, and it is not what this case is about.
		r.RemoteAddr = "198.51.100." + strconv.Itoa(source) + ":5100"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}

	arms := []struct{ name, login, password, code string }{
		{"nobody by that login", "nobody.here", rightPassword, ""},
		{"nobody at that address", "gone@example.com", rightPassword, ""},
		{"a directory this node cannot read", "broken.store", rightPassword, ""},
		{"a person suspended, with the right password", "sam.suspended", rightPassword, ""},
		{"a person who holds no password", "no.password", rightPassword, ""},
		{"a wrong password", "dana.sre", "not-the-passphrase-at-all", ""},
		// PAST THE FIRST FACTOR, and refused at the second — a path of its
		// own through the second-factor check, which must answer in the
		// same bytes at the same deadline as every arm above.
		{"the right password and a wrong app code", "tess.factor", rightPassword,
			wrongAppCode(t)},
		{"the right password and a spent recovery code", "tris.factor", rightPassword,
			spentRecovery},
	}
	var first *httptest.ResponseRecorder
	for i, arm := range arms {
		rec := signIn(i+1, arm.login, arm.password, arm.code)
		if first == nil {
			first = rec
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s answered %d (%s), want 401", arm.name, rec.Code, rec.Body)
			}
		}
		if rec.Code != first.Code || rec.Body.String() != first.Body.String() {
			t.Errorf("%s answered %d %s, and %s answered %d %s — two refusals "+
				"a caller can tell apart", arm.name, rec.Code, rec.Body,
				arms[0].name, first.Code, first.Body)
		}
	}
	_, failures := audit.snapshot()
	counted := map[types.FailureMethod]int{}
	for _, f := range failures {
		if !f.Throttled {
			counted[f.Method]++
		}
	}
	if counted[types.FailPassword] != len(arms)-2 ||
		counted[types.FailSecondFactor] != 2 {
		t.Errorf("the trail tallied %v, want one failed sign-in per arm: %d at "+
			"the password and 2 at the second factor", counted, len(arms)-2)
	}

	// THE CONTROLS: the right password is not the refusal, and neither is
	// the right password with the right code.
	if rec := signIn(len(arms)+1, "dana.sre", rightPassword, ""); rec.Code != http.StatusOK {
		t.Errorf("the right password answered %d (%s), want 200", rec.Code, rec.Body)
	}
	if rec := signIn(len(arms)+2, "tess.factor", rightPassword, appCode(t, clock)); rec.Code != http.StatusOK {
		t.Errorf("the right password and code answered %d (%s), want 200",
			rec.Code, rec.Body)
	}
}
