package setupapi_test

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// leaves has somebody disconnect kind, whose teardown has not finished.
func (s *surface) leaves(t *testing.T, kind integration.Kind) {
	t.Helper()
	if s.status == nil {
		t.Fatal("this surface has no status to record a disconnect on")
	}
	mustSaveStatus(t, s.status, integration.AskTeardown(integration.State{}, kind, false,
		iam.Actor{Name: "ana.admin", Kind: iam.ActorOperator}))
}

// saysLeaving reports a request that was refused since Crewlet is disconnecting the app called name.
func saysLeaving(t *testing.T, code int, body map[string]any, name string) bool {
	t.Helper()
	return code == http.StatusConflict && body["error"] == string(httpjson.CodeConflict) &&
		body["detail"] == "Crewlet is disconnecting "+name+"."
}

// policies is what a surface mounts, by pattern.
type policies map[string]authz.Policy

func (p policies) Handle(string, http.Handler)                   {}
func (p policies) MountedWith(pattern string, with authz.Policy) { p[pattern] = with }

// NO AGENT'S ACCESS CHANGES WHILE ITS INTEGRATION IS BEING DISCONNECTED: each route that would is
// refused with why, writes no revision and starts no sync, and takes the same request once the
// disconnect is over. EVERY MOUNTED ONE IS HERE, so a later route is asked for its case.
//
// Mutation: take accessStays out of any of them and its case is accepted.
func TestNoAccessChangesDuringADisconnect(t *testing.T) {
	t.Parallel()
	const (
		access = "/setup/integrations/{kind}/access"
		seat   = access + "/seats/{handle}/{lane}"
		at     = "/setup/integrations/robots/access"
		lead   = at + "/seats/sre-lead/robots/"
		on     = `{"seats": {"cto": {"robots": {"enabled": true, "level": "view"}}}}`
	)
	cases := map[string]struct{ pattern, method, path, body string }{
		"a save":              {"PUT " + access, http.MethodPut, at, on},
		"a save's check":      {"PUT " + access, http.MethodPut, at + "?dry_run=true", on},
		"the vendor's kept":   {"POST " + seat + "/{action}", http.MethodPost, lead + "keep", ""},
		"a rotate":            {"POST " + seat + "/{action}", http.MethodPost, lead + "rotate", ""},
		"a turn back on":      {"POST " + seat + "/{action}", http.MethodPost, lead + "restore", ""},
		"a retry":             {"POST " + seat + "/{action}", http.MethodPost, lead + "retry", ""},
		"a person's step":     {"POST " + seat + "/{action}", http.MethodPost, lead + "done", ""},
		"a trip to the app's": {"POST " + seat + "/trip", http.MethodPost, lead + "trip", `{"trip": "create"}`},
	}
	covered := map[string]bool{}
	for name, c := range cases {
		covered[c.pattern] = true
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, who := waitsForVisit(t, newSurface(t)), signedIn()
			s.access.observed = map[string]map[seataccess.Lane]seataccess.Observed{
				"sre-lead": {robots: {Exists: true, Enabled: true, Level: "view"}}}
			s.leaves(t, robotsKind)
			before := s.active(t).ID
			res := s.doAs(t, who, c.method, c.path, c.body, nil)
			if !saysLeaving(t, res.Code, decode(t, res), "Acme Robots") {
				t.Errorf("during the disconnect it answers %d %s", res.Code, res.Body)
			}
			if s.active(t).ID != before || len(s.access.syncs) != 0 {
				t.Errorf("a refused change wrote %s over %s and asked %+v", s.active(t).ID, before, s.access.syncs)
			}
			if err := s.status.ForgetIntegration(t.Context(), robotsKind); err != nil {
				t.Fatal(err)
			}
			if res := s.doAs(t, who, c.method, c.path, c.body, nil); res.Code != http.StatusOK {
				t.Errorf("once it is over it answers %d %s", res.Code, res.Body)
			}
		})
	}
	mounted := policies{}
	if err := newSurface(t).setup.Routes(mounted); err != nil {
		t.Fatal(err)
	}
	if len(mounted) == 0 {
		t.Fatal("no route is mounted")
	}
	for _, pattern := range slices.Sorted(maps.Keys(mounted)) {
		_, path, _ := strings.Cut(pattern, " ")
		p := mounted[pattern]
		if strings.HasPrefix(path, access) && p.Action != authz.ActionSetupRead && !covered[pattern] {
			t.Errorf("%s changes an agent's access and has no case here: refuse it with accessStays", pattern)
		}
	}
}

