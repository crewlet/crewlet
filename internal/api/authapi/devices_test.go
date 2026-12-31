package authapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/pushdevice"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/webpush"
	"github.com/crewlet/crewlet/internal/webpush/webpushtest"
)

// noDevices is a surface nobody is told on a device through, answering every
// call with err: what a case that is not about them holds, and what each
// refusal is read off.
type noDevices struct{ err error }

func (noDevices) Available() bool                             { return true }
func (d noDevices) ServerKey(context.Context) (string, error) { return "", d.err }
func (d noDevices) List(context.Context, uuid.UUID) ([]pushdevice.Device, error) {
	return nil, d.err
}

func (d noDevices) TurnOn(context.Context, pushdevice.Caller, pushdevice.Stated) (pushdevice.Kept, error) {
	return pushdevice.Kept{Off: pushdevice.OffEnded}, d.err
}

func (d noDevices) Keep(context.Context, pushdevice.Caller, pushdevice.Stated) (pushdevice.Kept, error) {
	return pushdevice.Kept{Off: pushdevice.OffEnded}, d.err
}

func (d noDevices) Remove(context.Context, uuid.UUID, string) (bool, error) { return false, d.err }

// deviceRig is the step-up rig, its one person's devices real over the memory
// fleet, and a push service that takes every message.
type deviceRig struct {
	*stepUpRig
	fleet   *memory.Fleet
	service *webpushtest.Service
	mux     *http.ServeMux
}

func newDeviceRig(t *testing.T, row session.Row) *deviceRig {
	t.Helper()
	return newDeviceRigOver(t, row, nil)
}

// newDeviceRigOver is [newDeviceRig] whose devices are judged on own, this node's own
// rows, where its callers are on another's; nil for one and the same.
func newDeviceRigOver(t *testing.T, row session.Row, own session.Directory) *deviceRig {
	t.Helper()
	r := &deviceRig{fleet: memory.NewFleet(), service: &webpushtest.Service{Status: http.StatusCreated},
		mux: http.NewServeMux()}
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1",
		Keys: map[string][]byte{"k1": []byte(strings.Repeat("k", 32))}})
	if err != nil {
		t.Fatal(err)
	}
	r.stepUpRig = newStepUpRigWith(t, row, func(o *authapi.Options) {
		judged := own
		if judged == nil {
			judged = o.Sessions
		} else {
			o.Directory = answeredElsewhere{estate: o.Directory.(*estate), t: t}
			o.OutOfService = func(context.Context) bool { return true }
		}
		devices, err := pushdevice.New(pushdevice.Options{Records: r.fleet, Identity: judged, Cipher: cipher,
			KeyCounts: fixtureSigner(t).KeyCounts,
			Secret:    func(context.Context) (string, error) { return strings.Repeat("a-company-secret", 4), nil },
			External:  o.Bootstrap.API.ExternalBase(), Client: httpxtest.InProcess(t, r.service)})
		if err != nil {
			t.Fatal(err)
		}
		o.Devices = devices
	}, false)
	r.svc.Routes(r.mux)
	return r
}

// A BROWSER IS TURNED ON AND LISTED ON A NODE WHOSE IDENTITY COPY IS OUT OF SERVICE:
// its caller is known by another node's rows, and a device this node's own can't judge
// is on the list. Mutation: leave off the list what the own rows can't say stands.
func TestABrowserIsTurnedOnWhereTheIdentityCopyIsOut(t *testing.T) {
	t.Parallel()
	r := newDeviceRigOver(t, session.RowValid, rows{session.Identity{Generation: 2}})
	b := webpushtest.NewBrowser(t, "https://push.example.net/one")
	if code, on := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, true), fresh, ""); code != http.StatusOK ||
		on["on"] != true {
		t.Fatalf("turning it on answered %d %v", code, on)
	}
	code, held := r.ask(t, http.MethodGet, "/auth/push", nil, fresh, "")
	if devices, _ := held["devices"].([]any); code != http.StatusOK || len(devices) != 1 {
		t.Errorf("the devices answered %d %v, want the one", code, held)
	}
}

// ask makes one request of the person's, on a proof taken at proved, through
// their session or, where it is named, a machine token of theirs.
func (r *deviceRig) ask(t *testing.T, method, path string, body any, proved time.Time, token string) (int,
	map[string]any) {

	t.Helper()
	via := token
	if via == "" {
		via = iam.SessionName(r.lineage.String())
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	req.RemoteAddr = "203.0.113.9:4711"
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Firefox/162.0")
	req.AddCookie(&http.Cookie{Name: session.HostCookieName, Value: r.cookie})
	req = req.WithContext(iam.WithPrincipal(req.Context(), iam.Principal{
		ID: uuid.MustParse(r.estate.person.ID), Login: "jane.doe", Kind: iam.KindPerson, Stage: iam.StageActive,
		Via: via, ReauthAt: fleettime.New(func() time.Time { return proved }, nil).LapseIn(time.Hour)}))
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s %s answered %d %q", method, path, rec.Code, rec.Body)
	}
	return rec.Code, answer
}

