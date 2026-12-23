package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
)

// at is every case's now.
var at = time.Date(2030, 3, 4, 5, 6, 7, 0, time.UTC)

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return raw
}

func b64(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

// device is a browser: the pair and the secret it made, and where its push
// service takes messages for it.
type device struct {
	private *ecdh.PrivateKey
	auth    []byte
	sub     Subscription
}

func newDevice(t *testing.T, endpoint string) device {
	t.Helper()
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, authBytes)
	_, _ = rand.Read(auth)
	return device{private: private, auth: auth, sub: Subscription{
		Endpoint: endpoint, P256dh: b64(private.PublicKey().Bytes()), Auth: b64(auth),
	}}
}

func mac(key []byte, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, key)
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// open reads a message as a browser does, written out from RFC 8291's steps on
// HMAC alone rather than with the package's own derivation.
func (d device) open(t *testing.T, body []byte) []byte {
	t.Helper()
	salt, size, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if size != 4096 || idlen != 65 || len(body) > 4096 {
		t.Fatalf("the header states a record of %d bytes and a key of %d, in a body of %d", size, idlen, len(body))
	}
	theirs := body[21 : 21+idlen]
	point, err := ecdh.P256().NewPublicKey(theirs)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := d.private.ECDH(point)
	if err != nil {
		t.Fatal(err)
	}
	ikm := mac(mac(d.auth, shared), []byte("WebPush: info\x00"), d.private.PublicKey().Bytes(), theirs, []byte{1})
	prk := mac(salt, ikm)
	key := mac(prk, []byte("Content-Encoding: aes128gcm\x00\x01"))[:16]
	nonce := mac(prk, []byte("Content-Encoding: nonce\x00\x01"))[:12]
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	record, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatalf("the browser cannot open the message: %v", err)
	}
	record = bytes.TrimRight(record, "\x00")
	if len(record) == 0 || record[len(record)-1] != 2 {
		t.Fatal("the record does not end as a last record does")
	}
	return record[:len(record)-1]
}

