package knowledgeapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/agent/skillsync"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/knowledgeapi"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
	"github.com/crewlet/crewlet/internal/module/ask"
)

// app is a wiki with these pages, which notes what it is told to do, or fails with err.
type app struct {
	err    error
	pages  []skills.Page
	did    []string
	titles []publish.Listed
}

func (a *app) Lacking(_ context.Context, spaces []string) ([]string, error) {
	return slices.DeleteFunc(spaces, func(key string) bool { return key == "ENG" }), a.err
}

func (a *app) Titled(context.Context, string, ...string) ([]publish.Listed, error) {
	return a.titles, a.err
}

func (a *app) Labelled(context.Context, string, string) ([]skills.Page, error) { return a.pages, a.err }

func (a *app) Write(_ context.Context, d publish.Draft) (publish.Written, error) {
	a.did = append(a.did, "wrote "+d.Space+"/"+d.Title)
	return publish.Written{ID: "7", URL: "https://wiki.example.com/7"}, a.err
}

func (a *app) Delete(_ context.Context, id string) error {
	a.did = append(a.did, "deleted "+id)
	return a.err
}

const deploy = "---\nkey: deploy\ntitle: Deploying\nsummary: How.\ntrigger:\n  tool: deploy\n---\nTag it.\n"

// node is the surface over a, whose tool skills are the same pages.
func node(a *app) knowledgeapi.Options {
	return knowledgeapi.Options{Clock: fleettime.New(nil, nil),
		Base: func() publish.Base {
			return publish.Base{Backend: "atlas", Title: "Atlas", Skills: "TS", Wiki: a}
		},
		Skills: func() skillsync.Source {
			return skillsync.Source{Backend: "atlas", Container: "TS",
				Walk: func(context.Context, string) ([]skills.Page, error) { return a.pages, a.err }}
		}}
}

func send(t *testing.T, with knowledgeapi.Options, grants []iam.Grant, route, body string, into any) *httptest.ResponseRecorder {
	t.Helper()
	return sendAs(t, with, iam.Principal{ID: uuid.NewSHA1(auth.TokenNamespace, []byte("ops")), Login: iam.TokenLogin("ops"),
		Kind: iam.KindMachine, Stage: iam.StageActive, Grants: grants, ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour)}, route, body, into)
}

func sendAs(t *testing.T, with knowledgeapi.Options, caller iam.Principal, route, body string, into any) *httptest.ResponseRecorder {
	t.Helper()
	s, err := knowledgeapi.New(with)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := s.Routes(mux); err != nil {
		t.Fatal(err)
	}
	method, path, _ := strings.Cut(route, " ")
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r.WithContext(iam.WithPrincipal(r.Context(), caller)))
	if into != nil {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatalf("%s answers %d %s: %v", route, w.Code, w.Body, err)
		}
	}
	return w
}

const onePage = `{"space":"ENG","title":"Deploying","text":"Tag it."}`

// EVERY ROUTE IS AN ADMINISTRATOR'S: one page of these carries the company's own account, and
// a tool skill among them is told to every agent.
func TestOnlyAnAdministratorPublishes(t *testing.T) {
	t.Parallel()
	for route, body := range map[string]string{
		"GET /knowledge/base": "", "GET /knowledge/spaces?key=ENG": "", "GET /knowledge/skills": "", "GET /knowledge/skills/imported": "",
		"PUT /knowledge/pages": onePage, "DELETE /knowledge/skills/1": "",
	} {
		a := &app{pages: []skills.Page{{ID: "1", Title: "Deploying", Text: deploy}}}
		if w := send(t, node(a), nil, route, body, nil); w.Code != http.StatusForbidden || len(a.did) != 0 {
			t.Errorf("%s without a grant answers %d, and did %v", route, w.Code, a.did)
		}
		if w := send(t, node(a), []iam.Grant{iam.GrantAdmin}, route, body, nil); w.Code/100 != 2 {
			t.Errorf("%s answers an administrator %d %s", route, w.Code, w.Body)
		}
	}
}

// WHAT CHANGES A PAGE ASKS WHO IT IS AGAIN, as every change an administrator makes does, and
// looking doesn't: a browser that was left open publishes nothing.
func TestAChangeNeedsAFreshSignIn(t *testing.T) {
	t.Parallel()
	away := iam.Principal{ID: uuid.New(), Login: "ada", Kind: iam.KindPerson, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}
	for route, body := range map[string]string{
		"GET /knowledge/base": "", "GET /knowledge/skills/imported": "", "PUT /knowledge/pages": onePage, "DELETE /knowledge/skills/1": "",
	} {
		a := &app{pages: []skills.Page{{ID: "1", Title: "Deploying", Text: deploy}}}
		looks := strings.HasPrefix(route, "GET ")
		if w := sendAs(t, node(a), away, route, body, nil); (w.Code/100 == 2) != looks || len(a.did) != 0 {
			t.Errorf("%s after an old sign-in answers %d %s, and did %v", route, w.Code, w.Body, a.did)
		}
	}
}

