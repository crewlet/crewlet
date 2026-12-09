package googleplay

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googlegrowth"
	"github.com/crewlet/crewlet/internal/growth"
)

// The probes a check may name.
const (
	probeTrack     = "track"
	probeReachable = "app_reachable"
)

// opTierConfigsList is app_reachable's read: one any app permission allows,
// holding nobody's words, as the identity check reaches an app ([reach]).
const opTierConfigsList = "androidpublisher.applications.deviceTierConfigs.list"

// codeJoin joins a release's version codes into one value: [check.Typed]
// refuses a comma.
const codeJoin = "+"

// releaseRollingOut is a release Play is still rolling out to a fraction of
// users: not settled, as draft, halted and completed are.
const releaseRollingOut = "inProgress"

// app_reachable's reasons.
const (
	reasonOK       = "ok"
	reasonNotFound = "not_found"
	reasonDenied   = "permission_denied"
)

// trackName is a track's name: a default or custom track, with a form
// factor's prefix where it has one (wear:production).
var trackName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:(?:wear|tv|automotive):)?[A-Za-z0-9][A-Za-z0-9_-]{0,49}$`)
})

// probeCredential and probePermission are what both probes read with.
const (
	probeCredential = "In a watch the watching agent's own Google identity, in a plan the company reader"
	probePermission = "View app information (read-only), on the app"
)

// Probes are the reads a check may make at Google Play (internal/check).
var Probes = sync.OnceValue(func() check.Probes {
	return check.Probes{
		{
			Integration: string(Kind), Name: probeTrack,
			Params: []check.ProbeParam{{Name: "app", Bound: true}, {Name: "track", Pattern: trackName()}},
			Fields: []string{"status", "version_codes"}, Credential: probeCredential, Permission: probePermission,
			Calls: 3,
			Said:  "The newest release on one of an app's tracks: its status and version codes, read in an edit that is discarded.",
		},
		{
			Integration: string(Kind), Name: probeReachable,
			Params: []check.ProbeParam{{Name: "app", Bound: true}},
			Fields: []string{"reachable", "reason"}, Credential: probeCredential, Permission: probePermission,
			Calls: 1,
			Said:  "Whether Google Play's API answers for an app, and why not: not_found or permission_denied.",
		},
	}
})

// ReadAs is whose Google identity a probe reads as, which its caller picks;
// the zero value is none, and refuses every read.
type ReadAs struct {
	handle string
	reader bool
}

// AsSeat reads as the seat's own Google identity, as a watch does.
func AsSeat(handle string) ReadAs { return ReadAs{handle: strings.TrimSpace(handle)} }

// AsReader reads as the company reader, as a plan does.
func AsReader() ReadAs { return ReadAs{reader: true} }

// Prober runs Google Play's probes as one identity.
type Prober struct {
	// p is the product with the identity's client, nil where this node
	// cannot read as it.
	p  *Product
	as ReadAs
}

// NewProber is p's probes read as as.
func NewProber(p *Product, as ReadAs) *Prober {
	pr := &Prober{as: as}
	switch {
	case as.reader:
		if c := p.readerClient(); c != nil {
			q := *p
			q.client = c
			pr.p = &q
		}
	case as.handle != "":
		pr.p = p
	}
	return pr
}

// Holds reports whether the identity holds the probe's read.
func (pr *Prober) Holds(_ context.Context, probe string) (bool, error) {
	if _, ok := Probes().Lookup(string(Kind), probe); !ok {
		return false, unknownProbe(probe)
	}
	if pr.p == nil {
		return false, nil
	}
	c := pr.p.deps.Company()
	if pr.as.reader {
		// Play shows the reader's permissions only to an admin, so this answers
		// from setup, which invites it with View app information on every app.
		return c != nil && c.Integrations.GrowthEnabled(string(Kind)) && googlegrowth.ReaderEmail(c) != "", nil
	}
	// Play shows a seat's permissions only to an admin, so this answers from
	// its block: every level needs View app information on its apps (needs).
	b := pr.p.seat(pr.as.handle)
	return b != nil && slices.ContainsFunc(b.Apps, pr.p.company().Reaches), nil
}

// Run reads once. A rate limit Google holds the call to is answered as the
// client met it, so a watch backs off.
func (pr *Prober) Run(ctx context.Context, probe string, target map[string]string) (check.Observation, error) {
	switch probe {
	case probeTrack:
		return pr.track(ctx, target)
	case probeReachable:
		return pr.reachable(ctx, target)
	}
	return check.Observation{}, unknownProbe(probe)
}

func unknownProbe(probe string) error {
	return fmt.Errorf("%w: Google Play declares no probe %q", check.ErrInvalid, probe)
}

// request is op's request on app, refused where the identity may not read app.
func (pr *Prober) request(id, app string, query map[string]string) (googlegrowth.Request, error) {
	if pr.p == nil {
		return googlegrowth.Request{}, fmt.Errorf("%w: this node reads Google Play as no such identity",
			check.ErrNotBound)
	}
	if !config.GooglePlayPackage(app) {
		return googlegrowth.Request{}, fmt.Errorf("%w: app %q is not a package name", check.ErrInvalid, app)
	}
	op, _ := pr.p.Catalog().Operation(id)
	req, err := newRequest(op, map[string]string{"packageName": app}, query, nil)
	if err != nil {
		return req, err
	}
	if pr.as.reader {
		if c := pr.p.company(); c == nil || !c.Enabled || !c.Reaches(app) {
			return req, fmt.Errorf("%w: app %s is not one of the company's Google Play apps", check.ErrNotBound, app)
		}
		return req, nil
	}
	if err = pr.p.inScope(pr.as.handle, req); err != nil {
		return req, fmt.Errorf("%w: %w", check.ErrNotBound, err)
	}
	return req, nil
}

// playTrack is a track as edits.tracks.list answers it, decoded no further:
// a release's name and notes are words, never read.
type playTrack struct {
	Track    string `json:"track"`
	Releases []struct {
		VersionCodes []versionCode `json:"versionCodes"`
		Status       string        `json:"status"`
	} `json:"releases"`
}

// track reads target's track in an edit opened and discarded, never committed.
func (pr *Prober) track(ctx context.Context, target map[string]string) (check.Observation, error) {
	app, track := target["app"], target["track"]
	if !trackName().MatchString(track) {
		return check.Observation{}, fmt.Errorf("%w: track %q is not a track's name", check.ErrInvalid, track)
	}
	req, err := pr.request(opTracksList, app, nil)
	if err != nil {
		return check.Observation{}, err
	}
	var raw []byte
	err = pr.p.inThrowawayEdit(ctx, pr.as.handle, app, func(id string) error {
		var sendErr error
		raw, sendErr = pr.p.client.Send(ctx, pr.as.handle, inEdit(req, id))
		return sendErr
	})
	if err != nil {
		return check.Observation{}, err
	}
	var answer struct {
		Tracks []playTrack `json:"tracks"`
	}
	if err = decode(raw, "the tracks", &answer); err != nil {
		return check.Observation{}, err
	}
	i := slices.IndexFunc(answer.Tracks, func(t playTrack) bool { return t.Track == track })
	if i < 0 {
		return check.Observation{Said: fmt.Sprintf("Google Play lists no %s track for %s.", track, app)}, nil
	}
	values, said := newestRelease(answer.Tracks[i])
	return check.Observation{Values: values, Said: fmt.Sprintf("The %s track of %s %s", track, app, said),
		Pending: values["status"] == releaseRollingOut}, nil
}

// newestRelease is the typed values of t's release with the highest version
// code, and what the sentence says of it.
func newestRelease(t playTrack) (map[string]string, string) {
	if len(t.Releases) == 0 {
		return nil, "holds no release."
	}
	best, top := 0, int64(-1)
	var bestCodes []int64
	for i, r := range t.Releases {
		codes := numbers(r.VersionCodes)
		if hi := slices.Max(append([]int64{0}, codes...)); hi > top {
			best, top, bestCodes = i, hi, codes
		}
	}
	values := map[string]string{}
	if status := t.Releases[best].Status; check.Typed(status) {
		values["status"] = status
	}
	var joined []string
	for _, c := range bestCodes {
		joined = append(joined, strconv.FormatInt(c, 10))
	}
	if codes := strings.Join(joined, codeJoin); check.Typed(codes) {
		values["version_codes"] = codes
	}
	said := "holds a newest release"
	if status := values["status"]; status != "" {
		said += " that is " + status
	}
	if codes := values["version_codes"]; strings.Contains(codes, codeJoin) {
		said += ", version codes " + codes
	} else if codes != "" {
		said += ", version code " + codes
	}
	return values, said + "."
}

// versionCode is a version code as Play writes it, an int64 in a string; 0
// where it is not a positive number, which the reading leaves out.
type versionCode int64

func (v *versionCode) UnmarshalJSON(b []byte) error {
	n, err := strconv.ParseInt(strings.Trim(string(b), `"`), 10, 64)
	if err != nil || n <= 0 {
		n = 0
	}
	*v = versionCode(n)
	return nil
}

