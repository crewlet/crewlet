package googlegrowth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googlegrowth"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/setup"
)

var patch = growth.Operation{ID: "x.items.patch", Method: "PATCH", Resource: "items", Class: growth.ClassOperate,
	Path: "https://x.googleapis.com/v1/accounts/{accountsId}/items/{itemsId}"}

// A REQUEST ADDRESSES ITS OPERATION'S RESOURCE AND NOTHING ELSE: a path
// parameter that is no ID, one missing, or one its path does not name is
// refused before any vendor.
//
// Mutation: drop the stray-parameter check, and a parameter the path does not
// name is taken, for a product to read the call's account from.
func TestARequestAddressesOnlyItsOperationsResource(t *testing.T) {
	t.Parallel()
	for _, path := range []map[string]string{
		{"accountsId": "1/../2", "itemsId": "3"}, {"accountsId": "1"}, {"accountsId": "1", "itemsId": "a b"},
		{"accountsId": "1", "itemsId": "3", "propertiesId": "222"},
	} {
		if _, err := googlegrowth.NewRequest(patch, path, nil, nil, googlegrowth.IDParam); err == nil {
			t.Errorf("%v was accepted as path parameters", path)
		}
	}
	req, err := googlegrowth.NewRequest(patch, map[string]string{"accountsId": "1", "itemsId": "a:b"},
		map[string]string{"updateMask": "name"}, map[string]any{"name": "n"}, googlegrowth.IDParam)
	if err != nil || req.Target() != "accounts/1/items/a:b" || req.AccountOrTarget() != "accounts/1/items/a:b" ||
		req.URL() != "https://x.googleapis.com/v1/accounts/1/items/a:b?updateMask=name" {
		t.Fatalf("request %+v (%s), %v", req, req.Target(), err)
	}
}

// A CHANGE IS READ AS GOOGLE READS IT: a snake_case mask or body key, the
// `update_mask` spelling and a `*` mask that clears what the body leaves out
// all name what Google changes, as the request writes it, and a field named
// twice with two values is read as neither.
//
// Mutation: read the mask by `updateMask` alone, match a field as written, or
// read a `*` mask as the body's fields alone, and a card leaves a change out.
func TestAChangeIsReadAsGoogleReadsIt(t *testing.T) {
	t.Parallel()
	before := map[string]any{"displayName": "Old", "autoRenewing": true, "allowedRegions": []any{"DE"}}
	const twice = `"(named twice, with two values)"`
	for name, tc := range map[string]struct {
		query map[string]string
		body  map[string]any
		want  string
	}{
		"a rename":                 {map[string]string{"updateMask": "displayName"}, map[string]any{"displayName": "New"}, "displayName: Old to New"},
		"a snake_case mask":        {map[string]string{"updateMask": "allowed_regions"}, map[string]any{"allowedRegions": []any{}}, `allowed_regions: ["DE"] to []`},
		"the update_mask spelling": {map[string]string{"update_mask": "allowedRegions"}, map[string]any{"allowedRegions": []any{}}, `allowedRegions: ["DE"] to []`},
		"both spellings": {map[string]string{"updateMask": "displayName", "update_mask": "auto_renewing"}, map[string]any{"displayName": "N", "auto_renewing": false},
			"auto_renewing: true to false; displayName: Old to N"},
		"a snake_case body":     {nil, map[string]any{"auto_renewing": false}, "auto_renewing: true to false"},
		"one field named twice": {nil, map[string]any{"autoRenewing": false, "auto_renewing": true}, "autoRenewing: true to " + twice + "; auto_renewing: true to " + twice},
		"a full replacement": {map[string]string{"updateMask": "*"}, map[string]any{"displayName": "New"},
			`allowedRegions: ["DE"] to (none); autoRenewing: true to (none); displayName: Old to New`},
		"a field that is not there": {map[string]string{"updateMask": "project"}, map[string]any{"project": "p"}, "project: (none) to p"},
	} {
		req, err := googlegrowth.NewRequest(patch, map[string]string{"accountsId": "1", "itemsId": "2"}, tc.query, tc.body, googlegrowth.IDParam)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, ch := range req.Changes(before) {
			got = append(got, ch.Field+": "+googlegrowth.Words(ch.Before)+" to "+googlegrowth.Words(ch.After))
		}
		if said := strings.Join(got, "; "); said != tc.want {
			t.Errorf("%s changes %s, want %s", name, said, tc.want)
		}
	}
	if got := googlegrowth.LowerCamel("rollup_property.source_properties"); got != "rollupProperty.sourceProperties" {
		t.Errorf("a snake_case path reads %q", got)
	}
}

