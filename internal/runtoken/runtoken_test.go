package runtoken_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// The package shipped no test file at all, which is how the whole-keyring
// derivation survived: every property below is one a caller assumed and
// nothing checked.

func ring(active string, keys ...runtoken.KeyMaterial) runtoken.Material {
	return runtoken.Material{ActiveID: active, Keys: keys}
}

var (
	k1 = runtoken.KeyMaterial{ID: "k1", Material: "material-one"}
	k2 = runtoken.KeyMaterial{ID: "k2", Material: "material-two"}
	k3 = runtoken.KeyMaterial{ID: "k3", Material: "material-three"}
)

func signer(t *testing.T, domain string, m runtoken.Material) *runtoken.Signer {
	t.Helper()
	s, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil), Domain: domain, Material: m})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// mint is s's token for subject, valid for ttl, failing t where s refuses to
// mint one.
func mint(t *testing.T, s *runtoken.Signer, subject string, ttl time.Duration) string {
	t.Helper()
	token, err := s.Mint(subject, ttl)
	if err != nil {
		t.Fatalf("Mint(%q): %v", subject, err)
	}
	return token
}

// mintAs is a token for subject under domain's signer over k1, with no
// expiry where lifelong, else valid for an hour.
func mintAs(t *testing.T, domain, subject string, lifelong bool) string {
	t.Helper()
	if !lifelong {
		return mint(t, signer(t, domain, ring("k1", k1)), subject, time.Hour)
	}
	s, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil), Domain: domain, Material: ring("k1", k1), Lifelong: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	token, err := s.MintLifelong(subject)
	if err != nil {
		t.Fatalf("MintLifelong(%q): %v", subject, err)
	}
	return token
}

// TestARotationDoesNotInvalidateAnOutstandingToken is the whole point.
//
// A detached executor holds its endpoint's token for as long as it runs,
// which is minutes to hours and outlives a rollout. The token names the
// key that signed it, so adding a key, flipping the active key and restarting
// every node leaves it valid throughout.
func TestARotationDoesNotInvalidateAnOutstandingToken(t *testing.T) {
	t.Parallel()
	const domain = "crewlet.test.v1"
	before := signer(t, domain, ring("k1", k1))
	token := mint(t, before, "run-abc", time.Hour)

	// Step one: k2 joins the ring, k1 still active. A node that has
	// restarted and one that has not both validate.
	added := signer(t, domain, ring("k1", k1, k2))
	if got := added.Validate(token); got != "run-abc" {
		t.Fatalf("adding a key invalidated a live token: %q", got)
	}

	// Step two: the active key flips to k2, k1 still on the ring.
	flipped := signer(t, domain, ring("k2", k1, k2))
	if got := flipped.Validate(token); got != "run-abc" {
		t.Fatalf("flipping the active key invalidated a live token: %q", got)
	}
	// And the other direction, which is what splits a fleet mid-rollout:
	// a token minted by the flipped node validates at one that has not
	// flipped yet, because k2 is on both rings.
	fresh := mint(t, flipped, "run-def", time.Hour)
	if got := added.Validate(fresh); got != "run-def" {
		t.Fatalf("a node that had not flipped refused a peer's token: %q", got)
	}

	// Step three: k1 is dropped once nothing signed under it can still be
	// presented. NOW the old token is refused, which is what the drop is
	// for — an unknown tag is never retried against the active key.
	dropped := signer(t, domain, ring("k2", k2))
	if got := dropped.Validate(token); got != "" {
		t.Errorf("a token signed under a dropped key still validated: %q", got)
	}
	if got := dropped.Validate(fresh); got != "run-def" {
		t.Errorf("dropping k1 invalidated a token signed under k2: %q", got)
	}
}

