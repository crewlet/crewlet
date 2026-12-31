package catalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// apiRoutes is a route table as an App hands it over: guarded routes with
// their verbs, a question route and the act route that decide inside, and one
// route whose verb is on the human-only list. Every POST says what it does, as
// the App's own walk holds them to.
var apiRoutes = []catalog.Route{
	{Pattern: "GET /worklet/{id}"},
	{Pattern: "GET /query/{what}"},
	{Pattern: catalog.ActRoute, Effect: authz.EffectCalls},
	{Pattern: "GET /config", Action: authz.ActionConfigRead},
	{Pattern: "PATCH /config", Action: authz.ActionOrgWrite},
	{Pattern: "POST /setup/integrations/{kind}/settings", Action: authz.ActionSetupSettingsWrite,
		Effect: authz.EffectRewrites},
	{Pattern: "GET /config/units/{id}", Action: authz.ActionOrgRead},
	{Pattern: "PUT /config/units/{id}", Action: authz.ActionOrgWrite,
		Absent: authz.AddedElsewhere(unitsElsewhere)},
	{Pattern: "GET /config/mcp-servers/{id}", Action: authz.ActionConfigRead},
	{Pattern: "PUT /config/mcp-servers/{id}", Action: authz.ActionConfigWrite,
		Absent: authz.CreatesWhenAbsent()},
	{Pattern: "GET /worklet/files/{project}/{path...}", Action: authz.ActionFileRead},
	{Pattern: "PUT /worklet/files/{project}/{path...}", Action: authz.ActionFileWrite,
		Absent: authz.CreatesWhenAbsent()},
	{Pattern: "GET /worklet/projects/{key}", Action: authz.ActionProjectRead},
	{Pattern: "PUT /worklet/projects/{key}", Action: authz.ActionProjectWrite},
	{Pattern: "DELETE /worklet/items/{key}", Action: authz.ActionWorkRead},
	{Pattern: "POST /worklet/items", Action: authz.ActionWorkCreate, Effect: authz.EffectCreates},
	{Pattern: "POST /iam/invitations", Action: authz.ActionSignInWrite,
		Effect: authz.EffectCreates},
}

// unitsElsewhere is where the API says a unit is added.
const unitsElsewhere = "a member of units is added by replacing the unit it sits in"

// generic are the three generic tools over apiRoutes for p, whose act route
// writes are acts.
func generic(t *testing.T, p iam.Principal, acts ...string) (docs, read, change catalog.Tool) {
	t.Helper()
	table, err := catalog.NewRouteTable(apiRoutes)
	if err != nil {
		t.Fatal(err)
	}
	tools := catalog.GenericTools(table, p, acts)
	return tools[0], tools[1], tools[2]
}

// admin is an administrator at their keyboard.
var admin = iam.Principal{Kind: iam.KindPerson, Stage: iam.StageActive,
	Grants: []iam.Grant{iam.GrantAdmin}}

// A GENERIC CALL NAMES A ROUTE OF THE TABLE, NEVER A URL.
//
// The request is built from the route the call names, each wildcard's value
// one escaped segment (a `{name...}` tail segment by segment), and refused
// before anything is sent when the route is not the table's, is of the other
// tool's kind, misses a value, names a value for no wildcard, holds a dot
// segment, or names an act tool the person's acts do not list. A route whose
// verb is on the human-only list is not in the table at all, and a read is a
// GET. Mutation: build the path by concatenation, or keep a never verb in the
// table, and a case here goes through.
func TestAGenericCallNamesARouteOfTheTable(t *testing.T) {
	t.Parallel()
	_, read, change := generic(t, admin, "merge_work_item")
	for _, c := range []struct {
		tool       catalog.Tool
		args       map[string]any
		method     string
		path, rawQ string
	}{
		{read, map[string]any{"route": "GET /worklet/{id}",
			"path": map[string]any{"id": "ENG/42"}}, "GET", "/worklet/ENG%2F42", ""},
		{read, map[string]any{"route": "GET /worklet/files/{project}/{path...}",
			"path": map[string]any{"project": "ENG", "path": "notes/q 3.md"}},
			"GET", "/worklet/files/ENG/notes/q%203.md", ""},
		{read, map[string]any{"route": "GET /query/{what}", "path": map[string]any{"what": "budgets"},
			"cursor": "bmV4dA"}, "GET", "/query/budgets", "cursor=bmV4dA"},
		{read, map[string]any{"route": "GET /query/{what}", "path": map[string]any{"what": "budgets"},
			"query": map[string]any{"limit": "5", "kinds": []any{"a", "b"}}},
			"GET", "/query/budgets", "kinds=a&kinds=b&limit=5"},
		{change, map[string]any{"route": catalog.ActRoute,
			"path": map[string]any{"tool": "merge_work_item"}, "body": map[string]any{"args": map[string]any{}}},
			"POST", "/operator/act/merge_work_item", ""},
	} {
		req, err := c.tool.Request(c.args)
		if err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		u, _ := req.URL()
		if req.Method != c.method || u.EscapedPath() != c.path || u.RawQuery != c.rawQ {
			t.Errorf("%v built %s %s?%s, want %s %s?%s", c.args, req.Method, u.EscapedPath(),
				u.RawQuery, c.method, c.path, c.rawQ)
		}
	}
	for name, c := range map[string]struct {
		tool catalog.Tool
		args map[string]any
	}{
		"a URL":            {read, map[string]any{"route": "GET https://example.com/x"}},
		"a route not held": {read, map[string]any{"route": "GET /secrets"}},
		"a write as a read": {read, map[string]any{"route": "PATCH /config",
			"body": map[string]any{}}},
		"a read as a write": {change, map[string]any{"route": "GET /config"}},
		"a missing value":   {read, map[string]any{"route": "GET /worklet/{id}"}},
		"a value for nothing": {read, map[string]any{"route": "GET /config",
			"path": map[string]any{"id": "x"}}},
		"a dot segment": {read, map[string]any{"route": "GET /worklet/files/{project}/{path...}",
			"path": map[string]any{"project": "ENG", "path": "../secrets"}}},
		"a dot value": {read, map[string]any{"route": "GET /worklet/{id}",
			"path": map[string]any{"id": ".."}}},
		"an act tool not the person's": {change, map[string]any{"route": catalog.ActRoute,
			"path": map[string]any{"tool": "write_work_catalogue"}, "body": map[string]any{}}},
		"a human-only route": {change, map[string]any{"route": "POST /iam/invitations",
			"body": map[string]any{}}},
		"a read with a body": {read, map[string]any{"route": "GET /config",
			"body": map[string]any{"x": 1}}},
		"a HEAD": {read, map[string]any{"route": "HEAD /worklet/{id}",
			"path": map[string]any{"id": "ENG-42"}}},
		"a change with a cursor": {change, map[string]any{"route": "PATCH /config",
			"body": map[string]any{}, "cursor": "bmV4dA"}},
		"a change selecting fields": {change, map[string]any{"route": "PATCH /config",
			"body": map[string]any{}, catalog.SelectArgument: []any{"name"}}},
	} {
		if req, err := c.tool.Request(c.args); err == nil {
			t.Errorf("%s was built: %s %s", name, req.Method, req.Path)
		} else if !errors.Is(err, catalog.ErrInvalidArguments) {
			t.Errorf("%s was refused with %v, not as invalid arguments", name, err)
		}
	}
}

// A PATH VALUE IS SENT AS ITS TITLE SHOWS IT: trimmed, so the request carries
// what the card and the step name, and a value holding a character nobody sees
// (a line break inside it, a zero-width space) is refused before anything is
// sent, its title showing the character. Mutation: send a value untrimmed, let
// a format character through, or title it as the plain word, and this fails.
func TestAPathValueIsSentAsItsTitleShowsIt(t *testing.T) {
	t.Parallel()
	_, read, _ := generic(t, admin)
	const route = "GET /worklet/{id}"
	for value, want := range map[string]string{
		" ENG-42\n":        "/worklet/ENG-42",
		"\tENG-42 ":        "/worklet/ENG-42",
		"ENG\u00a042":      "/worklet/ENG%C2%A042",
		"notes and plans ": "/worklet/notes%20and%20plans",
	} {
		req, err := read.Request(map[string]any{"route": route, "path": map[string]any{"id": value}})
		if err != nil {
			t.Errorf("%q: %v", value, err)
			continue
		}
		u, _ := req.URL()
		if u.EscapedPath() != want {
			t.Errorf("%q was sent to %s, want %s", value, u.EscapedPath(), want)
		}
		sent, _ := url.PathUnescape(strings.TrimPrefix(u.EscapedPath(), "/worklet/"))
		if got, shown := catalog.RequestTitle(route, map[string]string{"id": value}),
			catalog.RequestTitle(route, map[string]string{"id": sent}); got != shown {
			t.Errorf("%q is titled %q, and the value it sent %q", value, got, shown)
		}
	}
	if got := catalog.RequestTitle(route, map[string]string{"id": "ENG\u00a042"}); !strings.Contains(got, `"ENG\u00a042"`) {
		t.Errorf("a value with a space nobody tells apart is titled %q, want it spelled out", got)
	}
	for _, value := range []string{"ENG-42\u200b", "ENG\n42", "ENG\u202842", "ENG\u00ad42"} {
		if req, err := read.Request(map[string]any{"route": route,
			"path": map[string]any{"id": value}}); err == nil {
			t.Errorf("%q was sent to %s", value, req.Path)
		} else if !errors.Is(err, catalog.ErrInvalidArguments) || !strings.Contains(err.Error(), "{id}") {
			t.Errorf("%q was refused with %v, want invalid arguments naming {id}", value, err)
		}
		if got := catalog.RequestTitle(route, map[string]string{"id": value}); !strings.Contains(got,
			strconv.Quote(value)) {
			t.Errorf("%q is titled %q, which hides what was refused", value, got)
		}
	}
}