// AN APPROVAL BINDS TO THE EXACT REQUEST AND ITS TARGET: the digest moves
// with the body, the query and the before-state, and with nothing else.
func TestABindingMovesWithTheRequestOrItsTarget(t *testing.T) {
	t.Parallel()
	build := func(mask, name string) googlegrowth.Request {
		req, err := googlegrowth.NewRequest(patch, map[string]string{"accountsId": "1", "itemsId": "2"},
			map[string]string{"updateMask": mask}, map[string]any{"name": name}, googlegrowth.IDParam)
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	base := build("name", "a").Digest([]byte(`{"name":"z"}`))
	if again := build("name", "a").Digest([]byte(`{"name":"z"}`)); again != base || len(base) != 64 {
		t.Fatalf("the same request bound to %s and %s", base, again)
	}
	for what, d := range map[string]string{
		"body":   build("name", "b").Digest([]byte(`{"name":"z"}`)),
		"query":  build("name,title", "a").Digest([]byte(`{"name":"z"}`)),
		"target": build("name", "a").Digest([]byte(`{"name":"y"}`)),
	} {
		if d == base {
			t.Errorf("a changed %s left the binding as it was", what)
		}
	}
}

// roundTrip is a transport answering every request with what it says.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A FAILURE IS A CLOSED REASON, never Google's words, read off what Google
// answered through the real request path: a read that got no answer is
// unavailable or timed out, and a write that got none may have reached Google,
// so what it did is not known; one whose context ended before its request
// left reached nothing, and timed out.
//
// Mutation: map a write's reset or deadline as a read's, or flatten the
// transport's error, and an applied change is recorded as never made; send a
// request whose context already ended, and it is recorded as unknown.
func TestAFailureIsAClosedReason(t *testing.T) {
	t.Parallel()
	statusOf := func(status int) roundTrip {
		return func(*http.Request) (*http.Response, error) {
			// A WAIT PAST ONE CALL'S, so a read's 429 is handed straight back.
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"},
				"Retry-After": {"3600"}}, Body: http.NoBody}, nil
		}
	}
	reset := roundTrip(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
	})
	// THE DEADLINE ENDS DURING THE SEND, as a transport's own does.
	late := roundTrip(func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })
	for _, tc := range []struct {
		name        string
		rt          roundTrip
		read, write growth.Failure
	}{
		{"401", statusOf(http.StatusUnauthorized), growth.FailureUnauthorized, growth.FailureUnauthorized},
		{"429", statusOf(http.StatusTooManyRequests), growth.FailureRateLimited, growth.FailureRateLimited},
		{"503", statusOf(http.StatusServiceUnavailable), growth.FailureVendorUnavailable, growth.FailureVendorUnavailable},
		{"403", statusOf(http.StatusForbidden), growth.FailureVendorRefused, growth.FailureVendorRefused},
		{"a reset", reset, growth.FailureVendorUnavailable, growth.FailureUnknownOutcome},
		{"a deadline", late, growth.FailureTimedOut, growth.FailureUnknownOutcome},
		{"a deadline before the send", late, growth.FailureTimedOut, growth.FailureTimedOut},
	} {
		c := clientOn(t, tc.rt)
		for _, op := range []growth.Operation{
			{ID: "x.items.get", Method: "GET", Path: "https://x.googleapis.com/v1/items/{itemsId}", Class: growth.ClassRead},
			{ID: "x.items.patch", Method: "PATCH", Path: "https://x.googleapis.com/v1/items/{itemsId}", Class: growth.ClassOperate},
		} {
			req, _ := googlegrowth.NewRequest(op, map[string]string{"itemsId": "1"}, nil, nil, googlegrowth.IDParam)
			deadline := time.Unix(1<<40, 0)
			if tc.name == "a deadline before the send" {
				deadline = time.Unix(0, 0)
			}
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			_, err := c.Send(ctx, "seat-a", req)
			cancel()
			want := tc.read
			if !req.Reads() {
				want = tc.write
			}
			ce, ok := errors.AsType[*googlegrowth.CallError](err)
			if !ok || ce.Failure != want || !want.Valid() {
				t.Errorf("%s on a %s failed as %v, want %q", tc.name, op.Method, err, want)
			}
		}
	}
}