// A RENEWAL REACHES AN ISSUER THAT IS BUILT ALREADY, since a node builds each
// once and the fleet's keys are renewed while it runs: what it mints next names
// the new key, and what it minted before goes on working.
func TestARenewalReachesAnIssuerThatIsBuiltAlready(t *testing.T) {
	t.Parallel()
	const domain = "crewlet.test.v1"
	live := keyring.NewLive(ring("k1", k1))
	s, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil), Domain: domain, Material: live})
	if err != nil {
		t.Fatal(err)
	}
	before := mint(t, s, "run-abc", time.Hour)
	live.Replace(ring("k2", k1, k2))
	if got := s.Validate(before); got != "run-abc" {
		t.Errorf("the renewal invalidated a live token: %q", got)
	}
	after := mint(t, s, "run-def", time.Hour)
	if got := signer(t, domain, ring("k2", k2)).Validate(after); got != "run-def" {
		t.Errorf("after the renewal a token isn't signed under the new key: a node that holds it alone reads %q", got)
	}
}

// A KEY DERIVED FOR A TOKEN OUTLIVES A ROTATION as the token does, and is no
// signature: what it names for a box stays named so while the token works.
func TestAKeyDerivedForATokenIsTheSameWhileItValidates(t *testing.T) {
	t.Parallel()
	over := func(m runtoken.Material) *runtoken.Signer {
		s, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil), Domain: "crewlet.test.v1", Material: m,
			Lifelong: true})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return s
	}
	before, flipped, dropped := over(ring("k1", k1)), over(ring("k2", k1, k2)), over(ring("k2", k2))
	for kind, minted := range map[string]func(*runtoken.Signer) (string, error){
		"a token that expires": func(s *runtoken.Signer) (string, error) { return s.Mint("run-abc", time.Hour) },
		"a token for life":     func(s *runtoken.Signer) (string, error) { return s.MintLifelong("run-abc") },
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			token, err := minted(before)
			if err != nil {
				t.Fatal(err)
			}
			key := before.DeriveFor(token, "ids|run-abc")
			if len(key) != 32 {
				t.Fatalf("derived %d bytes", len(key))
			}
			if got := flipped.DeriveFor(token, "ids|run-abc"); !bytes.Equal(got, key) {
				t.Error("flipping the active key changed the key derived for a token k1 signed")
			}
			later, err := minted(flipped)
			if err != nil {
				t.Fatal(err)
			}
			if got := flipped.DeriveFor(later, "ids|run-abc"); bytes.Equal(got, key) {
				t.Error("a token k2 signed is given k1's")
			}
			if got := before.DeriveFor(token, "ids|run-def"); bytes.Equal(got, key) {
				t.Error("two labels share a key")
			}
			if got := before.DeriveFor(token+"x", "ids|run-abc"); got != nil {
				t.Error("a forged token is given a key")
			}
			if got := dropped.DeriveFor(token, "ids|run-abc"); got != nil {
				t.Error("a token of a dropped key is given one")
			}
		})
	}
}

// TestTheKeyringsOrderDoesNotChangeAToken: two processes read the same
// document and nothing promises the same order.
func TestTheKeyringsOrderDoesNotChangeAToken(t *testing.T) {
	t.Parallel()
	const domain = "crewlet.test.v1"
	one := signer(t, domain, ring("k1", k1, k2, k3))
	two := signer(t, domain, ring("k1", k3, k2, k1))
	if got := two.Validate(mint(t, one, "subject", time.Hour)); got != "subject" {
		t.Errorf("the token depends on the keyring's order: %q", got)
	}
}

// TestADomainSeparatesTheIssuers. Without it a token minted for the telemetry
// receiver would validate at the tool bridge: both are HMACs over the same
// fleet keyring, and the subject is just a string.
func TestADomainSeparatesTheIssuers(t *testing.T) {
	t.Parallel()
	material := ring("k1", k1)
	otlp := signer(t, "crewlet.otlp.v1", material)
	bridge := signer(t, "crewlet.mcp.v1", material)
	token := mint(t, otlp, "trace-1", time.Hour)
	if got := bridge.Validate(token); got != "" {
		t.Errorf("one issuer's token validated at another: %q", got)
	}
	if got := otlp.Validate(token); got != "trace-1" {
		t.Errorf("an issuer refused its own token: %q", got)
	}
	// The tag differs too, so the two issuers' tokens are not even
	// confusable before the signature is compared.
	if tagOf(mint(t, otlp, "x", time.Hour)) == tagOf(mint(t, bridge, "x", time.Hour)) {
		t.Error("two domains produced the same key tag")
	}
}

