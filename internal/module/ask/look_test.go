package ask

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// answering is a program that sends a write first, if it can, and then answers.
func answering(sent *error, answer any) func(context.Context, asktest.Question) (any, error) {
	return func(ctx context.Context, q asktest.Question) (any, error) {
		_, *sent = q.Post(ctx, "https://api.meter.example.com/v1/projects", "company", map[string]any{}, nil)
		return answer, nil
	}
}

// TestACheckReadsTheFilesFields holds a reading to the fields of the definition's
// check, and to values a condition can be held to whole.
func TestACheckReadsTheFilesFields(t *testing.T) {
	for name, c := range map[string]struct {
		answer any
		want   string // the failure, or empty
	}{
		"a reading":         {map[string]any{"values": map[string]string{"state": "ok", "used": "12"}}, ""},
		"half of one":       {map[string]any{"values": map[string]string{"state": "ok"}, "pending": true}, ""},
		"nothing there":     {map[string]any{"values": map[string]string{}}, ""},
		"a field of no one": {map[string]any{"values": map[string]string{"owner": "ada"}}, `reads "owner"`},
		"an empty value":    {map[string]any{"values": map[string]string{"state": ""}}, `under "state"`},
		"a long value":      {map[string]any{"values": map[string]string{"state": strings.Repeat("a", maxFact+1)}}, `under "state"`},
		"two lines":         {map[string]any{"values": map[string]string{"state": "a\nb"}}, `under "state"`},
		"a sentence":        {map[string]any{"values": map[string]string{}, "said": "All is well."}, "not in the shape of one"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			var write error
			b.program["check"] = answering(&write, c.answer)
			got, err := b.Check(t.Context(), &b.Definition.Checks[0], map[string]string{"project": "shop"})
			if write == nil || b.requests() != "" {
				t.Errorf("a check could write: %v, %q", write, b.requests())
			}
			if c.want == "" {
				if want := c.answer.(map[string]any)["values"]; err != nil || !maps.Equal(got.Values, want.(map[string]string)) {
					t.Errorf("reads %+v, %v", got, err)
				}
				return
			}
			if run := failed(t, err); run.Reason != host.Broke || !strings.Contains(run.Why, c.want) {
				t.Errorf("says %v, want %q", run, c.want)
			}
		})
	}
}

// TestAQuestionAboutTheVendorSaysWhatItIsAbout holds the three questions as a program
// gets them.
func TestAQuestionAboutTheVendorSaysWhatItIsAbout(t *testing.T) {
	b := newBench(t)
	var asked struct {
		Do, Check, Part string
		Args            map[string]string
	}
	note := func(answer any) func(context.Context, asktest.Question) (any, error) {
		return func(_ context.Context, q asktest.Question) (any, error) { return answer, q.Into(&asked) }
	}
	b.program["check"] = note(map[string]any{"values": map[string]string{}})
	b.program["check_holds"] = note(map[string]any{"holds": true})
	b.program["atlas"] = note(map[string]any{"entries": []any{}})
	c := &b.Definition.Checks[0]
	if _, err := b.Check(t.Context(), c, map[string]string{"project": "shop"}); err != nil || asked.Do != "check" ||
		asked.Check != "project" || asked.Args["project"] != "shop" {
		t.Errorf("a check asks %+v, %v", asked, err)
	}
	if ok, err := b.Holds(t.Context(), c); !ok || err != nil || asked.Do != "check_holds" || asked.Check != "project" {
		t.Errorf("whether it holds asks %+v: %v, %v", asked, ok, err)
	}
	if _, err := b.Atlas(t.Context(), &b.Definition.Atlas.Parts[1]); err != nil || asked.Do != "atlas" || asked.Part != "alerts" {
		t.Errorf("the atlas asks %+v, %v", asked, err)
	}
}

