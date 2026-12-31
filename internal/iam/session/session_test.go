package session_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	rings "github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// --- the rig ----------------------------------------------------------------- //

// signedIn is one live session, everything about it consistent, at a clock the
// test moves.
type signedIn struct {
	t       *testing.T
	signer  *session.Signer
	clock   *clock
	lineage uuid.UUID
	cookie  string
	person  string
	dir     *directory
	chart   *chartView
}

const (
	personID = "018f3a9c-0000-7000-8000-0000000000aa"
	startPos = 4096
	absolute = 8 * time.Hour
)

// keyring is a two-key keyring, so a keyring rotation is exercised by material
// that actually carries two rather than by one key wearing two names.
func keyring() runtoken.Material {
	return runtoken.Material{
		ActiveID: "k2",
		Keys: []runtoken.KeyMaterial{
			{ID: "k1", Material: "the-previous-key-material"},
			{ID: "k2", Material: "the-active-key-material"},
		},
	}
}

func newSignedIn(t *testing.T) *signedIn {
	t.Helper()
	// A FIXED INSTANT, so a deadline is a value the test names rather than
	// something it has to wait for.
	c := &clock{at: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)}
	signer, err := session.New(session.Options{Material: keyring(), Clock: fleettime.New(c.now, nil)})
	if err != nil {
		t.Fatalf("build a signer: %v", err)
	}
	lineage, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint a lineage: %v", err)
	}
	cookie, err := signer.Mint(session.Mint{
		Lineage: lineage, Person: personID, Epoch: 3, Generation: 1,
		StartPosition: startPos, SignedInAt: fleettime.StoredStarted(c.at), AbsoluteExpiresAt: fleettime.StoredDeadline(c.at.Add(absolute)),
	})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	return &signedIn{
		t: t, signer: signer, clock: c, lineage: lineage, cookie: cookie,
		person: personID,
		dir: &directory{identity: session.Identity{
			Applied:    startPos,
			Generation: 1,
			Session:    session.LineageRow{Found: true, Epoch: 3},
			Person: session.PersonRow{
				Found: true, Epoch: 3, Stage: iam.StageActive,
				Login: "sarah.chen", Seat: "platform-lead",
			},
		}},
		chart: &chartView{
			seats: map[string]session.Seat{
				"platform-lead": {Handle: "platform-lead", Kind: "human"},
			},
		},
	}
}

func (s *signedIn) validate() session.Validation {
	s.t.Helper()
	return s.signer.Validate(s.t.Context(), s.dir, s.cookie)
}

type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

type directory struct {
	identity session.Identity
	err      error
	calls    int
	mu       sync.Mutex

	// meanwhile is what happens while the rows are read, nil for nothing.
	meanwhile func()
}

func (d *directory) Resolve(context.Context, string, string) (session.Identity, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if d.meanwhile != nil {
		d.meanwhile()
	}
	if d.err != nil {
		return session.Identity{}, d.err
	}
	return d.identity, nil
}

type chartView struct {
	seats map[string]session.Seat
	err   error
}

func (c *chartView) Seat(_ context.Context, ref string) (session.Seat, bool, error) {
	if c.err != nil {
		return session.Seat{}, false, c.err
	}
	seat, found := c.seats[ref]
	return seat, found, nil
}

// --- the keyring ------------------------------------------------------------- //

