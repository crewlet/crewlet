package call

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module"
)

// TestARedirectTakesNoKeyAlong holds where a request may be sent on to, and
// that a key goes to the host the definition named and to no other.
func TestARedirectTakesNoKeyAlong(t *testing.T) {
	for name, c := range map[string]struct {
		tool   string
		status int
		to     string
		want   []string // every address asked, in order
		fails  string
	}{
		"a read, moved on its host":     {"search", 308, "/v2/search", []string{"/v1/search", "https://api.desk.example/v2/search"}, ""},
		"a read, found on its host":     {"bare", 302, "/v2/tickets", []string{"/v1/tickets", "https://api.desk.example/v2/tickets"}, ""},
		"a write, moved on its host":    {"tell", 307, "/v2/tell", []string{"/v1/tell", "https://api.desk.example/v2/tell"}, ""},
		"a write, found elsewhere":      {"tell", 302, "/v2/tell", []string{"/v1/tell"}, "302"},
		"a write, sent to another host": {"tell", 307, "https://files.example/x", []string{"/v1/tell"}, "307"},
		"a read, sent to another host":  {"own", 302, "https://files.example/x?sig=1", []string{"/base/api/me", "https://files.example/x?sig=1"}, ""},
		"a POST that reads, elsewhere":  {"search", 307, "https://files.example/x", []string{"/v1/search"}, "307"},
		"a read, sent on without TLS":   {"bare", 302, "http://files.example/x", []string{"/v1/tickets"}, "without TLS"},
		"a read, sent nowhere":          {"open", 302, "", []string{"/status"}, "302"},
	} {
		b := newBench(t)
		b.vendor.answer = func(w http.ResponseWriter, _ seen, n int) {
			if n == 1 {
				if c.to != "" {
					w.Header().Set("Location", c.to)
				}
				w.WriteHeader(c.status)
				return
			}
			fmt.Fprint(w, `{}`)
		}
		_, err := b.tool(t, c.tool, "ada", map[string]any{"q": "x", "text": "x"})
		if (err == nil) != (c.fails == "") || err != nil && !strings.Contains(err.Error(), c.fails) {
			t.Errorf("%s said %v, want %q", name, err, c.fails)
		}
		all := b.vendor.requests()
		if len(all) != len(c.want) {
			t.Errorf("%s made %d requests, want %d", name, len(all), len(c.want))
			continue
		}
		for i, want := range c.want {
			if asked, _, _ := strings.Cut(all[i].url, "?api_key="); !strings.HasSuffix(asked, want) {
				t.Errorf("%s asked %s, want %s", name, all[i].url, want)
			}
		}
		if len(all) < 2 {
			continue
		}
		first, then := fmt.Sprint(all[0].header, all[0].body), fmt.Sprint(all[1].header, all[1].body)
		if other := strings.HasPrefix(c.want[1], "https://files."); other && strings.Contains(then, "key-of") {
			t.Errorf("%s took the key along: %s", name, then)
		} else if !other && first != then {
			t.Errorf("%s sent\n%s\nfirst and then\n%s", name, first, then)
		}
	}
	b := newBench(t)
	b.vendor.answer = func(w http.ResponseWriter, _ seen, n int) {
		w.Header().Set("Location", fmt.Sprintf("/again/%d", n))
		w.WriteHeader(http.StatusFound)
	}
	if _, err := b.tool(t, "open", "ada", nil); err == nil || !strings.Contains(err.Error(), "more than 5 times in a row") || len(b.vendor.requests()) != maxHops+1 {
		t.Errorf("a circle of redirects said %v after %d requests", err, len(b.vendor.requests()))
	}
}

// TestADefinitionsHostIsReachedOnThePublicInternetAlone holds that a module's
// author cannot point the engine at the company's own network, while an address
// a person of the company gave is dialled as it is.
func TestADefinitionsHostIsReachedOnThePublicInternetAlone(t *testing.T) {
	named := strings.NewReplacer("api.desk.example", "127.0.0.1").Replace(desk)
	d, err := module.Parse([]byte(named))
	if err != nil {
		t.Fatal(err)
	}
	b := newBench(t)
	c, err := New(Options{Definition: d, Connection: "desk", Stored: b.stored.get})
	if err != nil {
		t.Fatal(err)
	}
	c.pause = b.clock.Wait
	b.Caller = c
	if _, err := b.tool(t, "open", "ada", nil); !errors.Is(err, httpx.ErrNotPublic) || failure(t, err).Outcome != module.Wrong {
		t.Errorf("a definition that names this machine said %v", err)
	}
	b.stored.set("company.url", "http://"+httpxtest.Refusing(t))
	if _, err := b.tool(t, "own", "ada", nil); err == nil || errors.Is(err, httpx.ErrNotPublic) {
		t.Errorf("an address the company gave said %v, and it is only not there", err)
	}
	// A server of the company's own that sends the engine on is no longer an
	// address the company gave.
	srv := httptest.NewServer(http.RedirectHandler("https://127.0.0.1:1/secrets", http.StatusFound))
	defer srv.Close()
	b.stored.set("company.url", srv.URL)
	if _, err := b.tool(t, "own", "ada", nil); !errors.Is(err, httpx.ErrNotPublic) {
		t.Errorf("sent on to this machine by a server of the company's, it said %v", err)
	}
	for name, o := range map[string]Options{
		"no definition": {Connection: "desk", Stored: b.stored.get},
		"no connection": {Definition: d, Stored: b.stored.get},
		"nothing kept":  {Definition: d, Connection: "desk"},
	} {
		if _, err := New(o); err == nil {
			t.Errorf("a caller was made with %s", name)
		}
	}
}

