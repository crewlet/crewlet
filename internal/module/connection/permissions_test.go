package connection_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// hub is the hub's vendor and its program: each agent's app, and what an owner there let
// an app have at most.
type hub struct {
	*works
	allows map[string]module.PermissionLevel // the ceiling
	apps   map[string]ask.Access
}

func newHub(t *testing.T) *hub {
	h := &hub{works: newWorks(t), apps: map[string]ask.Access{}, allows: map[string]module.PermissionLevel{
		"contents": module.PermissionRead, "issues": module.PermissionWrite, "workflows": module.PermissionWrite}}
	h.definition = moduletest.Hub
	h.program = asktest.Program{
		"options": func(context.Context, asktest.Question) (any, error) { return h.options, nil }, "accounts": h.accounts, "change": h.change,
	}
	h.options = ask.OptionsAnswer{Scope: &ask.ScopeOffer{Entries: []ask.Entry{{Value: "acme/web"}}}}
	return h
}

// accounts says of an app the lower of what is wanted and what it may have.
func (h *hub) accounts(_ context.Context, q asktest.Question) (any, error) {
	var asked ask.AccountsQuestion
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	out := map[string]*ask.Seen{}
	for _, m := range asked.Agents {
		seen := &ask.Seen{}
		if app, made := h.apps[m.Handle]; made {
			*seen = ask.Seen{There: true, On: true, ID: "app-" + m.Handle, Credential: ask.Good, Ceiling: maps.Clone(h.allows)}
			seen.Ceiling["pages"] = module.PermissionWrite // one of the vendor's that the file has not
			seen.Scope, seen.Permissions = app.Scope, map[string]module.PermissionLevel{}
			for key, level := range app.Permissions {
				if level.Rank() > h.allows[key].Rank() {
					level = h.allows[key]
				}
				seen.Permissions[key] = level
			}
		}
		out[m.Handle] = seen
	}
	return ask.AccountsAnswer{Agents: out}, nil
}

func (h *hub) change(_ context.Context, q asktest.Question) (any, error) {
	var asked ask.ChangeQuestion
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	me := asked.Agent
	h.changes = append(h.changes, me.Handle+" "+asked.Change)
	h.apps[me.Handle] = me.Access
	for key, level := range me.Permissions {
		if level.Rank() > h.allows[key].Rank() {
			return ask.ChangeAnswer{Waits: &ask.Waits{For: "Let the app have " + key, URL: "https://hub.example.com/apps"}}, nil
		}
	}
	return ask.ChangeAnswer{}, nil
}

// has records that the agent's account is the app of that id, with a key.
func (h *hub) has(handle, id string) {
	h.t.Helper()
	if err := h.ledger.Put(h.t.Context(), seataccess.Record{Kind: "desk", Handle: handle, Account: &seataccess.Account{ID: id},
		Credential: &seataccess.Credential{Variable: hubKey, MintedAt: time.Now().UTC()}}); err != nil {
		h.t.Fatal(err)
	}
}

const (
	hubKey = "MODULE_DESK__KEY__ADA"
	hubAda = "Ada, integrations: {desk: {enabled: true, permissions: {contents: read, issues: write}, scope: [acme/web]}}"
)

// AN APP HOLDS THE PERMISSIONS THE DOCUMENT NAMES, a person reads which ones change, and
// one the vendor's side does not have waits for its owner there.
func TestAProgramGivesPermissionsOneByOne(t *testing.T) {
	t.Parallel()
	h := newHub(t)
	h.apps["ada"] = ask.Access{Scope: []string{"acme/web"}}
	if err := h.sealed.Record(t.Context(), hubKey, "app-key"); err != nil {
		t.Fatal(err)
	}
	h.has("ada", "app-ada")
	h.sync(hubAda)
	h.did("ada", "ok", "ada level")
	want := map[string]module.PermissionLevel{"contents": module.PermissionRead, "issues": module.PermissionWrite}
	if got := h.apps["ada"].Permissions; !reflect.DeepEqual(got, want) {
		t.Errorf("the vendor was asked for %v, want %v", got, want)
	}
	said := func() string {
		rec, _ := h.ledger.Record("desk", "ada")
		if len(rec.Lanes["desk"].Sync.Steps) == 0 {
			return ""
		}
		return rec.Lanes["desk"].Sync.Steps[0].Text
	}
	if got, want := said(), "Change what its account may do to Contents: Read-only and Issues: Read and write at Acme Hub"; got != want {
		t.Errorf("a person reads %q, want %q", got, want)
	}
	h.sync(hubAda)
	h.did("ada", "ok")

	h.sync("Ada, integrations: {desk: {enabled: true, permissions: {contents: write}, scope: [acme/web]}}")
	h.did("ada", "waiting: Let the app have contents", "ada level")
	if got, want := said(), "Change what its account may do to Contents: Read and write and Issues: No access at Acme Hub"; got != want {
		t.Errorf("a person reads %q, want %q", got, want)
	}
	rec, _ := h.ledger.Record("desk", "ada")
	seen := rec.Lanes["desk"].Observed
	if seen.Permissions["contents"] != module.PermissionRead || seen.Ceiling["contents"] != module.PermissionRead || len(seen.Ceiling) != 3 {
		t.Errorf("the ledger has %v of at most %v", seen.Permissions, seen.Ceiling)
	}
}

