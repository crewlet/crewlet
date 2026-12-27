package queries_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/codehost"
)

// unfurlSources is chat's sources on a deployment reached at
// https://crewlet.example.com, with the record questions a preview asks
// answered by stand-ins that say who asked them.
func unfurlSources(t *testing.T) (*queries.Registry, *[]string) {
	t.Helper()
	s := chatSources(t, newStubChat(), &stubChatSearch{}, nil)
	s.DashboardBase = func() string { return "https://crewlet.example.com" }
	r := queries.NewRegistry()
	queries.Register(r, s)
	var asked []string
	answer := func(what string, body map[string]any, refuse error) queries.Answer {
		return func(_ context.Context, p queries.Params) (any, error) {
			asked = append(asked, what+" "+p.String("id"))
			if refuse != nil {
				return nil, refuse
			}
			return body, nil
		}
	}
	r.Register("work_item", queries.Everybody(), answer("work_item", map[string]any{
		"task": map[string]any{"key": "ENG-12", "title": "Rotate keys", "status": "In progress",
			"status_group": "active", "assignee": "sre"}}, nil))
	r.Register("page", queries.Everybody(), answer("page", nil,
		errors.Join(queries.ErrUnauthorized)))
	r.Register("artifact", queries.Everybody(), answer("artifact", map[string]any{
		"title": "Launch plan", "kind": "doc", "owner": "pm", "owner_kind": "agent"}, nil))
	return r, &asked
}

// A LINK IS PREVIEWED AS ITS RECORD ONLY WHEN IT IS THIS DASHBOARD'S OWN, and
// only as the caller may read it: each record is asked of its own screen's
// question, the href is built from the record, and a link under another
// origin, or to a record the caller may not open, is drawn without one.
//
// Mutation: drop the origin check and the lookalike link is previewed as the
// company's task; swallow the refusal and the page is previewed.
func TestALinkIsPreviewedAsTheRecordItOpens(t *testing.T) {
	t.Parallel()
	r, asked := unfurlSources(t)
	got, err := r.Answer(asAna(t), "chat_unfurls", map[string]any{"urls": []any{
		"https://crewlet.example.com/#/worklet/ENG-12",
		"https://lookalike.example.net/#/worklet/ENG-12",
		"https://crewlet.example.com/#/doclet/pages/0b9d2a52-6d1c-4f0e-9a51-2a7f3c1d9e31",
		"https://crewlet.example.com/#/artifacts/0b9d2a52-6d1c-4f0e-9a51-2a7f3c1d9e32",
		"https://github.com/acme/web/pull/41",
	}})
	body := chatJSON(t, got, err)
	unfurls, _ := body["unfurls"].([]any)
	if len(unfurls) != 2 {
		t.Fatalf("previewed %d links, want the task and the artifact: %v", len(unfurls), unfurls)
	}
	task, _ := unfurls[0].(map[string]any)
	want := map[string]any{"kind": "task", "code": "ENG-12", "title": "Rotate keys",
		"status": "In progress", "tone": "info", "owner": "sre", "href": "#/worklet/ENG-12",
		"url": "https://crewlet.example.com/#/worklet/ENG-12"}
	for k, v := range want {
		if task[k] != v {
			t.Errorf("the task's %s is %v, want %v", k, task[k], v)
		}
	}
	artifact, _ := unfurls[1].(map[string]any)
	if artifact["kind"] != "artifact" || artifact["owner"] != "pm" ||
		artifact["href"] != "#/artifacts/0b9d2a52-6d1c-4f0e-9a51-2a7f3c1d9e32" {
		t.Errorf("the artifact previewed as %v", artifact)
	}
	if len(*asked) != 3 {
		t.Errorf("the record questions asked were %v, want one per own address", *asked)
	}

	// AN ARTIFACT'S LINK IS PREVIEWED AS THE ARTIFACT (ADR-0200), opening its
	// page in place; the same link on another host, or carrying more, is not.
	id, err := artifacts.ParseID("0b9d2a52-6d1c-4f0e-9a51-2a7f3c1d9e32")
	if err != nil {
		t.Fatal(err)
	}
	got, err = r.Answer(asAna(t), "chat_unfurls", map[string]any{"urls": []any{
		id.Link("https://crewlet.example.com"),
		id.Link("https://lookalike.example.net"),
		id.Link("https://crewlet.example.com") + "?panel=details",
		id.Link("https://crewlet.example.com") + "/standalone",
	}})
	body = chatJSON(t, got, err)
	unfurls, _ = body["unfurls"].([]any)
	if len(unfurls) != 1 {
		t.Fatalf("previewed %d links, want the artifact's own link alone: %v", len(unfurls), unfurls)
	}
	linked, _ := unfurls[0].(map[string]any)
	if linked["kind"] != "artifact" || linked["href"] != "#/artifacts/"+id.String() ||
		linked["url"] != id.Link("https://crewlet.example.com") {
		t.Errorf("the artifact's link previewed as %v", linked)
	}

	// ONE MESSAGE'S LINKS AT A TIME.
	nine := make([]any, 9)
	for i := range nine {
		nine[i] = "https://crewlet.example.com/#/worklet/ENG-12"
	}
	if _, err := r.Answer(asAna(t), "chat_unfurls", map[string]any{"urls": nine}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("nine links answered %v, want bad params", err)
	}
}