// numbers are the version codes that are positive numbers, ascending.
func numbers(codes []versionCode) []int64 {
	var out []int64
	for _, c := range codes {
		if c > 0 {
			out = append(out, int64(c))
		}
	}
	slices.Sort(out)
	return out
}

// reachable reads whether Google Play's API answers for target's app: its
// refusal to find it or let the identity see it is a reading, not a failure.
func (pr *Prober) reachable(ctx context.Context, target map[string]string) (check.Observation, error) {
	app := target["app"]
	req, err := pr.request(opTierConfigsList, app, map[string]string{"pageSize": "1"})
	if err != nil {
		return check.Observation{}, err
	}
	_, err = pr.p.client.Send(ctx, pr.as.handle, req)
	reason, err := reachReason(err)
	if err != nil {
		return check.Observation{}, err
	}
	values := map[string]string{"reachable": strconv.FormatBool(reason == reasonOK), "reason": reason}
	said := "Google Play's API answers for " + app + "."
	switch reason {
	case reasonNotFound:
		said = "Google Play's API cannot find " + app + " (not_found): it has no upload yet, or the identity is " +
			"not invited to it."
	case reasonDenied:
		said = "Google Play's API does not show " + app + " to the identity (permission_denied)."
	}
	return check.Observation{Values: values, Said: said}, nil
}

// reachReason is the reason Google's answer to the read says, or err where
// the call failed for any other reason.
func reachReason(err error) (string, error) {
	if err == nil {
		return reasonOK, nil
	}
	call, isCall := errors.AsType[*googlegrowth.CallError](err)
	refusal, isRefusal := errors.AsType[*growth.Refusal](err)
	if isCall && isRefusal && call.Failure == growth.FailureVendorRefused {
		switch refusal.Kind {
		case growth.RefusedNotFound:
			return reasonNotFound, nil
		case growth.RefusedForbidden:
			return reasonDenied, nil
		}
	}
	return "", err
}