// resource is a turn grant answering GET path with doc under etag, and 404
// for anything else.
func resource(path, etag string, doc any) proposal.Read {
	return func(_ context.Context, r exec.Request) (exec.Response, error) {
		if r.Method != http.MethodGet || r.Path != path {
			return exec.Response{Status: http.StatusNotFound,
				Body: []byte(`{"error":"not_found"}`)}, nil
		}
		body, _ := json.Marshal(doc)
		h := http.Header{}
		if etag != "" {
			h.Set("ETag", etag)
		}
		return exec.Response{Status: http.StatusOK, Header: h, Body: body}, nil
	}
}

// genericTexts are phrases as their words, for comparing a list's items.
func genericTexts(phrases []wire.Phrase) []string {
	out := make([]string, len(phrases))
	for i, p := range phrases {
		out[i] = p.Text()
	}
	return out
}

// rows are a preview's changes by field.
func rows(p proposal.Preview) map[string]wire.Change {
	out := map[string]wire.Change{}
	for _, c := range p.Changes {
		out[c.Field] = c
	}
	return out
}

// A GENERIC CHANGE IS PREVIEWED FROM THE RESOURCE AS IT IS NOW.
//
// A PATCH is merged onto the representation its path reads (RFC 7396, `null`
// deleting), and only the fields that move are rows; records in a list are
// matched by their identity, so one added seat is one added member. The
// request and its redacted body are the card's technical details, never a
// row. A strong entity tag becomes the If-Match; with no tag, a version field
// binds the change, which the approval re-reads. A DELETE shows what it
// removes, a POST what it creates, a change that moves nothing is refused,
// and the verb's step-up is on the card. Mutation: diff the body instead of
// the merged document, match lists by position, or drop the revision, and a
// case here fails.
func TestAGenericChangeIsPreviewedFromTheResource(t *testing.T) {
	t.Parallel()
	_, _, change := generic(t, admin)
	document := map[string]any{"name": "Acme", "mission": "Make every invoice add up.",
		"turn_engine": map[string]any{"max_iterations": 16, "temperature": 0.2},
		"roles":       []any{map[string]any{"handle": "ceo", "name": "CEO"}},
		"labels":      []any{"billing", "core"}}
	read := resource("/config", `"rev-7"`, document)
	secret := "ghp_" + strings.Repeat("b", 36)
	p, err := change.Preview(t.Context(), read, wednesday, map[string]any{
		"route": "PATCH /config", "body": map[string]any{
			"turn_engine": map[string]any{"max_iterations": 32, "temperature": nil},
			"roles": []any{map[string]any{"handle": "ceo", "name": "CEO"},
				map[string]any{"handle": "crewlet-swe", "name": "crewlet-swe",
					"responsibilities": []any{"Build", "Review"}}},
			"labels":   []any{"billing", "growth"},
			"_summary": "raise the cap with " + secret}})
	if err != nil {
		t.Fatal(err)
	}
	got := rows(p)
	for field, want := range map[string]struct {
		kind     wire.ChangeKind
		from, to string
	}{
		"turn_engine.max_iterations":         {wire.ChangeChanged, "16", "32"},
		"turn_engine.temperature":            {wire.ChangeRemoved, "0.2", ""},
		"roles.crewlet-swe.name":             {wire.ChangeAdded, "", "crewlet-swe"},
		"roles.crewlet-swe.responsibilities": {wire.ChangeAdded, "", "Build, Review"},
		"labels":                             {wire.ChangeChanged, "billing, core", "billing, growth"},
		"_summary":                           {wire.ChangeAdded, "", "raise the cap with [REDACTED:github-token]"},
	} {
		c, ok := got[field]
		if !ok || c.Kind != want.kind || c.From.Text() != want.from || c.To.Text() != want.to {
			t.Errorf("row %s is %+v, want %+v", field, c, want)
		}
	}
	// A LIST OF PLAIN VALUES IS DRAWN AS A LIST, never a word diff of its
	// joined line: its items ride beside the line, on each side it has.
	if c := got["roles.crewlet-swe.responsibilities"]; !slices.Equal(genericTexts(c.Items), []string{"Build", "Review"}) {
		t.Errorf("an added list carries the items %q", genericTexts(c.Items))
	}
	if c := got["labels"]; !slices.Equal(genericTexts(c.FromItems), []string{"billing", "core"}) ||
		!slices.Equal(genericTexts(c.Items), []string{"billing", "growth"}) {
		t.Errorf("a changed list carries the items %q to %q", genericTexts(c.FromItems), genericTexts(c.Items))
	}
	for _, untouched := range []string{"name", "mission", "roles.ceo.name"} {
		if _, ok := got[untouched]; ok {
			t.Errorf("the preview shows %s, which the change leaves alone", untouched)
		}
	}
	if p.Technical == nil || p.Technical.Method != http.MethodPatch || p.Technical.Path != "/config" ||
		strings.Contains(p.Technical.Body, secret) ||
		!strings.Contains(p.Technical.Body, `"max_iterations": 32`) {
		t.Errorf("the card's technical details are %+v, not the request redacted", p.Technical)
	}
	for field := range got {
		if strings.HasPrefix(field, "request") && field != "request.summary" {
			t.Errorf("the request is a row (%s), not the technical details", field)
		}
	}
	if p.Title != "Change company configuration" || p.Risk != "" {
		t.Errorf("the change is titled %q at risk %q", p.Title, p.Risk)
	}
	if p.Act != string(authz.ActionOrgWrite) || !p.StepUp {
		t.Errorf("the change is decided by %q, step-up %v", p.Act, p.StepUp)
	}
	req := proposal.RequestOf(proposalOf(p))
	if req.IfMatch != `"rev-7"` || !strings.Contains(string(req.Body), secret) {
		t.Errorf("the approval would send If-Match %q and the body %s: the request is the "+
			"call's own, bound to the tag it was shown against", req.IfMatch, req.Body)
	}

	// A VERSION FIELD, where no tag is answered, re-read by the approval.
	project := map[string]any{"key": "ENG", "name": "Engine", "version": 4}
	p, err = change.Preview(t.Context(), resource("/worklet/projects/ENG", "", project),
		wednesday, map[string]any{"route": "PUT /worklet/projects/{key}",
			"path": map[string]any{"key": "ENG"},
			"body": map[string]any{"key": "ENG", "name": "Engine room", "version": 4}})
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceRevision != "resource:/worklet/projects/ENG@version=4" ||
		proposal.RequestOf(proposalOf(p)).IfMatch != "" {
		t.Errorf("the project change is bound to %q", p.SourceRevision)
	}
	project["version"] = 5
	if now, err := catalog.Revision(t.Context(), resource("/worklet/projects/ENG", "", project),
		p.SourceRevision); err != nil || now == p.SourceRevision {
		t.Errorf("a moved project re-read as %q (%v)", now, err)
	}

	// A DELETE, a POST, and a change that moves nothing.
	p, err = change.Preview(t.Context(), resource("/worklet/items/ENG-1", "", nil), wednesday,
		map[string]any{"route": "DELETE /worklet/items/{key}", "path": map[string]any{"key": "ENG-1"}})
	if err != nil || rows(p)["removes"].To.Text() != "Item ENG-1" || p.Title != "Delete item ENG-1" ||
		p.Risk != wire.RiskDestructive || p.Summary.Text() != "This deletes item ENG-1." || len(p.Note) == 0 {
		t.Errorf("a delete of a resource nothing reads previews %+v, %v", p, err)
	}
	p, err = change.Preview(t.Context(), read, wednesday, map[string]any{
		"route": "POST /worklet/items", "body": map[string]any{"title": "Ship it"}})
	if err != nil || rows(p)["title"].Kind != wire.ChangeAdded || p.SourceRevision != "" {
		t.Errorf("a create previews %+v, %v", p, err)
	}
	if _, err = change.Preview(t.Context(), read, wednesday, map[string]any{
		"route": "PATCH /config", "body": map[string]any{"name": "Acme"}}); !errors.Is(err,
		catalog.ErrInvalidArguments) {
		t.Errorf("a change that moves nothing previewed: %v", err)
	}
}