// RFC 8291's own example (section 5) is sealed to the bytes it prints.
//
// Mutation: swap the two public points in the key's info, or drop its zero
// byte, and no browser opens a message.
func TestTheStandardsOwnExampleIsSealedAsItPrints(t *testing.T) {
	t.Parallel()
	once, err := ecdh.P256().NewPrivateKey(unb64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	to, err := Subscription{
		Endpoint: "https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV",
		P256dh:   "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4",
		Auth:     "BTBZMqHH6r4Tts7J_aSIgg",
	}.receiver()
	if err != nil {
		t.Fatal(err)
	}
	got, err := sealWith(to, []byte("When I grow up, I want to be a watermelon"), 0, once,
		unb64(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml" +
		"mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT" +
		"pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64(got) != want {
		t.Errorf("sealed as\n%s\nwant\n%s", b64(got), want)
	}
}

// sent is one request a stand-in push service took.
type sent struct {
	method, host, path string
	header             http.Header
	body               []byte
}

// service is a push service answering every request alike.
type service struct {
	status int
	header http.Header
	said   string

	mu   sync.Mutex
	took []sent
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.took = append(s.took, sent{method: r.Method, host: r.Host, path: r.RequestURI, header: r.Header.Clone(), body: body})
	s.mu.Unlock()
	for name, values := range s.header {
		w.Header()[name] = values
	}
	w.WriteHeader(s.status)
	_, _ = io.WriteString(w, s.said)
}

const secret = "bm90LWEtcmVhbC1zZWNyZXQtYnV0LWxvbmctZW5vdWdoLWZvci1vbmU="

func newSender(t *testing.T, s *service, now func() time.Time) (*Sender, *Key) {
	t.Helper()
	key, err := NewKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := NewSender(Options{
		Key: key, Contact: "https://crewlet.example.com", Client: httpxtest.InProcess(t, s), Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return sender, key
}

func fixed() time.Time { return at }

// claims verifies a request's token under the key it states, and reads it.
func claims(t *testing.T, authorization, public string) map[string]any {
	t.Helper()
	parts := regexp.MustCompile(`^vapid t=([\w-]+)\.([\w-]+)\.([\w-]+), k=([\w-]+)$`).FindStringSubmatch(authorization)
	if parts == nil {
		t.Fatalf("the authorization is %q", authorization)
	}
	if parts[4] != public {
		t.Fatalf("the request states the key %s, and a browser subscribes with %s", parts[4], public)
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), unb64(t, parts[4]))
	if err != nil {
		t.Fatal(err)
	}
	digest, sig := sha256.Sum256([]byte(parts[1]+"."+parts[2])), unb64(t, parts[3])
	if len(sig) != 64 || !ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("the token does not verify under the key beside it")
	}
	if header := string(unb64(t, parts[1])); header != `{"alg":"ES256","typ":"JWT"}` {
		t.Errorf("the token's header is %s, want the standard's two members alone", header)
	}
	var out map[string]any
	if err := json.Unmarshal(unb64(t, parts[2]), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A message reaches the address the browser gave, readable by that browser
// alone, under a token for that push service and no other.
//
// Mutation: sign for the whole address in place of its origin, and Apple's and
// Google's refuse every message.
func TestAMessageReachesItsPushServiceSignedForThatServiceAlone(t *testing.T) {
	t.Parallel()
	s := &service{status: http.StatusCreated}
	sender, key := newSender(t, s, fixed)
	d := newDevice(t, "https://push.example.net:443/wpush/v2/gAAAA?token=abc")
	got := sender.Send(t.Context(), d.sub, Message{Payload: []byte(`{"web_push":8030}`), TTL: 90 * time.Minute, About: "task:CORE-1"})
	if got.Outcome != Delivered || got.Status != http.StatusCreated {
		t.Fatalf("the answer is %+v", got)
	}
	r := s.took[0]
	if r.method != http.MethodPost || r.path != "/wpush/v2/gAAAA?token=abc" {
		t.Errorf("sent %s %s", r.method, r.path)
	}
	if payload := d.open(t, r.body); string(payload) != `{"web_push":8030}` {
		t.Errorf("the browser reads %q", payload)
	}
	for name, want := range map[string]string{"Content-Encoding": "aes128gcm", "Ttl": "5400", "Urgency": "high"} {
		if got := r.header.Get(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	c := claims(t, r.header.Get("Authorization"), key.Public())
	until, _ := c["exp"].(float64)
	if c["aud"] != "https://push.example.net" || c["sub"] != "https://crewlet.example.com" ||
		int64(until) <= at.Unix() || int64(until) > at.Add(24*time.Hour).Unix() {
		t.Errorf("the token claims %v", c)
	}
}

// Every message is one size, whatever it says, and small enough for the
// tightest push service.
//
// Mutation: seal with no padding, and the length tells a push service a mention
// from a question.
func TestEveryMessageIsOneSize(t *testing.T) {
	t.Parallel()
	s := &service{status: http.StatusCreated}
	sender, _ := newSender(t, s, fixed)
	d := newDevice(t, "https://push.example.net/a")
	for _, payload := range []string{"x", strings.Repeat("y", MaxPayloadBytes)} {
		if got := sender.Send(t.Context(), d.sub, Message{Payload: []byte(payload)}); got.Outcome != Delivered {
			t.Fatalf("a message of %d bytes: %+v", len(payload), got)
		}
	}
	for i, r := range s.took {
		if len(r.body) != 2151 {
			t.Errorf("message %d is %d bytes on the wire, want 2151", i, len(r.body))
		}
	}
	if bytes.Equal(s.took[0].body[:86], s.took[1].body[:86]) {
		t.Error("two messages share a key and a salt")
	}
	if got := sender.Send(t.Context(), d.sub, Message{Payload: make([]byte, MaxPayloadBytes+1)}); got.Outcome != Refused ||
		len(s.took) != 2 {
		t.Errorf("a message past the bound: %+v, %d sent", got, len(s.took))
	}
}

// A token is signed once for the messages of the next hours, renewed while it
// is still good, and never shown to a second push service.
//
// Mutation: key the held tokens by nothing, and one service could send as this
// engine at another.
func TestATokenIsKeptPerPushServiceAndRenewedInTime(t *testing.T) {
	t.Parallel()
	now := at
	s := &service{status: http.StatusCreated}
	sender, key := newSender(t, s, func() time.Time { return now })
	a, b := newDevice(t, "https://a.example.net/1"), newDevice(t, "https://b.example.net/1")
	token := func(d device) string {
		t.Helper()
		if got := sender.Send(t.Context(), d.sub, Message{Payload: []byte("x")}); got.Outcome != Delivered {
			t.Fatalf("%+v", got)
		}
		return s.took[len(s.took)-1].header.Get("Authorization")
	}
	first := token(a)
	if again := token(a); again != first {
		t.Error("the next message signed another token")
	}
	if other := token(b); claims(t, other, key.Public())["aud"] != "https://b.example.net" {
		t.Error("another push service was handed the first one's token")
	}
	now = at.Add(tokenRenew + time.Second)
	renewed := token(a)
	if until := claims(t, renewed, key.Public())["exp"].(float64); int64(until) != now.Add(tokenLife).Unix() {
		t.Errorf("past half its life the token still ends at %v", time.Unix(int64(until), 0))
	}
	// A clock set back by a day would leave a token past the standard's day.
	now = at.Add(-24 * time.Hour)
	if until := claims(t, token(a), key.Public())["exp"].(float64); int64(until) != now.Add(tokenLife).Unix() {
		t.Errorf("a clock set back leaves a token that ends at %v", time.Unix(int64(until), 0))
	}
}

// One secret is one key on every node, and another secret another key.
//
// Mutation: make the key at random, and each node refuses the devices the
// others subscribed.
func TestOneSecretIsOneKeyOnEveryNode(t *testing.T) {
	t.Parallel()
	a, err := NewKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewKey(secret)
	c, _ := NewKey(strings.ToUpper(secret))
	if a.Public() != b.Public() || a.Public() == c.Public() {
		t.Errorf("two nodes hold %s and %s, and another company %s", a.Public(), b.Public(), c.Public())
	}
	if point := unb64(t, a.Public()); len(point) != 65 || point[0] != 4 {
		t.Errorf("a browser is handed %d bytes starting %#x, want an uncompressed point", len(point), point[0])
	}
	if _, err := NewKey("short"); err == nil {
		t.Error("a secret of five bytes made a key")
	}
}

// What a push service answers decides what becomes of the device and the
// message: only a 404 or a 410 ends a device.
//
// Mutation: read a 403 as gone, and one wrong token takes every device off.
func TestWhatAnAnswerMeans(t *testing.T) {
	t.Parallel()
	d := newDevice(t, "https://push.example.net/a")
	for _, c := range []struct {
		status int
		after  string
		want   Outcome
		wait   time.Duration
	}{
		{status: 200, want: Delivered},
		{status: 201, want: Delivered},
		{status: 202, want: Delivered},
		{status: 204, want: Delivered},
		{status: 307, want: Retry},
		{status: 400, want: Refused},
		{status: 401, want: Refused},
		{status: 403, want: Refused},
		{status: 404, want: Gone},
		{status: 408, want: Retry},
		{status: 410, want: Gone},
		{status: 413, want: Refused},
		{status: 425, want: Retry},
		{status: 429, after: "120", want: Retry, wait: 2 * time.Minute},
		{status: 500, want: Retry},
		{status: 503, after: at.Add(time.Hour).Format(http.TimeFormat), want: Retry, wait: time.Hour},
	} {
		s := &service{status: c.status, header: http.Header{"Location": {"https://other.example.net/"}}}
		if c.after != "" {
			s.header.Set("Retry-After", c.after)
		}
		sender, _ := newSender(t, s, fixed)
		got := sender.Send(t.Context(), d.sub, Message{Payload: []byte("x")})
		if got.Outcome != c.want || got.Status != c.status || got.After != c.wait || !got.Outcome.Valid() {
			t.Errorf("%d: %+v, want %s after %s", c.status, got, c.want, c.wait)
		}
		if len(s.took) != 1 {
			t.Errorf("%d: %d requests, want one: a redirect is never followed", c.status, len(s.took))
		}
	}
}

// What a push service says of a message it did not take is kept without the
// device's address, and so is a failure to reach it.
//
// Mutation: log the answer as it came, and a log names a person's device.
func TestARefusalNeverSaysTheAddress(t *testing.T) {
	t.Parallel()
	const token = "dGhpcy1pcy1vbmUtZGV2aWNlcy1vd24tdG9rZW4"
	d := newDevice(t, "https://push.example.net/w/?token="+token+"&v=1")
	s := &service{status: 403, header: http.Header{"Content-Type": {"application/json"}},
		said: `{"reason":"BadJwtToken","url":"/w/?token=` + token + `"}`}
	sender, key := newSender(t, s, fixed)
	got := sender.Send(t.Context(), d.sub, Message{Payload: []byte("x")})
	if strings.Contains(got.Reason, token) || !strings.Contains(got.Reason, "BadJwtToken") {
		t.Errorf("the reason is %q", got.Reason)
	}
	s.said = strings.Repeat("no ", 2000)
	if got := sender.Send(t.Context(), d.sub, Message{Payload: []byte("x")}); len(got.Reason) > maxReasonBytes {
		t.Errorf("a reason of %d bytes", len(got.Reason))
	}

	down, err := NewSender(Options{Key: key, Contact: "mailto:ops@example.com", Now: fixed,
		Client: &http.Client{Transport: failing{}}})
	if err != nil {
		t.Fatal(err)
	}
	got = down.Send(t.Context(), d.sub, Message{Payload: []byte("x")})
	if got.Outcome != Retry || got.Status != 0 || strings.Contains(got.Reason, token) || !strings.Contains(got.Reason, "no route") {
		t.Errorf("no answer: %+v", got)
	}
}

// failing is a network that reaches nobody.
type failing struct{}

func (failing) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no route to host")
}

// A device whose address leads back into the engine's own network is sent
// nothing: whoever registers a device names the address.
//
// Mutation: send on the shared client, and a signed-in person can aim the
// engine at its own neighbours.
func TestAnAddressInsideTheNetworkIsNeverReached(t *testing.T) {
	t.Parallel()
	key, err := NewKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := NewSender(Options{Key: key, Contact: "https://crewlet.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "[::1]", "169.254.169.254"} {
		got := sender.Send(context.Background(), newDevice(t, "https://"+host+"/a").sub, Message{Payload: []byte("x")})
		if got.Outcome != Retry || got.Status != 0 || !strings.Contains(got.Reason, "public") {
			t.Errorf("%s: %+v, want it refused as not public", host, got)
		}
	}
}

// Only what a browser's push manager makes is a subscription, and the refusal
// names the member and never its value.
//
// Mutation: take a point off the curve, and an answer gives the engine's key
// away.
func TestOnlyABrowsersOwnSubscriptionIsTaken(t *testing.T) {
	t.Parallel()
	good := newDevice(t, "https://push.example.net/a").sub
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	if got := good.Service(); got != "https://push.example.net" {
		t.Errorf("its service is %q", got)
	}
	off := unb64(t, good.P256dh)
	off[64] ^= 1
	for name, change := range map[string]func(*Subscription){
		"endpoint: none":        func(s *Subscription) { s.Endpoint = "" },
		"endpoint: http":        func(s *Subscription) { s.Endpoint = "http://push.example.net/a" },
		"endpoint: no host":     func(s *Subscription) { s.Endpoint = "https:///a" },
		"endpoint: credentials": func(s *Subscription) { s.Endpoint = "https://user:pass@push.example.net/a" },
		"endpoint: other port":  func(s *Subscription) { s.Endpoint = "https://push.example.net:8443/a" },
		"endpoint: fragment":    func(s *Subscription) { s.Endpoint = "https://push.example.net/a#b" },
		"endpoint: not one":     func(s *Subscription) { s.Endpoint = "https://push.example.net/%zz" },
		"endpoint: too long":    func(s *Subscription) { s.Endpoint += strings.Repeat("a", maxEndpointBytes) },
		"p256dh: not base64url": func(s *Subscription) { s.P256dh = "!!" },
		"p256dh: off the curve": func(s *Subscription) { s.P256dh = b64(off) },
		"p256dh: short":         func(s *Subscription) { s.P256dh = s.P256dh[:40] },
		"auth: short":           func(s *Subscription) { s.Auth = "AAAA" },
		"auth: not base64url":   func(s *Subscription) { s.Auth = "BTBZMqHH6r4Tts7J_aSIgg==" },
	} {
		s := good
		change(&s)
		err := s.Check()
		member, _, _ := strings.Cut(name, ":")
		if err == nil || !strings.Contains(err.Error(), "`"+member+"`") {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "example.net") {
			t.Errorf("%s: the refusal says the address: %v", name, err)
		}
		if s.Service() != "" {
			t.Errorf("%s: it has a service", name)
		}
	}
}

// The topic tells a push service that a later message replaces an earlier one
// on one device, and nothing else: not what it is about, nor that two devices
// hear of the same thing.
//
// Mutation: send the subject itself, and the service reads which task it is.
func TestATopicSaysNothingToThePushService(t *testing.T) {
	t.Parallel()
	key, err := NewKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	one := key.topic("https://a.example.net/1", "task:CORE-12")
	if one != key.topic("https://a.example.net/1", "task:CORE-12") {
		t.Error("a later message about the same thing has another topic")
	}
	if one == key.topic("https://a.example.net/2", "task:CORE-12") || one == key.topic("https://a.example.net/1", "task:CORE-13") {
		t.Error("another device or another subject has the same topic")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{32}$`).MatchString(one) {
		t.Errorf("the topic is %q, want 32 characters of base64url", one)
	}
}

// A notification is written as the standard names it, cut to what a message
// holds, and refused where a browser would show nothing.
//
// Mutation: write `url` for `navigate`, and Safari shows no notification.
func TestANotificationIsTheStandardsMessage(t *testing.T) {
	t.Parallel()
	n := Notification{Title: "Ada asks: ship it?", Body: "<b>R&D</b> says yes", Open: "https://crewlet.example.com/dashboard#/inbox",
		Tag: "ask:CORE-1", Again: true, At: at}
	raw, err := n.Encode()
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"web_push":8030,"notification":{"title":"Ada asks: ship it?","body":"<b>R&D</b> says yes",` +
		`"navigate":"https://crewlet.example.com/dashboard#/inbox","tag":"ask:CORE-1","renotify":true,"timestamp":1898831167000}}`
	if string(raw) != want {
		t.Errorf("encoded as\n%s\nwant\n%s", raw, want)
	}

	for name, body := range map[string]string{
		"long":     strings.Repeat("żółw ", 4000),
		"controls": strings.Repeat("\x01", 4000),
	} {
		long := n
		long.Body, long.Title = body, body
		raw, err := long.Encode()
		var read message
		if err != nil || len(raw) > MaxPayloadBytes || json.Unmarshal(raw, &read) != nil {
			t.Fatalf("%s: %d bytes, %v", name, len(raw), err)
		}
		// AS MUCH OF THE BODY AS FITS, and marked: dropped whole, a person is
		// told that somebody wrote and nothing of what.
		if got := read.Notification.Body; len(got) < 100 || !strings.HasSuffix(got, "…") {
			t.Errorf("%s: the body is cut to %d bytes, %q", name, len(got), got)
		}
	}

	for name, change := range map[string]func(*Notification){
		"no title":             func(n *Notification) { n.Title = "" },
		"no address":           func(n *Notification) { n.Open = "" },
		"an address not https": func(n *Notification) { n.Open = "http://crewlet.example.com/" },
		"again with no tag":    func(n *Notification) { n.Tag = "" },
		"an endless address":   func(n *Notification) { n.Open += strings.Repeat("a", MaxPayloadBytes) },
	} {
		bad := n
		change(&bad)
		if raw, err := bad.Encode(); err == nil {
			t.Errorf("%s was encoded: %s", name, raw)
		}
	}
}

// A sender says who sends, or is not built.
func TestASenderNeedsAKeyAndAContact(t *testing.T) {
	t.Parallel()
	key, err := NewKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	for _, contact := range []string{"", "crewlet.example.com", "http://crewlet.example.com", "https://"} {
		if _, err := NewSender(Options{Key: key, Contact: contact}); err == nil {
			t.Errorf("the contact %q was taken", contact)
		}
	}
	if _, err := NewSender(Options{Contact: "https://crewlet.example.com"}); err == nil {
		t.Error("a sender with no key was built")
	}
}
