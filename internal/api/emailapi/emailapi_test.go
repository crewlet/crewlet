package emailapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// began is the instant every stop here is stamped with.
var began = time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)

// person is somebody signed in who proved it within the step-up window, holding grants.
func person(login string, grants ...iam.Grant) iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: login, Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: grants, ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour)}
}

func admin() iam.Principal { return person("jane.founder", iam.GrantAdmin) }

// audits keeps every record published.
type audits struct {
	mu   sync.Mutex
	rows []types.OperatorActed
}

func (a *audits) Publish(_ context.Context, _ string, ev *events.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if row, ok := ev.Data.(*types.OperatorActed); ok {
		a.rows = append(a.rows, *row)
	}
	return nil
}

// last is the newest record, of rows records in all.
func (a *audits) last(t *testing.T, rows int) types.OperatorActed {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.rows) != rows {
		t.Fatalf("%d calls left %d audit records, want one each", rows, len(a.rows))
	}
	return a.rows[rows-1]
}

// surface serves the routes over store, auditing into audit.
func surface(t *testing.T, store emailapi.Store, audit *audits) http.Handler {
	t.Helper()
	svc, err := emailapi.New(emailapi.Options{Store: store, Audit: audit, Clock: fleettime.New(nil, nil),
		Now: func() time.Time { return began }})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := svc.Routes(mux); err != nil {
		t.Fatal(err)
	}
	return mux
}

// answered is what a call was answered.
type answered struct {
	status int
	body   map[string]any
	etag   string
}

// call makes one request as as.
func call(t *testing.T, h http.Handler, as iam.Principal, method, body, ifMatch string) answered {
	t.Helper()
	req := httptest.NewRequestWithContext(iam.WithPrincipal(t.Context(), as), method, "/email/stop", strings.NewReader(body))
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	out := answered{status: w.Code, etag: w.Header().Get("ETag")}
	if err := json.Unmarshal(w.Body.Bytes(), &out.body); err != nil {
		t.Fatalf("%s answered %d with %q", method, w.Code, w.Body.String())
	}
	return out
}

const complained = `{"reason": " a customer complained "}`

// AN ADMINISTRATOR STOPS EMAIL WITH A REASON, AND THE FIRST STOP STANDS: who, why and when are
// on the record every node watches, a second stop changes nothing and is told of the first,
// and each call is audited as its caller's, without the reason.
//
// Mutation: write a second stop over the first, or stamp the stop with the caller of the
// answer instead of the one who stopped.
func TestAStopStandsWithItsReasonAndASecondChangesNothing(t *testing.T) {
	t.Parallel()
	store, audit := coordmemory.NewFleet(), &audits{}
	h := surface(t, store, audit)
	got := call(t, h, admin(), http.MethodPut, complained, "")
	stop, found, err := store.EmailStop(t.Context())
	if err != nil || !found || stop.By != "jane.founder" || stop.ByKind != iam.ActorOperator ||
		stop.Reason != "a customer complained" || !stop.At.Equal(began) {
		t.Fatalf("the stop on record is %+v (%t, %v)", stop, found, err)
	}
	said, _ := got.body["stop"].(map[string]any)
	if got.status != http.StatusOK || got.body["already"] != false || said["by"] != "jane.founder" ||
		said["reason"] != "a customer complained" || said["version"] != float64(stop.Version) || got.etag == "" {
		t.Errorf("the stop was answered %+v", got)
	}
	rec := audit.last(t, 1)
	if rec.Tool != emailapi.AuditStop || rec.Outcome != types.AuditApplied || rec.OperatorID != "jane.founder" ||
		rec.Transport != types.TransportWork {
		t.Errorf("the stop was audited as %+v", rec)
	}

	again := call(t, h, person("omar.ali", iam.GrantAdmin), http.MethodPut, `{"reason": "the bill"}`, "")
	said, _ = again.body["stop"].(map[string]any)
	if again.status != http.StatusOK || again.body["already"] != true || said["by"] != "jane.founder" || again.etag != got.etag {
		t.Errorf("a second stop was answered %+v, want jane's as it stands", again)
	}
	if now, _, _ := store.EmailStop(t.Context()); now != stop {
		t.Errorf("a second stop left %+v, want the first as it was", now)
	}
	if rec := audit.last(t, 2); rec.OperatorID != "omar.ali" || rec.Outcome != types.AuditApplied {
		t.Errorf("the second stop was audited as %+v", rec)
	}
}