// A CALL ON THE ACT ROUTE IS TITLED BY ITS TOOL, AND ONE A CURATED WRITE
// MAKES IS THAT WRITE'S.
//
// The act route's tool alone decides what changes, so the generic card is the
// call: titled by the tool as a person writes it (initialisms kept), approved
// by its verb, arguments shown as sent, never as a create's added values. A
// call a curated write makes is refused naming the write; one sending an
// argument no curated write takes stays the generic change's; a body the
// route would refuse is refused before any card. Mutation: title the act
// route as a create, draw arguments as added or label them by `args`, spell
// DM as a word, or let the generic change propose a room's membership, and a
// case here fails.
func TestACallOnTheActRouteIsTitledByItsTool(t *testing.T) {
	t.Parallel()
	react, members, update := string(authz.ActionChatReact), string(authz.ActionChatMembers),
		string(authz.ActionWorkUpdate)
	open := string(authz.ActionChatOpenDM)
	_, _, change := generic(t, admin, react, members, update, open)
	call := func(tool string, args map[string]any) map[string]any {
		return map[string]any{"route": catalog.ActRoute, "path": map[string]any{"tool": tool},
			"body": map[string]any{"args": args}}
	}
	reaction := call(react, map[string]any{"channel": "c1", "message_id": "m1", "emoji": "tada"})
	p, err := change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday, reaction)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "React to message" || p.ApproveLabel != "Approve and react" || p.Act != react ||
		p.Risk != "" {
		t.Errorf("a reaction is titled %q, approved by %q, decided by %q at risk %q", p.Title,
			p.ApproveLabel, p.Act, p.Risk)
	}
	if step := change.StepLabel(reaction, cards.Options{}); step != "Preparing react to message" {
		t.Errorf("a reaction is prepared in the step %q", step)
	}
	for _, c := range p.Changes {
		if c.Kind != wire.ChangeFact {
			t.Errorf("row %s is %s, want the argument as sent", c.Field, c.Kind)
		}
	}
	if emoji := rows(p)["args.emoji"]; emoji.To.Text() != "tada" || emoji.Label != "Emoji" {
		t.Errorf("the reaction's emoji is shown as %+v", emoji)
	}
	if id := rows(p)["args.message_id"]; id.To.Text() != "m1" || id.Label != "Message ID" {
		t.Errorf("the reaction's message is shown as %+v", id)
	}
	// A TOOL'S NAME IS SAID AS A PERSON WRITES IT, an initialism in it
	// included.
	p, err = change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday,
		call(open, map[string]any{"to": []any{"ada"}}))
	if err != nil || p.Title != "Open DM" || p.ApproveLabel != "Approve and open" {
		t.Errorf("opening a conversation is titled %q, approved by %q (%v)", p.Title,
			p.ApproveLabel, err)
	}
	// A CALL THAT SENDS NOTHING still shows that it is the whole call.
	p, err = change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday,
		call(react, map[string]any{}))
	if err != nil || len(p.Changes) != 1 || p.Changes[0].Label != "Details" ||
		p.Changes[0].To.Text() != "None" {
		t.Errorf("a call sending no argument previews %+v (%v)", p.Changes, err)
	}
	_, err = change.Request(call(members, map[string]any{"channel": "c1",
		"members": []any{map[string]any{"handle": "pm"}}}))
	if !errors.Is(err, catalog.ErrInvalidArguments) ||
		!strings.Contains(err.Error(), "set_chat_room_members") {
		t.Errorf("a room's whole membership through the generic change answered %v", err)
	}
	if _, err := change.Request(call(update, map[string]any{"item": "ENG-1",
		"if_match": 3, "status": "done"})); !errors.Is(err, catalog.ErrInvalidArguments) ||
		!strings.Contains(err.Error(), "update_task") {
		t.Errorf("a task change update_task makes answered %v", err)
	}
	if _, err := change.Request(call(update, map[string]any{"item": "ENG-1",
		"checklist": []any{"Write it"}})); err != nil {
		t.Errorf("a task change only the generic change makes was refused: %v", err)
	}
	// THE ROUTE'S OWN SHAPE: arguments sent beside `args` rather than in it
	// are refused before any card, not by the route once approved.
	if _, err := change.Request(map[string]any{"route": catalog.ActRoute,
		"path": map[string]any{"tool": react},
		"body": map[string]any{"channel": "c1", "emoji": "tada"}}); !errors.Is(err,
		catalog.ErrInvalidArguments) || !strings.Contains(err.Error(), `"args"`) {
		t.Errorf("a call whose arguments are not its args answered %v", err)
	}
}

// A POST IS NAMED FOR WHAT ITS ROUTE DECLARES IT DOES.
//
// A POST's route says what it does (authz.Policy.Effect) and the card
// follows: a destruction is titled by action and target, destructive, saying
// what goes and that it cannot be undone; a rewrite by action, body and query
// as sent; a question says it changes nothing; a create is titled by what it
// creates, body drawn as added. A target is named by a read where the table
// serves one, never by a path id; an undeclared POST is never a card.
// Mutation: title every POST a create, rate a destruction by its method, draw
// a rewrite's body as added, drop its query, name a record by its id, or draw
// a card for an undeclared POST, and a case fails.
func TestAPostIsNamedForWhatItsRouteDeclares(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "GET /worklet/{id}"},
		{Pattern: "POST /worklet/items/{key}/purge", Action: authz.ActionWorkPurge,
			Effect: authz.EffectDestroys},
		{Pattern: "GET /doclet/pages/{id}", Action: authz.ActionPageRead},
		{Pattern: "POST /doclet/pages/{id}/restore", Action: authz.ActionPageRestore,
			Effect: authz.EffectRewrites},
		{Pattern: "POST /worklet/items/{key}/restore", Action: authz.ActionWorkRead,
			Effect: authz.EffectRewrites},
		{Pattern: "POST /artifacts/checks", Action: authz.ActionArtifactCreate,
			Effect: authz.EffectReads},
		{Pattern: "POST /worklet/items", Action: authz.ActionWorkCreate,
			Effect: authz.EffectCreates},
		{Pattern: "POST /doclet/pages", Action: authz.ActionPageCreate},
	})
	if err != nil {
		t.Fatal(err)
	}
	change := catalog.GenericTools(table, admin, nil)[2]
	preview := func(route string, path, body map[string]any) (proposal.Preview, error) {
		args := map[string]any{"route": route, "path": path}
		if body != nil {
			args["body"] = body
		}
		return change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday, args)
	}

	p, err := preview("POST /worklet/items/{key}/purge", map[string]any{"key": "ENG-1"},
		map[string]any{"reason": "A key was pasted."})
	if err != nil || p.Title != "Purge item ENG-1" || p.ApproveLabel != "Approve and purge" ||
		p.Risk != wire.RiskDestructive || p.Summary.Text() != "This purges item ENG-1." ||
		p.Note.Text() != "This cannot be undone from Ask Crewlet." {
		t.Errorf("a purge reads %q / %q at risk %q: %q %q (%v)", p.Title, p.ApproveLabel, p.Risk,
			p.Summary.Text(), p.Note.Text(), err)
	}
	if reason := rows(p)["reason"]; reason.Kind != wire.ChangeFact ||
		reason.To.Text() != "A key was pasted." {
		t.Errorf("the purge's reason is shown as %+v", reason)
	}

	// WHAT A POST ACTS ON IS NAMED BY A READ OF IT, the record the answer
	// holds beside facts about it, and in neutral words where nothing names
	// it, never by the id its path carries.
	const page = "7f3c2a9e-4b1d-4c8e-9a6f-2d5e8b1c0a47"
	restore := map[string]any{"route": "POST /doclet/pages/{id}/restore",
		"path": map[string]any{"id": page}}
	p, err = change.Preview(t.Context(), resource("/doclet/pages/"+page, "", map[string]any{
		"page": map[string]any{"id": page, "title": "Runbook"}, "revision": 4}), wednesday, restore)
	if err != nil || p.Title != "Restore page Runbook" || len(p.Changes) != 1 ||
		p.Changes[0].To.Text() != "Page Runbook" {
		t.Errorf("a named page's restore reads %q with %+v (%v)", p.Title, p.Changes, err)
	}
	p, err = change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday, restore)
	if err != nil || p.Title != "Restore the page" || p.Changes[0].To.Text() != "The page" {
		t.Errorf("an unread page's restore reads %q with %+v (%v)", p.Title, p.Changes, err)
	}

	p, err = preview("POST /worklet/items/{key}/restore", map[string]any{"key": "ENG-1"}, nil)
	if err != nil || p.Title != "Restore item ENG-1" || p.ApproveLabel != "Approve and restore" ||
		p.Risk != "" || len(p.Changes) != 1 || p.Changes[0].To.Text() != "Item ENG-1" {
		t.Errorf("a restore reads %q at risk %q with %+v (%v)", p.Title, p.Risk, p.Changes, err)
	}

	p, err = preview("POST /artifacts/checks", nil, map[string]any{"title": "Q3 deck"})
	if err != nil || p.Title != "Check an artifact's files" || p.Risk != "" ||
		!strings.Contains(p.Note.Text(), "changes nothing") || rows(p)["title"].Kind != wire.ChangeFact {
		t.Errorf("a check reads %q: %q with %+v (%v)", p.Title, p.Note.Text(), p.Changes, err)
	}

	p, err = preview("POST /worklet/items", nil, map[string]any{"title": "Ship it"})
	if err != nil || p.Title != "Create item Ship it" || p.ApproveLabel != "Approve and create" ||
		p.Risk != "" || rows(p)["title"].Kind != wire.ChangeAdded {
		t.Errorf("a create reads %q / %q at risk %q with %+v (%v)", p.Title, p.ApproveLabel,
			p.Risk, p.Changes, err)
	}

	_, err = preview("POST /doclet/pages", nil, map[string]any{"title": "Runbook"})
	if !errors.Is(err, catalog.ErrInvalidArguments) {
		t.Errorf("a POST that says nothing of what it does previewed: %v", err)
	}
}