// AN AGENT'S OWN FORM TURNS IT ON, so it is held as its access is. The company's own stays open,
// since a teardown may wait for the very value it changes.
func TestOnlyTheCompanysFormIsSavedDuringADisconnect(t *testing.T) {
	t.Parallel()
	s := workingAtDesk(t)
	s.leaves(t, "desk")
	before := s.active(t).ID
	res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"token": "pat-2"}}`, nil)
	if !saysLeaving(t, res.Code, decode(t, res), "Acme Desk") || s.active(t).ID != before || s.vault.values[leadsToken] != "pat-1" {
		t.Errorf("an agent's form answers %d %s, with its token %q", res.Code, res.Body, s.vault.values[leadsToken])
	}
	if res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", deskRotate, nil); res.Code != http.StatusCreated {
		t.Errorf("the company's form answers %d %s", res.Code, res.Body)
	}
}

// NOR DOES ITS FORM TURN AN AGENT ON that is off, whether the document says so or has nothing of
// it: its token goes to nobody and is not kept, and the same save is taken once the disconnect is
// over.
//
// Mutation: refuse only an agent that is on, or have the vendor judge the token first.
func TestNoAgentIsTurnedOnByItsFormDuringADisconnect(t *testing.T) {
	t.Parallel()
	for name, handle := range map[string]string{"turned off": "sre-lead", "never turned on": "cto"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := staffedBy(t, levelledDigest, "false")
			var asked atomic.Int32
			s.answersAt(t, func(token string) string {
				if token != "pat-read" {
					return ""
				}
				asked.Add(1)
				return `{"id": "U1", "role": "read"}`
			})
			s.leaves(t, "desk")
			before, sealed := s.active(t).ID, "MODULE_DESK__TOKEN__"+strings.ToUpper(strings.ReplaceAll(handle, "-", "_"))
			save := func() *httptest.ResponseRecorder {
				return s.do(t, http.MethodPost, "/setup/integrations/desk/inputs",
					`{"seat": "`+handle+`", "values": {"token": "pat-read"}}`, nil)
			}
			res := save()
			_, kept := s.vault.get(sealed)
			if !saysLeaving(t, res.Code, decode(t, res), "Acme Desk") || s.active(t).ID != before || kept {
				t.Errorf("its form answers %d %s, and its token is kept: %v", res.Code, res.Body, kept)
			}
			if n := asked.Load(); n != 0 {
				t.Errorf("the vendor was asked %d times about a token that cannot be saved", n)
			}
			if err := s.status.ForgetIntegration(t.Context(), "desk"); err != nil {
				t.Fatal(err)
			}
			res = save()
			if _, kept := s.vault.get(sealed); res.Code != http.StatusCreated || asked.Load() == 0 || !kept {
				t.Errorf("once it is over its form answers %d %s, and its token is kept: %v", res.Code, res.Body, kept)
			}
		})
	}
}

// A CHOSEN GRANT IS REFUSED AS A SAVE IS, in words that the agent's request is answered with, and
// before anybody is asked to prove who they are.
func TestNoRequestedGrantIsSavedDuringADisconnect(t *testing.T) {
	t.Parallel()
	s := newGrantsSurface(t)
	s.access.requests = map[string]seataccess.GrantRequest{"abcde12345": logsRequest("abcde12345", "sre")}
	s.leaves(t, robotsKind)
	err := s.setup.SaveRequestedGrant(founderAsking(), "sre", "abcde12345", false, func(bool) error {
		t.Error("admit was asked for a grant that cannot be saved")
		return nil
	})
	var refused *seataccess.GrantRefused
	if !errors.As(err, &refused) || refused.Reason != "Crewlet is disconnecting Acme Robots" || len(s.sreGrants(t)) != 0 {
		t.Errorf("the grant = %v, and the SRE holds %+v", err, s.sreGrants(t))
	}
}

// NOBODY SETS OUT TO AN APP THAT IS BEING DISCONNECTED, by a page they opened before either. Who
// was there already comes back, and what they made is recorded, so that it can be taken away.
func TestATripDuringADisconnectOnlyEnds(t *testing.T) {
	t.Parallel()
	s, who := waitsForVisit(t, newSurface(t)), signedIn()
	early, away := s.setsOut(t, who), s.setsOut(t, who)
	if res := s.goes(t, who, away); res.Code != http.StatusSeeOther {
		t.Fatalf("setting out answers %d %s", res.Code, res.Body)
	}
	s.leaves(t, robotsKind)
	res := s.goes(t, who, early)
	if len(s.access.setOuts) != 1 || !strings.Contains(res.Body.String(), "Crewlet is disconnecting Acme Robots") {
		t.Errorf("setting out during the disconnect answers %d %s, and the program is asked %q", res.Code, res.Body, s.access.setOuts)
	}
	s.lands(t, who, away)
	if len(s.access.cameBack) != 1 || !s.access.lastSync(t).Asks[0].Ask.Back {
		t.Errorf("who comes back is heard as %q, with the sync %+v", s.access.cameBack, s.access.syncs)
	}
}

// WHAT TAKES AWAY, AND WHAT ONLY READS, STAYS OPEN during a disconnect: the tab and a draft's
// review, an account removed by hand, all about an agent that left, and the company's document,
// where one leaves.
func TestADisconnectHoldsNothingThatTakesAway(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	s.leaves(t, robotsKind)
	const at = "/setup/integrations/robots/access"
	for name, c := range map[string]struct{ method, path, body string }{
		"the tab":                 {http.MethodGet, at, ""},
		"an agent's row":          {http.MethodGet, at + "/seats/cto/robots", ""},
		"a draft's review":        {http.MethodPost, at + "/plan", `{"seats": {"cto": {"robots": {"enabled": true, "level": "view"}}}}`},
		"an account's removal":    {http.MethodPost, at + "/seats/cto/robots/remove", ""},
		"the check of the app":    {http.MethodGet, "/setup/integrations/robots", ""},
		"asking to disconnect it": {http.MethodDelete, "/setup/integrations/robots", `{}`},
	} {
		if res := s.do(t, c.method, c.path, c.body, nil); res.Code != http.StatusOK && res.Code != http.StatusAccepted {
			t.Errorf("%s answers %d %s", name, res.Code, res.Body)
		}
	}
	s.access.ghost, s.access.departed = "left", true
	for _, action := range []seataccess.SeatAction{seataccess.ActionRemove, seataccess.ActionRetry} {
		asked := len(s.access.agentsSyncs())
		res := s.do(t, http.MethodPost, at+"/seats/left/robots/"+string(action), "", nil)
		if res.Code != http.StatusOK || len(s.access.agentsSyncs()) != asked+1 {
			t.Errorf("%s of an agent that left answers %d %s", action, res.Code, res.Body)
		}
	}
	fired := s.do(t, http.MethodPatch, "/config", `{"roles": [{"name": "Owner", "handle": "owner", "kind": "human"}]}`,
		map[string]string{"Content-Type": "application/merge-patch+json", "X-Summary": "both agents leave"})
	if fired.Code != http.StatusOK && fired.Code != http.StatusCreated {
		t.Errorf("firing them answers %d %s", fired.Code, fired.Body)
	}
}

// WHETHER IT IS LEAVING IS NOT GUESSED: where the status can't be read, nothing is written and the
// answer is that it can't be read now.
func TestNoAccessChangesWhereADisconnectCannotBeRead(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	s.leaves(t, robotsKind)
	s.status.loadErr = errors.New("the fleet is away")
	before := s.active(t).ID
	res := s.do(t, http.MethodPut, "/setup/integrations/robots/access",
		`{"seats": {"cto": {"robots": {"enabled": true, "level": "view"}}}}`, nil)
	if res.Code != http.StatusServiceUnavailable || s.active(t).ID != before {
		t.Errorf("it answers %d %s", res.Code, res.Body)
	}
}

// ONLY THE APP THAT IS LEAVING REFUSES, and one that is connected again after a forced disconnect
// takes an agent at once.
func TestAnAppBesideOneThatLeavesAndOneConnectedAgainTakeAgents(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.access.options = nil
	s.seedDocument(t, strings.NewReplacer(
		`"modules": {`, `"modules": {"robots": {"source": "ghcr.io/acme/crewlet-robots", "version": "1.0.0", "digest": "`+robotsDigest+`"}, `,
		`"integrations": {"desk": {"settings"`, `"integrations": {"robots": {"settings": {"key": "${MODULE_ROBOTS__KEY}"}}, "desk": {"settings"`,
	).Replace(levelledOnDoc))
	s.vault.values = map[string]string{"MODULE_DESK__KEY": "sk-1", "MODULE_ROBOTS__KEY": "sk-1"}
	on := func(kind, level string) (int, map[string]any) {
		t.Helper()
		res := s.do(t, http.MethodPut, "/setup/integrations/"+kind+"/access",
			`{"seats": {"reviewer": {"`+kind+`": {"enabled": true, "level": "`+level+`"}}}}`, nil)
		return res.Code, decode(t, res)
	}
	s.leaves(t, "desk")
	if code, body := on("desk", "read"); !saysLeaving(t, code, body, "Acme Desk") {
		t.Errorf("the app that is leaving answers %d %v", code, body)
	}
	if code, body := on("robots", "view"); code != http.StatusOK {
		t.Errorf("the app beside it answers %d %v", code, body)
	}
	if res := s.do(t, http.MethodDelete, "/setup/integrations/desk", `{"force": true}`, nil); res.Code != http.StatusOK {
		t.Fatalf("disconnecting it anyway = %d: %s", res.Code, res.Body)
	}
	s.connect(t, "desk", deskConnect)
	if code, body := on("desk", "read"); code != http.StatusOK {
		t.Errorf("connected again, it answers %d %v", code, body)
	}
}
