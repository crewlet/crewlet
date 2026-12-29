package configapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// packages is the modules one node reaches, and what it was asked to keep.
type packages struct {
	unread, unkept error
	kept           int
}

func (p *packages) Definition(_ context.Context, _ string, m config.Module) (*module.Definition, error) {
	return &module.Definition{Name: "tracker", Title: "Tracker", Version: m.Version, Tools: []module.Tool{{Name: "find"}},
		People: &module.People{Label: "Tracker ID",
			Shape: &module.Shape{Pattern: regexp.MustCompile(`\A(?:u-.+)\z`), Says: "begins with u-"}},
		Company: module.Party{Settings: []module.Setting{
			{Name: "triage", Kind: module.SettingAgent, Label: "Who triages", Optional: true}}}}, p.unread
}

func (p *packages) Keep(_ context.Context, modules map[string]config.Module) error {
	if p.unkept != nil {
		return config.ModuleUnavailable("tracker", p.unkept)
	}
	p.kept += len(modules)
	return nil
}

const trackerDoc = `{"name":"Acme","modules":{"tracker":{"version":"2.1.0","digest":"sha256:` +
	`aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}`

// A CHANGE THAT NAMES A MODULE TAKES EFFECT ONLY ONCE THE COMPANY KEEPS ITS
// PACKAGE, and one that can't be had changes nothing and says which and why.
func TestAModuleIsReadAndKeptBeforeAChangeTakesEffect(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		packages *packages
		says     string
	}{
		"can't be read": {&packages{unread: errors.New("the registry did not answer")}, "the registry did not answer"},
		"can't be kept": {&packages{unkept: errors.New("the object store is full")}, "the object store is full"},
		"nobody reads":  {nil, "modules.tracker"},
	} {
		s := newSurfaceWith(t, func(o *configapi.Options) {
			if tc.packages != nil {
				o.Modules = tc.packages
			}
		})
		res := s.do(t, http.MethodPut, "/config", trackerDoc, map[string]string{"X-Summary": "install the tracker"})
		if res.Code < 400 || res.Code >= 500 || !strings.Contains(res.Body.String(), tc.says) ||
			!strings.Contains(res.Body.String(), "modules.tracker") {
			t.Errorf("a module that %s answers %d %s", name, res.Code, res.Body)
		}
		if _, pointed, err := s.plane.Target(t.Context()); err != nil || pointed {
			t.Errorf("a module that %s was activated (%v)", name, err)
		}
		if stored, err := s.configs.List(t.Context(), 0, 0); err != nil || len(stored) != 0 {
			t.Errorf("a module that %s stored %d revisions (%v)", name, len(stored), err)
		}
	}

	p := &packages{}
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Modules = p })
	if res := s.do(t, http.MethodPut, "/config", trackerDoc, map[string]string{"X-Summary": "install the tracker"}); res.Code >= 300 {
		t.Fatalf("a module that can be had answers %d %s", res.Code, res.Body)
	}
	if p.kept != 1 {
		t.Errorf("kept %d packages, want the one named", p.kept)
	}
}