// statement is what b's page posts, under the key the surface answers.
func (r *deviceRig) statement(t *testing.T, b webpushtest.Browser, pressed bool) map[string]any {
	t.Helper()
	code, held := r.ask(t, http.MethodGet, "/auth/push", nil, clock, "")
	if code != http.StatusOK || held["available"] != true {
		t.Fatalf("the devices answered %d %v", code, held)
	}
	return map[string]any{"endpoint": b.Endpoint, "p256dh": b.P256dh, "auth": b.Auth,
		"server_key": held["server_key"], "groups": []string{"needs_you"}, "turned_on": pressed}
}

func (r *deviceRig) announced(t *testing.T) []string {
	t.Helper()
	var out []string
	emitted, _ := r.audit.snapshot()
	for _, e := range emitted {
		switch e := e.(type) {
		case types.IAMDeviceAdded:
			if e.Person != r.estate.person.ID || e.Lineage != r.lineage.String() || e.Remote != "203.0.113.9" {
				t.Errorf("announced %+v, want the person, their session and where from", e)
			}
			out = append(out, "added "+e.Device)
		case types.IAMDeviceRemoved:
			out = append(out, "removed "+e.Device+" by "+e.By+" "+e.OperatorID)
		}
	}
	return out
}

var (
	fresh  = clock.Add(-time.Minute)
	lapsed = clock.Add(-2 * time.Hour)
)

// A DEVICE IS FILED UNDER THE COMPANY'S NUMBER, WHATEVER ITS COOKIE STATES. It outlasts the session, so under a
// number that somebody forged with a leaked key it would go on being told after everybody was signed out.
//
// Mutation: file it under the cookie's.
func TestADeviceIsFiledUnderTheCompanysNumber(t *testing.T) {
	t.Parallel()
	r := newDeviceRig(t, session.RowValid)
	forged, err := fixtureSigner(t).Mint(session.Mint{Lineage: r.lineage, Person: r.estate.person.ID, StartPosition: 1, Epoch: 3,
		Generation: 1000, SignedInAt: fleettime.StoredStarted(clock), AbsoluteExpiresAt: fleettime.StoredDeadline(r.absolute)})
	if err != nil {
		t.Fatal(err)
	}
	r.cookie = forged
	b := webpushtest.NewBrowser(t, "https://push.example.net/one")
	code, on := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, true), fresh, "")
	if code != http.StatusOK || on["on"] != true {
		t.Fatalf("the premise: turning it on answered %d %v", code, on)
	}
	rec, found, err := r.fleet.PushDevice(t.Context(), fmt.Sprint(on["id"]))
	if err != nil || !found || rec.Session.Generation != 2 {
		t.Errorf("the device is filed under the number %d (%t, %v), want 2, which the company is at", rec.Session.Generation, found, err)
	}
}

// A PERSON TURNS NOTIFICATIONS ON IN THEIR BROWSER, SEES IT AMONG THEIR DEVICES
// AND REMOVES IT, each said once in the trail. The device is filed under the
// session the cookie names, which is what ends it, and restating it at a load
// on a lapsed proof confirms it and announces nothing.
//
// Mutation: file it under anything but the presented bearer, or announce a
// confirmation.
func TestAPersonTurnsNotificationsOnListsTheirBrowserAndRemovesIt(t *testing.T) {
	t.Parallel()
	r := newDeviceRig(t, session.RowValid)
	b := webpushtest.NewBrowser(t, "https://push.example.net/one")
	code, on := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, true), fresh, "")
	if code != http.StatusOK || on["on"] != true || on["reached"] != true {
		t.Fatalf("turning it on answered %d %v", code, on)
	}
	id := fmt.Sprint(on["id"])
	rec, found, err := r.fleet.PushDevice(t.Context(), id)
	want := coord.PushSession{Lineage: r.lineage.String(), Epoch: 3, Generation: 2, Start: 1, KeyTag: strings.Split(r.cookie, ".")[1]}
	if err != nil || !found || rec.Person != r.estate.person.ID || rec.Session != want {
		t.Errorf("the device is filed as %+v (%v), want the session %+v", rec, err, want)
	}

	code, kept := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, false), lapsed, "")
	if code != http.StatusOK || kept["on"] != true || kept["id"] != id || kept["reached"] != false {
		t.Errorf("restating it on a lapsed proof answered %d %v", code, kept)
	}
	code, held := r.ask(t, http.MethodGet, "/auth/push", nil, lapsed, "")
	devices, _ := held["devices"].([]any)
	if code != http.StatusOK || len(devices) != 1 {
		t.Fatalf("the devices answered %d %v, want the one", code, held)
	}
	d, _ := devices[0].(map[string]any)
	if d["id"] != id || d["service"] != "https://push.example.net" || !strings.Contains(fmt.Sprint(d["user_agent"]),
		"Firefox") || fmt.Sprint(d["groups"]) != "[needs_you]" || d["added_at"] == nil || d["seen_at"] == nil {
		t.Errorf("the device is shown as %v", d)
	}

	for range 2 {
		if code, gone := r.ask(t, http.MethodDelete, "/auth/push/"+id, nil, lapsed, ""); code != http.StatusOK ||
			gone["status"] != "removed" {
			t.Errorf("removing it answered %d %v", code, gone)
		}
	}
	code, off := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, false), fresh, "")
	if code != http.StatusOK || off["on"] != false || off["off"] != "removed" {
		t.Errorf("restating it once removed answered %d %v", code, off)
	}
	by := "jane.doe " + iam.SessionName(r.lineage.String())
	if got := strings.Join(r.announced(t), "; "); got != "added "+id+"; removed "+id+" by "+by {
		t.Errorf("announced %q, want it added once and removed once, by %s", got, by)
	}
}

