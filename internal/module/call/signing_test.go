package call

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/crewlet/crewlet/internal/module"
)

const (
	bucket = "https://examplebucket.s3.amazonaws.com"
	queue  = "https://example.amazonaws.com"
	api    = "https://api.stores.example"
)

// stores is a made-up storehouse that takes requests signed in every way that makes one good
// for itself alone, or shows a second secret.
const stores = `
format: 1
name: stores
version: 1.0.0
title: Acme Stores
summary: A storehouse nobody runs.
category: cloud
hosts: [examplebucket.s3.amazonaws.com, example.amazonaws.com, api.stores.example, "{company.url}"]
program:
  protocol: 1
  reads: [{post: "https://examplebucket.s3.amazonaws.com/*/search"}]
company:
  settings:
    url: {kind: url, label: Address}
    key: {kind: secret, label: Key}
    signer: {kind: secret, label: Signing key}
    session: {kind: secret, label: Session, optional: true}
    region: {kind: choice, label: Region, default: eu-1, options: [eu-1, us-1]}
    visit: {kind: secret, label: Session of that region, only: {region: us-1}}
  keeps:
    lent:
      secret: true
      issued: {post: https://api.stores.example/v1/grants, as: open, parts: {id: grant.id, key: grant.key, session: grant.session}, lasts: 1h}
agent:
  settings:
    token: {kind: secret, label: Token}
  servers:
    whole: {url: "{company.url}/mcp", as: queue}
    scoped: {url: "https://api.stores.example/mcp?v=1", as: scoped}
auth:
  bucket: {sigv4: {service: s3, region: us-east-1, key_id: "{company.key}", secret: "{company.signer}", token: "{company.session}"}}
  queue: {sigv4: {service: service, region: us-east-1, key_id: "{company.key}", secret: "{company.signer}", token: "{company.session}"}}
  tagged:
    headers: {X-Agent: "{agent.handle}"}
    query: {by: "{agent.handle} & co"}
    sigv4: {service: s3, region: "{company.region}", key_id: "{company.key}@{agent.handle}", secret: "{agent.token}", token: "{company.visit}"}
  lent: {sigv4: {service: s3, region: us-east-1, key_id: "{company.lent.id}", secret: "{company.lent.key}", token: "{company.lent.session}"}}
  scoped:
    headers: {Authorization: "Bearer {jwt}"}
    jwt: {algorithm: HS256, key: "{company.signer}", lasts: 10m, request: {claim: scope, without: [limit, cursor]}}
  proven:
    headers: {Authorization: "Bearer {agent.token}"}
    query: {proof: "{hmac}"}
    hmac: {hash: sha256, signs: "{agent.token}", secret: "{company.signer}", value: "{hex}"}
  sealed:
    headers: {X-Proof: "v1 {hmac}"}
    json: {proof: "{hmac}"}
    hmac: {hash: sha1, signs: "{company.key}:{agent.handle}", secret: "{company.signer}", value: "sha1={base64}"}
  both:
    headers: {Authorization: "Bearer {jwt}"}
    query: {proof: "{hmac}"}
    jwt: {algorithm: HS256, key: "{company.signer}", lasts: 10m, request: {claim: request}}
    hmac: {hash: sha256, signs: "{company.key}", secret: "{company.signer}", value: "{hex}"}
  timed:
    headers: {Authorization: "Bearer {jwt}"}
    jwt: {algorithm: HS256, key: "{company.signer}", lasts: 10m}
  open: {headers: {X-Key: "{company.key}"}}
answers: {says: error.message}
tools:
  object:
    about: Read an object.
    args: {key: {about: Its key}, type: {about: Its kind, optional: true}}
    get: "https://examplebucket.s3.amazonaws.com/files/{args.key}?versions"
    as: bucket
    query: {response-content-type: "{args.type}"}
  borrow: {about: Read an object with what was lent., get: "https://examplebucket.s3.amazonaws.com/lent", as: lent}
  store: {about: Store an object., args: {key: {about: Its key}, text: {about: What it says}}, put: "{company.url}/{args.key}", as: tagged, headers: {X-Amz-Acl: private}, text: "{args.text}"}
  message: {about: Send a message., args: {queue: {about: Its name}, text: {about: What it says}}, post: "https://example.amazonaws.com/{args.queue}/messages", as: queue, json: {text: "{args.text}"}}
  notes:
    about: Read the notes on a thing.
    args: {id: {about: Its id}, tags: {about: Tags, kind: list, optional: true}, limit: {about: How many, kind: number, optional: true}}
    get: "https://api.stores.example/v1/things/{args.id}?all=1"
    as: scoped
    query: {"filter[tag]": "{args.tags}", limit: "{args.limit}"}
  mine: {about: Read what is mine., get: https://api.stores.example/v1/me, as: proven}
  hours: {about: Read when it is open., get: https://api.stores.example/v1/hours, as: timed}
  seal: {about: Seal a thing., post: https://api.stores.example/v1/seal, as: sealed, json: {all: true}}
  ask: {about: Ask the program., by: program, writes: false}
`

