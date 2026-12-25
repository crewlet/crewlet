package authapi_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// WHERE A PASSWORD CAN'T BE CHECKED HERE, EVERY LOGIN'S REFUSAL SAYS SO.
//
// One person's password is sealed under a key this node lacks. Said of them
// alone it would name them, so an unknown login, a wrong password and their own
// right one are one 503 in one body, each a counted failure, with no Retry-After
// since no wait brings a key back; and somebody whose password opens still signs
// in. The CONTROLS: a node whose ring has the key signs them in, and once no
// password is under it a wrong one is a wrong password again.
//
// Mutations: answer the 503 for the person alone and the unknown login's differs;
// refuse before the password is checked and the right one is 503.
func TestAPasswordThatCantBeCheckedIsEveryLoginsRefusal(t *testing.T) {
	t.Parallel()
	hasher := credential.NewHasher(cheap, 1)
	digest, err := hasher.Hash(t.Context(), rightPassword)
	if err != nil {
		t.Fatal(err)
	}
	source := 0
	signIn := func(mux *http.ServeMux, login, password string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"login": login, "password": password})
		r := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(string(body)))
		// A SOURCE PER ATTEMPT, so none is the curve's refusal.
		source++
		r.RemoteAddr = "198.51.100." + strconv.Itoa(source) + ":5100"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	node := func(sealer authapi.Sealer, keys ...string) (*http.ServeMux, *recordingAudit) {
		audit := &recordingAudit{}
		mux := http.NewServeMux()
		buildWith(t, bootstrapFor(t), func(o *authapi.Options) {
			o.Hasher, o.Audit, o.Sealer = hasher, audit, sealer
			o.Directory = armsDirectory{verifier: digest, foreignKeys: keys}
		}).Routes(mux)
		return mux, audit
	}

	lacking, audit := node(stubSealer{}, lostKey)
	arms := []struct{ name, login, password string }{
		{"nobody by that login", "nobody.here", rightPassword},
		{"nobody at that address", "gone@example.com", rightPassword},
		{"a directory this node cannot read", "broken.store", rightPassword},
		{"a person suspended", "sam.suspended", rightPassword},
		{"a person who holds no password", "no.password", rightPassword},
		{"a wrong password", "dana.sre", "not-the-passphrase-at-all"},
		{"the right password under the lost key", "lost.key", rightPassword},
		{"a wrong password under the lost key", "lost.key", "not-the-passphrase-at-all"},
	}
	first := signIn(lacking, arms[0].login, arms[0].password)
	if first.Code != http.StatusServiceUnavailable ||
		codeOf(t, first) != string(httpjson.CodeIdentityUnavailable) {
		t.Fatalf("%s answered %d %s, want 503 %s", arms[0].name, first.Code,
			first.Body, httpjson.CodeIdentityUnavailable)
	}
	if held := first.Header().Get("Retry-After"); held != "" {
		t.Errorf("the refusal names a wait of %s seconds, and no wait brings a key back", held)
	}
	for _, words := range []string{"may be wrong", "can't check", "reset link"} {
		if !strings.Contains(first.Body.String(), words) {
			t.Errorf("the refusal does not say %q: %s", words, first.Body)
		}
	}
	for _, arm := range arms[1:] {
		if rec := signIn(lacking, arm.login, arm.password); rec.Code != first.Code ||
			rec.Body.String() != first.Body.String() ||
			!maps.EqualFunc(rec.Header(), first.Header(), slices.Equal[[]string]) {
			t.Errorf("%s answered %d %s %v, and %s answered %d %s %v — two refusals a "+
				"caller can tell apart", arm.name, rec.Code, rec.Body, rec.Header(),
				arms[0].name, first.Code, first.Body, first.Header())
		}
	}
	if _, failures := audit.snapshot(); len(failures) != len(arms) ||
		slices.ContainsFunc(failures, func(f authevents.Failure) bool {
			return f.Method != types.FailPassword
		}) {
		t.Errorf("%d refusals were counted as %+v", len(arms), failures)
	}
	if rec := signIn(lacking, "dana.sre", rightPassword); rec.Code != http.StatusOK {
		t.Errorf("a password this node can open answered %d %s beside one it can't",
			rec.Code, rec.Body)
	}

	holding, _ := node(ringWithLostKey, lostKey)
	if rec := signIn(holding, "lost.key", rightPassword); rec.Code != http.StatusOK {
		t.Errorf("a node whose ring has the key answered %d %s", rec.Code, rec.Body)
	}
	moved, _ := node(stubSealer{})
	for what, mux := range map[string]*http.ServeMux{
		"a node whose ring caught up":            holding,
		"a node with no password under that key": moved,
	} {
		if rec := signIn(mux, "dana.sre", "not-the-passphrase-at-all"); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s answered a wrong password %d %s, want 401", what, rec.Code, rec.Body)
		}
	}
}