// looking is a bench whose program looks as the agents, ada and bo.
func looking(t *testing.T) *bench {
	t.Helper()
	b := newBench(t, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n")
	b.stored["agent.name of bo"], b.stored["agent.token of bo"] = "Bo", "the-token-of-bo"
	b.agents = func() ([]string, bool, error) { return []string{"bo", "ada"}, true, nil }
	return b
}

// TestAProgramLooksAsTheAgentsWhereItsFileSaysSo holds who the four questions are asked as
// at a vendor where the company has no account: each names those who are on, a request goes
// out as any of them, and what one of them signs in with is shown as none of the others'.
func TestAProgramLooksAsTheAgentsWhereItsFileSaysSo(t *testing.T) {
	b := looking(t)
	b.answer = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Header.Get("Authorization")) }
	var told string
	look := func(answer any) func(context.Context, asktest.Question) (any, error) {
		return func(ctx context.Context, q asktest.Question) (any, error) {
			var asked struct{ Agents []Agent }
			if err := q.Into(&asked); err != nil {
				return nil, err
			}
			for _, a := range asked.Agents {
				got, err := q.Send(ctx, protocol.Request{Method: "GET", URL: api + "/v1/me", As: "agent", Agent: a.Handle})
				if err != nil {
					return nil, err
				}
				told += fmt.Sprintf("%s (%s) %v %s; ", a.Handle, a.Name, a.Settings["token"], got.Body)
			}
			return answer, nil
		}
	}
	b.program["check"] = look(map[string]any{"values": map[string]string{}})
	b.program["check_holds"] = look(map[string]any{"holds": true})
	b.program["atlas"] = look(map[string]any{"entries": []any{}})
	b.program["options"] = look(map[string]any{})
	c := &b.Definition.Checks[0]
	for do, ask := range map[Do]func() error{
		DoCheck:   func() error { return second(b.Check(t.Context(), c, nil)) },
		DoHolds:   func() error { return second(b.Holds(t.Context(), c)) },
		DoAtlas:   func() error { return second(b.Atlas(t.Context(), &b.Definition.Atlas.Parts[0])) },
		DoOptions: func() error { return second(b.Offer(t.Context())) },
	} {
		told, b.got = "", nil
		if err := ask(); err != nil {
			t.Errorf("%s: %v", do, err)
		}
		if want := "bo (Bo) true Bearer " + call.Withheld + "; ada (Ada) true Bearer " + call.Withheld + "; "; told != want {
			t.Errorf("%s: the program is told %q, want %q", do, told, want)
		}
		if want := "GET " + api + "/v1/me Bearer the-token-of-bo\nGET " + api + "/v1/me Bearer the-token-of-ada"; b.requests() != want {
			t.Errorf("%s: the vendor got\n%s\nwant\n%s", do, b.requests(), want)
		}
	}
}

// TestWhereNobodyCanBeLookedAsNothingIsAsked holds what a program that looks as the agents
// comes to without any: with nobody on there is nothing to look with, which is no failure,
// and where an account is not known yet nobody can say.
func TestWhereNobodyCanBeLookedAsNothingIsAsked(t *testing.T) {
	away := errors.New("not read yet")
	for name, c := range map[string]struct {
		all, nobody bool
		err         error
	}{
		"nobody is on":                 {all: true, nobody: true},
		"one who has no account yet":   {},
		"before the accounts are read": {err: away},
	} {
		b := looking(t)
		b.agents = func() ([]string, bool, error) { return nil, c.all, c.err }
		asked := func(context.Context, asktest.Question) (any, error) { return nil, errors.New("asked all the same") }
		for _, do := range []Do{DoCheck, DoHolds, DoAtlas, DoOptions} {
			b.program[string(do)] = asked
		}
		probe := &b.Definition.Checks[0]
		_, check := b.Check(t.Context(), probe, nil)
		_, part := b.Atlas(t.Context(), &b.Definition.Atlas.Parts[0])
		for what, err := range map[string]error{"a check": check, "a part": part, "what can be given": second(b.Offer(t.Context()))} {
			if err == nil || strings.Contains(err.Error(), "asked all the same") || errors.Is(err, ErrNobody) != c.nobody || !errors.Is(err, c.err) && c.err != nil {
				t.Errorf("%s: %s comes to %v", name, what, err)
			}
		}
		if ok, err := b.Holds(t.Context(), probe); ok || (err == nil) != c.nobody || err != nil && strings.Contains(err.Error(), "asked all the same") {
			t.Errorf("%s: whether a check may be made is %v, %v", name, ok, err)
		}
	}
}