// signing is a bench of the storehouse.
func signing(t *testing.T) *bench {
	t.Helper()
	return benchOf(t, stores, map[string]any{
		"company.url": "https://stores.internal:8443/base/", "company.key": "key-of-the-company", "company.signer": "a-signing-secret",
		"company.region": "eu-1", "agent.token": "token-of-an-agent",
	})
}

// last is the request the vendor got last.
func (b *bench) last(t *testing.T) seen {
	t.Helper()
	all := b.vendor.requests()
	if len(all) == 0 {
		t.Fatal("the vendor got nothing")
	}
	return all[len(all)-1]
}

// checked holds a whole request to the signature that AWS's own signer makes of what its vendor
// got: a signer that agrees only with itself certifies nothing.
func checked(t *testing.T, s seen, secret string) {
	t.Helper()
	written := s.header.Get("Authorization")
	credential, rest, _ := strings.Cut(strings.TrimPrefix(written, "AWS4-HMAC-SHA256 Credential="), ", SignedHeaders=")
	names, _, _ := strings.Cut(rest, ", Signature=")
	of := strings.Split(credential, "/")
	if len(of) != 5 {
		t.Fatalf("it is signed as %q", written)
	}
	req, err := http.NewRequestWithContext(t.Context(), s.method, s.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	signed := strings.Split(names, ";")
	for _, name := range signed {
		if name != "host" {
			req.Header[http.CanonicalHeaderKey(name)] = s.header.Values(name)
		}
	}
	at, err := time.Parse("20060102T150405Z", s.header.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(s.body))
	hash, isS3 := hex.EncodeToString(sum[:]), of[3] == "s3"
	by := aws.Credentials{AccessKeyID: of[0], SecretAccessKey: secret, SessionToken: s.header.Get("X-Amz-Security-Token")}
	if err := v4.NewSigner().SignHTTP(t.Context(), by, req, hash, of[3], of[2], at, func(o *v4.SignerOptions) { o.DisableURIPathEscaping = isS3 }); err != nil {
		t.Fatal(err)
	}
	if want := req.Header.Get("Authorization"); written != want {
		t.Errorf("%s %s is signed as\n%s\nand AWS's signer says\n%s", s.method, s.url, written, want)
	}
	if req.URL.String() != s.url {
		t.Errorf("it goes to\n%s\nand is signed for\n%s", s.url, req.URL)
	}
	if sent := s.header.Get("X-Amz-Content-Sha256"); (sent != "") != isS3 || isS3 && sent != hash {
		t.Errorf("the hash of the body is sent to %s as %q", of[3], sent)
	}
	for name := range s.header {
		if strings.HasPrefix(name, "X-Amz-") && !slices.Contains(signed, strings.ToLower(name)) {
			t.Errorf("%s is sent and not signed", name)
		}
	}
}

// TestAWholeIsSignedWithOneFetchOfThree holds that a key, its name and its session are of
// one fetch, and that all of the request is signed again with the next three where the
// vendor takes the first no more.
func TestAWholeIsSignedWithOneFetchOfThree(t *testing.T) {
	b := signing(t)
	b.vendor.answer = func(w http.ResponseWriter, s seen, n int) {
		switch {
		case strings.HasSuffix(s.url, "/v1/grants"):
			fmt.Fprintf(w, `{"grant": {"id": "lent-%d", "key": "secret-%d", "session": "session-%d"}}`, n, n, n)
		case strings.Contains(s.header.Get("Authorization"), "Credential=lent-1/"):
			w.WriteHeader(http.StatusUnauthorized)
		default:
			fmt.Fprint(w, `{}`)
		}
	}
	if _, err := b.tool(t, "borrow", "ada", nil); err != nil {
		t.Fatal(err)
	}
	all := b.vendor.requests()
	if len(all) != 4 {
		t.Fatalf("the vendor got %+v", all)
	}
	for i, n := range map[int]string{1: "1", 3: "3"} {
		if by := all[i].header; !strings.Contains(by.Get("Authorization"), "Credential=lent-"+n+"/") || by.Get("X-Amz-Security-Token") != "session-"+n {
			t.Errorf("request %d is signed with %v", i+1, by)
		}
		checked(t, all[i], "secret-"+n)
	}
}

// claims are what a request's token says.
func claims(t *testing.T, s seen) map[string]any {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(s.header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		t.Fatalf("the token is %q", s.header.Get("Authorization"))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A WHOLE REQUEST IS SIGNED AS THE EXAMPLES OF THOSE WHO CHECK IT: the four of S3's guide, and of
// AWS's suite, for every other service, those that differ in what a request holds.
func TestAWholeRequestIsSignedAsItsExamplesAre(t *testing.T) {
	type by struct {
		as, key, secret string
		at              time.Time
	}
	s3 := by{"bucket", "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)}
	suite := by{"queue", "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)}
	for name, c := range map[string]struct {
		by            by
		send          Passed
		session       string
		signed, proof string
	}{
		"S3's GET Object": {s3, Passed{Method: "GET", URL: bucket + "/test.txt", Header: http.Header{"Range": {"bytes=0-9"}}}, "",
			"host;range;x-amz-content-sha256;x-amz-date", "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"},
		"S3's PUT Object": {s3, Passed{Method: "PUT", URL: bucket + "/test$file.text", Body: []byte("Welcome to Amazon S3."),
			Header: http.Header{"Date": {"Fri, 24 May 2013 00:00:00 GMT"}, "X-Amz-Storage-Class": {"REDUCED_REDUNDANCY"}}}, "",
			"date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class", "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd"},
		"S3's GET Bucket Lifecycle": {s3, Passed{Method: "GET", URL: bucket + "?lifecycle"}, "",
			"host;x-amz-content-sha256;x-amz-date", "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"},
		"S3's Get Bucket (List Objects)": {s3, Passed{Method: "GET", URL: bucket + "/?prefix=J&max-keys=2"}, "",
			"host;x-amz-content-sha256;x-amz-date", "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"},
		"get-vanilla": {suite, Passed{Method: "GET", URL: queue}, "",
			"host;x-amz-date", "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"},
		"get-vanilla-query-order-key-case": {suite, Passed{Method: "GET", URL: queue + "/?Param2=value2&Param1=value1"}, "",
			"host;x-amz-date", "b97d918cfa904a5beff61c982a1b6f458b799221646efd99d3219ec94cdf2500"},
		"get-slashes": {suite, Passed{Method: "GET", URL: queue + "//example//"}, "",
			"host;x-amz-date", "9a624bd73a37c9a373b5312afbebe7a714a789de108f0bdfe846570885f57e84"},
		"get-vanilla-with-session-token": {suite, Passed{Method: "GET", URL: queue + "/"}, "6e86291e8372ff2a2260956d9b8aae1d763fbf315fa00fa31553b73ebf194267",
			"host;x-amz-date;x-amz-security-token", "07ec1639c89043aa0e3e2de82b96708f198cceab042d4a97044c66dd9f74e7f8"},
		"post-header-key-sort": {suite, Passed{Method: "POST", URL: queue + "/", Header: http.Header{"My-Header1": {"value1"}}}, "",
			"host;my-header1;x-amz-date", "c5410059b04c1ee005303aed430f6e6645f61f4dc9e1461ec8f8916fdf18852c"},
		"post-x-www-form-urlencoded": {suite, Passed{Method: "POST", URL: queue + "/", Body: []byte("Param1=value1"),
			Header: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}}, "",
			"content-type;host;x-amz-date", "ff11897932ad3f4e8b18135d722051e5ac45fc38421b1da7b9d196a0fe09473a"},
		// These two have the characters that net/http leaves as they are, and the signature is
		// what AWS's own signer for Go makes.
		"an object with an odd name": {by{"bucket", suite.key, suite.secret, suite.at}, Passed{Method: "PUT", Body: []byte("ü"),
			URL:    bucket + "/files/2026%2FQ4%20a+b!$&'(%C3%BC).txt?x=1%2B2&x=1+2&acl&k-=2&k%2F=1&by=ada+%26+co",
			Header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "X-Amz-Meta-Note": {" two  spaces, a\ttab "}}}, "a-session-token",
			"content-type;host;x-amz-content-sha256;x-amz-date;x-amz-meta-note;x-amz-security-token", "fb0418f6971dac6306a977d531647d82c9afb2a34b5215098906b91fb7d9aad2"},
		"a message to one": {suite, Passed{Method: "POST", Body: []byte(`{"text":"ü"}`), URL: queue + "/2026%2FQ4%20a+b!$&'(%C3%BC).txt/messages?x=1%2B2&x=1+2&acl&k-=2&k%2F=1",
			Header: http.Header{"Content-Type": {"application/json"}}}, "",
			"content-type;host;x-amz-date", "0fe3cc40a65a74872ce94b866e006a70d20fc74d4e6b7c57ff9155b89216e24a"},
	} {
		t.Run(name, func(t *testing.T) {
			b := signing(t)
			b.clock.now = c.by.at
			b.stored.set("company.key", c.by.key)
			b.stored.set("company.signer", c.by.secret)
			if c.session != "" {
				b.stored.set("company.session", c.session)
			}
			c.send.As = c.by.as
			if _, err := b.pass(t, c.send); err != nil {
				t.Fatal(err)
			}
			got := b.last(t)
			_, service, _ := strings.Cut(got.header.Get("Authorization"), "/us-east-1/")
			service, _, _ = strings.Cut(service, "/")
			want := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s/us-east-1/%s/aws4_request, SignedHeaders=%s, Signature=%s",
				c.by.key, c.by.at.Format("20060102"), service, c.signed, c.proof)
			if got.header.Get("Authorization") != want || service != map[string]string{"bucket": "s3", "queue": "service"}[c.by.as] {
				t.Errorf("%s %s is signed as\n%s\nwant\n%s", got.method, got.url, got.header.Get("Authorization"), want)
			}
		})
	}
}

// WHAT IS SIGNED IS WHAT IS SENT, however a place was filled: the vendor computes the signature
// over the characters it gets, so each goes out as it was signed.
func TestAWholeRequestIsSentAsItIsSigned(t *testing.T) {
	const odd = "2026/Q4 a+b!$&'(ü).txt"
	b := signing(t)
	b.stored.set("company.region", "us-1")
	b.stored.set("company.visit", "session-of-the-region")
	for name, c := range map[string]struct {
		tool, secret, url string
		args              map[string]any
		header            map[string]string
	}{
		"a read of S3's": {"object", "a-signing-secret", bucket + "/files/2026/Q4%20a%2Bb%21%24%26%27%28%C3%BC%29.txt?response-content-type=text%2Fplain%3B%20a%2Bb&versions=",
			map[string]any{"key": odd, "type": "text/plain; a+b"}, map[string]string{"X-Amz-Security-Token": "", "Accept": "application/json"}},
		"a write of S3's at the company's own": {"store", "token-of-an-agent", "https://stores.internal:8443/base/2026/Q4%20a%2Bb%21%24%26%27%28%C3%BC%29.txt?by=ada%20%26%20co",
			map[string]any{"key": odd, "text": "ü"}, map[string]string{"X-Amz-Security-Token": "session-of-the-region", "X-Agent": "ada", "X-Amz-Acl": "private",
				"Content-Type": "text/plain; charset=utf-8"}},
		"a write of another service's": {"message", "a-signing-secret", queue + "/2026%2FQ4%20a%2Bb%21%24%26%27%28%C3%BC%29.txt/messages",
			map[string]any{"queue": odd, "text": "ü"}, map[string]string{"Content-Type": "application/json"}},
	} {
		if _, err := b.tool(t, c.tool, "ada", c.args); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := b.last(t)
		if got.url != c.url {
			t.Errorf("%s goes to\n%s\nwant\n%s", name, got.url, c.url)
		}
		for header, want := range c.header {
			if got.header.Get(header) != want {
				t.Errorf("%s has %s %q, want %q", name, header, got.header.Get(header), want)
			}
		}
		checked(t, got, c.secret)
	}
	if got := b.vendor.requests(); !slices.ContainsFunc(got, func(s seen) bool {
		return strings.Contains(s.header.Get("Authorization"), "Credential=key-of-the-company@ada/20261226/us-1/s3/aws4_request")
	}) {
		t.Errorf("nobody signed as the key and the agent, for the region: %+v", got)
	}
	// What carries a request may write these anew, and drop a port that says nothing.
	own := http.Header{"X-Amzn-Trace-Id": {"Root=1"}, "X-Note": {"two  spaces"}}
	if _, err := b.pass(t, Passed{Method: "GET", URL: queue + ":443/a%2Fb/c?x=1+2", As: "queue", Header: own}); err != nil {
		t.Fatal(err)
	}
	got := b.last(t)
	if signed := got.header.Get("Authorization"); strings.Contains(signed, "trace") || strings.Contains(signed, "user-agent") || got.header.Get("X-Amzn-Trace-Id") != "Root=1" {
		t.Errorf("a trace is sent as %q and signed in %s", got.header.Get("X-Amzn-Trace-Id"), signed)
	}
	if want := queue + "/a%2Fb/c?x=1%202"; got.url != want {
		t.Errorf("a program's request goes to %s, want %s", got.url, want)
	}
	checked(t, got, "a-signing-secret")
}

// EACH TRY IS SIGNED FOR ITSELF: a signature says when it was made, and a vendor takes no old one.
func TestEachTryIsSignedAnew(t *testing.T) {
	b := signing(t)
	b.vendor.answer = func(w http.ResponseWriter, _ seen, n int) {
		if n%3 != 0 {
			w.WriteHeader(http.StatusBadGateway)
		}
		fmt.Fprint(w, `{}`)
	}
	if _, err := b.tool(t, "object", "ada", map[string]any{"key": "a"}); err != nil {
		t.Fatal(err)
	}
	all := b.vendor.requests()
	if len(all) != 3 || all[0].header.Get("X-Amz-Date") != "20261226T100000Z" || all[2].header.Get("X-Amz-Date") != "20261226T100002Z" {
		t.Fatalf("it was sent as %+v", all)
	}
	for _, s := range all {
		checked(t, s, "a-signing-secret")
	}
	// A program's address is written once, and each try adds what its auth has to it.
	if _, err := b.pass(t, Passed{Method: "GET", URL: bucket + "/a?z=1", As: "tagged", Agent: "ada"}); err != nil {
		t.Fatal(err)
	}
	if all = b.vendor.requests()[3:]; len(all) != 3 {
		t.Fatalf("it was sent as %+v", all)
	}
	for _, s := range all {
		if want := bucket + "/a?by=ada%20%26%20co&z=1"; s.url != want {
			t.Errorf("it goes to %s, want %s", s.url, want)
		}
		checked(t, s, "token-of-an-agent")
	}
}

// A TOKEN SAYS WHICH REQUEST IT IS FOR, by the words of the address before they are escaped, so it
// makes no other: every parameter that is sent is in it but those the vendor leaves out.
func TestATokenSaysWhichRequestItIsFor(t *testing.T) {
	b := signing(t)
	if _, err := b.tool(t, "notes", "ada", map[string]any{"id": "7/8 ü", "tags": []any{"b & c", "a"}, "limit": 5.0}); err != nil {
		t.Fatal(err)
	}
	got := b.last(t)
	if want := []any{"GET /v1/things/7/8 ü?all=1&filter[tag]=b & c&filter[tag]=a"}; !slices.Equal(claims(t, got)["scope"].([]any), want) {
		t.Errorf("%s has a token for %q, want %q", got.url, claims(t, got)["scope"], want)
	}
	if want := api + "/v1/things/7%2F8%20%C3%BC?all=1&filter%5Btag%5D=b+%26+c&filter%5Btag%5D=a&limit=5"; got.url != want {
		t.Errorf("it goes to\n%s\nwant\n%s", got.url, want)
	}
	for _, c := range []struct{ method, url, as, claim, want string }{
		{"POST", api + "/v1/things", "scoped", "scope", "POST /v1/things"},
		{"GET", api, "scoped", "scope", "GET /"},
		{"DELETE", api + "/v1/things/7?z=1&a=x%20y&cursor=c&a=b&e&sort=up", "scoped", "scope", "DELETE /v1/things/7?a=x y&a=b&e=&sort=up&z=1"},
		{"GET", api + "/v1/things?limit=2&cursor=c", "scoped", "scope", "GET /v1/things"},
		{"GET", api + "/v1/things?z=1&limit=2", "both", "request",
			"GET /v1/things?limit=2&proof=0c973a0374c57586cf7ed186e8f7c2bfbefb6271942fee8f0f30130cdb529752&z=1"},
	} {
		if _, err := b.pass(t, Passed{Method: c.method, URL: c.url, As: c.as}); err != nil {
			t.Fatal(err)
		}
		got := claims(t, b.last(t))
		if says, _ := got[c.claim].([]any); len(says) != 1 || says[0] != c.want {
			t.Errorf("%s %s has a token for %q, want %q alone", c.method, c.url, got[c.claim], c.want)
		}
		if got["iat"] == nil || got["exp"] == nil {
			t.Errorf("the token says %v, and never when it ends", got)
		}
	}
}

// A HASH SHOWS THE SECOND SECRET AND NEVER SENDS IT: the known example of an HMAC, in each place and
// each way it is written.
func TestAHashShowsASecretItNeverSends(t *testing.T) {
	b := signing(t)
	b.stored.set("agent.token", "The quick brown fox jumps over the lazy dog")
	b.stored.set("company.key", "The quick brown fox jumps over the lazy")
	b.stored.set("company.signer", "key")
	if _, err := b.tool(t, "mine", "ada", nil); err != nil {
		t.Fatal(err)
	}
	got := b.last(t)
	if want := "https://api.stores.example/v1/me?proof=f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8"; got.url != want ||
		got.header.Get("Authorization") != "Bearer The quick brown fox jumps over the lazy dog" {
		t.Errorf("it goes to\n%s\nas %q, want\n%s", got.url, got.header.Get("Authorization"), want)
	}
	if _, err := b.tool(t, "seal", " dog", nil); err != nil {
		t.Fatal(err)
	}
	// SHA-1 over `The quick brown fox jumps over the lazy: dog`.
	const proof = "sha1=EeMeHdaSH2/Px7XfhtKMj4qJma0="
	if got = b.last(t); got.header.Get("X-Proof") != "v1 "+proof || got.body != `{"all":true,"proof":"`+proof+`"}` {
		t.Errorf("it has %q and says %s, want %s", got.header.Get("X-Proof"), got.body, proof)
	}
}

// WHAT SIGNED A REQUEST NEVER COMES BACK, neither a secret nor what was made with one, however the
// vendor quotes it.
func TestWhatSignedARequestIsNeverHandedBack(t *testing.T) {
	for tool, secrets := range map[string]func(s seen) []string{
		"object": func(s seen) []string {
			_, signature, _ := strings.Cut(s.header.Get("Authorization"), "Signature=")
			return []string{signature, "key-of-the-company", "session-of-the-company"}
		},
		"notes": func(s seen) []string { return []string{strings.TrimPrefix(s.header.Get("Authorization"), "Bearer ")} },
		"mine": func(s seen) []string {
			_, proof, _ := strings.Cut(s.url, "proof=")
			return []string{proof, "token-of-an-agent"}
		},
		"seal": func(s seen) []string {
			proof := strings.TrimPrefix(s.header.Get("X-Proof"), "v1 ")
			bare := strings.TrimPrefix(proof, "sha1=")
			return []string{proof, bare, url.QueryEscape(proof), url.QueryEscape(bare)}
		},
	} {
		b := signing(t)
		b.stored.set("company.session", "session-of-the-company")
		var quoted string
		b.vendor.answer = func(w http.ResponseWriter, s seen, _ int) {
			quoted = strings.Join(append(secrets(s), "a word"), " and ")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, quoted)
		}
		_, err := b.tool(t, tool, "ada", map[string]any{"key": "a", "id": "1"})
		said := failure(t, err).Says
		if !strings.HasSuffix(said, " and a word") || !strings.HasPrefix(said, Withheld) {
			t.Errorf("%s: of %q it hands back %q", tool, quoted, said)
		}
		for _, secret := range append(secrets(b.last(t)), "a-signing-secret") {
			if len(secret) < leastSecret || strings.Contains(said, secret) {
				t.Errorf("%s hands back %q in %q", tool, secret, said)
			}
		}
	}
}

// WHAT SIGNS A REQUEST GOES ALONG TO NO OTHER, on the same host too where it was made for one
// address. A read is still followed to another host, with nothing that signed it.
func TestWhatIsMadeForOneRequestIsSentWithNoOther(t *testing.T) {
	for name, c := range map[string]struct {
		tool, to string
		follows  bool
	}{
		"a whole one, on its host":   {"object", "/elsewhere", false},
		"a whole one, to another":    {"object", "https://files.example/x", true},
		"a scoped one, on its host":  {"notes", "/v2/notes", false},
		"a scoped one, to another":   {"notes", "https://files.example/x", true},
		"one with any token, there":  {"hours", "/v2/hours", true},
		"one with a hash, the same":  {"mine", "/v2/me", true},
		"one with a hash, elsewhere": {"mine", "https://files.example/x", true},
	} {
		b := signing(t)
		b.vendor.answer = func(w http.ResponseWriter, _ seen, n int) {
			if n == 1 {
				w.Header().Set("Location", c.to)
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			fmt.Fprint(w, `{}`)
		}
		_, err := b.tool(t, c.tool, "ada", map[string]any{"key": "a", "id": "1"})
		all := b.vendor.requests()
		if !c.follows {
			if failed := failure(t, err); failed.Outcome != module.Wrong || !strings.Contains(err.Error(), "307") || len(all) != 1 {
				t.Errorf("%s said %v after %d requests", name, err, len(all))
			}
			continue
		}
		if err != nil || len(all) != 2 {
			t.Fatalf("%s said %v after %d requests", name, err, len(all))
		}
		if signed := all[1].header.Get("Authorization") + all[1].header.Get("X-Amz-Date"); (signed != "") != strings.HasPrefix(c.to, "/") {
			t.Errorf("%s was signed there with %q", name, signed)
		}
	}
}

// AN ADDRESS THAT IS SIGNED IS ONE THE VENDOR READS THE SAME, and what a program writes is judged,
// and shown, as it goes out.
func TestAnAddressIsJudgedAndShownAsItIsSigned(t *testing.T) {
	for name, c := range map[string]struct {
		send Passed
		want string
	}{
		"a step up":                    {Passed{Method: "GET", URL: api + "/v1" + "/../admin", As: "open"}, "a part of its path that is only dots"},
		"one in disguise":              {Passed{Method: "GET", URL: api + "/v1" + "/%2e%2E/admin", As: "open"}, "a part of its path that is only dots"},
		"a part that stays":            {Passed{Method: "GET", URL: queue + "/a/./b", As: "queue"}, "a part of its path that is only dots"},
		"a step among S3's slashes":    {Passed{Method: "GET", URL: bucket + "/a%2F..%2Fb", As: "bucket"}, "a part of its path that is only dots"},
		"one among anybody's":          {Passed{Method: "GET", URL: api + "/v1" + "/..%2Fadmin", As: "open"}, "a part of its path that is only dots"},
		"a query of two readings":      {Passed{Method: "GET", URL: bucket + "/?a;b=1", As: "bucket"}, "can't be signed with its query"},
		"the same for a token":         {Passed{Method: "GET", URL: api + "/v1" + "?a=%zz", As: "scoped"}, "can't be signed with its query"},
		"the signature's time":         {Passed{Method: "GET", URL: queue, As: "queue", Header: http.Header{"X-Amz-Date": {"20261226T100000Z"}}}, `writes "X-Amz-Date" itself`},
		"the signature's header":       {Passed{Method: "GET", URL: queue, As: "queue", Header: http.Header{"Authorization": {"own"}}}, `writes "Authorization" itself`},
		"the hash of S3's body":        {Passed{Method: "GET", URL: bucket, As: "bucket", Header: http.Header{"X-Amz-Content-Sha256": {"UNSIGNED-PAYLOAD"}}}, `writes "X-Amz-Content-Sha256" itself`},
		"the session, though none was": {Passed{Method: "GET", URL: queue, As: "queue", Header: http.Header{"X-Amz-Security-Token": {"own"}}}, `writes "X-Amz-Security-Token" itself`},
	} {
		b := signing(t)
		_, err := b.pass(t, c.send)
		if no, ok := errors.AsType[*Unsent](err); !ok || !strings.Contains(no.Why, c.want) || len(b.vendor.requests()) != 0 {
			t.Errorf("%s says %v after %d requests, want %q", name, err, len(b.vendor.requests()), c.want)
		}
		if _, err := b.Show(t.Context(), c.send); err == nil {
			t.Errorf("%s, which is never sent, is shown", name)
		}
	}

	b := signing(t)
	_, err := b.tool(t, "object", "ada", map[string]any{"key": "a/../b"})
	if err == nil || !strings.Contains(err.Error(), "a part of its path that is only dots") || len(b.vendor.requests()) != 0 {
		t.Errorf("a key with a step up says %v after %d requests", err, len(b.vendor.requests()))
	}

	send := Passed{Method: "GET", URL: bucket + "/a%2Fb!?x=1+2&acl", As: "bucket"}
	shown, err := b.Show(t.Context(), send)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.pass(t, send); err != nil {
		t.Fatal(err)
	}
	if want := bucket + "/a/b%21?acl=&x=1%202"; shown.Address != want || b.last(t).url != want {
		t.Errorf("it is shown as %s and goes to %s, want %s", shown.Address, b.last(t).url, want)
	}
	args := map[string]any{"key": "a/b c", "type": "a b"}
	drawn, err := b.Draw(t.Context(), b.request("object"), For{Agent: "ada", Args: args})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.tool(t, "object", "ada", args); err != nil {
		t.Fatal(err)
	}
	if want := bucket + "/files/a/b%20c?response-content-type=a%20b&versions="; drawn.Address != want || b.last(t).url != want {
		t.Errorf("it is drawn as %s and goes to %s, want %s", drawn.Address, b.last(t).url, want)
	}

	// The file says that a search under one part of the path reads: with S3 this is under two.
	for address, writes := range map[string]bool{"/a/search": false, "/a%2Fb/search": true, "/a/b/search": true} {
		asked := false
		if _, err := b.pass(t, Passed{Method: "POST", URL: bucket + address, As: "bucket", Writing: func() error { asked = true; return nil }}); err != nil {
			t.Fatal(err)
		}
		if asked != writes {
			t.Errorf("a search at %s is taken for a write: %t, want %t", address, asked, writes)
		}
	}
}

// NOTHING GOES OUT HALF SIGNED: what signs a request is there, or the request is not sent, and only a
// session that the definition calls optional is left out.
func TestARequestIsSignedInFullOrNotSent(t *testing.T) {
	for _, c := range []struct{ tool, without string }{
		{"object", "company.key"}, {"object", "company.signer"}, {"store", "agent.token"}, {"store", "company.visit"},
		{"mine", "company.signer"}, {"mine", "agent.token"}, {"seal", "company.key"}, {"notes", "company.signer"},
	} {
		b := signing(t)
		b.stored.set("company.region", "us-1")
		b.stored.set("company.visit", "session-of-the-region")
		args := map[string]any{"key": "a", "text": "x", "id": "1"}
		if _, err := b.tool(t, c.tool, "ada", args); err != nil {
			t.Fatalf("%s: %v", c.tool, err)
		}
		b.stored.set(c.without, nil)
		_, err := b.tool(t, c.tool, "ada", args)
		if missing, ok := errors.AsType[*module.Missing](err); !ok || missing.Place != c.without || len(b.vendor.requests()) != 1 {
			t.Errorf("%s without {%s} says %v after %d requests more", c.tool, c.without, err, len(b.vendor.requests())-1)
		}
	}
	b := signing(t)
	b.stored.set("company.session", "two\nlines")
	if _, err := b.tool(t, "object", "ada", map[string]any{"key": "a"}); err == nil || !strings.Contains(err.Error(), "the header X-Amz-Security-Token") {
		t.Errorf("a session of two lines says %v", err)
	}
	down := errors.New("the store did not answer")
	b.Caller.stored = func(context.Context, string, string) (any, bool, error) { return nil, false, down }
	for _, tool := range []string{"object", "store", "mine", "seal", "notes"} {
		if _, err := b.tool(t, tool, "ada", map[string]any{"key": "a", "text": "x", "id": "1"}); !errors.Is(err, down) {
			t.Errorf("%s with a store that is down says %v", tool, err)
		}
	}
}

// A TOOL SERVER'S MESSAGES ARE SIGNED THE SAME, each for itself, with the headers and the body the
// client wrote, and the client's own request stays as it was.
func TestAServersMessagesAreSignedWhole(t *testing.T) {
	b := signing(t)
	b.stored.set("company.url", "https://stores.internal:443/base")
	for name, want := range map[string]string{"whole": "", "scoped": "POST /mcp?v=1"} {
		i := slices.IndexFunc(b.def.Agent.Servers, func(s module.Server) bool { return s.Name == name })
		s, err := b.Server(t.Context(), &b.def.Agent.Servers[i], "ada")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := post(t, s); err != nil {
			t.Fatal(err)
		}
		got := b.last(t)
		if want != "" {
			if says := claims(t, got)["scope"].([]any); len(says) != 1 || says[0] != want {
				t.Errorf("a message has a token for %q, want %q", says, want)
			}
			continue
		}
		if got.url != "https://stores.internal/base/mcp" || got.body != `{"id":1}` || !strings.Contains(got.header.Get("Authorization"), ";mcp-session-id;") {
			t.Errorf("a message goes out as %+v", got)
		}
		checked(t, got, "a-signing-secret")
	}
}