// ONE THAT CANNOT BE GIVEN YET SAYS WHY, beside the others.
func TestAPermissionTheVendorHasNotIsClosed(t *testing.T) {
	t.Parallel()
	h := newHub(t)
	h.options.Permissions = []ask.PermissionOffer{{Value: "workflows", Closed: &ask.Closed{Why: "Your plan has no workflows", Fix: "Upgrade it"}}}
	in := h.input(h.company(hubAda))
	lane := in.Vendor.Catalog().Lanes[0]
	if lane.Levels || len(lane.Permissions) != 3 || lane.Permissions[2].Key != "workflows" || !lane.Permissions[2].WriteOnly || !lane.Permissions[0].AdministersOnWrite {
		t.Fatalf("the lane offers %+v", lane.Permissions)
	}
	session, err := in.Vendor.Open(t.Context(), in.Open)
	if err != nil {
		t.Fatal(err)
	}
	got, err := seataccess.ReadOptions(t.Context(), in.Vendor, session, in.Open, "desk")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Permissions) != 3 || got.Permissions[0].Unavailable != "" || got.Permissions[2].Unavailable == "" {
		t.Errorf("what can be given is %+v", got.Permissions)
	}
	// ONE THAT ADMINISTERS ASKS WHOEVER GIVES IT to sign in again, and no other does.
	on := func(held map[string]module.PermissionLevel) seataccess.Desired {
		return seataccess.Desired{Enabled: true, Permissions: held}
	}
	for level, want := range map[module.PermissionLevel]bool{module.PermissionRead: false, module.PermissionWrite: true} {
		if raise := seataccess.NeedsStepUp(got, on(nil), on(map[string]module.PermissionLevel{"contents": level, "issues": module.PermissionWrite})); raise != want {
			t.Errorf("giving Contents at %q needs a fresh sign-in: %v, want %v", level, raise, want)
		}
	}
}

// tokens is the hub's vendor as Ada signs in there, for the connection as now has it.
type tokens struct {
	*hub
	now  *connection.Connection
	made []string // the body of each token's request
	by   *call.Caller
}

