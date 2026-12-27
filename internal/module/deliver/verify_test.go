package deliver_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/whsec"
)

// tracker is the made-up module, with one passage of its file replaced.
func tracker(t *testing.T, replace ...string) *module.Definition {
	t.Helper()
	raw, err := os.ReadFile("../testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file := string(raw)
	for i := 0; i+1 < len(replace); i += 2 {
		if strings.Count(file, replace[i]) != 1 {
			t.Fatalf("%q stands in the file %d times, and a case replaces one place", replace[i], strings.Count(file, replace[i]))
		}
		file = strings.Replace(file, replace[i], replace[i+1], 1)
	}
	d, err := module.Parse([]byte(file))
	if err != nil {
		t.Fatalf("a good definition was refused:\n%v", err)
	}
	return d
}

// proof is the tracker's webhook with another proof.
func proof(t *testing.T, yaml string) module.Proof {
	t.Helper()
	const was = `    kind: hmac
    header: X-Tracker-Signature
    part: v1
    hash: sha256
    value: "{hex}"
    signs: "{time}.{body}"
    time: {part: t, within: 5m}
`
	return tracker(t, was, yaml).Webhook.Proof
}

func headers(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(pairs); i += 2 {
		h.Add(pairs[i], pairs[i+1])
	}
	return h
}

func sign(secret, text string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(text))
	return hex.EncodeToString(m.Sum(nil))
}

// TestTheVendorsOwnExamplesAreProven holds the checks to signatures this
// repository did not compute: the examples GitHub, Slack and the Standard
// Webhooks libraries publish. A check and a test that shared one mistake
// would agree with each other and refuse every real delivery.
func TestTheVendorsOwnExamplesAreProven(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		proof    module.Proof
		delivery deliver.Delivery
		secret   string
		at       int64
	}{
		"GitHub": {
			proof: proof(t, "    kind: hmac\n    header: X-Hub-Signature-256\n    hash: sha256\n    value: \"sha256={hex}\"\n    signs: \"{body}\"\n"),
			delivery: deliver.Delivery{
				Body:   []byte("Hello, World!"),
				Header: headers("X-Hub-Signature-256", "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"),
			},
			secret: "It's a Secret to Everybody",
		},
		"Slack": {
			proof: proof(t, "    kind: hmac\n    header: X-Slack-Signature\n    hash: sha256\n    value: \"v0={hex}\"\n    signs: \"v0:{time}:{body}\"\n    time: {header: X-Slack-Request-Timestamp, within: 5m}\n"),
			delivery: deliver.Delivery{
				Body: []byte("token=xyzz0WbapA4vBCDEFasx0q6G&team_id=T1DC2JH3J&team_domain=testteamnow&channel_id=G8PSS9T3V&channel_name=foobar&user_id=U2CERLKJA&user_name=roadrunner&command=%2Fwebhook-collect&text=&response_url=https%3A%2F%2Fhooks.slack.com%2Fcommands%2FT1DC2JH3J%2F397700885554%2F96rGlfmibIGlgcZRskXaIFfN&trigger_id=398738663015.47445629121.803a0bc887a14d10d2c447fce8b6703c"),
				Header: headers(
					"X-Slack-Signature", "v0=a2114d57b48eac39b9ad189dd8316235a7b4a8d21a10bd27519666489c69b503",
					"X-Slack-Request-Timestamp", "1531420618",
				),
			},
			secret: "8f742231b10e8888abcd99yyyzzz85a5",
			at:     1531420618,
		},
		// Its key is 24 bytes, which GitLab's rule refuses.
		"Standard Webhooks": {
			proof: proof(t, "    kind: standard\n"),
			delivery: deliver.Delivery{
				Body: []byte(`{"test": 2432232314}`),
				Header: headers(
					"webhook-id", "msg_p5jXN8AQM9LWM0D4loKWxJek",
					"webhook-timestamp", "1614265330",
					"webhook-signature", "v2,AAAA v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=",
				),
			},
			secret: whsec.Prefix + "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw",
			at:     1614265330,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Unix(c.at, 0)
			if err := deliver.Verify(c.proof, c.delivery, c.secret, now); err != nil {
				t.Fatalf("the vendor's own example is refused: %v", err)
			}
			other := c.delivery
			other.Body = append([]byte(" "), c.delivery.Body...)
			if err := deliver.Verify(c.proof, other, c.secret, now); !errors.Is(err, deliver.ErrUnproven) {
				t.Errorf("the signature of one body carries another: %v", err)
			}
		})
	}
}

const secret = "a-signing-secret-of-the-tracker"

// signed is a delivery the tracker's vendor signed at the given second.
func signed(body, at string) deliver.Delivery {
	return deliver.Delivery{
		Body:   []byte(body),
		Header: headers("X-Tracker-Signature", "t="+at+", v1="+sign(secret, at+"."+body)),
	}
}