// A DEPLOYMENT WITH NO FLEET KEYRING IS REFUSED, NEVER GIVEN A PER-PROCESS KEY.
//
// A key of this process's own would be catastrophic here: every ingress node
// would derive a different key and reject every other node's cookies, so a
// browser would be signed in on whichever node its request happened to reach
// and signed out on the next one — with nothing in the config looking wrong.
//
// And the refusal says which half of the ring is missing. Mutation: leave the
// active id out of errNoActiveKey and the active-id rows go red.
func TestANilKeyIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		material runtoken.Material
		says     string
	}{
		"an empty keyring": {runtoken.Material{}, "the keyring is empty"},
		"an active id naming nothing": {runtoken.Material{
			ActiveID: "k9",
			Keys:     []runtoken.KeyMaterial{{ID: "k1", Material: "m"}},
		}, "the active key is \"k9\" and the ring holds \"k1\""},
		"keys with no active id": {runtoken.Material{
			Keys: []runtoken.KeyMaterial{{ID: "k1", Material: "m"}},
		}, "the active key is \"\" and the ring holds \"k1\""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			signer, err := session.New(session.Options{Clock: fleettime.New(nil, nil), Material: tc.material})
			if !errors.Is(err, session.ErrNoKeyring) {
				t.Fatalf("New returned (%v, %v), want %v", signer, err,
					session.ErrNoKeyring)
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the refusal does not say %q: %v", tc.says, err)
			}
			if signer != nil {
				t.Error("a signer was returned beside the refusal, so a caller " +
					"that logged the error and carried on would mint cookies " +
					"no peer can read")
			}
		})
	}
}

// THE SIGNING DOMAIN IS WHAT STOPS ONE CREDENTIAL VALIDATING AS ANOTHER.
//
// A per-run token and a session bearer are HMACs over the SAME fleet keyring,
// so without a domain in the derivation a cookie would authenticate at the
// telemetry receiver a sandbox can reach, and a token a sandbox holds would
// authenticate as somebody's browser session.
func TestASessionBearerDoesNotValidateAtTheOtlpReceiver(t *testing.T) {
	t.Parallel()
	rig := newSignedIn(t)

	// The receiver's own signer, over the same keyring.
	receiver, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil),
		Domain: otlpDomain, Material: keyring(),
	})
	if err != nil {
		t.Fatalf("runtoken.New: %v", err)
	}
	if subject := receiver.Validate(rig.cookie); subject != "" {
		t.Errorf("the session cookie validated at the telemetry receiver as %q",
			subject)
	}

	// And the other direction: the receiver's token in the cookie slot.
	token, err := receiver.Mint("trace-1", time.Hour)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if got := rig.signer.Validate(t.Context(), rig.dir, token); got.Row !=
		session.RowMalformed {
		t.Errorf("a per-run token presented as a cookie landed on %q, want %q",
			got.Row, session.RowMalformed)
	}

	// THE TWO CHECKS ABOVE WOULD PASS ON A SHARED DOMAIN, because the two
	// formats differ — so they are not what this case is about. THIS is:
	// a bearer of this package's own shape, signed under the SAME keyring
	// entry but through the receiver's domain, which is exactly what an
	// endpoint that shared the domain would produce.
	forged := resignForDomain(t, rig.cookie, otlpDomain, "k2",
		"the-active-key-material")
	if got := rig.signer.Validate(t.Context(), rig.dir, forged); got.Row !=
		session.RowMalformed {
		t.Errorf("a bearer signed through the telemetry receiver's domain "+
			"landed on %q, want %q — the two endpoints are HMACs over one "+
			"keyring, and without a domain in the derivation each one's "+
			"credential opens the other", got.Row, session.RowMalformed)
	}
}

// otlpDomain is the telemetry receiver's own, as internal/sandbox declares it.
const otlpDomain = "crewlet/otlp/v1"