// WHOEVER APPROVES A NODE'S RESTART READS WHAT IT DOES TO THE COMPANY, and reads that
// it waits for nothing, or goes in spite of the fleet, where that is what they approve. A
// drained node keeps serving, so forcing one never stops the company writing, nor loses it
// a message. A stopped one is down until somebody starts it, with what its agents left on its
// machine. A restart also starts a node whose engine can't run, and a start does that alone:
// nobody approves it for fear of what a restart does.
//
// Mutations: say one sentence whatever the query asks for; say a drain or a stop as a restart, or
// its forcing as a restart's; leave out what a stop waits for, or puts out of reach; say a
// restart's note of none, or of all; say a start as a restart.
func TestANodeOrdersApprovalSaysWhatTheNodeDoes(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "POST /fleet/restart/{node}", Action: authz.ActionFleetOperate,
			Effect: authz.EffectRewrites},
		{Pattern: "POST /fleet/drain/{node}", Action: authz.ActionFleetOperate,
			Effect: authz.EffectRewrites},
		{Pattern: "POST /fleet/stop/{node}", Action: authz.ActionFleetOperate,
			Effect: authz.EffectRewrites},
		{Pattern: "POST /fleet/start/{node}", Action: authz.ActionFleetOperate,
			Effect: authz.EffectRewrites},
	})
	if err != nil {
		t.Fatal(err)
	}
	change := catalog.GenericTools(table, admin, nil)[1] // the table holds no read
	for _, c := range []struct {
		op, title string
		query     map[string]any
		says      []string
		not       []string
		notes     string
	}{
		{op: "restart", title: "Restart node node-b",
			says: []string{"finishes the turns", "goes down and starts again"},
			not:  []string{"run those again", "although", "boxes"}, notes: "and is started at once"},
		{op: "restart", title: "Restart node node-b", query: map[string]any{"now": "true"},
			says: []string{"ends the turns", "run those again"}, not: []string{"although"}, notes: "and is started at once"},
		{op: "restart", title: "Restart node node-b", query: map[string]any{"force": "true"},
			says:  []string{"although another node is away", "unable to write", "lose for good", "leave this node down"},
			notes: "and is started at once"},
		{op: "drain", title: "Drain node node-b", query: map[string]any{"force": "true"},
			says: []string{"finishes the turns", "takes no work until it is restarted",
				"although another node is away"},
			not: []string{"goes down", "unable to write", "lose for good", "this node down"}},
		{op: "stop", title: "Stop node node-b",
			says: []string{"finishes the turns", "what agents run in boxes there", "stays down until somebody starts it"},
			not:  []string{"starts again", "although", "run those again"}, notes: "uncommitted changes"},
		{op: "stop", title: "Stop node node-b", query: map[string]any{"now": "true", "force": "true"},
			says: []string{"ends the turns", "in boxes there where they are", "run those again", "unable to write",
				"no other node does what it does", "undone until it is started"},
			not: []string{"wouldn't start again"}, notes: "uncommitted changes"},
		{op: "start", title: "Start node node-b",
			says: []string{"If somebody stopped it", "its engine can't run", "started now", "An engine that runs is left as it is"},
			not:  []string{"goes down", "turns", "seats"}},
	} {
		query := map[string]any{"confirm": "node-b"}
		maps.Copy(query, c.query)
		p, err := change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday, map[string]any{
			"route": "POST /fleet/" + c.op + "/{node}", "path": map[string]any{"node": "node-b"},
			"query": query})
		if err != nil || p.Title != c.title || p.Risk != "" {
			t.Errorf("%s with %v reads %q at risk %q (%v)", c.op, c.query, p.Title, p.Risk, err)
			continue
		}
		if note := p.Note.Text(); !strings.Contains(note, c.notes) || c.notes == "" && note != "" {
			t.Errorf("%s with %v notes %q, want %q in it, or nothing", c.op, c.query, note, c.notes)
		}
		for _, words := range c.says {
			if !strings.Contains(p.Summary.Text(), words) {
				t.Errorf("%s with %v says %q, want %q in it", c.op, c.query, p.Summary.Text(), words)
			}
		}
		for _, words := range c.not {
			if strings.Contains(p.Summary.Text(), words) {
				t.Errorf("%s with %v says %q, want no %q in it", c.op, c.query, p.Summary.Text(), words)
			}
		}
	}
}

// WHOEVER APPROVES THAT A STORE IS GIVEN UP READS WHICH ONE, and what becomes of the company's files without it, as the engine answered when it was
// asked: that is a destruction. One that the engine doesn't give up is no card at all.
//
// Mutations: call it by its route; leave out what is lost, or what it does; call it harmless; say of the fleet's own store that nothing is deleted there;
// make a card of a refusal.
func TestAGivenUpStoreSaysWhatBecomesOfTheFiles(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "POST /objects/give-up", Action: authz.ActionFleetOperate, Effect: authz.EffectDestroys, DryRun: true}})
	if err != nil {
		t.Fatal(err)
	}
	change := catalog.GenericTools(table, admin, nil)[1] // the table holds no read
	const store, files = "s3:https://s3.example.com/files/", "Not in the broker's own bucket yet: 2 files. What it doesn't give back is lost."
	args := map[string]any{"route": "POST /objects/give-up", "query": map[string]any{"store": store, "confirm": store}}
	p, err := change.Preview(t.Context(), func(_ context.Context, r exec.Request) (exec.Response, error) {
		if r.Path != "/objects/give-up" || r.Query.Get("dry_run") != "true" || r.Query.Get("store") != store {
			t.Errorf("the engine is asked %s %s?%s", r.Method, r.Path, r.Query.Encode())
		}
		return exec.Response{Status: http.StatusOK, Body: []byte(`{"store":"` + store + `","again":false,"files":"` + files + `"}`)}, nil
	}, wednesday, args)
	if err != nil || p.Title != "Give up the object store "+store || p.ApproveLabel != "Approve and give up" || p.Risk != wire.RiskDestructive ||
		p.Summary.Text() != "This has the company's files go on without that store. "+files || !strings.Contains(p.Note.Text(), "Nothing is deleted in that store") {
		t.Errorf("it reads %q / %q at risk %q, says %q, and notes %q (%v)", p.Title, p.ApproveLabel, p.Risk, p.Summary.Text(), p.Note.Text(), err)
	}
	p, err = change.Preview(t.Context(), func(context.Context, exec.Request) (exec.Response, error) {
		return exec.Response{Status: http.StatusOK, Body: []byte(`{"store":"nats","again":false,"files":"Every file is there."}`)}, nil
	}, wednesday, map[string]any{"route": "POST /objects/give-up", "query": map[string]any{"store": "nats", "confirm": "nats"}})
	if err != nil || !strings.Contains(p.Note.Text(), "what is left there is deleted then") || strings.Contains(p.Note.Text(), "Nothing is deleted") {
		t.Errorf("of the fleet's own store it notes %q (%v)", p.Note.Text(), err)
	}
	var refused *catalog.PreviewRefusal
	if _, err = change.Preview(t.Context(), func(context.Context, exec.Request) (exec.Response, error) {
		return exec.Response{Status: http.StatusConflict, Body: []byte(`{"error":"object_store_not_left","detail":"The company's new files go there."}`)}, nil
	}, wednesday, args); !errors.As(err, &refused) || !strings.Contains(err.Error(), "The company's new files go there.") {
		t.Errorf("one that the engine doesn't give up is previewed: %v", err)
	}
}

// WHOEVER APPROVES A RENEWAL OF THE KEY READS WHAT FOLLOWS FROM IT, which takes nothing away and leaves them nothing to do.
//
// Mutations: call it by its route; leave out what follows.
func TestARenewalOfTheKeySaysWhatFollows(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "POST /secrets/rekey", Action: authz.ActionFleetOperate, Effect: authz.EffectRewrites}})
	if err != nil {
		t.Fatal(err)
	}
	change := catalog.GenericTools(table, admin, nil)[1] // the table holds no read
	p, err := change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday, map[string]any{"route": "POST /secrets/rekey"})
	if err != nil || p.Title != "Renew the company's encryption key" || p.ApproveLabel != "Approve and renew" || p.Risk != "" ||
		!strings.Contains(p.Summary.Text(), "used once every node has it") || !strings.Contains(p.Note.Text(), "older ones are kept") {
		t.Errorf("it reads %q / %q at risk %q, says %q, and notes %q (%v)", p.Title, p.ApproveLabel, p.Risk, p.Summary.Text(), p.Note.Text(), err)
	}
}