func tokensOf(h *hub) *tokens {
	h.t.Helper()
	if err := h.sealed.Record(h.t.Context(), hubKey, "app-key"); err != nil {
		h.t.Fatal(err)
	}
	k := &tokens{hub: h}
	k.is(hubAda)
	vendor := httpxtest.InProcess(h.t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tokens" {
			fmt.Fprint(w, `{}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		k.made = append(k.made, string(body))
		fmt.Fprintf(w, `{"token": "tok-%d", "ends": "2099-01-01T00:00:00Z"}`, len(k.made))
	}))
	seen := func(ctx context.Context, agent string) (seataccess.Record, error) {
		rec, _, err := h.ledger.SeatRecord(ctx, "desk", agent)
		return rec, err
	}
	var err error
	if k.by, err = call.New(call.Options{Definition: k.now.Module, Connection: k.now.Name, HTTP: vendor,
		Stored: func(ctx context.Context, agent, place string) (any, bool, error) {
			return k.now.StoredWithin(h.sealed.Held, seen)(ctx, agent, place)
		}}); err != nil {
		h.t.Fatal(err)
	}
	return k
}

// is makes role what the company wants of Ada.
func (k *tokens) is(role string) {
	k.t.Helper()
	var err error
	if k.now, err = connection.Of(k.company(role), "desk"); err != nil {
		k.t.Fatal(err)
	}
}

// uses has Ada read a file, for which a token with this body is asked for, or none where
// the last one still serves.
func (k *tokens) uses(why, want string) {
	k.t.Helper()
	before := len(k.made)
	if err := k.sends(); err != nil {
		k.t.Fatalf("%s: %v", why, err)
	}
	if made := k.made[before:]; want == "" && len(made) != 0 || want != "" && (len(made) != 1 || !sameJSON(k.t, made[0], want)) {
		k.t.Errorf("%s: a token was asked for with %q, want %q", why, made, want)
	}
}

func (k *tokens) sends() error {
	_, err := k.by.Send(k.t.Context(), &k.now.Module.Tools[0].Request, call.For{Agent: "ada", Args: map[string]any{"path": "a"}})
	return err
}

// A TOKEN IS MADE WITH WHAT ITS AGENT WAS GIVEN, and made anew once that changed: the old
// one still does what the agent may do no more.
func TestATokenHasThePermissionsOfItsAgent(t *testing.T) {
	t.Parallel()
	k := tokensOf(newHub(t))
	for _, step := range []struct{ role, want string }{
		{hubAda, `{"permissions": {"metadata": "read", "contents": "read", "issues": "write"}, "repositories": ["web"]}`},
		{hubAda, ""},
		{"Ada, integrations: {desk: {enabled: true, permissions: {issues: write}, scope: [acme/web]}}",
			`{"permissions": {"metadata": "read", "issues": "write"}, "repositories": ["web"]}`},
		{"Ada, integrations: {desk: {enabled: true, permissions: {issues: write}}}", `{"permissions": {"metadata": "read", "issues": "write"}}`},
		{"Ada, integrations: {desk: {enabled: true}}", `{"permissions": {"metadata": "read"}}`},
	} {
		k.is(step.role)
		k.uses(step.role, step.want)
	}
}

// A RAISE THAT WAITS LEAVES AN AGENT WHAT IT HAS: the vendor refuses a token for more than
// the account has, so none is asked for with it until the account was seen to have it.
// What the vendor took away is asked for no more either, and a lowering counts at once.
func TestAWaitingRaiseLeavesAnAgentItsToken(t *testing.T) {
	t.Parallel()
	h := newHub(t)
	h.options.Scope.Entries = append(h.options.Scope.Entries, ask.Entry{Value: "acme/app"})
	h.apps["ada"] = ask.Access{Scope: []string{"acme/web"}}
	k := tokensOf(h)
	h.has("ada", "app-ada")
	h.sync(hubAda)
	h.did("ada", "ok", "ada level")
	k.uses("what was applied", `{"permissions": {"metadata": "read", "contents": "read", "issues": "write"}, "repositories": ["web"]}`)

	const raised = "Ada, integrations: {desk: {enabled: true, permissions: {contents: write, issues: write}, scope: [acme/web, acme/app]}}"
	k.is(raised)
	k.uses("a raise no pass has met", "")
	wanted, _, err := k.now.Stored(h.sealed.Held)(t.Context(), "ada", "agent.permissions")
	if want := map[string]any{"metadata": "read", "contents": "write", "issues": "write"}; err != nil || !reflect.DeepEqual(wanted, want) {
		t.Errorf("beside the ledger the company wants %v (%v), want %v", wanted, err, want)
	}
	h.apps["ada"] = ask.Access{Scope: []string{"acme/web"}, Permissions: h.apps["ada"].Permissions}
	h.program["change"] = func(context.Context, asktest.Question) (any, error) {
		return ask.ChangeAnswer{Waits: &ask.Waits{For: "Say yes to it"}}, nil
	}
	h.sync(raised)
	k.uses("a raise that waits", "")

	h.allows["contents"] = module.PermissionWrite
	h.program["change"] = h.change
	h.sync(raised)
	k.uses("a raise that is there", `{"permissions": {"metadata": "read", "contents": "write", "issues": "write"}, "repositories": ["app", "web"]}`)

	k.is("Ada, integrations: {desk: {enabled: true, permissions: {contents: read, issues: read}, scope: [acme/web]}}")
	k.uses("a lowering no pass has met", `{"permissions": {"metadata": "read", "contents": "read", "issues": "read"}, "repositories": ["web"]}`)

	rec, _ := h.ledger.Record("desk", "ada")
	lane := rec.Lanes["desk"]
	lane.Observed.Permissions = map[string]module.PermissionLevel{"contents": module.PermissionRead}
	rec.Lanes["desk"] = lane
	if err := h.ledger.Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	k.uses("what somebody took away there", `{"permissions": {"metadata": "read", "contents": "read"}, "repositories": ["web"]}`)

	lane.Observed.Scope = []string{"acme/else"}
	rec.Lanes["desk"] = lane
	if err := h.ledger.Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	before := len(k.made)
	if _, missing := errors.AsType[*module.Missing](k.sends()); !missing || len(k.made) != before {
		t.Errorf("with none of its repositories there, %d tokens were asked for, want none and a wait", len(k.made)-before)
	}
	h.ledger.Fail = errors.New("the ledger is away")
	if err := k.sends(); !errors.Is(err, h.ledger.Fail) || len(k.made) != before {
		t.Errorf("with the record unread: %v, and %d tokens asked for", err, len(k.made)-before)
	}
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}