// TestOnlyWhatTheVendorSignedIsProven is every way a delivery fails the
// tracker's check, and the ways one is written that pass it.
func TestOnlyWhatTheVendorSignedIsProven(t *testing.T) {
	t.Parallel()
	const body, at = `{"type":"ping"}`, "1700000000"
	now := time.Unix(1700000000, 0)
	good := sign(secret, at+"."+body)
	p := tracker(t).Webhook.Proof

	cases := map[string]struct {
		header string
		want   error
	}{
		"as it is sent":                {"t=" + at + ",v1=" + good, nil},
		"with capitals":                {"t=" + at + ",v1=" + strings.ToUpper(good), nil},
		"beside another secret's":      {"t=" + at + ",v1=" + sign("the-secret-before", at+"."+body) + ",v1=" + good, nil},
		"no header":                    {"", deliver.ErrUnproven},
		"no signature":                 {"t=" + at, deliver.ErrUnproven},
		"an empty signature":           {"t=" + at + ",v1=", deliver.ErrUnproven},
		"half a signature":             {"t=" + at + ",v1=" + good[:32], deliver.ErrUnproven},
		"another version's":            {"t=" + at + ",v0=" + good, deliver.ErrUnproven},
		"another secret's":             {"t=" + at + ",v1=" + sign("not-the-secret", at+"."+body), deliver.ErrUnproven},
		"no time":                      {"v1=" + good, deliver.ErrUnproven},
		"a time that is none":          {"t=soon,v1=" + sign(secret, "soon."+body), deliver.ErrUnproven},
		"a time nobody signed":         {"t=1700000001,v1=" + good, deliver.ErrUnproven},
		"a recent time before the one": {"t=1700000001,t=" + at + ",v1=" + good, deliver.ErrUnproven},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := deliver.Delivery{Body: []byte(body)}
			if c.header != "" {
				d.Header = headers("X-Tracker-Signature", c.header)
			}
			if err := deliver.Verify(p, d, secret, now); !errors.Is(err, c.want) {
				t.Errorf("got %v, want %v", err, c.want)
			}
		})
	}
	// The log has to tell a vendor that signs nothing from one that signs
	// with another secret: the two are repaired in different places.
	unsigned := deliver.Verify(p, deliver.Delivery{Body: []byte(body), Header: headers("X-Tracker-Signature", "t="+at)}, secret, now)
	if unsigned == nil || !strings.Contains(unsigned.Error(), "no signature in the header X-Tracker-Signature") {
		t.Errorf("a delivery without a signature is refused with %q", unsigned)
	}
}

// TestAHashNobodyKnowsProvesNothing holds that an empty signature is not taken for a
// hash that this build can't make.
func TestAHashNobodyKnowsProvesNothing(t *testing.T) {
	t.Parallel()
	p := proof(t, "    kind: hmac\n    header: X-Tracker-Signature\n    hash: sha256\n    value: \"{hex}\"\n    signs: \"{body}\"\n")
	p.Hash = "md5"
	d := deliver.Delivery{Header: headers("X-Tracker-Signature", ""), Body: []byte("{}")}
	if err := deliver.Verify(p, d, "secret", time.Now()); err == nil || !strings.Contains(err.Error(), "no hash called") {
		t.Errorf("it said %v", err)
	}
}

// TestAnOldDeliveryIsWorthless holds the window on both sides, and that each
// way a vendor writes its time is read as the same instant.
func TestAnOldDeliveryIsWorthless(t *testing.T) {
	t.Parallel()
	p := tracker(t).Webhook.Proof
	for _, at := range []string{"1700000000", "1700000000000", "2023-11-14T22:13:20Z"} {
		for late, ok := range map[time.Duration]bool{
			0: true, 5 * time.Minute: true, -5 * time.Minute: true,
			5*time.Minute + time.Second: false, -5*time.Minute - time.Second: false,
		} {
			err := deliver.Verify(p, signed(`{}`, at), secret, time.Unix(1700000000, 0).Add(late))
			if (err == nil) != ok {
				t.Errorf("signed at %s and read %s later: %v", at, late, err)
			}
		}
	}
}