// resignForDomain rebuilds a bearer's tag and mac under another domain's key,
// leaving every other field alone.
func resignForDomain(t *testing.T, cookie, domain, id, material string) string {
	t.Helper()
	parts := strings.Split(cookie, ".")
	parts[1] = runtoken.KeyTag(domain, id)
	payload := strings.Join(parts[:len(parts)-1], ".")
	mac := hmac.New(sha256.New, runtoken.DeriveKey(domain, id, material))
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// WHAT AN ENDED KEY SIGNED IS OVER, AND NOTHING THAT IT SAYS IS HANDED ON: everybody was signed out, since
// somebody may have the key, and they may have written this. A connection that it opened before ends as well.
// It is told from one under a key that this node never had, and from one that only names the ended key, which
// are no bearers of this fleet.
//
// NOTHING IS READ FOR ANY OF THEM. The person id and the key tag both look like things to look up, and
// looking either up before the mac has verified lets an unauthenticated caller make this node read a row of
// their choosing, for every cookie they care to send.
//
// Mutations: refuse it as one of an unknown key; hand on who it names; take it for ended by its tag alone.
func TestABearerWhoseKeyCountsNoMoreIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		known  runtoken.Source
		signed string // under k2, by whichever key has this material
		want   session.Row
	}{
		"of a key that ended":         {keyring(), "the-active-key-material", session.RowEnded},
		"that names one alone":        {keyring(), "another key's material", session.RowMalformed},
		"of a key that nobody has":    {nil, "the-active-key-material", session.RowMalformed},
		"of one that this node lacks": {runtoken.OneKey("k1", "the-previous-key-material"), "the-active-key-material", session.RowMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSignedIn(t)
			signer, err := session.New(session.Options{
				Material: runtoken.OneKey("k3", "the-key-that-came-after"), Known: tc.known,
				Clock: fleettime.New(rig.clock.now, nil),
			})
			if err != nil {
				t.Fatalf("build the signer: %v", err)
			}
			cookie := resignForDomain(t, rig.cookie, session.SigningDomain, "k2", tc.signed)
			for of, got := range map[string]session.Validation{
				"a request":          signer.Validate(t.Context(), rig.dir, cookie),
				"an open connection": signer.ValidateOpen(t.Context(), rig.dir, cookie),
			} {
				if got.Row != tc.want || got.Answer(session.NeedRead) != session.AnswerRefuse {
					t.Errorf("that of %s landed on %q (%s) and answers a read %q, want %q, refused", of, got.Row, got.Detail,
						got.Answer(session.NeedRead), tc.want)
				}
				if got.Bearer != (session.Bearer{}) {
					t.Errorf("that of %s hands on %+v, which anybody may have written", of, got.Bearer)
				}
			}
			if rig.dir.calls != 0 {
				t.Errorf("the directory was read %d times for it: an unauthenticated caller can then price a request by "+
					"sending rubbish", rig.dir.calls)
			}
		})
	}
}

// A KEYRING ROTATION LOGS NOBODY OUT, WHICH IS THE WHOLE POINT OF THE TAG.
//
// Add a key, restart, flip active, restart: at every step a node holds both
// keys, so a cookie minted under either verifies — and the re-issue moves the
// session onto the new key the first time it is used.
func TestAddingAKeyLogsNobodyOutAndTheReissueMovesThem(t *testing.T) {
	t.Parallel()
	rig := newSignedIn(t)

	// The fleet before k2 existed mints the cookie...
	before, err := session.New(session.Options{
		Material: runtoken.OneKey("k1", "the-previous-key-material"),
		Clock:    fleettime.New(rig.clock.now, nil),
	})
	if err != nil {
		t.Fatalf("build the old signer: %v", err)
	}
	cookie, err := before.Mint(session.Mint{
		Lineage: rig.lineage, Person: personID, Epoch: 3, Generation: 1,
		StartPosition: startPos,
		SignedInAt:    fleettime.StoredStarted(rig.clock.now()), AbsoluteExpiresAt: fleettime.StoredDeadline(rig.clock.now().Add(absolute)),
	})
	if err != nil {
		t.Fatalf("mint under the old key: %v", err)
	}

	// ...and the fleet that has added k2 and flipped active still serves
	// it, then hands back one under the new key.
	rig.clock.advance(10 * time.Minute)
	got := rig.signer.Validate(t.Context(), rig.dir, cookie)
	if got.Row != session.RowValid {
		t.Fatalf("a cookie from before the rotation landed on %q: %s",
			got.Row, got.Detail)
	}
	if got.Reissue == "" {
		t.Fatal("no re-issue, so the session would stay on the old key for as " +
			"long as it lasts")
	}
	next := rig.signer.Validate(t.Context(), rig.dir, got.Reissue)
	if next.Row != session.RowValid {
		t.Errorf("the re-issued cookie landed on %q: %s", next.Row, next.Detail)
	}
	if strings.Split(got.Reissue, ".")[1] == strings.Split(cookie, ".")[1] {
		t.Error("the re-issue was signed under the old key's tag, so a " +
			"rotation would never drain")
	}
}

