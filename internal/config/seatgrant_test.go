package config_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

var grantedAt = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)

// grantNode is a node whose clock runs skew from the fleet's true time, its
// measure of that off by err and known within; unmeasured has none.
type grantNode struct {
	skew, err, within time.Duration
	unmeasured        bool
}

// at is n's Clock when the fleet's true time is fleet.
func (n grantNode) at(fleet time.Time) fleettime.Clock {
	now := func() time.Time { return fleet.Add(n.skew) }
	if n.unmeasured {
		return fleettime.New(now, nil)
	}
	return fleettime.New(now, func() (time.Duration, time.Duration, bool) { return n.skew + n.err, n.within, true })
}

// grantNodes are measured nodes ahead of the fleet, behind it (the fleet
// ahead of them) and on it, each measure off by its whole bound either way,
// every bound within [iam.WindowClockErr].
func grantNodes() []grantNode {
	var out []grantNode
	for _, skew := range []time.Duration{40 * time.Minute, -3 * time.Minute, 0} {
		for _, within := range []time.Duration{iam.WindowClockErr, 500 * time.Millisecond} {
			for _, sign := range []time.Duration{-1, 0, 1} {
				out = append(out, grantNode{skew: skew, err: sign * within, within: within})
			}
		}
	}
	return out
}

// A GRANT WITH NO EXPIRY IS PERMANENT ON EVERY CLOCK: an absent or null
// expires_at decodes to none from YAML and JSON alike, and the grant is live
// whatever any node's clock reads. Mutation: read a nil expiry as lapsed in
// Live and every case is red.
func TestAGrantWithNoExpiryIsPermanentOnEveryClock(t *testing.T) {
	t.Parallel()
	var decoded []config.SeatGrant
	for _, doc := range []string{"{id: gabcdefghij, permission: Origin Write}", "{permission: x, expires_at: null}",
		"{permission: x, expires_at:}"} {
		var g config.SeatGrant
		if err := yaml.Unmarshal([]byte(doc), &g); err != nil {
			t.Fatalf("YAML %s: %v", doc, err)
		}
		decoded = append(decoded, g)
	}
	for _, doc := range []string{`{"permission": "x"}`, `{"permission": "x", "expires_at": null}`} {
		var g config.SeatGrant
		if err := json.Unmarshal([]byte(doc), &g); err != nil {
			t.Fatalf("JSON %s: %v", doc, err)
		}
		decoded = append(decoded, g)
	}
	for i, g := range decoded {
		if g.ExpiresAt != nil {
			t.Fatalf("grant %d decoded with an expiry %s, want none", i, g.ExpiresAt.Shown())
		}
		for _, n := range append(grantNodes(), grantNode{unmeasured: true}) {
			for _, at := range []time.Time{{}, grantedAt, grantedAt.Add(100 * 365 * 24 * time.Hour)} {
				if !g.Live(n.at(at)) {
					t.Errorf("grant %d is not live on %+v at %s", i, n, at)
				}
			}
		}
		if left, lapses := g.Left(grantNode{unmeasured: true}.at(grantedAt)); lapses {
			t.Errorf("grant %d lapses in %s, want never", i, left)
		}
	}
}

// A GRANT IS LIVE BEFORE ITS EXPIRY AND NOT FROM IT: a future one holds, with
// its time left, and a past one does not, with none.
func TestAGrantIsLiveBeforeItsExpiryAndNotFromIt(t *testing.T) {
	t.Parallel()
	raw := grantNode{unmeasured: true}
	g := config.SeatGrant{ExpiresAt: config.SeatGrantLapseIn(raw.at(grantedAt), time.Hour)}
	for _, c := range []struct {
		at   time.Duration
		live bool
		left time.Duration
	}{
		{0, true, time.Hour}, {time.Hour - time.Nanosecond, true, time.Nanosecond},
		{time.Hour, false, 0}, {2 * time.Hour, false, 0},
	} {
		clock := raw.at(grantedAt.Add(c.at))
		left, lapses := g.Left(clock)
		if g.Live(clock) != c.live || !lapses || left != c.left {
			t.Errorf("%s on: live %v with %s left (lapses %v), want live %v with %s left",
				c.at, g.Live(clock), left, lapses, c.live, c.left)
		}
	}
}