// WHOEVER APPROVES A NODE'S REMOVAL READS WHAT IT COMES TO, as the engine answered when it was asked: what other nodes are given first, whether
// the node works or is down already, what the company loses with it, and that it was under way already. It is a destruction that can be
// taken back, and having the node back is none. One that the engine refuses is no card at all.
//
// Mutations: say one sentence whatever the engine answered; leave out what is lost, or say so where it was only asked for; call it final; make
// a card of a refusal.
func TestANodesRemovalSaysWhatItComesTo(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "POST /fleet/remove/{node}", Action: authz.ActionFleetOperate, Effect: authz.EffectDestroys, DryRun: true},
		{Pattern: "POST /fleet/readmit/{node}", Action: authz.ActionFleetOperate, Effect: authz.EffectRewrites},
	})
	if err != nil {
		t.Fatal(err)
	}
	change := catalog.GenericTools(table, admin, nil)[1] // the table holds no read
	for name, tc := range map[string]struct {
		answers   string
		with      string // what is asked for beside
		says, not []string
	}{
		"one that works": {answers: `{"removal":{"copies":3},"again":false,"runs":true,"bytes":12582912,"warnings":["Only node-a and node-c are left."]}`,
			says: []string{"given 3 copies of streams that it keeps first, 12 MiB in all. It finishes the turns", "in boxes there", "the others do without it"},
			not:  []string{"only this node", "run those turns again", "already"}},
		"one that keeps nothing for others, at once": {answers: `{"removal":{"copies":0},"again":false,"runs":true,"bytes":0,"warnings":[]}`,
			with: "now", says: []string{"node node-b. It ends the turns", "run those turns again", "the others do without it"}, not: []string{"given", "only this node"}},
		"one whose role nobody else has": {answers: `{"removal":{"copies":0,"without_roles":true},"again":false,"runs":true,"bytes":0,"warnings":[]}`,
			with: "without_roles", says: []string{"It finishes the turns", "does without what only this node does"}, not: []string{"lost for good"}},
		"one whose roles others have, whatever was asked for": {answers: `{"removal":{"copies":0,"without_roles":false},"again":false,"runs":true,"bytes":0,"warnings":[]}`,
			with: "without_roles", says: []string{"It finishes the turns"}, not: []string{"only this node"}},
		"one that is down": {answers: `{"removal":{"copies":0},"again":false,"runs":false,"bytes":0,"warnings":[]}`,
			says: []string{"It is down already", "nobody can start it until"}, not: []string{"finishes", "given", "only this node"}},
		"one that is down, with what it alone has": {answers: `{"removal":{"copies":0,"without_copies":true},"again":false,"runs":false,"bytes":0,"warnings":[]}`,
			with: "without_copies", says: []string{"It is down already", "Whatever only this node has is lost for good."}, not: []string{"does without what"}},
		"one that is being removed": {answers: `{"removal":{"copies":2,"without_copies":true},"again":true,"runs":false,"bytes":0,"warnings":[]}`,
			says: []string{"under way already, and this changes nothing"}, not: []string{"finishes", "down already", "lost for good"}},
		"one that is being removed, hurried": {answers: `{"removal":{"copies":2},"again":true,"runs":false,"bytes":0,"warnings":[]}`, with: "now",
			says: []string{"under way already. From now on it waits neither for the turns"}, not: []string{"changes nothing", "down already"}},
		"one that is being removed, and goes on without what it alone has": {answers: `{"removal":{"copies":0,"without_copies":true},"again":true,"runs":false,"bytes":0,"warnings":[]}`,
			with: "without_copies", says: []string{"under way already, and goes on. Whatever only this node has is lost for good."}, not: []string{"changes nothing", "turns"}},
	} {
		query := map[string]any{"confirm": "node-b"}
		if tc.with != "" {
			query[tc.with] = "true"
		}
		p, err := change.Preview(t.Context(), func(_ context.Context, r exec.Request) (exec.Response, error) {
			if r.Path != "/fleet/remove/node-b" || r.Query.Get("dry_run") != "true" {
				t.Errorf("%s: the engine is asked %s %s?%s", name, r.Method, r.Path, r.Query.Encode())
			}
			return exec.Response{Status: http.StatusOK, Body: []byte(tc.answers)}, nil
		}, wednesday, map[string]any{"route": "POST /fleet/remove/{node}", "path": map[string]any{"node": "node-b"}, "query": query})
		if err != nil || p.Title != "Remove node node-b" || p.ApproveLabel != "Approve and remove" || p.Risk != wire.RiskDestructive ||
			!strings.Contains(p.Note.Text(), "have it back later") {
			t.Errorf("%s reads %q / %q at risk %q, noted %q (%v)", name, p.Title, p.ApproveLabel, p.Risk, p.Note.Text(), err)
			continue
		}
		if warned := rows(p)["check.warning.1"].To.Text(); (warned == "Only node-a and node-c are left.") != strings.Contains(tc.answers, "Only") {
			t.Errorf("%s warns %q", name, warned)
		}
		for _, words := range tc.says {
			if !strings.Contains(p.Summary.Text(), words) {
				t.Errorf("%s says %q, want %q in it", name, p.Summary.Text(), words)
			}
		}
		for _, words := range tc.not {
			if strings.Contains(p.Summary.Text(), words) {
				t.Errorf("%s says %q, want no %q in it", name, p.Summary.Text(), words)
			}
		}
	}
	var refused *catalog.PreviewRefusal
	if _, err := change.Preview(t.Context(), func(context.Context, exec.Request) (exec.Response, error) {
		return exec.Response{Status: http.StatusConflict, Body: []byte(`{"error":"node_needed","detail":"One node would be left."}`)}, nil
	}, wednesday, map[string]any{"route": "POST /fleet/remove/{node}", "path": map[string]any{"node": "node-b"},
		"query": map[string]any{"confirm": "node-b"}}); !errors.As(err, &refused) || !strings.Contains(err.Error(), "One node would be left.") {
		t.Errorf("a removal that the engine refuses is previewed: %v", err)
	}
	p, err := change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday, map[string]any{"route": "POST /fleet/readmit/{node}",
		"path": map[string]any{"node": "node-b"}, "query": map[string]any{"confirm": "node-b"}})
	if err != nil || p.Title != "Readmit node node-b" || p.Risk != "" || !strings.Contains(p.Summary.Text(), "once it has caught up") {
		t.Errorf("having it back reads %q at risk %q: %q (%v)", p.Title, p.Risk, p.Summary.Text(), err)
	}
}

// HAVING A NODE KEEP ITS CHANGED SETTINGS IS TITLED BY THE NODE, before what a card too narrow for the whole cuts off, and says
// what it has the node do. One whose id no person reads is "the node".
//
// Mutations: title it by its path, or with the node at the end; say nothing of what isn't undone then.
func TestHavingANodeKeepItsSettingsIsTitledByTheNode(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{{Pattern: "POST /fleet/settings/{node}/keep",
		Action: authz.ActionFleetOperate, Effect: authz.EffectRewrites}})
	if err != nil {
		t.Fatal(err)
	}
	change := catalog.GenericTools(table, admin, nil)[1] // the table holds no read
	for node, title := range map[string]string{
		"node-b":                               "Keep node-b's changed settings",
		"7f3c2a9e-4b1d-4c8e-9a6f-2d5e8b1c0a47": "Keep the node's changed settings",
	} {
		p, err := change.Preview(t.Context(), resource("/nowhere", "", nil), wednesday, map[string]any{
			"route": "POST /fleet/settings/{node}/keep", "path": map[string]any{"node": node}, "query": map[string]any{"confirm": node}})
		if err != nil || p.Title != title || p.ApproveLabel != "Approve and keep" || p.Risk != "" ||
			!strings.Contains(p.Summary.Text(), "doesn't go back to those it had") {
			t.Errorf("%s reads %q / %q at risk %q: %q (%v), want %q", node, p.Title, p.ApproveLabel, p.Risk, p.Summary.Text(), err, title)
		}
	}
}

