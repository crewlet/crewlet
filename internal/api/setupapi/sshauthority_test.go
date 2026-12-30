package setupapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
)

const sshConnect = `{"values": {"enabled": "true"}, "generate": ["certificate_authority"]}`

// sealedCA is the public line of the authority sealed under its own name.
func sealedCA(t *testing.T, s *surface) string {
	t.Helper()
	held, ok := s.vault.get("SSH_CERTIFICATE_AUTHORITY")
	if !ok {
		t.Fatal("nothing is sealed as SSH_CERTIFICATE_AUTHORITY")
	}
	ca, err := setup.ParseSSHCertificateAuthority(held)
	if err != nil {
		t.Fatal(err)
	}
	return ca.PublicLine()
}

func seal(t *testing.T, s *surface, name, value string) {
	t.Helper()
	if err := s.vault.Set(context.Background(), name, value, secrets.Author{}, secrets.SourceSetup,
		time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func newCA(t *testing.T) string {
	t.Helper()
	value, err := setup.ShapeSSHCertificateAuthority.Mint()
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// CONNECTING AGAIN KEEPS THE AUTHORITY SERVERS ALREADY TRUST: connect,
// disconnect and connect give one public line, and what a staged rotation left
// sealed is neither written over nor taken up again.
func TestReconnectingSSHKeepsTheAuthorityServersTrust(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t)
	s.connect(t, "ssh", sshConnect)
	first := sealedCA(t, s)
	held, _ := s.vault.get("SSH_CERTIFICATE_AUTHORITY")
	next, retired := newCA(t), "ssh-ed25519 AAAA retired\n"
	seal(t, s, "SSH_CERTIFICATE_AUTHORITY_NEXT", next)
	seal(t, s, "SSH_CERTIFICATE_AUTHORITIES_RETIRED", retired)

	if res := s.do(t, http.MethodDelete, "/setup/integrations/ssh", `{"force": true}`, nil); res.Code != http.StatusOK {
		t.Fatalf("disconnect = %d: %s", res.Code, res.Body)
	}
	if doc := s.do(t, http.MethodGet, "/config", "", nil).Body.String(); strings.Contains(doc, "SSH_CERTIFICATE") {
		t.Fatalf("the disconnected document still names the authority: %s", doc)
	}
	res := s.do(t, http.MethodPost, "/setup/integrations/ssh/inputs", sshConnect, nil)
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"wrote_secrets":[]`) {
		t.Errorf("connecting again = %d, want nothing sealed: %s", res.Code, res.Body)
	}

	if again := sealedCA(t, s); again != first {
		t.Errorf("connecting again made a new authority: %q, was %q", again, first)
	}
	if now, _ := s.vault.get("SSH_CERTIFICATE_AUTHORITY"); now != held {
		t.Error("connecting again wrote over the sealed authority")
	}
	doc := s.do(t, http.MethodGet, "/config", "", nil).Body.String()
	if !strings.Contains(doc, "${SSH_CERTIFICATE_AUTHORITY}") {
		t.Errorf("the document does not point at the kept authority: %s", doc)
	}
	if strings.Contains(doc, "SSH_CERTIFICATE_AUTHORITY_NEXT") {
		t.Errorf("connecting took up a rotation the disconnect ended: %s", doc)
	}
	for name, want := range map[string]string{"SSH_CERTIFICATE_AUTHORITY_NEXT": next,
		"SSH_CERTIFICATE_AUTHORITIES_RETIRED": retired} {
		if got, _ := s.vault.get(name); got != want {
			t.Errorf("connecting changed what is sealed as %s", name)
		}
	}
}

// WHAT IS SEALED UNDER THE AUTHORITY'S NAME IS NEVER WRITTEN OVER BY A
// CONNECT: not where it is no authority, not where the store cannot say what it
// holds, and not by a value somebody sends.
func TestAConnectDoesNotWriteOverASealedAuthority(t *testing.T) {
	t.Parallel()
	other := newCA(t)
	sent := `{"values": {"enabled": "true", "certificate_authority": ` + fmt.Sprintf("%q", other) + `}}`
	for name, tc := range map[string]struct {
		held   string
		unread error
		body   string
		status int
		says   string
	}{
		"not an authority": {held: "nonsense", body: sshConnect, status: http.StatusConflict,
			says: "SSH_CERTIFICATE_AUTHORITY"},
		"the store is unreachable": {held: "nonsense",
			unread: fmt.Errorf("read: %w", coord.ErrUnavailable), body: sshConnect,
			status: http.StatusServiceUnavailable, says: "SSH_CERTIFICATE_AUTHORITY"},
		"the row does not open": {held: "nonsense", unread: errors.New("no key opens it"), body: sshConnect,
			status: http.StatusConflict, says: "SSH_CERTIFICATE_AUTHORITY"},
		"another authority sent": {held: newCA(t), body: sent, status: http.StatusConflict,
			says: "rotat"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			s.seed(t)
			seal(t, s, "SSH_CERTIFICATE_AUTHORITY", tc.held)
			s.vault.unread = tc.unread
			before := s.active(t).ID

			res := s.do(t, http.MethodPost, "/setup/integrations/ssh/inputs", tc.body, nil)

			if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.says) {
				t.Errorf("connect = %d: %s", res.Code, res.Body)
			}
			if strings.Contains(res.Body.String(), "PRIVATE KEY") {
				t.Error("the refusal carries a private key")
			}
			if now, _ := s.vault.get("SSH_CERTIFICATE_AUTHORITY"); now != tc.held {
				t.Error("the sealed value was written over")
			}
			if s.active(t).ID != before {
				t.Error("a refused connect changed the document")
			}
		})
	}
}

// THE SAME AUTHORITY SENT AGAIN CHANGES NOTHING, so it is no refusal.
func TestSendingTheSealedAuthorityAgainConnects(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t)
	held := newCA(t)
	seal(t, s, "SSH_CERTIFICATE_AUTHORITY", held)
	s.connect(t, "ssh", `{"values": {"enabled": "true", "certificate_authority": `+fmt.Sprintf("%q", held)+`}}`)
}
