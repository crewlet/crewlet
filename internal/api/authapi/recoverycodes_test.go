package authapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// enrol runs both legs of an enrolment through cookie's session.
func enrol(t *testing.T, r *issuerRig, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	offered := r.post(t, auth.PathAuthTOTP, "{}", cookie)
	var seed struct{ Secret string }
	if err := json.Unmarshal(offered.Body.Bytes(), &seed); err != nil || seed.Secret == "" {
		t.Fatalf("the first leg answered %d (%s)", offered.Code, offered.Body)
	}
	code, err := credential.TOTPCode(seed.Secret, credential.TOTPStep(r.clock()))
	if err != nil {
		t.Fatal(err)
	}
	proof, _ := json.Marshal(map[string]string{"secret": seed.Secret, "code": code})
	enrolled := r.post(t, auth.PathAuthTOTP, string(proof), cookie)
	if enrolled.Code != http.StatusOK {
		t.Fatalf("the enrolment answered %d (%s)", enrolled.Code, enrolled.Body)
	}
	return enrolled
}

// THE FIRST RECOVERY CODES RIDE THE ENROLMENT: a person who joined through the
// issuer enrols in the session the invitation opened, and the whole issuer
// session that replaces it may never ask for codes, so the enrolment answers
// them. Replacing an authenticator keeps the codes a person already saved.
// Mutation: drop the codes from the enrolment's write and the first row finds
// none; issue them whatever is held and the second row replaces a saved set.
func TestTheFirstRecoveryCodesRideTheEnrolment(t *testing.T) {
	t.Parallel()
	t.Run("a person who joined through the issuer", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, nil)
		passwordOnly(r.estate)
		enrolled := enrol(t, r, r.issuerSession(t, true, true, clock))
		var answer struct {
			Session       *struct{ Status string }
			RecoveryCodes []string `json:"recovery_codes"`
		}
		_ = json.Unmarshal(enrolled.Body.Bytes(), &answer)
		if answer.Session == nil || answer.Session.Status != "signed_in" || len(answer.RecoveryCodes) != 10 {
			t.Fatalf("the enrolment answered %s, want a session and ten codes", enrolled.Body)
		}
		r.estate.mu.Lock()
		_, held := firstOf(r.estate.person.Credentials, iamdomain.MethodRecovery)
		r.estate.mu.Unlock()
		if !held {
			t.Error("the codes answered are stored nowhere")
		}
	})
	t.Run("a person replacing an authenticator", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, nil)
		whole := r.issuerSession(t, false, false, clock)
		enrolled := enrol(t, r, whole)
		if strings.Contains(enrolled.Body.String(), "recovery_codes") {
			t.Errorf("replacing an authenticator answered %s, want the saved codes kept", enrolled.Body)
		}
		r.estate.mu.Lock()
		kept, _ := firstOf(r.estate.person.Credentials, iamdomain.MethodRecovery)
		r.estate.mu.Unlock()
		if kept.ID != "codes" {
			t.Errorf("the recovery codes are now %q, want the person's own set kept", kept.ID)
		}
	})
}

// firstOf is the first credential of method a set holds.
func firstOf(held []iamdomain.Credential, method iamdomain.CredentialMethod) (iamdomain.Credential, bool) {
	for _, c := range held {
		if c.Method == method {
			return c, true
		}
	}
	return iamdomain.Credential{}, false
}