// AN ANSWER SAYS WHICH SETTINGS NAME A SEAT, a module's too, which only its
// definition knows, and so does the refusal of a change that takes the seat one
// names: that is when a client needs it.
func TestAnAnswerSaysWhichSettingsNameASeat(t *testing.T) {
	t.Parallel()
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Modules = &packages{} })
	doc := func(triage string) string {
		return strings.TrimSuffix(trackerDoc, "}") +
			`,"integrations":{"tracker":{"settings":{"triage":"` + triage + `"}}},"roles":[{"name":"Ada"}]}`
	}
	for triage, code := range map[string]int{"ada": http.StatusOK, "bob": http.StatusBadRequest} {
		res := s.do(t, http.MethodPut, "/config?dry_run=true", doc(triage), nil)
		var answer struct {
			Derived config.Derived `json:"derived"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil || res.Code != code {
			t.Fatalf("%s: %d %s (%v)", triage, res.Code, res.Body, err)
		}
		want := []config.SeatSetting{{Path: config.Path{"integrations", "tracker", "settings", "triage"},
			Subject: "Tracker", Label: "Who triages", Holds: config.HoldsAgent}}
		if got := answer.Derived.SeatSettings[:1]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", triage, got, want)
		}
	}
}

// A DISCONNECT TAKES THE LIMITS ON THE CONNECTION'S TOOLS WITH IT, from every
// seat and unit in the same revision: one left would refuse the disconnect.
func TestADisconnectTakesItsLimitsWithIt(t *testing.T) {
	t.Parallel()
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Modules = &packages{} })
	const limits = `"mcp_limits":{"tracker":{"enabled":false}}`
	doc := strings.TrimSuffix(trackerDoc, "}") + `,"integrations":{"tracker":{}},"units":[{"name":"Money","id":"money",` + limits +
		`,"roles":[{"name":"Ada","handle":"ada",` + limits + `,"integrations":{"tracker":{"enabled":true}}}]},` +
		`{"name":"Support","id":"support","roles":[{"name":"Bob","handle":"bob",` + limits + `}]}]}`
	if res := s.do(t, http.MethodPut, "/config", doc, map[string]string{"X-Summary": "connect the tracker"}); res.Code >= 300 {
		t.Fatalf("connecting answers %d %s", res.Code, res.Body)
	}
	out, err := s.service().Disconnect(t.Context(), configapi.DisconnectRequest{
		Kind: "tracker", Summary: "disconnect the tracker", By: iam.Actor{Name: "jane", Kind: iam.ActorHuman}})
	if err != nil {
		t.Fatal(err)
	}
	if left := s.activeDocument(t); strings.Contains(left, "mcp_limits") || !slices.Equal(out.SeatsOff, []string{"ada"}) {
		t.Errorf("%q were turned off and this is left:\n%s", out.SeatsOff, left)
	}
}

// A PERSON'S ACCOUNT IS JUDGED WHERE SOMEBODY WRITES IT and refused there; one that
// stands at fault is a warning on every other change, a disconnect of its app too, and
// stays in the document.
func TestAPersonsAccountIsJudgedWhereItIsWritten(t *testing.T) {
	t.Parallel()
	const at = "roles[0].contact.accounts.tracker"
	doc := func(account string) string {
		return strings.TrimSuffix(trackerDoc, "}") + `,"integrations":{"tracker":{}},"roles":[` +
			`{"name":"Jane","kind":"human","contact":{"accounts":{"tracker":"` + account + `"}}}]}`
	}
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Modules = &packages{} })
	taken := func(why string, warned bool, method, body string) {
		t.Helper()
		res := s.do(t, method, "/config", body, summaryHeader)
		if res.Code >= 300 {
			t.Fatalf("%s answers %d %s", why, res.Code, res.Body)
		}
		if got := warnedAt(decode(t, res), at); got != warned {
			t.Errorf("%s warns of the account: %v, want %v", why, got, warned)
		}
	}

	taken("the first document, whose account is wrong", true, http.MethodPut, doc("jane"))
	taken("a change of something else", true, http.MethodPatch, `{"timezone":"Europe/Berlin"}`)
	refused := refusalOf(t, s.do(t, http.MethodPut, "/config", doc("kim"), summaryHeader), http.StatusBadRequest, "validation_error")
	if p := problemAt(t, refused, at); !strings.Contains(p.Message, "begins with u-") {
		t.Errorf("another wrong one is refused with %q", p.Message)
	}
	taken("a right one", false, http.MethodPut, doc("u-1"))

	if _, err := s.service().Disconnect(t.Context(), configapi.DisconnectRequest{
		Kind: "tracker", Summary: "disconnect the tracker", By: iam.Actor{Name: "jane", Kind: iam.ActorHuman}}); err != nil {
		t.Fatalf("its app's disconnect is refused: %v", err)
	}
	if left := s.activeDocument(t); !strings.Contains(left, "u-1") {
		t.Errorf("the account went with its app:\n%s", left)
	}
}

// A KEY MADE FOR A FORM NOBODY SAVED IS TOLD OF FROM THE FLEET'S SETTINGS, where the
// module that asks for it is installed. Nothing is installed before the first import, so
// there is none then, and that is no failure.
func TestTheSettingsSayWhichSetupAKeyIsFor(t *testing.T) {
	t.Parallel()
	const key, installed = "MODULE_CLOUD__AUTHORITY", `{"name":"Acme","modules":{"cloud":{"source":"ghcr.io/acme/crewlet-cloud",` +
		`"version":"1.0.0","digest":"` + moduletest.Digest + `"}}}`
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Modules = moduletest.Packages{moduletest.Digest: moduletest.Cloud} })
	if got, err := s.svc.SetupKeys(t.Context(), []string{key}); err != nil || len(got) != 0 {
		t.Errorf("before the first import the key is for %+v (%v), want none and no failure", got, err)
	}
	if res := s.do(t, http.MethodPut, "/config", installed, map[string]string{"X-Summary": "install the cloud"}); res.Code >= 300 {
		t.Fatalf("installing answers %d %s", res.Code, res.Body)
	}
	got, err := s.svc.SetupKeys(t.Context(), []string{key, "OTHER"})
	if want := map[string]connection.Setup{key: {Connection: "cloud", Title: "Acme Cloud", Name: "Acme Cloud"}}; err != nil || !maps.Equal(got, want) {
		t.Errorf("the keys are for %+v (%v), want %+v", got, err, want)
	}
}
