package authapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/secrets"
)

// A SECOND FACTOR'S SEED IS SEALED BEFORE IT ENTERS ANY RECORD, AND STILL
// SIGNS ITS HOLDER IN.
//
// In the clear the seed would reach the person's document, credential row and
// trail entry on every data node, snapshot and backup. The enrolment seals it
// under the fleet keyring, bound to the person and credential, before the write
// is formed: nothing the writer is handed carries it, and it opens only as that
// credential. The next sign-in checks a code against it as before.
// Mutation: store in.Secret rather than the sealed value and the set carries it.
func TestASecondFactorsSeedIsSealedBeforeItEntersAnyRecord(t *testing.T) {
	t.Parallel()
	r := newSignInRig(t)
	secret, err := credential.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	step := credential.TOTPStep(clock)
	code, err := credential.TOTPCode(secret, step)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"secret": secret, "code": code})
	if rec := r.asPerson(http.MethodPost, "/auth/totp", string(body)); rec.Code != http.StatusOK {
		t.Fatalf("the enrolment answered %d (%s)", rec.Code, rec.Body)
	}

	r.estate.mu.Lock()
	held := r.estate.person.Credentials
	written, _ := json.Marshal(held)
	var app iamdomain.Credential
	for _, c := range held {
		if c.Method == iamdomain.MethodTOTP {
			app = c
		}
	}
	r.estate.mu.Unlock()
	if strings.Contains(string(written), secret) {
		t.Fatalf("the credential set the writer was handed carries the seed "+
			"in the clear: %s", written)
	}
	if app.ID == "" || app.ID == "app" {
		t.Fatalf("no new second factor was stored: %+v", held)
	}
	opened, err := stubSealer{}.OpenCredential(r.estate.person.ID,
		app.ID, iamdomain.FieldTOTP, app.Verifier)
	if err != nil || opened != secret {
		t.Fatalf("the stored seed opens as (%q, %v), want the seed enrolled", opened, err)
	}

	// THE ENROLMENT'S OWN CODE IS SPENT, so the sign-in presents the next.
	next, err := credential.TOTPCode(secret, step+1)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.login(t, "jane.doe", password, next); got != http.StatusOK {
		t.Errorf("a code from the sealed seed answered %d, want the sign-in", got)
	}
}

// A SEED THAT DOES NOT OPEN IS NEVER A MATCH.
//
// A seed that is not this credential's — pasted from another credential,
// enrolled in the clear, or sealed under a key this node's ring no longer
// holds — is refused exactly as a wrong code is: the one generic refusal, and
// no session. Opening fetches nothing, so there is no outage to tell apart from
// it.
//
// The CONTROL is the rig's own seed, sealed as its credential, which signs in.
// Mutation: fall back to the stored value when it does not open and the
// in-the-clear row signs in.
func TestASeedThatDoesNotOpenIsNeverAMatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		seed   func(t *testing.T, person string) string
		status int
		code   httpjson.Code
	}{
		{"the credential's own sealed seed (the control)",
			func(t *testing.T, person string) string {
				return sealedSeed(t, person, "app", totpSeed)
			}, http.StatusOK, ""},
		{"a seed sealed for another credential",
			func(t *testing.T, person string) string {
				return sealedSeed(t, person, "a-replaced-credential", totpSeed)
			}, http.StatusUnauthorized, httpjson.CodeSignInRefused},
		{"a seed written in the clear",
			func(*testing.T, string) string { return totpSeed },
			http.StatusUnauthorized, httpjson.CodeSignInRefused},
		{"a seed sealed under a key this node's ring does not hold",
			func(t *testing.T, person string) string {
				return sealedUnderAnotherRing(t, person, "app", totpSeed)
			}, http.StatusUnauthorized, httpjson.CodeSignInRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newSignInRig(t)
			r.estate.mu.Lock()
			for i, c := range r.estate.person.Credentials {
				if c.Method == iamdomain.MethodTOTP {
					r.estate.person.Credentials[i].Verifier = tc.seed(t, r.estate.person.ID)
				}
			}
			r.estate.mu.Unlock()
			rec := r.signIn(t, "jane.doe", password, appCode(t, clock))
			if rec.Code != tc.status {
				t.Fatalf("answered %d (%s), want %d", rec.Code, rec.Body, tc.status)
			}
			if tc.status == http.StatusOK {
				return
			}
			var answer map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &answer)
			if answer["error"] != string(tc.code) {
				t.Errorf("answered %v, want %s", answer["error"], tc.code)
			}
			r.estate.mu.Lock()
			opened := len(r.estate.starts)
			r.estate.mu.Unlock()
			if opened != 0 {
				t.Errorf("a session was opened on a seed that did not open")
			}
		})
	}
}

// sealedUnderAnotherRing is a seed sealed as the right credential under a
// keyring key the rig's ring does not hold — a key dropped before the seed was
// re-sealed.
func sealedUnderAnotherRing(t *testing.T, person, credentialID, seed string) string {
	t.Helper()
	return sealedUnderLostKey(person, credentialID, iamdomain.FieldTOTP, seed)
}

// lostKey is a keyring key [fixtureSealer] lacks, and ringWithLostKey the ring
// of a node that has both.
const lostKey = "k0"

var ringWithLostKey = func() *iamdomain.Sealer {
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: lostKey, Keys: map[string][]byte{
		lostKey: []byte(strings.Repeat("0", 32)), "k1": []byte(strings.Repeat("s", 32))}})
	if err != nil {
		panic(err)
	}
	sealer, err := iamdomain.NewSealer(cipher)
	if err != nil {
		panic(err)
	}
	return sealer
}()

// sealedUnderLostKey is a value sealed as one credential's under [lostKey].
func sealedUnderLostKey(person, credentialID string, field iamdomain.Field,
	value string) string {

	sealed, err := ringWithLostKey.SealCredential(person, credentialID, field, value)
	if err != nil {
		panic(err)
	}
	return sealed
}
