package call

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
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

// ONE AUTH SIGNS FOR EVERY HOST OF A CLOUD, for the service and the region in the name the
// program chose, and signs nothing for a host that has neither.
func TestAProgramsRequestIsSignedForTheHostItChose(t *testing.T) {
	b, _ := signingIn(t)
	send := func(address string) (*Answer, error) {
		return b.pass(t, Passed{Method: "GET", URL: address, As: "anywhere", Agent: "ada"})
	}
	if _, err := send("https://queues.ap-3.cloud.example/v1/all?b=2&a=1"); err != nil {
		t.Fatal(err)
	}
	signedAs(t, b.last(t), "ap-3", "queues")
	before := len(b.vendor.requests())
	for address, want := range map[string]string{
		"https://api.eu-1.cloud.example/servers":    "signs for the service in a host's name, and api.eu-1.cloud.example has none",
		"https://queues.europe.cloud.example/v1":    "its hosts don't list it",
		"https://files.eu-1.cloud.example/v1":       "its hosts don't list it",
		"https://queues.eu-1.cloud.example.us/v1/a": "its hosts don't list it",
	} {
		if _, err := send(address); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s says %v, want %q", address, err, want)
		}
	}
	if after := len(b.vendor.requests()); after != before {
		t.Errorf("%d requests went out all the same", after-before)
	}
}

// A PROGRAM SAYS WHAT EACH REQUEST IS SIGNED FOR, one word for each that the file asks for,
// and nothing goes out with another. Whoever allows the request reads them.
func TestAProgramsRequestIsSignedForTheWordsItBrings(t *testing.T) {
	b, _ := signingIn(t)
	send := func(as string, where map[string]string) (*Answer, error) {
		return b.pass(t, Passed{Method: "GET", URL: "https://api.eu-1.cloud.example/", As: as, Agent: "ada", Where: where})
	}
	for _, project := range []string{"abc-0001", "abc-0002"} {
		if _, err := send("files", map[string]string{"project": project, "mode": "as team"}); err != nil {
			t.Fatal(err)
		}
		got := b.last(t).header
		id := "id-" + strings.TrimPrefix(got.Get("X-Amz-Security-Token"), "token-")
		if !strings.Contains(got.Get("Authorization"), " Credential="+id+"@"+project+"/") || got.Get("X-Mode") != "as team" {
			t.Errorf("for %s it goes out as %v", project, got)
		}
	}
	before := len(b.vendor.requests())
	for name, c := range map[string]struct {
		as    string
		where map[string]string
		want  string
	}{
		"none":              {"files", nil, `the request says nothing under where of the project that "files" signs for`},
		"one is left out":   {"files", map[string]string{"project": "abc-0001"}, "of the mode"},
		"one more":          {"files", map[string]string{"project": "abc-0001", "mode": "plain", "zone": "a"}, `has "zone" under where`},
		"another word":      {"files", map[string]string{"project": "abc-0001", "mode": "team"}, `has "team" under where as the mode`},
		"more than a match": {"files", map[string]string{"project": "abc-0001/x", "mode": "plain"}, `has "abc-0001/x" under where as the project`},
		"a line break":      {"files", map[string]string{"project": "abc-0001\n", "mode": "plain"}, "under where as the project"},
		"an empty one":      {"files", map[string]string{"project": "", "mode": "plain"}, `has "" under where as the project`},
		"an auth without":   {"agent", map[string]string{"project": "abc-0001"}, `"agent" signs for nothing of that name`},
		"nobody":            {module.Nobody, map[string]string{"project": "abc-0001"}, "which only an auth takes"},
	} {
		_, err := send(c.as, c.where)
		if unsent, ok := errors.AsType[*Unsent](err); !ok || !strings.Contains(unsent.Why, c.want) {
			t.Errorf("%s: it says %v, want %q", name, err, c.want)
		}
		if shown, err := b.Show(t.Context(), Passed{Method: "GET", URL: "https://api.eu-1.cloud.example/", As: c.as, Agent: "ada", Where: c.where}); err == nil {
			t.Errorf("%s: it is never sent, and shown as %+v", name, shown)
		}
	}
	if after := len(b.vendor.requests()); after != before {
		t.Errorf("%d requests went out all the same", after-before)
	}
	where := map[string]string{"project": "abc-0001", "mode": "plain"}
	shown, err := b.Show(t.Context(), Passed{Method: "GET", URL: "https://api.eu-1.cloud.example/", As: "files", Agent: "ada", Where: where})
	if err != nil || !maps.Equal(shown.Where, where) {
		t.Errorf("it is shown as %+v, %v", shown, err)
	}
}