// AN ATTEMPT THAT COULDN'T BE CHECKED CLIMBS THE CURVE, or a node lacking a key
// would be the place to guess without one. Mutation: release the ticket instead
// of failing it and the fourth try is served.
func TestAnUncheckedAttemptClimbsTheCurve(t *testing.T) {
	t.Parallel()
	r := newSignInRig(t)
	r.estate.passwordKeys = []string{lostKey}
	for guess := 1; guess <= 3; guess++ {
		if got := r.login(t, "jane.doe", "not-the-password-at-all", ""); got != http.StatusServiceUnavailable {
			t.Fatalf("guess %d answered %d, want 503", guess, got)
		}
	}
	if got := r.login(t, "jane.doe", "not-the-password-at-all", ""); got != http.StatusTooManyRequests {
		t.Errorf("the fourth guess answered %d, want 429", got)
	}
}

// SOMEBODY SIGNED IN IS TOLD OF THEIR OWN PASSWORD ALONE.
//
// A step-up and a password change check the caller's own row, so theirs under a
// lost key is a 503 that sends them for a reset link, counted as a failure; and
// a colleague's says nothing here: a wrong password of theirs is wrong.
//
// Mutation: ask about the company's keys here as the sign-in does and the
// colleague's row turns the second refusal into a 503.
func TestAStepUpAndAPasswordChangeSpeakOfTheirOwnPasswordAlone(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{
		"/auth/step-up":  `{"password":"` + password + `"}`,
		"/auth/password": changeBody(password, newPassword),
	}
	wrong := map[string]string{
		"/auth/step-up":  `{"password":"not-the-password-at-all"}`,
		"/auth/password": changeBody("not-the-password-at-all", newPassword),
	}
	for path, body := range bodies {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := newSignInRig(t)
			passwordOnly(r.estate)
			digest := openedPassword(t, r.estate.person.ID, r.estate.person.Credentials[0])
			r.estate.passwordKeys = []string{lostKey}
			if rec := r.asPerson(http.MethodPost, path, wrong[path]); rec.Code != http.StatusUnauthorized {
				t.Errorf("a wrong password beside a colleague's lost key answered %d %s, "+
					"want 401", rec.Code, rec.Body)
			}
			r.estate.person.Credentials[0].Verifier = sealedUnderLostKey(r.estate.person.ID,
				r.estate.person.Credentials[0].ID, iamdomain.FieldPassword, digest)
			rec := r.asPerson(http.MethodPost, path, body)
			if rec.Code != http.StatusServiceUnavailable ||
				!strings.Contains(rec.Body.String(), "reset link") {
				t.Errorf("their own under the lost key answered %d %s, want 503 "+
					"naming the reset link", rec.Code, rec.Body)
			}
			if _, failures := r.audit.snapshot(); len(failures) != 2 {
				t.Errorf("counted %d failures, want both", len(failures))
			}
			if len(r.estate.passwordSets) != 0 {
				t.Error("a password that wasn't checked was changed")
			}
		})
	}
}