// A RENEWAL REACHES THE SIGNER THAT IS BUILT ALREADY: a node builds it once,
// and the fleet's keys are renewed while it runs. Nobody is signed out, and
// the next cookie anybody is given names the new key.
func TestARenewalReachesTheSignerThatIsBuiltAlready(t *testing.T) {
	t.Parallel()
	rig := newSignedIn(t)
	live := rings.NewLive(runtoken.OneKey("k1", "the-previous-key-material"))
	signer, err := session.New(session.Options{Material: live, Clock: fleettime.New(rig.clock.now, nil)})
	if err != nil {
		t.Fatalf("build a signer: %v", err)
	}
	start := session.Mint{
		Lineage: rig.lineage, Person: personID, Epoch: 3, Generation: 1, StartPosition: startPos,
		SignedInAt:        fleettime.StoredStarted(rig.clock.now()),
		AbsoluteExpiresAt: fleettime.StoredDeadline(rig.clock.now().Add(absolute)),
	}
	before, err := signer.Mint(start)
	if err != nil {
		t.Fatalf("mint before the renewal: %v", err)
	}
	live.Replace(keyring())
	if got := signer.Validate(t.Context(), rig.dir, before); got.Row != session.RowValid {
		t.Errorf("the renewal had a live session land on %q: %s", got.Row, got.Detail)
	}
	after, err := signer.Mint(start)
	if err != nil {
		t.Fatalf("mint after the renewal: %v", err)
	}
	if tag := strings.Split(after, ".")[1]; tag != runtoken.KeyTag(session.SigningDomain, "k2") {
		t.Errorf("after the renewal a cookie names the key tagged %q, want k2's", tag)
	}
}

// A COOKIE IS RENEWED UNDER THE KEYS THAT LET IT IN. Somebody has the old ones, everybody is signed out with another,
// and that happens while a request of theirs waits for the rows. Read again for the answer, the keys would hand them a
// cookie under the new one, which says whatever they wrote into the old.
//
// Mutation: read the keys again where the cookie is renewed.
func TestACookieIsRenewedUnderTheKeysThatLetItIn(t *testing.T) {
	t.Parallel()
	for name, world := range map[string]func(*session.Identity){
		"on rows that hold the session": func(*session.Identity) {},
		"on rows that don't yet":        func(is *session.Identity) { is.Applied, is.Session.Found = startPos-1, false },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSignedIn(t)
			world(&rig.dir.identity)
			after := runtoken.OneKey("k3", "the-key-that-came-after")
			live, known := rings.NewLive(keyring()), keyring()
			known.Keys = append(known.Keys, after.Keys...)
			signer, err := session.New(session.Options{Material: live, Known: known, Clock: fleettime.New(rig.clock.now, nil)})
			if err != nil {
				t.Fatalf("build a signer: %v", err)
			}
			rig.clock.advance(session.ReissueAfter + time.Minute)
			rig.dir.meanwhile = func() { live.Replace(after) }
			got := signer.Validate(t.Context(), rig.dir, rig.cookie)
			if got.Answer(session.NeedRead) != session.AnswerServe || got.Reissue == "" {
				t.Fatalf("a request that was let in before landed on %q (%s) and got the cookie %q, want one", got.Row, got.Detail, got.Reissue)
			}
			if next := signer.Validate(t.Context(), rig.dir, got.Reissue); next.Row != session.RowEnded {
				t.Errorf("the cookie that it got lands on %q (%s), want %q as the one it came with", next.Row, next.Detail, session.RowEnded)
			}
		})
	}
}

// changing is a ring with something that happens right after it was next read.
type changing struct {
	*rings.Live[runtoken.Material]
	then *func()
}

func (c changing) Ring() (runtoken.Material, uint64) {
	ring, version := c.Live.Ring()
	then := *c.then
	*c.then = func() {}
	then()
	return ring, version
}