// signedAs holds s to a signature of the session that ada was given, over all of it that
// nobody on the way changes, and answers the headers it is over.
func signedAs(t *testing.T, s seen, region, service string) []string {
	t.Helper()
	at, err := url.Parse(s.url)
	if err != nil {
		t.Fatal(err)
	}
	when, err := time.Parse(sigv4.DateFormat, s.header.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	_, names, _ := strings.Cut(s.header.Get("Authorization"), "SignedHeaders=")
	names, _, _ = strings.Cut(names, ",")
	header := http.Header{}
	for _, name := range strings.Split(names, ";") {
		if name != "host" {
			header[http.CanonicalHeaderKey(name)] = s.header.Values(name)
		}
	}
	n := strings.TrimPrefix(s.header.Get("X-Amz-Security-Token"), "token-")
	want := sigv4.Sign(sigv4.Request{Method: s.method, Host: at.Host, Path: at.Path, Query: at.Query(), Header: header, PayloadHash: sigv4.PayloadHash([]byte(s.body))},
		sigv4.Credentials{AccessKeyID: "id-" + n, SecretAccessKey: "key-" + n, SessionToken: "token-" + n}, region, service, when)
	if got := s.header.Get("Authorization"); got != want {
		t.Errorf("%s is signed as %s, want %s", s.url, got, want)
	}
	return strings.Split(names, ";")
}

// A TOOL SERVER THAT TAKES A SIGNATURE gets one over what it is sent, its meta and the
// headers of the protocol with it, and none over what may change on the way.
func TestAToolServerIsSentASignature(t *testing.T) {
	b, _ := signingIn(t)
	s, err := b.Server(t.Context(), &b.def.Agent.Servers[0], "ada")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://tools.eu-1.cloud.example/mcp"; s.Address() != want {
		t.Errorf("it is at %s, want %s", s.Address(), want)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.Address(), strings.NewReader(`{"id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{"Accept": "application/json, text/event-stream", "Content-Type": "application/json", "Mcp-Session-Id": "s-1",
		"Mcp-Protocol-Version": "2025-11-25", "User-Agent": "a client", "Accept-Encoding": "gzip"} {
		req.Header.Set(name, v)
	}
	resp, err := s.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	sent := b.last(t)
	if want := `{"id":1,"method":"tools/list","params":{"_meta":{"ACME_REGION":"eu-1"}}}`; sent.body != want {
		t.Errorf("it is sent %s, want %s", sent.body, want)
	}
	over := signedAs(t, sent, "eu-1", "api")
	if want := []string{"accept", "content-type", "host", "mcp-protocol-version", "mcp-session-id", "x-amz-date", "x-amz-security-token", "x-pass"}; !slices.Equal(over, want) {
		t.Errorf("the signature is over %v, want %v", over, want)
	}
}

// A CREDENTIAL THAT COMES IN XML is read by its paths like any other.
func TestACredentialIsReadOutOfXML(t *testing.T) {
	b, values := signingIn(t)
	file := strings.NewReplacer("{id: session.id, key: session.key, token: session.token}", "{id: Answer.Session.Id, key: Answer.Session.Key, token: Answer.Session.Token}",
		"expires: session.ends_at", "expires: Answer.Session.Ends").Replace(moduletest.Cloud)
	x := benchOf(t, file, values)
	x.vendor.answer = func(w http.ResponseWriter, s seen, n int) {
		if !strings.HasSuffix(s.url, "/sessions") {
			b.vendor.answer(w, s, n)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<Answer xmlns="urn:acme"><Session><Id>id-%d</Id><Key>key-%d</Key><Token>token-%d</Token><Ends>%s</Ends></Session></Answer>`,
			n, n, n, x.clock.Now().Add(time.Hour).Format(time.RFC3339))
	}
	if _, err := x.tool(t, "list_servers", "ada", nil); err != nil {
		t.Fatal(err)
	}
	signedAs(t, x.last(t), "eu-1", "api")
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