// TestAPartReadWithoutOneOfTheAgentsMayLackSomething holds that a read which one agent's
// account was missing from is never taken for the whole of a part, whatever the program says.
func TestAPartReadWithoutOneOfTheAgentsMayLackSomething(t *testing.T) {
	for name, c := range map[string]struct{ all, says, more bool }{
		"all of them":                {all: true},
		"without one":                {more: true},
		"one the vendor turned away": {all: true, says: true, more: true},
	} {
		b := looking(t)
		b.agents = func() ([]string, bool, error) { return []string{"ada"}, c.all, nil }
		b.program["atlas"] = func(context.Context, asktest.Question) (any, error) {
			return map[string]any{"entries": []any{}, "more": c.says}, nil
		}
		if got, err := b.Atlas(t.Context(), &b.Definition.Atlas.Parts[0]); err != nil || got.More != c.more {
			t.Errorf("%s: it reads as %+v, %v, want more: %v", name, got, err, c.more)
		}
	}
}

// TestWhatCanBeChosenWithoutOneOfTheAgentsIsOpen holds that a list which one agent's account
// was missing from doesn't shut out what only that one sees.
func TestWhatCanBeChosenWithoutOneOfTheAgentsIsOpen(t *testing.T) {
	for _, all := range []bool{true, false} {
		b := benchOf(t, []byte(strings.Replace(moduletest.Robots, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n", 1)))
		b.agents = func() ([]string, bool, error) { return []string{"ada"}, all, nil }
		b.program["options"] = func(context.Context, asktest.Question) (any, error) {
			return map[string]any{"scope": map[string]any{"entries": []any{map[string]string{"value": "p1"}}}}, nil
		}
		if got, err := b.Offer(t.Context()); err != nil || got.Scope.Open == all || len(got.Scope.Entries) != 1 {
			t.Errorf("with all of them (%v) it offers %+v, %v", all, got, err)
		}
	}
}

// TestARefusalIsNoReading holds that a refusal reaches whoever asked, as an error where
// an answer was to be, and as a no where that was the question.
func TestARefusalIsNoReading(t *testing.T) {
	b := newBench(t)
	no := func(context.Context, asktest.Question) (any, error) {
		return map[string]any{"holds": true, "refused": map[string]string{"said": "The key may not read projects."}}, nil
	}
	b.program["check_holds"] = no
	if ok, err := b.Holds(t.Context(), &b.Definition.Checks[0]); ok || err != nil {
		t.Errorf("a refused check holds: %v, %v", ok, err)
	}
	refused := func(context.Context, asktest.Question) (any, error) {
		return map[string]any{"refused": map[string]string{"said": "The key may not read projects."}}, nil
	}
	b.program["check"], b.program["atlas"] = refused, refused
	_, check := b.Check(t.Context(), &b.Definition.Checks[0], nil)
	_, part := b.Atlas(t.Context(), &b.Definition.Atlas.Parts[0])
	for what, err := range map[string]error{"a check": check, "a part": part} {
		if r, ok := errors.AsType[*Refused](err); !ok || r.Said != "The key may not read projects." {
			t.Errorf("%s comes back as %v", what, err)
		}
	}
}

// TestAPartIsInTheAtlasesWords holds an answer to the atlas's vocabulary, and to being
// one: a program that forgets its entries has not said that there are none.
func TestAPartIsInTheAtlasesWords(t *testing.T) {
	entry := func(change func(map[string]any)) any {
		e := map[string]any{"at": "projects[0]", "kind": "service", "key": "shop", "says": map[string]string{"name": "Shop"},
			"relates": []any{map[string]any{"as": "monitored_by", "to": map[string]string{"kind": "monitor", "key": "meter/alert/1"}}}}
		change(e)
		return map[string]any{"entries": []any{e}}
	}
	relation := func(as, kind string) func(map[string]any) {
		return func(e map[string]any) {
			e["relates"] = []any{map[string]any{"as": as, "to": map[string]string{"kind": kind, "key": "meter/alert/1"}}}
		}
	}
	for name, c := range map[string]struct {
		answer any
		want   string
	}{
		"an entry":            {entry(func(map[string]any) {}), ""},
		"none":                {map[string]any{"entries": []any{}}, ""},
		"over":                {map[string]any{"over": 20000}, "there are more than 20000"},
		"over, and entries":   {map[string]any{"over": 20000, "entries": []any{}}, "stands in place of the entries"},
		"over less than none": {map[string]any{"over": -1}, "is over -1"},
		"over, and more":      {map[string]any{"over": 20000, "more": true}, "stands in place of the entries"},
		"over, and unread":    {map[string]any{"over": 20000, "unread": []any{}}, "stands in place of the entries"},
		"unread, and more":    {map[string]any{"entries": []any{}, "unread": []any{map[string]string{"kind": "service", "key": "shop"}}, "more": true}, ""},
		"an unread gadget":    {map[string]any{"entries": []any{}, "unread": []any{map[string]string{"kind": "gadget", "key": "a"}}}, `the kind "gadget"`},
		"nothing said":        {map[string]any{}, "has no entries"},
		"a kind of its own":   {entry(func(e map[string]any) { e["kind"] = "gadget" }), `the kind "gadget"`},
		"a fact of its own":   {entry(func(e map[string]any) { e["says"] = map[string]string{"colour": "red"} }), `says "colour"`},
		"a line of its own":   {entry(relation("likes", "monitor")), `as "likes"`},
		"a line to a gadget":  {entry(relation("monitored_by", "gadget")), `to a "gadget"`},
		"a word of its own":   {entry(func(e map[string]any) { e["colour"] = "red" }), "not in the shape of one"},
		"entries and refused": {map[string]any{"refused": map[string]string{}}, "refuses without a word"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.program["atlas"] = func(ctx context.Context, q asktest.Question) (any, error) {
				for range 3 {
					if _, err := q.Get(ctx, "https://api.meter.example.com/v1/projects", "company"); err != nil {
						return nil, err
					}
				}
				return c.answer, nil
			}
			got, err := b.Atlas(t.Context(), &b.Definition.Atlas.Parts[0])
			if over, ok := errors.AsType[*Over](err); ok {
				if over.Than != 20000 || over.Error() != c.want {
					t.Errorf("is over %d: %v, want %q", over.Than, over, c.want)
				}
				return
			}
			if c.want != "" {
				if run := failed(t, err); run.Reason != host.Broke || !strings.Contains(run.Why, c.want) {
					t.Errorf("says %v, want %q", run, c.want)
				}
				return
			}
			if err != nil || got.Calls != 3 {
				t.Fatalf("reads %+v, %v", got, err)
			}
			if len(got.Entries) == 1 && (got.Entries[0].Says["name"] != "Shop" ||
				!slices.Equal(got.Entries[0].Relates, []AtlasRelation{{As: atlas.RelationMonitoredBy, To: AtlasTarget{Kind: atlas.KindMonitor, Key: "meter/alert/1"}}})) {
				t.Errorf("the entry is %+v", got.Entries[0])
			}
		})
	}
}