// A KEY THAT REACHES THIS NODE AS IT READS THEM HAS NOT ENDED. It reads every key and then those that count, so
// somebody who has just signed in at another node, under that key, isn't signed out here. One that this node doesn't
// have at all it can tell nothing of, and one that counts no more has ended.
//
// Mutations: read those that count first; say of a key that this node doesn't have that it ended.
func TestAKeyThatComesInAsTheKeysAreReadHasNotEnded(t *testing.T) {
	t.Parallel()
	rig := newSignedIn(t)
	after := runtoken.OneKey("k3", "the-key-that-came-after")
	elsewhere, err := session.New(session.Options{Material: after, Clock: fleettime.New(rig.clock.now, nil)})
	if err != nil {
		t.Fatalf("build another node's signer: %v", err)
	}
	cookie, err := elsewhere.Mint(session.Mint{
		Lineage: rig.lineage, Person: personID, Epoch: 3, Generation: 1, StartPosition: startPos,
		SignedInAt:        fleettime.StoredStarted(rig.clock.now()),
		AbsoluteExpiresAt: fleettime.StoredDeadline(rig.clock.now().Add(absolute)),
	})
	if err != nil {
		t.Fatalf("mint there: %v", err)
	}
	then := func() {}
	counts, known := changing{rings.NewLive(keyring()), &then}, changing{rings.NewLive(keyring()), &then}
	signer, err := session.New(session.Options{Material: counts, Known: known, Clock: fleettime.New(rig.clock.now, nil)})
	if err != nil {
		t.Fatalf("build a signer: %v", err)
	}
	says := func(id string, wantCounts, wantKnown bool) {
		t.Helper()
		if counts, known := signer.KeyCounts(runtoken.KeyTag(session.SigningDomain, id)); counts != wantCounts || known != wantKnown {
			t.Errorf("%s counts: %v, known: %v; want %v, %v", id, counts, known, wantCounts, wantKnown)
		}
	}
	says("k2", true, true)
	says("k3", false, false)
	then = func() {
		every := keyring()
		every.Keys = append(every.Keys, after.Keys...)
		known.Replace(every)
		counts.Replace(after)
	}
	if got := signer.Validate(t.Context(), rig.dir, cookie); got.Row != session.RowValid {
		t.Errorf("somebody signed in under a key that has just come in lands on %q: %s", got.Row, got.Detail)
	}
	says("k3", true, true)
	says("k2", false, true)
}

// --- minting ----------------------------------------------------------------- //

// A MINT MISSING A FACT A NODE NEEDS IS REFUSED.
//
// Every one of these is a bearer some node would have to guess about: no
// lineage is a session nothing can end, no person is a row nobody can read
// first, and no absolute deadline read as "never" is a session nobody bounded.
func TestAMintMissingAFactANodeNeedsIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSignedIn(t)
	for name, in := range map[string]session.Mint{
		"no lineage at all": {
			Person: personID, SignedInAt: fleettime.StoredStarted(rig.clock.now()), AbsoluteExpiresAt: fleettime.StoredDeadline(rig.clock.now().Add(absolute)),
		},
		"no person": {
			Lineage:           rig.lineage,
			AbsoluteExpiresAt: fleettime.StoredDeadline(rig.clock.now().Add(absolute)),
		},
		"no absolute deadline": {Lineage: rig.lineage, Person: personID},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if cookie, err := rig.signer.Mint(in); err == nil {
				t.Errorf("minted %q", cookie)
			}
		})
	}
}

// A BEARER OF THE PREVIOUS FORMAT IS MALFORMED, NEVER MISREAD.
//
// v2 carried a rotation index in the session's own field, so its lineage,
// index and person were a triple where v3 has a pair. The version is what
// tells them apart, and it must: read as v3, a v2 bearer's index would be
// taken for its person — a row this node would then look up.
func TestABearerOfThePreviousFormatIsMalformed(t *testing.T) {
	t.Parallel()
	rig := newSignedIn(t)
	parts := strings.Split(rig.cookie, ".")
	pair := strings.Split(parts[3], "~")
	parts[0] = "v2"
	parts[3] = pair[0] + "~4~" + pair[1]
	rig.cookie = strings.Join(parts, ".")
	if got := rig.validate(); got.Row != session.RowMalformed {
		t.Errorf("a v2 bearer landed on %q: %s", got.Row, got.Detail)
	}
}