// TestAPageIsPublishedAsItIsSent holds a page to its own app, and what is wrong with one to
// being said before the app is asked.
func TestAPageIsPublishedAsItIsSent(t *testing.T) {
	t.Parallel()
	a := &app{}
	admin := []iam.Grant{iam.GrantAdmin}
	var done publish.Outcome
	if w := send(t, node(a), admin, "PUT /knowledge/pages", onePage, &done); w.Code != http.StatusOK || !done.Created || done.ID != "7" ||
		done.URL != "https://wiki.example.com/7" || !slices.Equal(a.did, []string{"wrote ENG/Deploying"}) {
		t.Errorf("answers %d %+v after %v", w.Code, done, a.did)
	}
	a.did = nil
	for name, body := range map[string]string{
		"no space": `{"title":"Deploying","text":"Tag it."}`, "a word of nothing asked for": `{"space":"ENG","title":"A","text":"","draft":true}`, "nothing": ``,
	} {
		if w := send(t, node(a), admin, "PUT /knowledge/pages", body, nil); w.Code != http.StatusBadRequest || len(a.did) != 0 {
			t.Errorf("%s answers %d after %v", name, w.Code, a.did)
		}
	}
	// THE LONGEST PAGE FITS, whatever its characters cost on the wire.
	longest := `{"space":"ENG","title":"A","text":"` + strings.Repeat(`\u0001`, publish.MaxText) + `"}`
	if w := send(t, node(a), admin, "PUT /knowledge/pages", longest, nil); w.Code != http.StatusOK {
		t.Errorf("the longest page answers %d %s", w.Code, w.Body)
	}
}

// refusal is an answer that says no.
type refusal struct{ Error, Detail string }

// WHAT THE APP SAYS REACHES WHOEVER ASKED, and somebody's own page is told from an app that
// failed: a second try mends only one of them.
func TestAStepThatTheAppDidNotDoSaysWhy(t *testing.T) {
	t.Parallel()
	admin := []iam.Grant{iam.GrantAdmin}
	for name, c := range map[string]struct {
		app    app
		route  string
		status int
		want   string
	}{
		"a page that was saved": {app{err: publish.ErrMoved}, "PUT /knowledge/pages", 409, publish.ErrMoved.Error()},
		"two of one title": {app{titles: []publish.Listed{{ID: "1", Title: "Deploying"}, {ID: "2", Title: "Deploying"}}},
			"PUT /knowledge/pages", 409, publish.ErrTwice.Error()},
		"an app that refuses": {app{err: fmt.Errorf("ask: %w", &ask.Refused{Said: "The key has ended.", Remedy: "Make another.", URL: "https://atlas.example.com/keys"})},
			"PUT /knowledge/pages", 502, "The key has ended. Make another. (https://atlas.example.com/keys)."},
		"an app that fails":         {app{err: errors.New("it is down")}, "GET /knowledge/spaces?key=ENG", 502, "it is down"},
		"skills that were not read": {app{err: errors.New("it is down")}, "GET /knowledge/skills", 502, "it is down"},
		"those of an import":        {app{err: errors.New("it is down")}, "GET /knowledge/skills/imported", 502, "it is down"},
		"somebody's own page":       {app{}, "DELETE /knowledge/skills/9", 409, publish.ErrNotOurs.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var no refusal
			if w := send(t, node(&c.app), admin, c.route, onePage, &no); w.Code != c.status || no.Error != "knowledge_failed" || no.Detail != httpjson.Sentence(c.want) {
				t.Errorf("answers %d %+v, want %d %q", w.Code, no, c.status, c.want)
			}
		})
	}
}

