package connection_test

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
)

// adaThere is Ada with an account at the chat.
func adaThere() ([]deliver.Agent, bool) {
	return []deliver.Agent{{Handle: "ada", IDs: []string{"u-ada"}}}, true
}

// loungeOf is the chat of a company that talks at the made-up one, by what its file says,
// with a vendor and a program of the test's own, and with email where that is so.
func loungeOf(t *testing.T, file string, p asktest.Program, api http.HandlerFunc, agents func() ([]deliver.Agent, bool), email ...bool) *connection.Chat {
	t.Helper()
	installed, connected := "lounge", "{lounge: {}}"
	if strings.Contains(file, "\nname: acme\n") {
		installed, connected = "acme", "{acme: {}, lounge: {base: acme}}"
	}
	company, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", installed) +
		"integrations: " + connected + "\nroles: [{name: Ada, handle: ada, integrations: {lounge: {enabled: true}}}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := company.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: file}); err != nil {
		t.Fatal(err)
	}
	c, err := connection.Of(company, "lounge")
	if err != nil {
		t.Fatal(err)
	}
	stored := c.Stored(variables{"MODULE_LOUNGE__TOKEN__ADA": "the-token-of-ada"}.read)
	of := call.Options{Definition: c.Module, Connection: c.Name, Stored: stored, HTTP: httpxtest.InProcess(t, api)}
	if c.Base != nil {
		of.Base, err = call.New(call.Options{Definition: c.Base.Module, Connection: c.Base.Name,
			Stored: c.Base.Stored(variables{}.read), HTTP: of.HTTP})
		if err != nil {
			t.Fatal(err)
		}
	}
	sender, err := call.New(of)
	if err != nil {
		t.Fatal(err)
	}
	asker, err := ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Sender: sender, Stored: stored,
		Program: host.Program{Module: "lounge"}, Runner: p})
	if err != nil {
		t.Fatal(err)
	}
	return connection.NewChat(c, connection.ChatOptions{Sender: sender, Asker: asker, Agents: agents, Email: slices.Contains(email, true)})
}

// AN AGENT AT WORK IS SHOWN BY ITS OWN ACCOUNT, where its answer goes and in the words that
// the engine gives, and is shown no longer by a request of its own, where the file has one.
//
// Mutations: sign as the company; send one request for the other; count a no as shown.
func TestAModulesChatShowsThatAnAgentWorks(t *testing.T) {
	t.Parallel()
	var got []string
	answers := http.StatusOK
	api := func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		got = append(got, strings.Join([]string{r.Method, r.Host + r.URL.Path, r.Header.Get("Authorization"), string(body)}, " "))
		w.WriteHeader(answers)
		_, _ = io.WriteString(w, "{}")
	}
	c := loungeOf(t, moduletest.Lounge, nil, api, adaThere)
	if !c.Shows() || !c.SupportsStatusText() || c.StatusRefresh() != 45*time.Second || c.StatusBackend() != "lounge" {
		t.Errorf("it shows it: %v, in words: %v, each %s, for what came by %q", c.Shows(), c.SupportsStatusText(), c.StatusRefresh(), c.StatusBackend())
	}
	set := c.SetStatus(t.Context(), notify.StatusPost{Handle: "ada", Channel: "C-1", Thread: "2.0", Text: "is on it..."})
	cleared := c.ClearStatus(t.Context(), "ada", "C-1", "2.0")
	if want := []string{
		`POST api.lounge.example.com/working Bearer the-token-of-ada {"channel":"C-1","says":"is on it...","thread":"2.0"}`,
		`POST api.lounge.example.com/idle Bearer the-token-of-ada {"channel":"C-1","thread":"2.0"}`,
	}; !set || !cleared || !slices.Equal(got, want) {
		t.Errorf("it was shown %v and taken away %v, by\n%s\nwant\n%s", set, cleared, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	answers = http.StatusForbidden
	if c.SetStatus(t.Context(), notify.StatusPost{Handle: "ada", Channel: "C-1", Thread: "2.0"}) || c.ClearStatus(t.Context(), "ada", "C-1", "2.0") {
		t.Error("what the app refused counts as shown, or as taken away")
	}

	before, rest, _ := strings.Cut(moduletest.Lounge, "      clear:\n")
	_, after, _ := strings.Cut(rest, "    thread: {by: program}\n")
	byItself := loungeOf(t, strings.Replace(before+after, `, says: "{args.text}"`, "", 1), nil, api, adaThere)
	got = nil
	if !byItself.ClearStatus(t.Context(), "ada", "C-1", "2.0") || len(got) != 0 || byItself.SupportsStatusText() || byItself.Reads() {
		t.Errorf("one that ends by itself, shows no words and reads no thread was asked %q, words %v, reads %v",
			got, byItself.SupportsStatusText(), byItself.Reads())
	}
}

// WHAT WAS SAID BEFORE IS HANDED OVER AS EVERY CHAT'S IS: the message that the others are
// under first, also where the app has it no longer; the agent's own words as its own,
// however its account is written; and what the app left out.
//
// A chat that is a product goes by the people of its module.
//
// Mutations: keep the order the program gave; compare an account as it is written; show a
// message that says nothing; go by the product's own people alone.
func TestAModulesChatIsReadBack(t *testing.T) {
	t.Parallel()
	for name, file := range map[string]string{"a module": moduletest.Lounge, "a product": moduletest.LoungeOfAcme()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			readsBack(t, strings.Replace(file, "people:\n", "people:\n  ignore_case: true\n", 1))
		})
	}
}