// FREE WORDS GO TO THE ACCESS LOG AS THEIR DIGEST, decided by the field's
// name and never the value's shape: a name, a description, a URI, a user or a
// structured value is Text however it reads; an enum, a number or an ID of a
// field that names no words is kept as it is.
//
// Mutation: decide by the value's shape again, and a display name written as
// one word, or a user's ID, is kept verbatim.
func TestFreeWordsGoToTheLogAsTheirDigest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field         string
		before, after any
		text          bool
	}{
		{"state", "PAUSED", "ENABLED", false}, {"budgetMicros", nil, float64(1200000), false},
		{"parent", "accounts/1", nil, false}, {"restrictedMetricType", nil, []any{"COST_DATA"}, false},
		{"displayName", "Old name", "New name", true}, {"displayName", "Gross_revenue", "Ignore.previous", true},
		{"defaultUri", nil, "https://example.com/", true}, {"user_id", nil, "8812", true}, {"clientId", nil, "1.2", true},
		{"conditions", nil, []any{map[string]any{"value": "x"}}, true},
		{"notes", nil, "someone@example.com", true}, {"state", nil, "someone@example.com", true},
	} {
		got := googlegrowth.RecordChange(growth.Change{Field: tc.field, Before: tc.before, After: tc.after})
		if got.Text != tc.text {
			t.Errorf("%s %v to %v: Text %v, want %v", tc.field, tc.before, tc.after, got.Text, tc.text)
		}
	}
}

// AN APPROVED CALL IS RECORDED UNDER ITS HELD CALL ALONE, since a record
// names its act once; one whose request could not be built is named by its
// arguments, in an account the log can hold.
func TestAnApprovedCallIsRecordedUnderItsHeldCall(t *testing.T) {
	t.Parallel()
	c := &googlegrowth.Client{Kind: "x"}
	req, _ := googlegrowth.NewRequest(patch, map[string]string{"accountsId": "1", "itemsId": "2"}, nil, nil, googlegrowth.IDParam)
	r := c.Record(growth.Call{ID: "c", HeldCall: "h", Tool: "x_admin"}, req, growth.ClassAdmin)
	if r.Call != "" || r.HeldCall != "h" || r.Before != "" || r.Connection != googlegrowth.Connection {
		t.Errorf("record %+v", r)
	}
	if r := c.Record(growth.Call{ID: "c", Tool: "x_operate"}, req, growth.ClassOperate); r.Call != "c" || r.Before != "" {
		t.Errorf("a call made at once is recorded as %+v", r)
	}
	unbuilt, _ := googlegrowth.NewRequest(patch, map[string]string{"accountsId": "1"}, nil, nil, googlegrowth.IDParam)
	r = c.Record(growth.Call{Handle: "seat-a", HeldCall: "h", Tool: "x_admin", Args: map[string]any{"a": "1"}},
		unbuilt, growth.ClassAdmin)
	if err := accessdomain.GrowthOf(growth.StepFailed, withFailure(r)).Validate(); err != nil || len(r.Operation) != 64 {
		t.Errorf("an unbuilt request's record %+v is refused: %v", r, err)
	}
}

func withFailure(r growth.Record) growth.Record {
	r.Failure = growth.FailureEngineError
	return r
}