// TestAnUnknownKeyTagIsRefused: a token naming a key this node does not hold
// is exactly as invalid as a forged one.
func TestAnUnknownKeyTagIsRefused(t *testing.T) {
	t.Parallel()
	const domain = "crewlet.test.v1"
	token := mint(t, signer(t, domain, ring("k1", k1)), "subject", time.Hour)
	other := signer(t, domain, ring("k2", k2))
	if got := other.Validate(token); got != "" {
		t.Errorf("a token naming an unheld key validated: %q", got)
	}
	// Even when the SAME material sits under a different id: an id is part
	// of the derivation, so a key moved to a new name is a new key.
	renamed := signer(t, domain, ring("kX", runtoken.KeyMaterial{ID: "kX", Material: k1.Material}))
	if got := renamed.Validate(token); got != "" {
		t.Errorf("a key renamed in the config still validated an old token: %q", got)
	}
}

// TestAForgedMalformedOrExpiredTokenIsRefused, and the caller cannot tell
// which, because telling it tells an attacker the same.
func TestAForgedMalformedOrExpiredTokenIsRefused(t *testing.T) {
	t.Parallel()
	const domain = "crewlet.test.v1"
	now := time.Unix(1_700_000_000, 0)
	s, err := runtoken.New(runtoken.Options{
		Domain: domain, Material: ring("k1", k1), Clock: fleettime.New(func() time.Time { return now }, nil),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	valid := mint(t, s, "subject", time.Hour)
	if got := s.Validate(valid); got != "subject" {
		t.Fatalf("a freshly minted token did not validate: %q", got)
	}
	for name, token := range map[string]string{
		"empty":          "",
		"one part":       "crewlet_rt1",
		"too few parts":  "crewlet_rt1.tag.subject.9999999999",
		"too many parts": valid + ".extra",
		"wrong version":  "crewlet_rt2" + strings.TrimPrefix(valid, "crewlet_rt1"),
		// The format before this one, which no tag shipped: refused, never
		// read as this one.
		"the bare v2 version": "v2" + strings.TrimPrefix(valid, "crewlet_rt1"),
		"tampered subject":    strings.Replace(valid, "subject", "subjecu", 1),
	} {
		if got := s.Validate(token); got != "" {
			t.Errorf("%s validated as %q", name, got)
		}
	}
	// EXPIRY, which travels in the token: the same signer with a clock
	// past the deadline refuses what it minted.
	now = now.Add(2 * time.Hour)
	if got := s.Validate(valid); got != "" {
		t.Errorf("an expired token validated as %q", got)
	}
}

// TestAMintIsFlooredAwayFromZero: a token that expired before it was handed
// over is a run that fails on its first call for a reason nothing in the
// config explains.
func TestAMintIsFlooredAwayFromZero(t *testing.T) {
	t.Parallel()
	s := signer(t, "crewlet.test.v1", ring("k1", k1))
	if got := s.Validate(mint(t, s, "subject", 0)); got != "subject" {
		t.Errorf("a zero ttl minted a token that was already invalid: %q", got)
	}
	if got := s.Validate(mint(t, s, "subject", -time.Hour)); got != "subject" {
		t.Errorf("a negative ttl minted a token that was already invalid: %q", got)
	}
}

// A TOKEN WITH NO EXPIRY LIVES ONLY IN A DOMAIN THAT SAYS SO: MintLifelong's
// token validates however far the clock moves, in a lifelong domain (its
// endpoint's own authority ends it), and is refused in any other, whose
// signer refuses such a token shown to it too, since its endpoint relies on
// expiry.
//
// Mutation: drop the Lifelong check from either side, or read the no-expiry
// mark as an instant, and a row goes red.
func TestATokenWithNoExpiryLivesOnlyInADomainThatSaysSo(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	build := func(domain string, lifelong bool) *runtoken.Signer {
		s, err := runtoken.New(runtoken.Options{Domain: domain, Material: ring("k1", k1), Clock: fleettime.New(clock, nil),
			Lifelong: lifelong})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return s
	}
	life, expiring := build("crewlet.life.v1", true), build("crewlet.expiring.v1", false)

	forLife, err := life.MintLifelong("subject")
	if err != nil {
		t.Fatalf("MintLifelong, in a lifelong domain: %v", err)
	}
	if _, err := expiring.MintLifelong("subject"); !errors.Is(err, runtoken.ErrLifelong) {
		t.Errorf("a domain whose tokens expire minted one with no expiry (%v), want ErrLifelong", err)
	}
	// The same bytes under the expiring domain's key: what a signer of that
	// domain would be shown, had anything minted it.
	sneaked, err := build("crewlet.expiring.v1", true).MintLifelong("subject")
	if err != nil {
		t.Fatal(err)
	}

	for _, at := range []time.Duration{0, time.Hour, 10 * 365 * 24 * time.Hour} {
		now = time.Unix(1_700_000_000, 0).Add(at)
		if got := life.Validate(forLife); got != "subject" {
			t.Errorf("%v on, a token with no expiry validated as %q, want its subject", at, got)
		}
		if got := expiring.Validate(sneaked); got != "" {
			t.Errorf("%v on, a domain whose tokens expire validated one with none as %q", at, got)
		}
	}
}

// A KEYRING THAT CANNOT SIGN FOR THE FLEET IS REFUSED, naming what is wrong.
//
// It used to take a per-process random key, which validates at the node that
// minted and nowhere else — so on a fleet, a box exporting to any other node
// was refused as forged with its configuration looking complete. That was the
// posture of a node with no keyring, and there is no such node any more: Tier
// A refuses a file without one and the engine refuses to start. What reaches
// here unusable is a caller's mistake, and it is refused by name, the two
// halves of which need different edits: an empty keyring is a missing block,
// an active id naming nothing is a typo in one line of one that exists.
//
// Mutation: fall back to a key of this process's own and every row validates.
func TestAKeyringThatCannotSignForTheFleetIsRefused(t *testing.T) {
	t.Parallel()
	const domain = "crewlet.test.v1"
	for name, tc := range map[string]struct {
		material runtoken.Material
		says     string
	}{
		"empty":            {runtoken.Material{}, "the ring is empty"},
		"no active id":     {ring("", k1), "is none of the ring's"},
		"active id unheld": {ring("k9", k1), `"k9" is none of the ring's`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if tc.material.Usable() {
				t.Fatal("a material that cannot sign for the fleet reported that it could")
			}
			s, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil), Domain: domain, Material: tc.material})
			if !errors.Is(err, runtoken.ErrNoKeyring) {
				t.Fatalf("New = %v, want ErrNoKeyring", err)
			}
			if s != nil {
				t.Error("a refused keyring still produced a signer")
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the refusal does not say %q: %v", tc.says, err)
			}
		})
	}
	if !ring("k1", k1).Usable() {
		t.Error("a keyring whose active id names one of its keys reported that it could not sign")
	}
}