// readsBack holds a chat, by what its file says, to [TestAModulesChatIsReadBack].
func readsBack(t *testing.T, file string) {
	t.Helper()
	var asked ask.ChatThreadQuestion
	answer := ask.ChatThreadAnswer{Older: 7, Short: true, Messages: []ask.ChatMessage{
		{ID: "2.1", By: "U-Ada", Text: "I look."},
		{ID: "2.0", By: "u-7", Text: "The build is red.", Files: []string{"log.txt", "shot.png"}},
		{ID: "2.2", By: "u-7"},
		{ID: "2.3", Name: "Deploy bot", Files: []string{"diff.txt"}},
	}}
	program := asktest.Program{string(ask.DoChatThread): func(_ context.Context, q asktest.Question) (any, error) {
		return answer, q.Into(&asked)
	}}
	c := loungeOf(t, file, program, http.NotFound, adaThere)
	if !c.Reads() || c.ThreadBackend() != "lounge" {
		t.Errorf("it reads a thread back: %v, of %q", c.Reads(), c.ThreadBackend())
	}
	got, ok := c.ReadThread(t.Context(), "ada", "C-1", "2.0")
	want := notify.Transcript{Older: 7, StoppedShort: true, Messages: []notify.Message{
		{ID: "2.0", SenderID: "u-7", Text: "The build is red. (shared file: log.txt, shot.png)"},
		{ID: "2.1", SenderID: "U-Ada", Text: "I look.", Own: true},
		{ID: "2.3", SenderName: "Deploy bot", Text: "(shared file: diff.txt)"},
	}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("the thread is (%v)\n%+v\nwant\n%+v", ok, got, want)
	}
	if asked.Agent.Handle != "ada" || asked.Channel != "C-1" || asked.Thread != "2.0" {
		t.Errorf("the program was asked %+v", asked)
	}

	answer.Messages = answer.Messages[:1]
	if got, ok := c.ReadThread(t.Context(), "ada", "C-1", "2.0"); !ok || len(got.Messages) != 2 || got.Messages[0].ID != "" || got.Messages[1].ID != "2.1" {
		t.Errorf("a thread whose first message is gone is %+v (%v)", got.Messages, ok)
	}
	answer.Messages = nil
	if got, ok := c.ReadThread(t.Context(), "ada", "C-1", "2.0"); !ok || len(got.Messages) != 0 {
		t.Errorf("an empty one is %+v (%v)", got.Messages, ok)
	}
}

// WHOM ANOTHER OF THE COMPANY'S AGENTS WROTE FOR IS TOLD OF NONE OF ITS MESSAGES, in a company with email: the app
// doesn't know, and somebody outside it may have been. It is known by its account, however that is written. What a
// person wrote, or somebody the company doesn't know, is theirs, and the agent's own stays its own. Without email
// nobody outside gives an agent work, and nothing is marked.
//
// Mutations, each red: mark every message, or the agent's own; compare an account as it is written; mark without
// email; or mark none.
func TestWhomAnotherAgentWroteForIsNotTold(t *testing.T) {
	t.Parallel()
	thread := asktest.Program{string(ask.DoChatThread): func(context.Context, asktest.Question) (any, error) {
		return ask.ChatThreadAnswer{Messages: []ask.ChatMessage{{ID: "2.0", By: "u-ben", Text: "Tom wants an answer."}, {ID: "2.1", By: "U-Ada", Text: "I look."},
			{ID: "2.2", By: "u-7", Text: "Please do."}, {ID: "2.3", By: "U-Ben", Text: "And today."}, {ID: "2.4", Name: "Deploy bot", Text: "Done."}}}, nil
	}}
	agents := func() ([]deliver.Agent, bool) {
		return []deliver.Agent{{Handle: "ben", IDs: []string{"b-1", "u-ben"}}, {Handle: "ada", IDs: []string{"u-ada"}}, {Handle: "cy"}}, true
	}
	file := strings.Replace(moduletest.Lounge, "people:\n", "people:\n  ignore_case: true\n", 1)
	for name, tc := range map[string]struct {
		email bool
		want  []string
	}{"with email": {true, []string{"2.0", "2.3"}}, "without": {false, nil}} {
		got, ok := loungeOf(t, file, thread, http.NotFound, agents, tc.email).ReadThread(t.Context(), "ada", "C-1", "2.0")
		if !ok || len(got.Messages) != 5 || got.WorkingForUnread || !got.Messages[1].Own {
			t.Fatalf("%s: the thread reads as %+v (%v)", name, got, ok)
		}
		var untold []string
		for _, m := range got.Messages {
			if m.WorkingForUntold {
				untold = append(untold, m.ID)
			}
			if m.WorkingFor != nil {
				t.Errorf("%s: message %s is said to be written for %+v, and the app doesn't know", name, m.ID, m.WorkingFor)
			}
		}
		if !slices.Equal(untold, tc.want) {
			t.Errorf("%s: whom they were written for can't be told of %v, want %v", name, untold, tc.want)
		}
	}
}