// ADDING A DEVICE ASKS A PROOF, RESTATING ONE ASKS NONE AND ADDS NONE. A page
// that loads has nobody to ask, so it is answered that notifications are off,
// never a refusal its screen would have to confirm away.
//
// Mutation: take the restating's word for the proof, and a week-old cookie adds a
// browser that outlives it.
func TestTurningNotificationsOnAsksAProofAndRestatingThemAddsNothing(t *testing.T) {
	t.Parallel()
	r := newDeviceRig(t, session.RowValid)
	b := webpushtest.NewBrowser(t, "https://push.example.net/one")
	code, refused := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, true), lapsed, "")
	if code != http.StatusForbidden || refused["error"] != "step_up_required" ||
		refused["window"] != string(iam.RecencyStepUp) {
		t.Errorf("turning it on, on a lapsed proof, answered %d %v; want a step-up asked", code, refused)
	}
	code, off := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, false), lapsed, "")
	if code != http.StatusOK || off["on"] != false || off["off"] != "ended" {
		t.Errorf("restating it on a lapsed proof answered %d %v; want it off", code, off)
	}
	if all, err := r.fleet.ListPushDevices(t.Context()); err != nil || len(all) != 0 || len(r.service.Took()) != 0 {
		t.Errorf("a lapsed proof left %+v (%v)", all, err)
	}
	if code, on := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, false), fresh, ""); code !=
		http.StatusOK || on["on"] != true {
		t.Errorf("restating it on a fresh proof answered %d %v, so the refusals above say nothing", code, on)
	}
}

// A MACHINE TOKEN ADDS NO BROWSER, pressed or restated: nobody is at one. It
// lists its owner's and removes one, as it ends its owner's sessions, and the
// trail names the token.
func TestAMachineTokenAddsNoBrowserAndMayRemoveOne(t *testing.T) {
	t.Parallel()
	r := newDeviceRig(t, session.RowValid)
	token := iam.MachineTokenName(uuid.Must(uuid.NewV7()).String())
	b := webpushtest.NewBrowser(t, "https://push.example.net/one")
	for _, pressed := range []bool{true, false} {
		code, refused := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, pressed), fresh, token)
		if code != http.StatusForbidden || refused["error"] != "token_refused" {
			t.Errorf("pressed %v: a token answered %d %v, want it refused as a token", pressed, code, refused)
		}
	}
	_, on := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, true), fresh, "")
	id := fmt.Sprint(on["id"])
	if code, held := r.ask(t, http.MethodGet, "/auth/push", nil, fresh, token); code != http.StatusOK ||
		len(held["devices"].([]any)) != 1 {
		t.Errorf("a token's listing answered %d %v", code, held)
	}
	if code, gone := r.ask(t, http.MethodDelete, "/auth/push/"+id, nil, fresh, token); code != http.StatusOK {
		t.Errorf("a token's removal answered %d %v", code, gone)
	}
	if got := r.announced(t); len(got) != 2 || got[1] != "removed "+id+" by jane.doe "+token {
		t.Errorf("announced %q, want the token named", got)
	}
}

// NOTHING IS TURNED ON THROUGH A SESSION THAT IS OVER.
func TestABrowserWhoseSessionIsOverIsNotTurnedOn(t *testing.T) {
	t.Parallel()
	r := newDeviceRig(t, session.RowEnded)
	b := webpushtest.NewBrowser(t, "https://push.example.net/one")
	code, refused := r.ask(t, http.MethodPost, "/auth/push", r.statement(t, b, true), fresh, "")
	if all, err := r.fleet.ListPushDevices(t.Context()); code != http.StatusUnauthorized || err != nil || len(all) != 0 {
		t.Errorf("an ended session answered %d %v and left %+v (%v)", code, refused, all, err)
	}
}