// WHERE NOTHING CAN BE PUBLISHED THAT IS THE ANSWER, and what a node reads as tool skills is
// asked all the same: a company in Doclet has them too.
func TestAKnowledgeBaseThatTakesNoPagesSaysSo(t *testing.T) {
	t.Parallel()
	admin, a := []iam.Grant{iam.GrantAdmin}, &app{pages: []skills.Page{{ID: "1", Title: "Deploying", Text: deploy}}}
	closed := node(a)
	closed.Base = func() publish.Base {
		return publish.Base{Backend: "doclet", Title: "Doclet", Skills: "TS", Closed: "They are in Doclet."}
	}
	var base knowledgeapi.Base
	if w := send(t, closed, admin, "GET /knowledge/base", "", &base); w.Code != http.StatusOK || base.Closed != "They are in Doclet." || base.Title != "Doclet" {
		t.Errorf("answers %d %+v", w.Code, base)
	}
	for _, route := range []string{"GET /knowledge/spaces?key=ENG", "PUT /knowledge/pages", "GET /knowledge/skills/imported", "DELETE /knowledge/skills/1"} {
		var no refusal
		if w := send(t, closed, admin, route, onePage, &no); w.Code != http.StatusConflict || no.Error != "knowledge_closed" || no.Detail != "They are in Doclet." {
			t.Errorf("%s answers %d %+v", route, w.Code, no)
		}
	}
	var found knowledgeapi.Skills
	if w := send(t, closed, admin, "GET /knowledge/skills", "", &found); w.Code != http.StatusOK || len(found.Loaded) != 1 {
		t.Errorf("its tool skills are %d %+v", w.Code, found)
	}
	off := node(a)
	off.Base = func() publish.Base { return publish.Base{Backend: "atlas", Title: "Atlas", Wiki: a} }
	off.Skills = func() skillsync.Source { return skillsync.Source{Backend: "atlas"} }
	for _, route := range []string{"GET /knowledge/skills", "GET /knowledge/skills/imported", "DELETE /knowledge/skills/1"} {
		var no refusal
		if w := send(t, off, admin, route, "", &no); w.Code != http.StatusConflict || !strings.Contains(no.Detail, "knowledge.skills_container") {
			t.Errorf("with its tool skills off %s answers %d %+v", route, w.Code, no)
		}
	}
	if len(a.did) != 0 {
		t.Errorf("it did %v", a.did)
	}
}

// TestTheSpacesAskedForAreNamed holds the question to spaces that a person named.
func TestTheSpacesAskedForAreNamed(t *testing.T) {
	t.Parallel()
	admin := []iam.Grant{iam.GrantAdmin}
	var answer knowledgeapi.Spaces
	if send(t, node(&app{}), admin, "GET /knowledge/spaces?key=eng&key=%20nope", "", &answer); !slices.Equal(answer.Lacking, []string{"NOPE"}) {
		t.Errorf("missing are %v", answer.Lacking)
	}
	for _, query := range []string{"", "?key=", "?key=ENG" + strings.Repeat("&key=ENG", 100)} {
		if w := send(t, node(&app{}), admin, "GET /knowledge/spaces"+query, "", nil); w.Code != http.StatusBadRequest {
			t.Errorf("a question for %d characters of spaces answers %d", len(query), w.Code)
		}
	}
}

// WHAT A NODE READS IS COUNTED BY THE RULES IT LOADS THEM BY, and a page that means to be a
// tool skill and is none is named: nothing else shows that it is missing.
func TestTheToolSkillsAreToldAsANodeLoadsThem(t *testing.T) {
	t.Parallel()
	a := &app{pages: []skills.Page{{ID: "1", Title: "Deploying", Text: deploy}, {ID: "2", Title: "Welcome", Text: "Hello."},
		{ID: "3", Title: "Broken", Text: "---\ntrigger:\n  tool: x\n---\nNo key.\n"}}}
	admin := []iam.Grant{iam.GrantAdmin}
	var found knowledgeapi.Skills
	send(t, node(a), admin, "GET /knowledge/skills", "", &found)
	if found.Container != "TS" || found.Pages != 3 || found.Ordinary != 1 || len(found.Undecodable) != 1 || !strings.Contains(found.Undecodable[0], "Broken") ||
		!slices.Equal(found.Loaded, []knowledgeapi.Loaded{{Key: "deploy", Title: "Deploying"}}) {
		t.Errorf("they are %+v", found)
	}
	var imported knowledgeapi.Imported
	send(t, node(a), admin, "GET /knowledge/skills/imported", "", &imported)
	if len(imported.Skills) != 2 || imported.Skills[0].Key != "deploy" || imported.Skills[1].Problem == "" {
		t.Errorf("those of an import are %+v", imported)
	}
	if w := send(t, node(a), admin, "DELETE /knowledge/skills/1", "", nil); w.Code != http.StatusNoContent || !slices.Equal(a.did, []string{"deleted 1"}) {
		t.Errorf("it answers %d after %v", w.Code, a.did)
	}
}