// A THREAD THAT CANNOT BE READ IS NO EMPTY ONE, and nobody is asked for one before this node
// knows which words there are the agent's own.
//
// Mutation: ask with an account that is not read, and the agent's own words are a stranger's.
func TestAThreadThatIsNotReadIsNoEmptyOne(t *testing.T) {
	t.Parallel()
	asked := 0
	refuses := asktest.Program{string(ask.DoChatThread): func(context.Context, asktest.Question) (any, error) {
		asked++
		return ask.ChatThreadAnswer{Refused: &ask.Refused{Said: "Not in this channel."}}, nil
	}}
	for name, c := range map[string]struct {
		agents func() ([]deliver.Agent, bool)
		asked  int
	}{
		"nobody's account is read":   {func() ([]deliver.Agent, bool) { return nil, false }, 0},
		"the agent has none":         {func() ([]deliver.Agent, bool) { return []deliver.Agent{{Handle: "ada"}}, true }, 0},
		"the agent is not there":     {func() ([]deliver.Agent, bool) { return []deliver.Agent{{Handle: "bo", IDs: []string{"u-bo"}}}, true }, 0},
		"its account may not see it": {adaThere, 1},
	} {
		asked = 0
		got, ok := loungeOf(t, moduletest.Lounge, refuses, http.NotFound, c.agents).ReadThread(t.Context(), "ada", "C-1", "2.0")
		if ok || len(got.Messages) != 0 || asked != c.asked {
			t.Errorf("%s: it reads as %+v (%v), asked %d times, want %d", name, got, ok, asked, c.asked)
		}
	}
}

// LINKS TO MESSAGES ARE DRAWN FOR EVERY WORKSPACE AN AGENT IS IN, each once: two agents may
// be in two. An agent whose program kept nothing yet has none, and neither has an app nobody
// talks on.
//
// Mutations: stop at the first agent that has one; give out the same one twice.
func TestLinksToMessagesAreDrawnForEveryWorkspace(t *testing.T) {
	t.Parallel()
	connected := func(file string) *connection.Connection {
		company, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", "lounge") +
			"integrations: {lounge: {}}\nroles:\n" +
			"  - {name: Ada, handle: ada, integrations: {lounge: {enabled: true}}}\n" +
			"  - {name: Bo, handle: bo, integrations: {lounge: {enabled: true}}}\n" +
			"  - {name: Cy, handle: cy, integrations: {lounge: {enabled: true}}}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if err := company.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: file}); err != nil {
			t.Fatal(err)
		}
		c, err := connection.Of(company, "lounge")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := connected(moduletest.LoungeLinked())
	of := func(agent string) string { return c.SecretName("site", agent) }
	at := func(workspace string) string { return "https://" + workspace + ".lounge.example.com/" }
	for name, tt := range map[string]struct {
		kept variables
		want []string
	}{
		"nobody has one":     {variables{}, nil},
		"one is new":         {variables{of("bo"): at("acme")}, []string{"acme"}},
		"all in one":         {variables{of("ada"): at("acme"), of("bo"): at("acme"), of("cy"): at("acme")}, []string{"acme"}},
		"in two":             {variables{of("ada"): at("acme"), of("bo"): at("acme-labs")}, []string{"acme", "acme-labs"}},
		"one is elsewhere":   {variables{of("ada"): "https://evil.example.net/", of("bo"): at("acme")}, []string{"acme"}},
		"no host's own name": {variables{of("ada"): at("evil.example.net/x")}, nil},
	} {
		var want []module.Form
		for _, workspace := range tt.want {
			host := workspace + ".lounge.example.com"
			want = append(want, module.Form{Address: "https://" + host + "/archives/{channel}/{message}", Shown: "Message in " + host})
		}
		base, forms := c.Messages(tt.kept.read)
		if !slices.Equal(forms, want) || (base == "") != (len(want) == 0) {
			t.Errorf("%s: under %q they are\n%+v\nwant\n%+v", name, base, forms, want)
		}
	}
	if base, forms := connected(moduletest.Desk).Messages(variables{}.read); base != "" || forms != nil {
		t.Errorf("a desk that nobody talks on has %q %+v", base, forms)
	}
}
