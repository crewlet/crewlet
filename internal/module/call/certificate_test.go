package call

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/crewlet/crewlet/internal/clientca"
	"github.com/crewlet/crewlet/internal/es256"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/sigv4"
)

// signingIn is a bench of the made-up cloud, with keys as the engine makes them.
func signingIn(t *testing.T) (*bench, map[string]any) {
	t.Helper()
	values := map[string]any{"company.slug": "acme", "company.region": "eu-1", "company.anchor": "acme:42:anchor/ab1"}
	for place, m := range map[string]module.Make{"company.authority": module.MakeAuthority, "company.key": module.MakeES256} {
		secret, err := m.New(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		values[place] = secret
	}
	b := benchOf(t, moduletest.Cloud, values)
	b.vendor.answer = func(w http.ResponseWriter, s seen, n int) {
		switch {
		case strings.HasSuffix(s.url, "/sessions"):
			fmt.Fprintf(w, `{"session": {"id": "id-%d", "key": "key-%d", "token": "token-%d", "ends_at": %q}}`, n, n, n, b.clock.Now().Add(time.Hour).Format(time.RFC3339))
		case strings.HasSuffix(s.url, "/token"):
			fmt.Fprintf(w, `{"token": "pass-%d"}`, n)
		default:
			fmt.Fprint(w, `{}`)
		}
	}
	return b, values
}

// certified holds a request to the certificate it came with: the authority vouches for it,
// it is for name and for minutes, and its key signed what the vendor got.
func certified(t *testing.T, b *bench, s seen, authority, name string) *x509.Certificate {
	t.Helper()
	of, err := clientca.Parse(authority)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(s.header.Get("X-Amz-X509"))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := leaf.CheckSignatureFrom(of.Cert); err != nil || leaf.Subject.CommonName != name || !leaf.NotAfter.Equal(b.clock.Now().UTC().Add(15*time.Minute).Truncate(time.Second)) {
		t.Errorf("it came with a certificate of %s until %s: %v", leaf.Subject, leaf.NotAfter, err)
	}
	written, signature, _ := strings.Cut(s.header.Get("Authorization"), ", Signature=")
	scope := s.header.Get("X-Amz-Date")[:8] + "/eu-1/signin/aws4_request"
	credential, names, _ := strings.Cut(written, ", SignedHeaders=")
	if credential != "AWS4-X509-ECDSA-SHA256 Credential="+leaf.SerialNumber.String()+"/"+scope {
		t.Errorf("it is signed as %q", credential)
	}
	at, err := url.Parse(s.url)
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	for _, name := range strings.Split(names, ";") {
		if name != "host" {
			header[http.CanonicalHeaderKey(name)] = s.header.Values(name)
		}
	}
	for _, name := range []string{"X-Amz-X509", "X-Amz-Date", "X-Account"} {
		if header.Get(name) == "" {
			t.Errorf("%s is not signed", name)
		}
	}
	body := sha256.Sum256([]byte(s.body))
	canonical, _ := sigv4.CanonicalRequest(sigv4.Request{Method: s.method, Host: at.Host, Path: at.Path, Header: header, PayloadHash: hex.EncodeToString(body[:])})
	whole := sha256.Sum256([]byte(canonical))
	sum := sha256.Sum256([]byte("AWS4-X509-ECDSA-SHA256\n" + s.header.Get("X-Amz-Date") + "\n" + scope + "\n" + hex.EncodeToString(whole[:])))
	sig, err := hex.DecodeString(signature)
	if err != nil || !ecdsa.VerifyASN1(leaf.PublicKey.(*ecdsa.PublicKey), sum[:], sig) {
		t.Errorf("the certificate's key did not sign what was sent: %v", err)
	}
	return leaf
}

// EACH AGENT SIGNS IN UNDER ITS OWN NAME, with a certificate made for the one request, and
// works with what that brought it. The authority's key stays here.
func TestEachAgentSignsInUnderItsOwnName(t *testing.T) {
	b, values := signingIn(t)
	numbers := map[string]string{}
	for _, agent := range []string{"ada", "senior-backend-engineer"} {
		before := len(b.vendor.requests())
		if _, err := b.tool(t, "list_servers", agent, nil); err != nil {
			t.Fatal(err)
		}
		var session string
		var passed bool
		for i, s := range b.vendor.requests()[before:] {
			switch {
			case strings.HasSuffix(s.url, "/sessions"):
				leaf := certified(t, b, s, values["company.authority"].(string), "acme-acme-seat-"+module.Short(agent))
				numbers[leaf.SerialNumber.String()] = agent
				if want := `"role":"42/` + module.Short(agent) + `"`; !strings.Contains(s.body, want) || strings.Contains(s.body, "profile") {
					t.Errorf("%s asks for %s", agent, s.body)
				}
				session = fmt.Sprintf("token-%d", before+i+1)
			case strings.HasSuffix(s.url, "/token"):
				passed = true
				form, err := url.ParseQuery(s.body)
				if err != nil {
					t.Fatal(err)
				}
				key, err := es256.ParseKey(values["company.key"].(string))
				if err != nil {
					t.Fatal(err)
				}
				token, err := jwt.Parse(form.Get("assertion"), func(*jwt.Token) (any, error) { return &key.PublicKey, nil },
					jwt.WithValidMethods([]string{"ES256"}), jwt.WithTimeFunc(b.clock.Now))
				if err != nil {
					t.Fatal(err)
				}
				id, _ := module.MakeES256.Public(values["company.key"].(string), "id")
				if who, _ := token.Claims.GetSubject(); who != module.Short(agent) || token.Header["kid"] != id {
					t.Errorf("%s asks as %s under the key %v", agent, who, token.Header["kid"])
				}
			}
			for _, sent := range []string{s.body, fmt.Sprint(s.header)} {
				if strings.Contains(sent, "PRIVATE") {
					t.Errorf("a private key was sent to %s", s.url)
				}
			}
		}
		if by := b.last(t).header; session == "" || by.Get("X-Amz-Security-Token") != session || !passed {
			t.Errorf("%s got the session %q, and works with %v", agent, session, by)
		}
	}
	if len(numbers) != 2 {
		t.Errorf("the certificates' numbers are %v", numbers)
	}
}

// WHOSE NAME IS TOO LONG IS NOT SIGNED IN AS ANOTHER: nothing is cut to fit.
func TestANameThatFitsNoCertificateSendsNothing(t *testing.T) {
	b, _ := signingIn(t)
	b.stored.set("company.slug", strings.Repeat("a", 60))
	if _, err := b.tool(t, "list_servers", "ada", nil); err == nil || !strings.Contains(err.Error(), "a certificate is for a name of 1 to 64 plain characters") {
		t.Errorf("it says %v", err)
	}
	b.stored.set("company.slug", "acme")
	b.stored.set("company.authority", nil)
	if _, err := b.tool(t, "list_servers", "ada", nil); err == nil || !strings.Contains(err.Error(), "{company.authority} has no value") {
		t.Errorf("without an authority it says %v", err)
	}
	for _, s := range b.vendor.requests() {
		if strings.HasSuffix(s.url, "/sessions") {
			t.Errorf("it was sent %+v", s)
		}
	}
}

// A PART THAT NOT EVERY SUCH TEXT HAS IS LEFT OUT where it stands alone, in what signs a
// request too. The text itself is not.
func TestAPartThatATextHasNoneOfIsLeftOut(t *testing.T) {
	const head = `headers: {X-Account: "{company.anchor.account}"}`
	_, values := signingIn(t)
	b := benchOf(t, strings.Replace(moduletest.Cloud, head, `headers: {X-Account: "{company.anchor}", X-Profile: "{company.anchor.profile}"}`, 1), values)
	b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) {
		fmt.Fprint(w, `{"token": "a", "session": {"id": "a", "key": "b", "token": "c"}}`)
	}
	signed := func() (*seen, error) {
		before := len(b.vendor.requests())
		_, err := b.tool(t, "list_servers", "ada", nil)
		for _, s := range b.vendor.requests()[before:] {
			if strings.HasSuffix(s.url, "/sessions") {
				return &s, err
			}
		}
		return nil, err
	}
	for anchor, want := range map[string]string{"acme:42:anchor/ab1": "", "acme:42:anchor/ab1/main": "main"} {
		b.stored.set("company.anchor", anchor)
		s, err := signed()
		if err != nil || s == nil {
			t.Fatalf("%s: %v", anchor, err)
		}
		if got, there := s.header["X-Profile"]; there != (want != "") || there && got[0] != want {
			t.Errorf("%s is sent as the profile %q", anchor, got)
		}
	}
	b.stored.set("company.anchor", nil)
	if s, err := signed(); err == nil || s != nil {
		t.Errorf("without an anchor it signs in as %+v, %v", s, err)
	}
	if missing, ok := errors.AsType[*module.Missing](b.absentAt("company.anchor.profile", b.values(t.Context(), nil, For{}))); !ok || missing.Place != "company.anchor.profile" {
		t.Errorf("a part of a text that is not there is missing as %v", missing)
	}
}