// TestAMissingSecretIsNoSecret holds the three failures apart: they lead a
// person to three different places, and none of them is a pass.
func TestAMissingSecretIsNoSecret(t *testing.T) {
	t.Parallel()
	token := proof(t, "    kind: token\n    header: X-Token\n")
	standard := proof(t, "    kind: standard\n")
	now := time.Unix(1700000000, 0)
	for name, c := range map[string]struct {
		proof  module.Proof
		secret string
		want   error
	}{
		"an hmac's":              {tracker(t).Webhook.Proof, "", deliver.ErrNoSecret},
		"a token":                {token, "", deliver.ErrNoSecret},
		"a standard one":         {standard, "", deliver.ErrNoSecret},
		"a token one can guess":  {token, "hunter2", deliver.ErrUnusableSecret},
		"a standard one in text": {standard, "a-secret-that-is-only-words", deliver.ErrUnusableSecret},
		"a standard one too short": {
			standard, whsec.Prefix + base64.StdEncoding.EncodeToString(make([]byte, 23)), deliver.ErrUnusableSecret,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Signed with the very secret that is missing, as a stranger would.
			d := signed(`{}`, "1700000000")
			d.Header.Set("X-Token", c.secret)
			d.Header.Set("X-Tracker-Signature", "t=1700000000,v1="+sign(c.secret, "1700000000.{}"))
			if err := deliver.Verify(c.proof, d, c.secret, now); !errors.Is(err, c.want) {
				t.Errorf("got %v, want %v", err, c.want)
			}
		})
	}
}

// TestATokenIsComparedWhole holds a token to its header or query value, and
// that neither ever leaves with the delivery.
func TestATokenIsComparedWhole(t *testing.T) {
	t.Parallel()
	const token = "a-token-of-thirty-characters-x"
	for name, p := range map[string]module.Proof{
		"header": proof(t, "    kind: token\n    header: X-Token\n"),
		"query":  proof(t, "    kind: token\n    query: token\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			with := func(v string) deliver.Delivery {
				d := deliver.Delivery{Body: []byte(`{}`), Header: headers("X-Other", "kept"), Query: url.Values{"other": {"kept"}}}
				if name == "header" {
					d.Header.Set("X-Token", v)
				} else {
					d.Query.Set("token", v)
				}
				return d
			}
			for _, wrong := range []string{"", token[:29], token + "x", strings.ToUpper(token)} {
				if err := deliver.Verify(p, with(wrong), token, time.Time{}); !errors.Is(err, deliver.ErrUnproven) {
					t.Errorf("%q passes for the token: %v", wrong, err)
				}
			}
			d := with(token)
			if err := deliver.Verify(p, d, token, time.Time{}); err != nil {
				t.Fatalf("the token is refused: %v", err)
			}
			doc, err := d.Doc(p)
			if err != nil {
				t.Fatal(err)
			}
			if v, ok := doc.Header("x-token"); ok {
				t.Errorf("an event can read the token in the header: %q", v)
			}
			if v, ok := doc.Query("token"); ok {
				t.Errorf("an event can read the token in the query: %q", v)
			}
			if h, _ := doc.Header("X-Other"); h != "kept" {
				t.Error("another header went with the token")
			}
			if q, _ := doc.Query("other"); q != "kept" {
				t.Error("another query value went with the token")
			}
			if d.Header.Get("X-Token")+d.Query.Get("token") != token {
				t.Error("reading the delivery changed the request it was given")
			}
		})
	}
}

// TestTheAddressSignedIsTheOneTheVendorWasGiven holds `{address}` to what the
// caller of this package says it is, whatever the request claims.
func TestTheAddressSignedIsTheOneTheVendorWasGiven(t *testing.T) {
	t.Parallel()
	p := proof(t, "    kind: hmac\n    header: X-Sig\n    hash: sha256\n    value: \"{base64}\"\n    signs: \"{address}{header.X-Id}{body}\"\n")
	const ours, theirs = "https://crewlet.example.com/webhooks/tracker", "https://elsewhere.example.com/webhooks/tracker"
	d := func(signedFor string) deliver.Delivery {
		raw, _ := hex.DecodeString(sign(secret, signedFor+"7{}"))
		return deliver.Delivery{
			Body: []byte(`{}`), Address: ours,
			Header: headers("X-Sig", base64.StdEncoding.EncodeToString(raw), "X-Id", "7", "Host", theirs, "X-Forwarded-Host", theirs),
		}
	}
	if err := deliver.Verify(p, d(ours), secret, time.Time{}); err != nil {
		t.Errorf("the address the vendor was given is refused: %v", err)
	}
	if err := deliver.Verify(p, d(theirs), secret, time.Time{}); !errors.Is(err, deliver.ErrUnproven) {
		t.Errorf("a delivery signed for another address is let in: %v", err)
	}
	for name, change := range map[string]func(*deliver.Delivery){
		"no address":       func(d *deliver.Delivery) { d.Address = "" },
		"no signed header": func(d *deliver.Delivery) { d.Header.Del("X-Id") },
	} {
		got := d(ours)
		change(&got)
		if err := deliver.Verify(p, got, secret, time.Time{}); !errors.Is(err, deliver.ErrUnproven) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