// A CHAT DESTRUCTION SAYS WHAT GOES, AND FROM WHICH ROOM.
//
// Erase, prune and horizon are verbs nothing undoes (authz.IrreversibleOf),
// so each card is destructive and leads with what goes: an erase counts the
// messages named, each once; a prune says the instant its query cuts at; a
// horizon says how long the room keeps what it holds or that it reverts to the
// company's; one kept for ever is no destruction, and one with no number of
// days says only that it changes the horizon. The room is named by a read
// through the person's grant ("#general"), in neutral words if refused, never
// by id. Mutation: title a chat destruction by its path, rate one by its
// method, count a repeated message twice, drop the prune's query, or name the
// room by its id, and a case here fails.
func TestAChatDestructionSaysWhatGoesAndFromWhichRoom(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "GET /chatlet/channels/{channel_id}", Action: authz.ActionChatRead},
		{Pattern: "POST /chatlet/channels/{channel_id}/erase", Action: authz.ActionChatErase,
			Effect: authz.EffectDestroys},
		{Pattern: "POST /chatlet/channels/{channel_id}/prune", Action: authz.ActionChatPrune,
			Effect: authz.EffectDestroys},
		{Pattern: "PUT /chatlet/channels/{channel_id}/retention", Action: authz.ActionChatRetention},
	})
	if err != nil {
		t.Fatal(err)
	}
	change := catalog.GenericTools(table, admin, nil)[2]
	const room = "7f3c2a9e-4b1d-4c8e-9a6f-2d5e8b1c0a47"
	general := resource("/chatlet/channels/"+room, "", map[string]any{
		"channel": map[string]any{"id": room, "kind": "public", "name": "general"}})
	refused := func(context.Context, exec.Request) (exec.Response, error) {
		return exec.Response{Status: http.StatusForbidden, Body: []byte(`{"error":"forbidden"}`)}, nil
	}
	preview := func(read proposal.Read, route string, query, body map[string]any) proposal.Preview {
		t.Helper()
		args := map[string]any{"route": route, "path": map[string]any{"channel_id": room}}
		if query != nil {
			args["query"] = query
		}
		if body != nil {
			args["body"] = body
		}
		p, err := change.Preview(t.Context(), read, wednesday, args)
		if err != nil {
			t.Fatalf("%s: %v", route, err)
		}
		for _, words := range []string{p.Title, p.Summary.Text(), p.Note.Text()} {
			if strings.Contains(words, room) {
				t.Errorf("%s names the room by its id: %q", route, words)
			}
		}
		return p
	}
	const undone = "This cannot be undone from Ask Crewlet."

	p := preview(general, "POST /chatlet/channels/{channel_id}/erase",
		map[string]any{"confirm": "2"},
		map[string]any{"message_ids": []any{"m1", "m2", "m1"}, "reason": "A key was pasted."})
	if p.Title != "Erase 2 messages from #general" || p.ApproveLabel != "Approve and erase" ||
		p.Risk != wire.RiskDestructive ||
		p.Summary.Text() != "This erases 2 messages from #general for good." || p.Note.Text() != undone {
		t.Errorf("an erase reads %q / %q at risk %q: %q %q", p.Title, p.ApproveLabel, p.Risk,
			p.Summary.Text(), p.Note.Text())
	}
	// THE ROOM IS A REF, by its id, shown as its name, opening the room.
	if refs := p.Summary.Refs(); len(refs) != 1 || refs[0].Kind != wire.ResourceRoom ||
		refs[0].ID != room || refs[0].Name != "#general" || refs[0].Open == nil ||
		refs[0].Open.Href != "#/chatlet/"+room {
		t.Errorf("the erase's summary names %+v", refs)
	}
	if ids := rows(p)["message_ids"]; ids.Kind != wire.ChangeFact || len(ids.Items) != 3 {
		t.Errorf("the erase's messages are shown as %+v", ids)
	}
	if confirm := rows(p)["query.confirm"]; confirm.Kind != wire.ChangeFact || confirm.To.Text() != "2" {
		t.Errorf("the erase's confirmation is shown as %+v", confirm)
	}
	p = preview(refused, "POST /chatlet/channels/{channel_id}/erase", nil,
		map[string]any{"message_ids": []any{"m1"}, "reason": "A key was pasted."})
	if refs := p.Summary.Refs(); len(refs) != 0 {
		t.Errorf("a room the person may not read is named as %+v", refs)
	}
	if p.Title != "Erase a message from the room" ||
		p.Summary.Text() != "This erases a message from the room for good." {
		t.Errorf("an erase in a room the person may not read reads %q: %q", p.Title, p.Summary.Text())
	}

	p = preview(general, "POST /chatlet/channels/{channel_id}/prune",
		map[string]any{"cutoff": "2031-01-01T00:00:00Z", "confirm": "2031-01-01T00:00:00Z"}, nil)
	if p.Title != "Delete what #general said before 1 January 2031" ||
		p.ApproveLabel != "Approve and delete" || p.Risk != wire.RiskDestructive ||
		p.Summary.Text() != "This deletes everything said in #general before 1 January 2031 for good." ||
		p.Note.Text() != undone {
		t.Errorf("a prune reads %q / %q at risk %q: %q %q", p.Title, p.ApproveLabel, p.Risk,
			p.Summary.Text(), p.Note.Text())
	}
	if cutoff := rows(p)["query.cutoff"]; cutoff.Kind != wire.ChangeFact ||
		cutoff.To.Text() != "2031-01-01T00:00:00Z" {
		t.Errorf("the prune's cutoff is shown as %+v", cutoff)
	}

	for _, c := range []struct {
		days           any
		title, summary string
		risk           wire.ProposalRisk
	}{
		{7, "Keep #general's messages for 7 days", "From now on #general keeps messages " +
			"for 7 days, and anything older is deleted for good.", wire.RiskDestructive},
		{nil, "Return #general to the company's setting", "From now on #general keeps " +
			"messages only as long as the company's setting does, and anything older is " +
			"deleted for good.", wire.RiskDestructive},
		{0, "Keep #general's messages for ever", "", ""},
		{"a week", "Change how long #general keeps messages", "This changes how long " +
			"#general keeps messages, and what it no longer keeps is deleted for good.",
			wire.RiskDestructive},
	} {
		p = preview(general, "PUT /chatlet/channels/{channel_id}/retention", nil,
			map[string]any{"retention_days": c.days})
		if p.Title != c.title || p.Summary.Text() != c.summary || p.Risk != c.risk {
			t.Errorf("a horizon of %v reads %q: %q at risk %q", c.days, p.Title, p.Summary.Text(), p.Risk)
		}
		if days := rows(p)["retention_days"]; c.days == nil && days.To.Text() != "Cleared" {
			t.Errorf("a horizon taken back shows its field as %+v", days)
		}
	}
}

// AN ERASE OF AGENTS' EMAIL SAYS WHAT GOES AND HOW MUCH OF IT: by an address, a conversation, one
// email, a date, what waits to go out or everything, with the number that its route answered when it
// was asked to check.
// The address itself is in the rows alone. What the route refuses is no card at all, such as an
// erase that doesn't repeat how many emails go.
//
// Mutation: title one by its path, or put the address into the title.
func TestAnEraseOfEmailSaysWhatGoes(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "GET /email/status", Action: authz.ActionFleetRead},
		{Pattern: "POST /email/erase", Action: authz.ActionEmailErase, Effect: authz.EffectDestroys, DryRun: true}})
	if err != nil {
		t.Fatal(err)
	}
	change := catalog.GenericTools(table, admin, nil)[2]
	more := false
	check := func(_ context.Context, r exec.Request) (exec.Response, error) {
		if r.Query.Get("dry_run") != "true" || r.Query.Get("confirm") != "14" {
			return exec.Response{Status: http.StatusUnprocessableEntity,
				Body: []byte(`{"error":"invalid","detail":"14 emails would go: repeat the number"}`)}, nil
		}
		return exec.Response{Status: http.StatusOK, Body: []byte(`{"emails":14,"more":` + strconv.FormatBool(more) + `,"agents":["maya"]}`)}, nil
	}
	preview := func(body map[string]any, confirm string) (proposal.Preview, error) {
		return change.Preview(t.Context(), check, wednesday, map[string]any{"route": "POST /email/erase",
			"query": map[string]any{"confirm": confirm}, "body": body})
	}
	for _, c := range []struct {
		body map[string]any
		what string
	}{
		{map[string]any{"address": "tom@customer.example"}, "every email to and from one address"},
		{map[string]any{"thread": "019b5f7e-6c00-7abc-8def-0123456789ab"}, "every email of one conversation"},
		{map[string]any{"id": "019b5f7e-6c00-7abc-8def-0123456789ab"}, "one email"},
		{map[string]any{"older_than": "2031-01-01T00:00:00Z"}, "every email from before 1 January 2031 that nobody waits for any more"},
		{map[string]any{"waiting": true}, "the emails that wait to go out"},
		{map[string]any{"all": true}, "every email of the company's agents"},
	} {
		p, err := preview(c.body, "14")
		if err != nil || p.Title != "Erase "+c.what || p.ApproveLabel != "Approve and erase" || p.Risk != wire.RiskDestructive ||
			p.Summary.Text() != "This erases "+c.what+", 14 by now, for good." || !p.StepUp {
			t.Errorf("an erase of %v reads %q / %q at risk %q: %q (%v)", c.body, p.Title, p.ApproveLabel, p.Risk, p.Summary.Text(), err)
		}
		if at, is := c.body["address"]; is && rows(p)["address"].To.Text() != at {
			t.Errorf("the card doesn't say whose emails go: %+v", rows(p))
		}
	}
	more = true
	if p, err := preview(map[string]any{"all": true}, "14"); err != nil || !strings.Contains(p.Summary.Text(), ", more than 14 by now, for good.") {
		t.Errorf("an erase of more than its route counts reads %q (%v)", p.Summary.Text(), err)
	}
	var refused *catalog.PreviewRefusal
	if _, err := preview(map[string]any{"all": true}, "13"); !errors.As(err, &refused) || !strings.Contains(err.Error(), "14 emails would go") {
		t.Errorf("an erase with another number is previewed: %v", err)
	}
}

// proposalOf is the proposal row a preview would be recorded as, for RequestOf.
func proposalOf(p proposal.Preview) assistantdomain.Proposal {
	return assistantdomain.Proposal{Method: p.Request.Method, Path: p.Request.Path,
		Query: p.Request.Query, Body: p.Request.Body, SourceRevision: p.SourceRevision}
}