// TestASubjectSurvivesTheRoundTrip over the shapes the two issuers actually
// mint: a trace id and a run id.
func TestASubjectSurvivesTheRoundTrip(t *testing.T) {
	t.Parallel()
	s := signer(t, "crewlet.test.v1", ring("k1", k1))
	for _, subject := range []string{
		"4bf92f3577b34da6a3ce929d0e0e4736",
		"019948a2-7c1e-7000-8000-0123456789ab",
		"",
	} {
		if got := s.Validate(mint(t, s, subject, time.Hour)); got != subject {
			t.Errorf("subject %q round-tripped as %q", subject, got)
		}
	}
}

// A MINTED TOKEN IS REDACTED, whoever minted it and wherever a box prints it.
//
// No collecting node holds the tokens its launch minted, so redaction knows
// them by SHAPE (this package's version literal, tag, subject, expiry,
// signature). redact spells the literal apart; this holds them to one
// spelling over a token of every domain, printed every way a box prints one.
// THE TICKET'S SUBJECT SPELLS A VENDOR'S KEY (base64url holds `sk-`), and the
// token is still taken whole. AND A SUBJECT WHOSE TOKEN WOULD NOT BE REDACTED IS NEVER MINTED: any byte
// Mint takes, up to redact.MaxReach bytes, is minted and redacted; any other is
// refused. Mutation: drop the run-token rule, open with bare `v2`, reorder the
// rules, require a non-empty subject, or let Mint take or refuse a byte
// wrongly, and a row fails.
func TestAMintedTokenIsRedacted(t *testing.T) {
	t.Parallel()
	marker := redact.Marker + "run-token]"
	s := signer(t, "crewlet.test.v1", ring("k1", k1))
	// A token's shape over subject as Mint would write it, its signature
	// another subject's, which redaction does not read: what a refused
	// subject's token would have been.
	shape := func(subject string) string {
		return strings.Replace(mint(t, s, "x", time.Hour), ".x.", "."+subject+".", 1)
	}
	held := func(name, subject string) {
		t.Helper()
		token, err := s.Mint(subject, time.Hour)
		switch {
		case err == nil && redact.Secrets(token) != marker:
			t.Errorf("%s was minted, and its token redacted to %q", name, redact.Secrets(token))
		case err != nil && !errors.Is(err, runtoken.ErrSubject):
			t.Errorf("%s was refused as %v, want runtoken.ErrSubject", name, err)
		case err != nil && strings.Contains(redact.Secrets(shape(subject)), marker):
			t.Errorf("%s was refused (%v), and a token's shape over it is redacted", name, err)
		}
	}
	for b := range 256 {
		held(fmt.Sprintf("a subject holding byte %#02x", b), "a"+string([]byte{byte(b)})+"b")
	}
	held("a subject of redact.MaxReach bytes", strings.Repeat("s", redact.MaxReach))
	held("a subject of a byte more", strings.Repeat("s", redact.MaxReach+1))

	claims := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat(
		`{"artifact":"019948a2-7c1e-7000-8000-0123456789ab","purpose":"view",`+
			`"capabilities":["read"],"lineage":"session:4f1c2a"}`, 20)))
	for _, issuer := range []struct {
		name, domain, subject string
		lifelong              bool // minted with no expiry, as its issuer mints it
	}{
		// The OTLP receiver's (internal/sandbox): a W3C trace id.
		{name: "telemetry", domain: "crewlet.otlp.v1", subject: "4bf92f3577b34da6a3ce929d0e0e4736"},
		// The tool bridge's (internal/api/mcpbridge): its job, its seat and
		// its run, "~" between; with no expiry, as the bridge mints it.
		{name: "tool bridge", domain: "crewlet.mcp.v1", lifelong: true,
			subject: "7c9e6679f4a14f3a9d1c0b2e8f5a6d3b~019948a2-7c1e-7000-8000-0123456789ab~" +
				"019948a2-7c1e-7000-8000-0123456789cd"},
		// An artifact view ticket's (internal/artifactserve/ticket): its
		// claims, base64url, a vendor's key spelled in their middle.
		{name: "view ticket", domain: "crewlet.artifact.view.v1",
			subject: claims[:1200] + "sk-" + strings.Repeat("Q", 24) + claims[1200:]},
		// No caller mints an empty subject, and Mint signs one and Validate
		// answers it like any other (TestASubjectSurvivesTheRoundTrip).
		{name: "empty subject", domain: "crewlet.test.v1"},
	} {
		token := mintAs(t, issuer.domain, issuer.subject, issuer.lifelong)
		for _, printed := range []string{
			token,
			"OTEL_EXPORTER_OTLP_ENDPOINT=https://engine.example.com/otlp/" + token + "/v1/traces",
			"$ cat \"$CREWLET_GIT_ACCESS_FILE\"\n" + token + "\n",
			"RUN_TOKEN=" + token,
			`{"mcpServers": {"crewlet": {"url": "https://engine.example.com/mcp/` + token + `"}}}`,
			"PATH=/usr/bin\nX=" + token + "\nHOME=/home/box",
		} {
			want := strings.Replace(printed, token, marker, 1)
			if got := redact.Secrets(printed); got != want {
				t.Errorf("%s: a token printed as\n%q\nwas redacted to\n%q\nwant\n%q",
					issuer.name, printed, got, want)
			}
		}
	}
}