// THE COOKIE NAME CARRIES THE `__Host-` PREFIX UNLESS THE DEPLOYMENT IS PLAIN
// HTTP, AND ANYTHING UNREADABLE TAKES THE PREFIX.
//
// The failure directions are not symmetric: a prefixed cookie on a loopback
// http deployment does not stick and somebody notices during setup, while an
// unprefixed one on a public https deployment works perfectly and silently
// accepts a cookie a sibling subdomain wrote.
func TestTheCookieNameDropsThePrefixOnlyForPlainHttp(t *testing.T) {
	t.Parallel()
	for external, want := range map[string]string{
		"https://crewlet.example.com": session.HostCookieName,
		"HTTPS://crewlet.example.com": session.HostCookieName,
		"":                            session.HostCookieName,
		"crewlet.example.com":         session.HostCookieName,
		"://%%bad":                    session.HostCookieName,
		"http://localhost:8000":       session.CookieBaseName,
		"  http://127.0.0.1:8000  ":   session.CookieBaseName,
	} {
		if got := session.CookieName(external); got != want {
			t.Errorf("CookieName(%q) = %q, want %q", external, got, want)
		}
	}
}

// THE COOKIE'S ATTRIBUTES ARE DECIDED IN ONE PLACE, AND EVERY ONE OF THEM IS
// LOAD-BEARING.
//
// They drift silently when they are written at each call site: the sign-in
// still works with `Secure` dropped, with `SameSite=None`, with a `Domain`
// attribute set — and each of those is a different way for somebody else's
// page to act as the person holding the cookie. Read as a browser reads them,
// off the response [session.Issue] sets them on.
func TestTheCookieCarriesEveryAttributeThatMakesItSafe(t *testing.T) {
	t.Parallel()
	const https = "https://crewlet.example.com"
	expires := time.Date(2026, 3, 2, 17, 0, 0, 0, time.UTC)
	for _, writer := range []struct {
		name  string
		write func(w http.ResponseWriter, external string)
	}{
		{"an issued cookie's", func(w http.ResponseWriter, external string) {
			session.Issue(w, external, "v2.value", fleettime.StoredDeadline(expires))
		}},
	} {
		got := oneCookie(t, writer.name, func(w http.ResponseWriter) { writer.write(w, https) })
		switch {
		case got.Name != session.HostCookieName:
			t.Errorf("%s: the name is %q", writer.name, got.Name)
		case got.Value != "v2.value":
			t.Errorf("%s: the value is %q, not the bearer it was handed", writer.name, got.Value)
		case !got.HttpOnly:
			t.Errorf("%s: not HttpOnly, so any script on the page can read the session", writer.name)
		case !got.Secure:
			t.Errorf("%s: not Secure, which a browser requires for the __Host- prefix "+
				"and which otherwise sends the cookie over plain http", writer.name)
		case got.Path != "/":
			t.Errorf("%s: the path is %q, which the __Host- prefix refuses and which "+
				"leaves part of the API without a credential", writer.name, got.Path)
		case got.Domain != "":
			t.Errorf("%s: a Domain of %q is set, which the __Host- prefix refuses — "+
				"it is what would let a sibling subdomain write this cookie",
				writer.name, got.Domain)
		case got.SameSite != http.SameSiteLaxMode:
			t.Errorf("%s: SameSite is %v, so a cross-site form can post as the person "+
				"holding it", writer.name, got.SameSite)
		case !got.Expires.Equal(expires):
			t.Errorf("%s: the expiry is %v, want the absolute deadline %v — the idle "+
				"one signs somebody out at the moment a re-issue would have moved "+
				"it, and none at all leaves a dead cookie re-presented for ever",
				writer.name, got.Expires, expires)
		}

		// A loopback http deployment drops the prefix AND the Secure flag,
		// because a browser refuses the Set-Cookie with either one alone.
		local := oneCookie(t, writer.name, func(w http.ResponseWriter) {
			writer.write(w, "http://localhost:8000")
		})
		if local.Name != session.CookieBaseName || local.Secure {
			t.Errorf("%s: the loopback cookie is %q (secure %v), want %q and not secure",
				writer.name, local.Name, local.Secure, session.CookieBaseName)
		}
	}

	// And the deletion of the name a deployment issues matches on name,
	// path and domain, or the browser keeps the original and the person
	// stays signed in.
	rec := httptest.NewRecorder()
	session.End(rec, https)
	var deleted *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == session.HostCookieName {
			deleted = c
		}
	}
	if deleted == nil || deleted.Path != "/" || deleted.Domain != "" || deleted.MaxAge >= 0 {
		t.Errorf("the sign-out's deletion of %s is %+v, which does not match the "+
			"cookie it is meant to delete", session.HostCookieName, deleted)
	}
}