// A STOP SAYS WHY: a body without a reason, with one past its bound or with anything else is
// refused, and email goes on.
//
// Mutation: stop email without a reason.
func TestAStopWithoutAReasonIsRefused(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"no body": "", "no reason": "{}", "an empty one": `{"reason": ""}`, "a blank one": `{"reason": " \n"}`,
		"another field": `{"reason": "x", "until": "tomorrow"}`, "two bodies": `{"reason": "x"} {"reason": "y"}`,
		"a word": `"stop"`, "one too long": `{"reason": "` + strings.Repeat("é", coord.MaxEmailStopReasonRunes+1) + `"}`,
	} {
		store, audit := coordmemory.NewFleet(), &audits{}
		got := call(t, surface(t, store, audit), admin(), http.MethodPut, body, "")
		if got.status != http.StatusBadRequest || got.body["error"] != "invalid_body" {
			t.Errorf("%s was answered %+v, want it refused", name, got)
		}
		if _, found, _ := store.EmailStop(t.Context()); found {
			t.Errorf("%s stopped email", name)
		}
		if rec := audit.last(t, 1); rec.Outcome != types.AuditRefused || rec.Refusal != "invalid_body" {
			t.Errorf("%s was audited as %+v", name, rec)
		}
	}
	long := `{"reason": "` + strings.Repeat("é", coord.MaxEmailStopReasonRunes) + `"}`
	if got := call(t, surface(t, coordmemory.NewFleet(), &audits{}), admin(), http.MethodPut, long, ""); got.status != http.StatusOK {
		t.Errorf("the longest reason there may be was answered %+v", got)
	}
}

// A LIFT NAMES THE STOP IT LIFTS, and lifts no other: without a version, with one that is
// none and with an earlier stop's it lifts nothing, the last told which stop stands. The
// stop that was read is lifted, and answered as it was.
//
// Mutation: lift whichever stop stands, or take a missing If-Match for it.
func TestALiftNamesTheStopItLifts(t *testing.T) {
	t.Parallel()
	store, audit := coordmemory.NewFleet(), &audits{}
	h := surface(t, store, audit)
	if got := call(t, h, admin(), http.MethodDelete, "", `"1"`); got.status != http.StatusNotFound {
		t.Errorf("lifting where none stands was answered %+v, want 404", got)
	}
	first := call(t, h, admin(), http.MethodPut, complained, "")
	lift := func(ifMatch string) answered { return call(t, h, admin(), http.MethodDelete, "", ifMatch) }
	if got := lift(first.etag); got.status != http.StatusOK {
		t.Fatalf("lifting the stop that was read was answered %+v", got)
	} else if lifted, _ := got.body["lifted"].(map[string]any); lifted["reason"] != "a customer complained" {
		t.Errorf("the lift answered %+v, want the stop as it was", got)
	}
	if rec := audit.last(t, 3); rec.Tool != emailapi.AuditResume || rec.Outcome != types.AuditApplied {
		t.Errorf("the lift was audited as %+v", rec)
	}
	second := call(t, h, person("omar.ali", iam.GrantAdmin), http.MethodPut, `{"reason": "the bill"}`, "")
	for ifMatch, want := range map[string]struct {
		status int
		code   string
	}{
		"": {http.StatusPreconditionRequired, "bad_if_match"}, "*": {http.StatusPreconditionRequired, "bad_if_match"},
		`"0"`: {http.StatusPreconditionRequired, "bad_if_match"}, first.etag: {http.StatusPreconditionFailed, "version_moved"},
	} {
		got := lift(ifMatch)
		if got.status != want.status || got.body["error"] != want.code {
			t.Errorf("lifting at %q was answered %+v, want %d %s", ifMatch, got, want.status, want.code)
		}
		if stands, _ := got.body["stop"].(map[string]any); want.code == "version_moved" && stands["by"] != "omar.ali" {
			t.Errorf("a lift of an earlier stop was answered %+v, want the one that stands", got)
		}
		if _, found, _ := store.EmailStop(t.Context()); !found {
			t.Fatalf("lifting at %q lifted omar's stop", ifMatch)
		}
	}
	if got := lift(second.etag); got.status != http.StatusOK {
		t.Errorf("lifting omar's stop as it stands was answered %+v", got)
	}
}