func tagOf(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

// measuredWithin is a node's clock whose measure says it is the fleet's own,
// known within 2 s either side.
func measuredWithin() (time.Duration, time.Duration, bool) { return 0, 2 * time.Second, true }

// A TOKEN ANOTHER NODE MINTED IS NEVER REFUSED EARLY: its expiry is stamped at
// the latest the minter's clock says the fleet's time can be, and judged at
// the earliest the judge's says, so the two measures' errors lengthen it and
// never shorten it. Its allowance is past the expiry, never before it.
func TestATokenIsStampedAtTheLatestAndJudgedAtTheEarliest(t *testing.T) {
	t.Parallel()
	const domain = "crewlet.test.v1"
	fleet := time.Unix(1_700_000_000, 0)
	minter := fleettime.New(func() time.Time { return fleet }, measuredWithin)
	var judgedAt time.Time
	judge := fleettime.New(func() time.Time { return judgedAt }, measuredWithin)
	build := func(c fleettime.Clock, allowance time.Duration) *runtoken.Signer {
		s, err := runtoken.New(runtoken.Options{Domain: domain, Material: ring("k1", k1), Clock: c,
			Allowance: allowance})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return s
	}
	token := mint(t, build(minter, 0), "subject", time.Minute)
	strict, lenient := build(judge, 0), build(judge, time.Hour)
	for _, tc := range []struct {
		name            string
		earliest        time.Time
		strict, lenient bool
	}{
		{"a minute of the fleet's time later, by a judge erring 2 s", fleet.Add(time.Minute - time.Second), true, true},
		{"once the judge's earliest passes the minter's latest plus the minute",
			fleet.Add(time.Minute + 2*time.Second), false, true},
		{"inside the allowance", fleet.Add(time.Minute + 59*time.Minute), false, true},
		{"past the allowance", fleet.Add(2*time.Minute + time.Hour), false, false},
	} {
		judgedAt = tc.earliest.Add(2 * time.Second)
		if got := strict.Validate(token) != ""; got != tc.strict {
			t.Errorf("%s: a signer with no allowance took it: %v, want %v", tc.name, got, tc.strict)
		}
		if got := lenient.Validate(token) != ""; got != tc.lenient {
			t.Errorf("%s: a signer allowing an hour took it: %v, want %v", tc.name, got, tc.lenient)
		}
	}
	if _, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil), Domain: domain, Material: ring("k1", k1),
		Allowance: -time.Second}); err == nil {
		t.Error("a signer was built that refuses a token before its expiry")
	}
}