// oneCookie is the one cookie write sets on a response, read back as a
// browser reads a Set-Cookie.
func oneCookie(t *testing.T, what string, write func(http.ResponseWriter)) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	write(rec)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("%s set %d cookies, want the bearer's one: %v", what, len(cookies), cookies)
	}
	return cookies[0]
}

// ONLY A SIGN-OUT EMPTIES THE BROWSER'S CACHE.
//
// An answer by object id is kept under a key naming who it is for, so issuing
// a cookie (a sign-in, a re-issue, a step-up) empties nothing. Ending a
// session the guard refused empties nothing either: the guard does that on
// every route the cookie reaches, and Chrome holds each such response until it
// has scanned this origin's whole cache. A person's own sign-out empties it,
// so what a tab that named no reader kept is not served to whoever uses the
// browser next.
//
// Mutations: send the header from Issue or End, red; drop it from SignOut,
// red.
func TestOnlyASignOutEmptiesTheBrowsersCache(t *testing.T) {
	t.Parallel()
	expires := time.Date(2026, 3, 2, 17, 0, 0, 0, time.UTC)
	for _, external := range []string{"https://crewlet.example.com", "http://localhost:8000"} {
		for _, tc := range []struct {
			name  string
			write func(http.ResponseWriter)
			// empties is whether the response empties the browser's
			// cache, SPELLED OUT rather than read back from the
			// package: `"cache"` alone, never `"cookies"`, which
			// reaches every host under the registrable domain, nor
			// `"storage"` or `"*"`.
			empties string
		}{
			{"an issued cookie", func(w http.ResponseWriter) {
				session.Issue(w, external, "v3.value", fleettime.StoredDeadline(expires))
			}, ""},
			{"a refused session's end", func(w http.ResponseWriter) { session.End(w, external) }, ""},
			{"a sign-out", func(w http.ResponseWriter) { session.SignOut(w, external) }, `"cache"`},
		} {
			rec := httptest.NewRecorder()
			tc.write(rec)
			if got := strings.Join(rec.Header().Values("Clear-Site-Data"), ", "); got != tc.empties {
				t.Errorf("%s on %s carried Clear-Site-Data %q, want %q", tc.name, external, got, tc.empties)
			}
			if len(rec.Result().Cookies()) == 0 {
				t.Errorf("%s on %s set no cookie: this case would hold the header beside nothing",
					tc.name, external)
			}
		}
	}
}

// A SIGNER IS NEVER BUILT OFF THE FLEET'S TIME: an unset Clock is refused
// naming the option, never read as this node's own clock, on which a bearer
// another node issued could end early (ADR-0203).
func TestASignerWithNoClockIsRefused(t *testing.T) {
	t.Parallel()
	signer, err := session.New(session.Options{Material: keyring()})
	if err == nil || signer != nil || !strings.Contains(err.Error(), "Options.Clock") {
		t.Fatalf("New with no Clock = %v, %v; want a refusal naming Options.Clock", signer, err)
	}
}