// ONLY A PERSON IS TOLD ANYTHING ON A DEVICE: a Tier A token's session is
// refused, saying why.
func TestOnlyAPersonIsToldOnADevice(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	surface(t).Routes(mux)
	for _, ask := range [][2]string{{http.MethodGet, "/auth/push"}, {http.MethodPost, "/auth/push"},
		{http.MethodDelete, "/auth/push/" + strings.Repeat("ab", 32)}} {
		req := httptest.NewRequest(ask[0], ask[1], strings.NewReader("{}"))
		req = req.WithContext(iam.WithPrincipal(req.Context(), iam.Principal{ID: uuid.Must(uuid.NewV7()),
			Login: "token:ops", Kind: iam.KindMachine, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin},
			ReauthAt: fleettime.New(func() time.Time { return clock }, nil).LapseIn(time.Minute)}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusForbidden || body["error"] != "forbidden" || body["detail"] == nil {
			t.Errorf("%s %s by a token answered %d %v, want 403 saying why", ask[0], ask[1], rec.Code, body)
		}
	}
}

// A CALLER THIS NODE CANNOT NAME IS TOLD SO, and one who is nobody is asked to
// sign in: only the first is worth asking again.
func TestACallerThisNodeCannotNameIsToldNothingOfDevices(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	surface(t).Routes(mux)
	for _, c := range []struct {
		who    func(context.Context) context.Context
		status int
		code   string
	}{
		{func(ctx context.Context) context.Context { return iam.WithUnresolved(ctx, errors.New("no estate")) },
			http.StatusServiceUnavailable, "identity_unavailable"},
		{iam.WithAnonymous, http.StatusUnauthorized, "invalid_token"},
	} {
		for _, ask := range [][2]string{{http.MethodGet, "/auth/push"}, {http.MethodPost, "/auth/push"},
			{http.MethodDelete, "/auth/push/" + strings.Repeat("ab", 32)}} {
			req := httptest.NewRequest(ask[0], ask[1], strings.NewReader("{}"))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req.WithContext(c.who(req.Context())))
			var body map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != c.status || body["error"] != c.code {
				t.Errorf("%s %s answered %d %v, want %d %s", ask[0], ask[1], rec.Code, body, c.status, c.code)
			}
		}
	}
}

// EACH REASON A DEVICE IS NOT TURNED ON HAS ITS OWN ANSWER: a node with no
// address of its own, a person at the bound and a browser stating nonsense are
// not a store that did not answer, which alone is worth asking again.
func TestEachReasonADeviceIsNotTurnedOnHasItsOwnAnswer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err    error
		status int
		code   string
		again  bool
	}{
		{pushdevice.ErrUnavailable, http.StatusConflict, "no_external_url", false},
		{pushdevice.ErrTooMany, http.StatusConflict, "too_many_devices", false},
		{pushdevice.ErrInvalid, http.StatusBadRequest, "invalid_body", false},
		{webpush.ErrInvalidSubscription, http.StatusBadRequest, "invalid_body", false},
		{coord.ErrUnavailable, http.StatusServiceUnavailable, "unavailable", true},
		{errors.New("a keyring that cannot seal"), http.StatusInternalServerError, "internal_error", false},
	} {
		mux := http.NewServeMux()
		r := newStepUpRigWith(t, session.RowValid, func(o *authapi.Options) {
			o.Devices = noDevices{fmt.Errorf("wrapped: %w", c.err)}
		}, false)
		r.svc.Routes(mux)
		for _, ask := range [][2]string{{http.MethodGet, "/auth/push"}, {http.MethodPost, "/auth/push"},
			{http.MethodDelete, "/auth/push/one"}} {
			req := httptest.NewRequest(ask[0], ask[1], strings.NewReader(`{"turned_on":true}`))
			req.AddCookie(&http.Cookie{Name: session.HostCookieName, Value: r.cookie})
			req = req.WithContext(iam.WithPrincipal(req.Context(), iam.Principal{
				ID: uuid.MustParse(r.estate.person.ID), Login: "jane.doe", Kind: iam.KindPerson, Stage: iam.StageActive,
				ReauthAt: fleettime.New(func() time.Time { return fresh }, nil).LapseIn(time.Hour)}))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			var body map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != c.status || body["error"] != c.code || (rec.Header().Get("Retry-After") != "") != c.again {
				t.Errorf("%s with %v answered %d %v, Retry-After %q; want %d %s", ask[0], c.err, rec.Code, body,
					rec.Header().Get("Retry-After"), c.status, c.code)
			}
		}
	}
}