// A RESET LINK'S NEW PASSWORD DOESN'T WAIT FOR THE OLD ONE'S TRIES.
//
// Somebody whose password can't be checked tries it until they wait, by login
// and by address, then spends their link: the next sign-in from that browser is
// served, by either name. THEIR ADDRESS IS UNDER THE LOST KEY TOO, as it would be,
// so nothing here can read it. The CONTROL is the same person from another source,
// whose failures nobody's link clears.
//
// Mutation: leave the curve alone in the spend and the login is 429.
func TestASpentResetLinkForgetsTheTriesBeforeIt(t *testing.T) {
	t.Parallel()
	const address = "jane.doe@example.com"
	r := newSignInRigWith(t, func(o *authapi.Options) {
		o.Directory = addressedEstate{o.Writer.(*estate), address}
	})
	passwordOnly(r.estate)
	mux := http.NewServeMux()
	r.svc.Routes(mux)
	const here, elsewhere = "203.0.113.9", "198.51.100.40"
	names := []string{"jane.doe", address}
	for _, name := range names {
		for _, source := range []string{here, elsewhere} {
			for range 3 {
				signInFrom(t, mux, source, name, "not-the-password-at-all", "")
			}
			if rec := signInFrom(t, mux, source, name, password, ""); rec.Code != http.StatusTooManyRequests {
				t.Fatalf("after three tries %s from %s answered %d, want 429; this "+
					"case tests nothing", name, source, rec.Code)
			}
		}
	}
	id, secret := withResetLink(t, r.estate, nil)
	if rec, _ := spendReset(t, mux, id, secret, newPassword); rec.Code != http.StatusOK {
		t.Fatalf("the spend answered %d %s", rec.Code, rec.Body)
	}
	for _, name := range names {
		if rec := signInFrom(t, mux, here, name, newPassword, ""); rec.Code != http.StatusOK {
			t.Errorf("the new password, by %s, answered %d %s", name, rec.Code, rec.Body)
		}
		if rec := signInFrom(t, mux, elsewhere, name, newPassword, ""); rec.Code != http.StatusTooManyRequests {
			t.Errorf("another source's tries at %s were forgotten too: %d", name, rec.Code)
		}
	}
}

// addressedEstate is an estate whose person signs in by an address this node
// can't open.
type addressedEstate struct {
	*estate
	address string
}

func (e addressedEstate) SignIn(ctx context.Context, login, blind string) (iamdomain.SignIn, error) {
	if blind != "" {
		login = e.person.Login
	}
	return e.estate.SignIn(ctx, login, "")
}

func (e addressedEstate) Person(context.Context, string) (iamdomain.PersonRow, error) {
	sealed, err := ringWithLostKey.Seal(e.person.ID, iamdomain.FieldEmail, e.address)
	return iamdomain.PersonRow{ID: e.person.ID, Login: e.person.Login,
		Kind: iam.KindPerson, EmailSealed: []byte(sealed)}, err
}

// A PASSWORD STORED ANOTHER WAY IS STILL THE ONE THAT WAS VERIFIED.
//
// A rekey or a re-hash landing between a change's check and its write rewrites
// the row's bytes and keeps its credential, so the change goes through; a
// password set in between is a new credential, and refuses it.
//
// Mutation: compare the stored bytes and the rekey refuses the change.
func TestARekeyDuringAPasswordChangeDoesntRefuseIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id     string
		status int
	}{
		"a rekey":                    {"pw", http.StatusOK},
		"another password, set then": {"pw-other", http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, h := passwordRig(t)
			cookie := signedIn(t, h)
			digest := openedPassword(t, r.estate.person.ID, r.estate.person.Credentials[0])
			r.estate.beforePassword = func(held []iamdomain.Credential) []iamdomain.Credential {
				out := slices.Clone(held)
				out[0].ID = tc.id
				out[0].Verifier = sealedPassword(r.estate.person.ID, tc.id, digest)
				return out
			}
			rec, _ := send(t, h, http.MethodPost, "/auth/password",
				changeBody(password, newPassword), cookie)
			if rec.Code != tc.status {
				t.Errorf("answered %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
		})
	}
}