// TestADefaultIsReachedOnThePublicInternetAlone holds that an address nobody at the company
// gave is the author's, whichever way a request goes there, and that one they gave on the
// same machine is dialled.
func TestADefaultIsReachedOnThePublicInternetAlone(t *testing.T) {
	here := "https://" + httpxtest.Refusing(t)
	d, err := module.Parse([]byte(strings.Replace(strings.Replace(desk,
		"url: {kind: url, label: Address}", `url: {kind: url, label: Address, default: "`+here+`"}`, 1),
		"auth:\n", "  servers:\n    ours: {url: \"{company.url}/mcp\", as: company}\nauth:\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	b := newBench(t)
	if b.Caller, err = New(Options{Definition: d, Connection: "desk", Stored: b.stored.get}); err != nil {
		t.Fatal(err)
	}
	b.pause = b.clock.Wait
	for name, send := range map[string]func(address string) error{
		"a request of the definition": func(string) error { _, err := b.tool(t, "own", "ada", nil); return err },
		"a program's": func(address string) error {
			_, err := b.pass(t, Passed{Method: "GET", URL: address + "/api/me", As: "company"})
			return err
		},
		"one to a tool server": func(string) error {
			s, err := b.Server(t.Context(), &d.Agent.Servers[0], "ada")
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = post(t, s)
			return err
		},
	} {
		for answer, public := range map[string]bool{"": true, here + "/": true, here + "/theirs": false} {
			b.stored.set("company.url", answer)
			address := cmp.Or(strings.TrimSuffix(answer, "/"), here)
			if err := send(address); err == nil || errors.Is(err, httpx.ErrNotPublic) != public {
				t.Errorf("%s, with the answer %q, said %v; held to the public internet: want %v", name, answer, err, public)
			}
		}
	}
}

// TestATokenIsSignedAsItsDefinitionSays holds the three ways a vendor checks a
// token, and that it lives no longer than the definition allows.
func TestATokenIsSignedAsItsDefinitionSays(t *testing.T) {
	block := func(kind string, der []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec, ecErr := x509.MarshalPKCS8PrivateKey(ecKey)
	for name, c := range map[string]struct {
		algorithm module.Algorithm
		secret    string
		check     any
	}{
		"a shared secret":           {module.HS256, "a-signing-secret", []byte("a-signing-secret")},
		"an RSA key":                {module.RS256, block("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey), nil), &rsaKey.PublicKey},
		"an RSA key out of a file":  {module.RS256, strings.ReplaceAll(block("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey), nil), "\n", `\n`), &rsaKey.PublicKey},
		"an RSA key on one line":    {module.RS256, strings.ReplaceAll(block("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey), nil), "\n", ""), &rsaKey.PublicKey},
		"an elliptic key":           {module.ES256, block("PRIVATE KEY", ec, ecErr), &ecKey.PublicKey},
		"an elliptic key in a file": {module.ES256, strings.ReplaceAll(block("PRIVATE KEY", ec, ecErr), "\n", `\n`), &ecKey.PublicKey},
		"an elliptic key, one line": {module.ES256, strings.ReplaceAll(block("PRIVATE KEY", ec, ecErr), "\n", ""), &ecKey.PublicKey},
	} {
		b := newBench(t)
		b.stored.set("company.signer", c.secret)
		b.stored.set("company.org", "key-7")
		b.auths["signed"].JWT.Algorithm = c.algorithm
		if _, err := b.tool(t, "token", "ada", nil); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		sent := strings.TrimPrefix(b.vendor.requests()[0].header.Get("Authorization"), "Bearer ")
		claims := jwt.MapClaims{}
		token, err := jwt.ParseWithClaims(sent, claims, func(*jwt.Token) (any, error) { return c.check, nil },
			jwt.WithValidMethods([]string{string(c.algorithm)}), jwt.WithTimeFunc(b.clock.Now), jwt.WithIssuedAt())
		if err != nil {
			t.Errorf("%s: the vendor says %v", name, err)
			continue
		}
		from, until := claims["iat"].(float64), claims["exp"].(float64)
		if now := float64(b.clock.Now().Unix()); from != now-60 || until != now+540 {
			t.Errorf("%s: it is good from %v to %v, seconds from now", name, from-now, until-now)
		}
		if claims["iss"] != "desk" || claims["sub"] != "ada" || claims["scope"] != "all" || claims["aud"] != nil || token.Header["kid"] != "key-7" {
			t.Errorf("%s: it says %v, %v", name, token.Header, claims)
		}
	}
	for _, algorithm := range []module.Algorithm{module.RS256, module.ES256, "none"} {
		b := newBench(t)
		b.auths["signed"].JWT.Algorithm = algorithm
		if _, err := b.tool(t, "token", "ada", nil); err == nil || strings.Contains(err.Error(), "a-signing-secret") || len(b.vendor.requests()) != 0 {
			t.Errorf("a key that is none for %s said %v", algorithm, err)
		}
	}
	// A token that lives a minute is not signed as one that ended already.
	b := newBench(t)
	b.auths["signed"].JWT.Lasts = time.Minute
	if _, err := b.tool(t, "token", "ada", nil); err != nil {
		t.Fatal(err)
	}
	claims := jwt.MapClaims{}
	sent := strings.TrimPrefix(b.vendor.requests()[0].header.Get("Authorization"), "Bearer ")
	if _, _, err := jwt.NewParser().ParseUnverified(sent, claims); err != nil || claims["exp"].(float64) != float64(b.clock.Now().Add(45*time.Second).Unix()) {
		t.Errorf("a token of a minute says %v, %v", claims, err)
	}
}