// ONLY AN ADMINISTRATOR STOPS EMAIL OR LIFTS THE STOP, as only one changes the settings: at a
// proof of their own that is fresh, or through a machine token of theirs. A member, an agent
// whatever it holds, and Ask Crewlet with a request its person approved are refused, and
// each refusal is audited.
//
// Mutation: mount either route on a verb a member or the assistant takes.
func TestOnlyAnAdministratorStopsEmailOrLiftsTheStop(t *testing.T) {
	t.Parallel()
	stale := admin()
	stale.ReauthAt = fleettime.Lapse{}
	assistant := admin()
	assistant.Via, assistant.AssistScope = iam.AssistName(uuid.Must(uuid.NewV7())), iam.AssistScopeExec
	token := admin()
	token.Via = iam.MachineTokenPrefix + uuid.NewString()
	agent := person("maya", iam.AllGrants...)
	agent.Kind, agent.Seat = iam.KindSeat, "maya"
	for name, tc := range map[string]struct {
		as     iam.Principal
		status int
		reason string
	}{
		"an administrator":                     {admin(), http.StatusOK, ""},
		"their machine token":                  {token, http.StatusOK, ""},
		"an administrator with an old proof":   {stale, http.StatusForbidden, "step_up"},
		"a member":                             {person("lee", iam.Apps...), http.StatusForbidden, "no_grant"},
		"an agent holding every permission":    {agent, http.StatusForbidden, "seat_refused"},
		"Ask Crewlet with an approved request": {assistant, http.StatusForbidden, "assist_refused"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, method := range []string{http.MethodPut, http.MethodDelete} {
				store, audit := coordmemory.NewFleet(), &audits{}
				h := surface(t, store, audit)
				body, ifMatch, calls := complained, "", 1
				if method == http.MethodDelete {
					body, ifMatch, calls = "", call(t, h, admin(), http.MethodPut, complained, "").etag, 2
				}
				got := call(t, h, tc.as, method, body, ifMatch)
				if got.status != tc.status || tc.reason != "" && got.body["reason"] != tc.reason && got.body["error"] != tc.reason+"_required" {
					t.Errorf("%s was answered %+v, want %d %s", method, got, tc.status, tc.reason)
				}
				want := types.AuditApplied
				if tc.status != http.StatusOK {
					want = types.AuditRefused
				}
				if rec := audit.last(t, calls); rec.Outcome != want {
					t.Errorf("%s was audited as %+v, want %s", method, rec, want)
				}
				if _, found, _ := store.EmailStop(t.Context()); found != ((method == http.MethodPut) == (tc.status == http.StatusOK)) {
					t.Errorf("after %s a stop stands: %t", method, found)
				}
			}
		})
	}
}

// lost is a store whose writes land and are not answered, or that answers nothing.
type lost struct {
	*coordmemory.Fleet
	reads bool
}

var errAway = errors.New("the store is away")

func (s lost) EmailStop(ctx context.Context) (coord.EmailStop, bool, error) {
	if s.reads {
		return coord.EmailStop{}, false, errAway
	}
	return s.Fleet.EmailStop(ctx)
}

func (s lost) CreateEmailStop(ctx context.Context, stop coord.EmailStop) (coord.EmailStop, bool, error) {
	_, _, _ = s.Fleet.CreateEmailStop(ctx, stop)
	return coord.EmailStop{}, false, errAway
}

func (s lost) DeleteEmailStop(ctx context.Context, version uint64) (bool, error) {
	_, _ = s.Fleet.DeleteEmailStop(ctx, version)
	return false, errAway
}

// A STORE THAT DOESN'T ANSWER IS SAID SO, never taken for a stop or for none: a write that was
// sent is audited as one that may have landed, and a node without a store sends elsewhere.
//
// Mutation: answer a stop the store never acknowledged as done, or audit it as failed.
func TestAStoreThatDoesNotAnswerIsNoStopAndNoLift(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		store   emailapi.Store
		method  string
		outcome types.AuditOutcome
	}{
		"a stop whose answer is lost": {lost{Fleet: coordmemory.NewFleet()}, http.MethodPut, types.AuditUnknown},
		"a lift that reads nothing":   {lost{Fleet: coordmemory.NewFleet(), reads: true}, http.MethodDelete, types.AuditFailed},
		"a stop without a store":      {nil, http.MethodPut, types.AuditFailed},
		"a lift without a store":      {nil, http.MethodDelete, types.AuditFailed},
	} {
		audit := &audits{}
		got := call(t, surface(t, tc.store, audit), admin(), tc.method, complained, `"1"`)
		if got.status != http.StatusServiceUnavailable || got.body["detail"] == "" {
			t.Errorf("%s was answered %+v, want 503 with what it means", name, got)
		}
		if rec := audit.last(t, 1); rec.Outcome != tc.outcome {
			t.Errorf("%s was audited as %+v, want %s", name, rec, tc.outcome)
		}
	}
	held := coordmemory.NewFleet()
	audit := &audits{}
	stop := call(t, surface(t, held, &audits{}), admin(), http.MethodPut, complained, "")
	if got := call(t, surface(t, lost{Fleet: held}, audit), admin(), http.MethodDelete, "", stop.etag); got.status != http.StatusServiceUnavailable {
		t.Errorf("a lift whose answer is lost was answered %+v", got)
	}
	if rec := audit.last(t, 1); rec.Outcome != types.AuditUnknown {
		t.Errorf("a lift whose answer is lost was audited as %+v, want unknown", rec)
	}
}