// A TOKEN NOBODY BOUNDED IS NEVER MINTED: the zero deadline is refused, never
// read as a token that never expires, and a deadline the caller holds is the
// token's own expiry to the second.
func TestATokenNobodyBoundedIsNeverMinted(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	clock := fleettime.New(func() time.Time { return now }, nil)
	s, err := runtoken.New(runtoken.Options{Domain: "crewlet.test.v1", Material: ring("k1", k1), Clock: clock})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if token, err := s.MintUntil("subject", fleettime.Deadline{}); err == nil {
		t.Fatalf("a token with no expiry was minted: %q", token)
	}
	token, err := s.MintUntil("subject", clock.DeadlineIn(time.Minute))
	if err != nil {
		t.Fatalf("MintUntil: %v", err)
	}
	if parts := strings.Split(token, "."); len(parts) != 5 || parts[3] != "1700000060" {
		t.Errorf("the token %q does not carry its deadline's second as its expiry", token)
	}
}

// A SIGNER IS NEVER BUILT OFF THE FLEET'S TIME: an unset Clock is refused
// naming the option, never read as this node's own clock, on which a token
// another node minted could be refused early (ADR-0203).
func TestASignerWithNoClockIsRefused(t *testing.T) {
	t.Parallel()
	s, err := runtoken.New(runtoken.Options{Domain: "crewlet.test.v1", Material: ring("k1", k1)})
	if err == nil || s != nil || !strings.Contains(err.Error(), "Options.Clock") {
		t.Fatalf("New with no Clock = %v, %v; want a refusal naming Options.Clock", s, err)
	}
}