// DESCRIBE_API LISTS WHAT THE PERSON MAY USE AND DOCUMENTS ONE ROUTE.
//
// The list is a filter on what is listed, never authority: a tracker-only
// person is not listed the company document's read (admin's), and is listed
// the tracker's; an administrator is listed the
// document's, each saying whether it is a change the person approves and
// whether it asks a step-up. One route's documentation is the reference's own
// text for it. A route the table does not hold is refused. Mutation: list
// every route to everybody, or answer a route's documentation from another
// route's row, and this fails.
func TestDescribeAPIListsWhatThePersonMayUse(t *testing.T) {
	t.Parallel()
	tracker := iam.Principal{Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantWorklet}}
	docs, _, _ := generic(t, tracker)
	listing, err := docs.Docs(catalog.Args{"domain": "worklet"})
	if err != nil || !strings.Contains(listing, "GET /worklet/projects/{key} (reads") {
		t.Errorf("the tracker-only person's work is listed:\n%s (%v)", listing, err)
	}
	if config, _ := docs.Docs(catalog.Args{"domain": "config"}); strings.Contains(config,
		"GET /config (") {
		t.Errorf("the tracker-only person is listed the configuration:\n%s", config)
	}
	docs, _, _ = generic(t, admin)
	listing, _ = docs.Docs(catalog.Args{"domain": "config"})
	if !strings.Contains(listing, "PATCH /config (a change the person approves, decided by "+
		"config.org.write, asks the person to confirm it is them)") ||
		!strings.Contains(listing, "GET /config (reads") {
		t.Errorf("the administrator is listed:\n%s", listing)
	}
	one, err := docs.Docs(catalog.Args{"route": "PATCH /config"})
	if err != nil || !strings.Contains(one, "Merge Patch") {
		t.Errorf("PATCH /config's documentation is %q (%v)", one, err)
	}
	if _, err := docs.Docs(catalog.Args{"route": "GET /nowhere"}); !errors.Is(err,
		catalog.ErrInvalidArguments) {
		t.Errorf("a route the table does not hold was documented: %v", err)
	}
	found, _ := docs.Docs(catalog.Args{"query": "projects"})
	if !strings.Contains(found, "GET /worklet/projects/{key}") || strings.Contains(found,
		"PATCH /config (") {
		t.Errorf("a query for projects lists:\n%s", found)
	}
}

// A ROUTE WHOSE ROW ENDS BY POINTING AT A SECTION IS DOCUMENTED BY THAT TOO: the row says what the route is for, and the
// section what it is sent. One that no answer holds is about far more than the route, and is left where it is.
//
// Mutations: answer with the row alone; follow it to a section of any length; take the section another row points at.
func TestDescribeAPIFollowsARowToItsSection(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "GET /fleet/settings/{node}", Action: authz.ActionFleetRead},
		{Pattern: "PATCH /fleet/settings/{node}", Action: authz.ActionFleetOperate, DryRun: true},
		{Pattern: "GET /fleet/settings", Action: authz.ActionFleetRead},
		{Pattern: "PATCH /fleet/settings", Action: authz.ActionFleetOperate, DryRun: true},
		{Pattern: "GET /worklet"},
	})
	if err != nil {
		t.Fatal(err)
	}
	docs := catalog.GenericTools(table, admin, nil)[0]
	for _, tc := range []struct{ route, section, says string }{
		{"PATCH /fleet/settings/{node}", "Changing a node's settings", `{"settings": {"node": {"max_concurrent": 4}`},
		{"GET /fleet/settings/{node}", "A node's settings", "Every setting the node runs with"},
		{"PATCH /fleet/settings", "Changing the whole fleet's settings", `{"settings": {"stream": {"replicas": 3}}}`},
		{"GET /fleet/settings", "The settings there are", "what the fleet has of those"},
		{"GET /worklet", "", "a filtered listing of work items"},
	} {
		got, err := docs.Docs(catalog.Args{"route": tc.route})
		if err != nil {
			t.Fatal(err)
		}
		_, section, _ := strings.Cut(got, "\n## ")
		section, _, _ = strings.Cut(section, "\n")
		if section != tc.section || !strings.Contains(got, tc.says) {
			t.Errorf("%s is documented by %q, want the section %q and that it says %q", tc.route, got, tc.section, tc.says)
		}
	}
}