// A GRANT IS NEVER HONOURED PAST ITS EXPIRY ON ANY NODE, whichever node mints
// it and whichever judges, a fleet ahead of either included: lapsed at its
// hour, live until the two measures' bounds short of it. Mutation: mint it at
// the fleet's latest, or judge it at the earliest, as a deadline is, and a
// node honours it past its hour.
func TestAGrantIsNeverHonouredPastItsExpiryOnAnyNode(t *testing.T) {
	t.Parallel()
	for _, minter := range grantNodes() {
		g := config.SeatGrant{ExpiresAt: config.SeatGrantLapseIn(minter.at(grantedAt), time.Hour)}
		for _, judge := range grantNodes() {
			if g.Live(judge.at(grantedAt.Add(time.Hour))) {
				t.Errorf("minted on %+v, judged on %+v: honoured at its hour", minter, judge)
			}
			if left, _ := g.Left(judge.at(grantedAt.Add(time.Hour))); left != 0 {
				t.Errorf("minted on %+v, judged on %+v: %s left at its hour", minter, judge, left)
			}
			short := 2 * (minter.within + judge.within)
			if !g.Live(judge.at(grantedAt.Add(time.Hour - short - time.Nanosecond))) {
				t.Errorf("minted on %+v, judged on %+v: lapsed %s short of its hour", minter, judge, short)
			}
		}
	}
}

// A GRANT'S CLOCK COUNTS NO MEASURE ERRING PAST ITS CAP: a node with no
// measure, or one erring past iam.WindowClockErr though inside
// objstore.AssumedClockSkew, mints and judges on its raw clock, so a one-hour
// grant it mints stands at least an hour less 40 s on it, by Live and by its
// time left, where half an hour a side would end it as it is minted.
// Mutation: drop the cap from the mint, from Live or from Left, and the
// half-hour measure ends the grant at once.
func TestAGrantsClockCountsNoMeasureErringPastItsCap(t *testing.T) {
	t.Parallel()
	for _, n := range []grantNode{{unmeasured: true}, {within: 30 * time.Minute}, {within: 30 * time.Minute,
		err: 30 * time.Minute}, {skew: -5 * time.Second, within: iam.WindowClockErr,
		err: iam.WindowClockErr}} {
		g := config.SeatGrant{ExpiresAt: config.SeatGrantLapseIn(n.at(grantedAt), time.Hour)}
		stands := time.Hour - 4*iam.WindowClockErr
		if !g.Live(n.at(grantedAt.Add(stands - time.Nanosecond))) {
			t.Errorf("%+v: a one-hour grant lapsed before %s", n, stands)
		}
		if left, _ := g.Left(n.at(grantedAt)); left < stands {
			t.Errorf("%+v: a one-hour grant has %s left as it is minted, want at least %s", n, left, stands)
		}
		if g.Live(n.at(grantedAt.Add(time.Hour))) {
			t.Errorf("%+v: a one-hour grant is honoured past its hour", n)
		}
	}
}

// A SEAT GRANT KEEPS ITS BYTES THROUGH YAML AND JSON, with an expiry and
// without: written as a time.Time field wrote it (absent when permanent, the
// instant in RFC 3339 otherwise), read back to the same instant, and written
// again byte for byte.
func TestASeatGrantKeepsItsBytesThroughYAMLAndJSON(t *testing.T) {
	t.Parallel()
	expiry := time.Date(2026, 11, 15, 13, 0, 0, 500000000, time.UTC)
	timed := config.SeatGrant{ID: "gabcdefghij", Permission: "Origin Write", GrantedBy: "Ada",
		GrantedAt: grantedAt, Reason: "an origin rule",
		ExpiresAt: config.SeatGrantLapseIn(grantNode{unmeasured: true}.at(expiry), 0)}
	permanent := timed
	permanent.ExpiresAt = nil
	wantYAML, err := yaml.Marshal(map[string]time.Time{"expires_at": expiry})
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(map[string]time.Time{"expires_at": expiry})
	if err != nil {
		t.Fatal(err)
	}
	for _, codec := range []struct {
		name      string
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
		says      string
	}{
		{"YAML", yaml.Marshal, yaml.Unmarshal, string(wantYAML)},
		{"JSON", json.Marshal, json.Unmarshal, strings.Trim(string(wantJSON), "{}")},
	} {
		for _, g := range []config.SeatGrant{timed, permanent} {
			first, err := codec.marshal(g)
			if err != nil {
				t.Fatalf("%s: %v", codec.name, err)
			}
			if said := strings.Contains(string(first), codec.says); said != (g.ExpiresAt != nil) ||
				strings.Contains(string(first), "expires_at") != (g.ExpiresAt != nil) {
				t.Errorf("%s writes %s, want the expiry as %s exactly when one is set", codec.name, first, codec.says)
			}
			var back config.SeatGrant
			if err := codec.unmarshal(first, &back); err != nil {
				t.Fatalf("%s: read %s back: %v", codec.name, first, err)
			}
			if (back.ExpiresAt == nil) != (g.ExpiresAt == nil) ||
				(g.ExpiresAt != nil && !back.ExpiresAt.Equal(*g.ExpiresAt)) {
				t.Errorf("%s reads %s back to a different expiry", codec.name, first)
			}
			if again, err := codec.marshal(back); err != nil || !bytes.Equal(again, first) {
				t.Errorf("%s writes it again as %s (%v), want %s", codec.name, again, err, first)
			}
		}
	}
}