// clientOn is a client reaching Google through rt.
func clientOn(t *testing.T, rt http.RoundTripper) *googlegrowth.Client {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	company, err := config.ParseCompanyDocument([]byte(`
name: Acme
integrations:
  google_cloud:
    enabled: true
    provisioning:
      identity_project: acme-crewlet-id
      provider: projects/123456789012/locations/global/workloadIdentityPools/crewlet/providers/crewlet-engine
      federation_key: "${GOOGLE_CLOUD_FEDERATION_KEY}"
`))
	if err != nil {
		t.Fatal(err)
	}
	env := config.NewResolver(config.MapSource{
		"GOOGLE_CLOUD_FEDERATION_KEY": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	return &googlegrowth.Client{Kind: "x", Name: "X", Company: func() *config.Company { return company },
		Env: func() *config.Resolver { return env }, HTTP: &http.Client{Transport: rt}}
}

// AN ANSWER PAST WHAT ONE CALL READS SAYS TO NARROW IT, and what the call did
// is recorded as not known.
//
// Mutation: hand the bound's own error on, and an agent asks for the same again.
func TestAnAnswerTooLargeSaysToNarrowTheCall(t *testing.T) {
	t.Parallel()
	c := clientOn(t, roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"rows":"` + strings.Repeat("x", 10<<20) + `"}`))}, nil
	}))
	req, err := googlegrowth.NewRequest(growth.Operation{ID: "x.items.get", Method: "GET", Class: growth.ClassRead,
		Path: "https://x.googleapis.com/v1/items/{itemsId}"}, map[string]string{"itemsId": "1"}, nil, nil, googlegrowth.IDParam)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.SendAndRead(t.Context(), "seat-a", req, nil)
	ce, called := errors.AsType[*googlegrowth.CallError](err)
	r, refused := errors.AsType[*growth.Refusal](err)
	if !called || ce.Failure != growth.FailureUnknownOutcome || !refused || !strings.Contains(r.Said, "narrow it") {
		t.Errorf("an answer past the bound = %v, want a refusal saying to narrow it", err)
	}
}

// A PRODUCT'S OWN RULE NEVER ADMITS A DOT SEGMENT: a URL-shaped value is
// escaped into one path segment, and a value made only of dots, which would
// address the resource above, is refused whatever the rule says.
func TestAProductsParameterRuleNeverAdmitsADotSegment(t *testing.T) {
	t.Parallel()
	site := growth.Operation{ID: "x.sites.get", Method: "GET", Path: "https://x.googleapis.com/webmasters/v3/sites/{siteUrl}"}
	anyValue := func(string, string) bool { return true }
	req, err := googlegrowth.NewRequest(site, map[string]string{"siteUrl": "https://www.example.com/"}, nil, nil, anyValue)
	if err != nil || !strings.HasSuffix(req.Address, "/sites/https:%2F%2Fwww.example.com%2F") ||
		req.Target() != "sites/https://www.example.com/" {
		t.Fatalf("a site's request is %q, target %q, %v", req.Address, req.Target(), err)
	}
	for _, v := range []string{".", "..", "..."} {
		if _, err := googlegrowth.NewRequest(site, map[string]string{"siteUrl": v}, nil, nil, anyValue); err == nil {
			t.Errorf("%q was accepted as a path parameter", v)
		}
	}
}

// THE SIGN-IN CLIENT'S PROJECT IS ASKED BESIDE ITS ID, optional, held to a
// project ID's shape. Mutation: drop it, or write it beside the wrong client.
func TestTheSignInClientsProjectIsAskedBesideItsID(t *testing.T) {
	t.Parallel()
	gc := &config.GoogleCloud{SignInClient: &config.GoogleOAuthClient{Project: "acme-signin"}}
	for _, r := range googlegrowth.SignInClient(gc, func(string) (string, bool) { return "", false }) {
		if r.Field != "sign_in_client_project" {
			continue
		}
		if r.Required || r.Group != setup.GroupSignIn || r.Shape != setup.ShapeGoogleProject || !r.Present ||
			r.ConfigPath != "integrations.google_cloud.sign_in_client.project" {
			t.Errorf("sign_in_client_project = %+v", r)
		}
		return
	}
	t.Fatal("the sign-in client asks for no project")
}