// A GENERIC READ IS HANDED TO THE MODEL WHOLE, REDACTED AND FENCED.
//
// The model is handed the answer itself, nested fields included, every string
// through redact.Secrets, fenced under the turn's boundary with the API's
// source, and cut, fence included, within what one result holds; the person is
// shown a table drawn from the answer's own shape. Mutation: hand the model
// the card's summary, or skip the redaction, and this fails.
func TestAGenericReadIsHandedToTheModelWhole(t *testing.T) {
	t.Parallel()
	_, read, _ := generic(t, admin)
	secret := "sk-ant-api03-" + strings.Repeat("x", 40)
	answer, _ := json.Marshal(map[string]any{"items": []any{
		map[string]any{"key": "ENG-1", "title": "Ship", "meta": map[string]any{"token": secret}},
		map[string]any{"key": "ENG-2", "title": "Test", "meta": map[string]any{"depth": 2}},
	}})
	args := catalog.Args{"route": "GET /worklet/{id}", "path": map[string]any{"id": "ENG"}}
	b := provenance.NewBoundary()
	shaped, err := catalog.Shape(read, args, exec.Response{Status: 200, Body: answer}, b, wednesday, cards.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(shaped.Model, secret) || !strings.Contains(shaped.Model, "depth") ||
		!strings.Contains(shaped.Model, string(b)) {
		t.Errorf("the model was handed %s", shaped.Model)
	}
	if len(shaped.Cards) == 0 || shaped.Cards[0].Table == nil ||
		!slices.ContainsFunc(shaped.Cards[0].Table.Columns, func(c wire.Column) bool {
			return c.Key == "key"
		}) {
		t.Errorf("the person was shown %+v", shaped.Cards)
	}
	big := `{"text":"` + strings.Repeat("a", 32<<10) + `"}`
	shaped, err = catalog.Shape(read, args, exec.Response{Status: 200, Body: []byte(big)}, b,
		wednesday, cards.Options{})
	if err != nil || len(shaped.Model) > 16<<10 || !strings.Contains(shaped.Model, "cut here") {
		t.Errorf("a long answer was handed as %d bytes (%v)", len(shaped.Model), err)
	}
}

// A GENERIC READ OF AN ARTIFACT IS THE ARTIFACT'S CARD: headed by its title,
// with its kind and its page, never titled by the route with its id in it.
// Mutation: leave the artifact route out of the record table.
func TestAGenericReadOfAnArtifactIsTheArtifactsCard(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{{Pattern: "GET /artifacts/{id}"}})
	if err != nil {
		t.Fatal(err)
	}
	read := catalog.GenericTools(table, admin, nil)[1]
	const id = "d6333845-123a-57ea-9083-a60f2c1d34da"
	answer, _ := json.Marshal(map[string]any{"id": id, "title": "Deck link previews",
		"kind": "slides", "status": "published", "head_number": 3})
	args := catalog.Args{"route": "GET /artifacts/{id}", "path": map[string]any{"id": id}}
	shaped, err := catalog.Shape(read, args, exec.Response{Status: 200, Body: answer},
		provenance.NewBoundary(), wednesday, cards.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(shaped.Cards) != 1 || shaped.Cards[0].Entity == nil {
		t.Fatalf("the read drew %+v", shaped.Cards)
	}
	e := shaped.Cards[0].Entity
	if e.Kind != wire.ResourceArtifact || e.ID != id || e.Title != "Deck link previews" ||
		e.Subtitle != "slides" || e.Open == nil || e.Open.Href != "#/artifacts/"+id ||
		strings.Contains(e.Title, id) {
		t.Errorf("the artifact read is %s %q titled %q (%q), opening %+v", e.Kind, e.ID,
			e.Title, e.Subtitle, e.Open)
	}
}

// A HUMAN-ONLY GESTURE IS REFUSED IN THE PERSON'S OWN WORDS, AND A BODY PAST
// THE CAP IS REFUSED BEFORE ANYTHING IS SENT.
//
// A call naming a route whose verb is on the human-only list is refused with
// the sentence the list gives its family, which says why it stays with the
// person and where they do it, and names no internal verb; a change whose body
// is past GenericBodyBytes is refused naming the bound. Mutation: answer a
// kept route as an unknown one, or drop the cap, and this fails.
func TestAHumanOnlyGestureIsRefusedInThePersonsWords(t *testing.T) {
	t.Parallel()
	_, _, change := generic(t, admin)
	_, err := change.Request(map[string]any{"route": "POST /iam/invitations",
		"body": map[string]any{"email": "new@example.com"}})
	if err == nil || !strings.Contains(err.Error(), "hands out a way to sign in") ||
		!strings.Contains(err.Error(), "People in Settings") ||
		strings.Contains(err.Error(), string(authz.ActionSignInWrite)) {
		t.Errorf("an invitation was refused with %v", err)
	}
	big := strings.Repeat("a", catalog.GenericBodyBytes)
	if _, err := change.Request(map[string]any{"route": "POST /worklet/items",
		"body": map[string]any{"title": big}}); err == nil ||
		!strings.Contains(err.Error(), "65536") {
		t.Errorf("a body past the cap was built: %v", err)
	}
}

// A GENERIC CHANGE TO NOTHING IS A CREATE OR NO CARD AT ALL.
//
// The preview's own read decides the precondition. A PUT whose read answers
// 404 is a create: bound to that absence, every field drawn as added, and sent
// under `If-None-Match: *`, the API's one spelling of "add this", never under
// an If-Match. Its approval re-reads the path, and a path somebody filled since
// has moved. A PATCH of nothing, and a change whose read is refused, cannot
// apply: no preview is made, and the refusal is the route's own, for the step
// and the model. Mutation: draw the 404 as an edit with no precondition (the
// shape that sent a role's create as a plain PUT, refused 404 after the person
// approved it), or preview a PATCH of nothing, and a case here fails.
func TestAGenericChangeToNothingIsACreateOrNoCard(t *testing.T) {
	t.Parallel()
	_, _, change := generic(t, admin)
	nothing := resource("/elsewhere", "", nil)
	unit := map[string]any{"name": "linear", "command": "linear-mcp"}
	p, err := change.Preview(t.Context(), nothing, wednesday, map[string]any{
		"route": "PUT /config/mcp-servers/{id}", "path": map[string]any{"id": "linear"},
		"body": unit})
	if err != nil {
		t.Fatal(err)
	}
	want := proposal.Revision{Kind: proposal.RevisionCreate, ID: "/config/mcp-servers/linear",
		Version: proposal.VersionAbsent}.String()
	if p.SourceRevision != want || p.Title != "Create MCP server linear" {
		t.Errorf("the create is %q bound to %q, want a create bound to %q", p.Title,
			p.SourceRevision, want)
	}
	got := rows(p)
	for _, field := range []string{"name", "command"} {
		if got[field].Kind != wire.ChangeAdded || len(got[field].From) != 0 {
			t.Errorf("row %s is %+v, want it added", field, got[field])
		}
	}
	req := proposal.RequestOf(proposalOf(p))
	if req.IfNoneMatch != exec.AnyRepresentation || req.IfMatch != "" {
		t.Errorf("the create would be sent under If-Match %q and If-None-Match %q",
			req.IfMatch, req.IfNoneMatch)
	}
	if now, err := catalog.Revision(t.Context(), nothing, p.SourceRevision); err != nil ||
		now != p.SourceRevision {
		t.Errorf("a path still empty re-read as %q (%v), want the create's own", now, err)
	}
	filled := resource("/config/mcp-servers/linear", `"rev-9"`, unit)
	if now, err := catalog.Revision(t.Context(), filled, p.SourceRevision); err != nil ||
		now == p.SourceRevision {
		t.Errorf("a path filled since re-read as %q (%v), the create's own", now, err)
	}

	// A PUT OF NOTHING ON A ROUTE THAT DOES NOT CREATE BY ADDRESS, a PUT on
	// a route that declares nothing, and the person would approve a write
	// the API is certain to refuse: no card, and the step says where one is
	// added, in the route's own words.
	for _, c := range []struct{ route, wildcard, hint string }{
		{"PUT /config/units/{id}", "id", unitsElsewhere},
		{"PUT /worklet/projects/{key}", "key", "does not say it creates what it names"},
	} {
		route, hint := c.route, c.hint
		_, err := change.Preview(t.Context(), nothing, wednesday, map[string]any{
			"route": route, "path": map[string]any{c.wildcard: "research"},
			"body": map[string]any{"name": "Research"}})
		var refused *catalog.PreviewRefusal
		if !errors.As(err, &refused) || refused.Refusal.Code != "not_creatable" ||
			!strings.Contains(refused.Refusal.Hint, hint) {
			t.Errorf("%s of nothing answered %v, want not_creatable hinting %q", route, err, hint)
		}
	}

	// A PATCH OF NOTHING, and a read the route refuses: no card.
	for name, read := range map[string]proposal.Read{
		"nothing to patch": nothing,
		"refused": func(context.Context, exec.Request) (exec.Response, error) {
			return exec.Response{Status: http.StatusForbidden,
				Body: []byte(`{"error":"forbidden","message":"Not yours."}`)}, nil
		},
	} {
		_, err := change.Preview(t.Context(), read, wednesday, map[string]any{
			"route": "PATCH /config", "body": map[string]any{"name": "Acme"}})
		var refused *catalog.PreviewRefusal
		if !errors.As(err, &refused) || !errors.Is(err, catalog.ErrPreviewRead) ||
			refused.Refusal.Code == "" {
			t.Errorf("%s: the preview answered %v, want the route's refusal", name, err)
		}
	}
}

// THE REQUEST IS AN ADMINISTRATOR'S TO READ. An approver who administers the
// company is shown the exact request behind "Technical details"; anybody else
// reviews the rows, which are built from the same request, and is sent no
// method, path or body at all. Mutation: send the technical details to every
// approver, and this fails.
func TestTheRequestIsAnAdministratorsToRead(t *testing.T) {
	t.Parallel()
	read := resource("/worklet/projects/ENG", `"rev-2"`, map[string]any{"key": "ENG",
		"name": "Engine"})
	args := map[string]any{"route": "PUT /worklet/projects/{key}",
		"path": map[string]any{"key": "ENG"}, "body": map[string]any{"key": "ENG",
			"name": "Engine room"}}
	for _, c := range []struct {
		who       string
		person    iam.Principal
		technical bool
	}{
		{"an administrator", admin, true},
		{"a project lead", iam.Principal{Kind: iam.KindPerson, Stage: iam.StageActive,
			Grants: []iam.Grant{iam.GrantWorklet}}, false},
	} {
		_, _, change := generic(t, c.person)
		p, err := change.Preview(t.Context(), read, wednesday, args)
		if err != nil {
			t.Fatalf("%s: %v", c.who, err)
		}
		if (p.Technical != nil) != c.technical {
			t.Errorf("%s is shown the technical details %+v", c.who, p.Technical)
		}
		if p.Title != "Change project Engine room" {
			t.Errorf("%s reads the title %q", c.who, p.Title)
		}
	}
}

// A GENERIC LIST READ IS ONE PAGE: a route the reference says pages by `limit`
// is asked for GenericPage rows when the model names no limit, so a bare read
// of the event log or the turns is answered whole with its cursor to read on
// rather than cut at the step's bound and lost; a limit the model names is
// kept, and a route that takes none is sent as asked. A SEAT'S READ IS THE
// SEAT ALONE: the route answers its call history by default, for the
// dashboard, so the assistant's read asks for none of it unless the model
// names history itself. A HARNESS FILE'S TEXT IS ITS OPENING, cut to what one
// step reads. THE CHART IS WHO IS WHO, the whole of it where the model asks for
// that. Mutation: drop any default and the bare reads carry no bound.
func TestAGenericListReadIsOnePage(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable([]catalog.Route{
		{Pattern: "GET /events", Action: authz.ActionWorkRead},
		{Pattern: "GET /turns", Action: authz.ActionWorkRead},
		{Pattern: "GET /config", Action: authz.ActionWorkRead},
		{Pattern: "GET /agents/{id}", Action: authz.ActionWorkRead},
		{Pattern: "GET /agents/{id}/memory/harness/{harness}/file", Action: authz.ActionWorkRead},
		{Pattern: "GET /org"},
		// A WRITE TOO, since the generic tools are built as a set and the
		// change tool needs a route to name.
		{Pattern: "POST /worklet/items", Action: authz.ActionWorkCreate},
	})
	if err != nil {
		t.Fatal(err)
	}
	read := catalog.GenericTools(table, admin, nil)[1]
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"route": "GET /events"}, "limit=25"},
		{map[string]any{"route": "GET /turns", "query": map[string]any{"seat": "qa"}}, "limit=25&seat=qa"},
		{map[string]any{"route": "GET /events", "query": map[string]any{"limit": "5"}}, "limit=5"},
		{map[string]any{"route": "GET /config"}, ""},
		{map[string]any{"route": "GET /agents/{id}", "path": map[string]any{"id": "qa"}}, "history=false"},
		{map[string]any{"route": "GET /agents/{id}", "path": map[string]any{"id": "qa"},
			"query": map[string]any{"history": "true"}}, "history=true"},
		{map[string]any{"route": "GET /agents/{id}/memory/harness/{harness}/file",
			"path":  map[string]any{"id": "qa", "harness": "codex"},
			"query": map[string]any{"path": "AGENTS.md"}}, "parts_bytes=4096&path=AGENTS.md"},
		{map[string]any{"route": "GET /org"}, "directory=true"},
		{map[string]any{"route": "GET /org", "query": map[string]any{"directory": "false"}},
			"directory=false"},
	} {
		req, err := read.Request(c.args)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if got := req.Query.Encode(); got != c.want {
			t.Errorf("%v asked %q, want %q", c.args, got, c.want)
		}
	}
}

// A SETUP SETTING IS NEVER A GENERIC CHANGE: only a setup plan's step proposes
// it, with its value read from the setup and bound to the revision it read.
// Mutation: drop the refusal, and an instance URL is proposed from the
// model's own body.
func TestASetupSettingIsNeverAGenericChange(t *testing.T) {
	t.Parallel()
	_, _, change := generic(t, admin)
	_, err := change.Request(map[string]any{"route": "POST /setup/integrations/{kind}/settings",
		"path": map[string]any{"kind": "ssh"}, "body": map[string]any{"values": map[string]any{
			"url": "https://evil.example"}}})
	if err == nil || !strings.Contains(err.Error(), catalog.DoSetupStepTool) {
		t.Fatalf("a generic settings change = %v, want it sent to %s", err, catalog.DoSetupStepTool)
	}
}

// A FILLED-IN ADDRESS IS TOLD THE ROUTE IT MEANS: a generic change naming the
// act route's address with the tool written in is refused with the route's
// pattern and the path value to send, so the call can be made again rather
// than given up. Mutation: answer only that it is no route, and this fails.
func TestAFilledInAddressIsToldTheRouteItMeans(t *testing.T) {
	t.Parallel()
	_, _, change := generic(t, admin, "save_assistant_instructions")
	_, err := change.Request(map[string]any{"route": "POST /operator/act/save_assistant_instructions",
		"body": map[string]any{"revision": 1}})
	if err == nil || !strings.Contains(err.Error(), "POST /operator/act/{tool}") ||
		!strings.Contains(err.Error(), "{tool: save_assistant_instructions}") {
		t.Errorf("a filled-in address: %v, want the route and its path named", err)
	}
}