// changes is the company's code host, which covers acme/web, answers the changes it
// holds by their numbers, and says which it was asked for.
type changes struct {
	held  map[int]codehost.Facts
	asked []int
}

func (c *changes) Change(address string) (codehost.Change, bool) {
	page, ok := strings.CutPrefix(address, "https://github.com/acme/web/pull/")
	number, _, _ := strings.Cut(page, "/")
	n, err := strconv.Atoi(number)
	return codehost.Change{Number: n, Name: "acme/web#" + number, Address: "https://github.com/acme/web/pull/" + number},
		ok && err == nil
}

func (c *changes) Preview(_ context.Context, change codehost.Change) (codehost.Facts, error) {
	c.asked = append(c.asked, change.Number)
	f, ok := c.held[change.Number]
	if !ok {
		return codehost.Facts{}, errors.New("not found")
	}
	return f, nil
}

// unfurled is what chat_unfurls answers for links at the company's code host, c.
func unfurled(t *testing.T, c *changes, links ...any) []map[string]any {
	t.Helper()
	s := chatSources(t, newStubChat(), &stubChatSearch{}, nil)
	s.CodeChanges = c
	got, err := askChat(t, s, "chat_unfurls", map[string]any{"urls": links})
	return rowsOf(t, chatJSON(t, got, err)["unfurls"])
}

// A CHANGE IS PREVIEWED ONLY WHERE THE COMPANY'S CODE HOST SAYS IT IS THE COMPANY'S,
// with its repository, number, title, state and size and nothing else; any other
// address, and a change that cannot be read, is drawn as a plain link. Nothing is
// fetched for a link that is left out.
//
// Mutation: answer the author too, and everybody in the room reads what the company's
// credential was given for its agents.
func TestAChangeIsPreviewedOnlyWhereItIsTheCompanys(t *testing.T) {
	t.Parallel()
	c := &changes{held: map[int]codehost.Facts{41: {Title: "Add a per-IP ceiling", State: codehost.Open, Draft: true,
		Added: 120, Removed: 14, Author: "dev"}}}
	got := unfurled(t, c, "https://github.com/acme/web/pull/41/files", "https://github.com/stranger/web/pull/7",
		"https://github.com/acme/web/pull/42", "https://github.example.com/acme/web/pull/41")
	if len(got) != 1 {
		t.Fatalf("previewed %v, want the one readable change of the company's", got)
	}
	want := map[string]any{"url": "https://github.com/acme/web/pull/41/files", "kind": "pull_request",
		"code": "acme/web#41", "title": "Add a per-IP ceiling", "status": "Draft", "tone": "neutral",
		"meta": "+120 -14", "href": "https://github.com/acme/web/pull/41"}
	if !maps.Equal(got[0], want) {
		t.Errorf("the preview is %v, want %v", got[0], want)
	}
	if !slices.Equal(c.asked, []int{41, 42}) {
		t.Errorf("the code host was asked for %v, want the two of the company's", c.asked)
	}
}

// A CHANGE'S STATE IS SAID IN ITS OWN PAGE'S WORDS, a draft one only while it is open.
func TestAChangesStateIsSaidInItsPagesWords(t *testing.T) {
	t.Parallel()
	c := &changes{held: map[int]codehost.Facts{1: {State: codehost.Open}, 2: {State: codehost.Open, Draft: true},
		3: {State: codehost.Merged}, 4: {State: codehost.Closed, Draft: true}}}
	got := unfurled(t, c, "https://github.com/acme/web/pull/1", "https://github.com/acme/web/pull/2",
		"https://github.com/acme/web/pull/3", "https://github.com/acme/web/pull/4")
	want := [][2]any{{"Open", "success"}, {"Draft", "neutral"}, {"Merged", "info"}, {"Closed", "neutral"}}
	if len(got) != len(want) {
		t.Fatalf("previewed %v", got)
	}
	for i, u := range got {
		if said := [2]any{u["status"], u["tone"]}; said != want[i] {
			t.Errorf("change %d is said to be %v, want %v", i+1, said, want[i])
		}
	}
}
