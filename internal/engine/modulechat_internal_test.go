package engine

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
)

// loungeCompany is a revision of e's company that has the made-up chat installed, its
// package holding definition. Ada and Bo are on there, and Cy is not.
func loungeCompany(t *testing.T, e *Engine, rest, definition string) *Company {
	t.Helper()
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", "lounge") + rest +
		"roles: [{name: Ada, handle: ada, integrations: {team_talk: {enabled: true}}}, " +
		"{name: Bo, handle: bo, integrations: {team_talk: {enabled: true}}}, {name: Cy, handle: cy}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
		t.Fatal(err)
	}
	company, err := NewCompanyWith(cfg, e.resolver())
	if err != nil {
		t.Fatal(err)
	}
	return company
}

// onLounge is the part of a company's document that connects it to the made-up chat.
const onLounge = "integrations: {team_talk: {module: lounge}}\n"

// loungeEngine is a node of a company that talks there. What the app is asked, by which
// account, comes on the channel, and p answers as the module's program.
func loungeEngine(t *testing.T, p asktest.Program) (*Engine, <-chan string) {
	t.Helper()
	e := connectedEngine(t, "")
	(&standInHost{Program: p}).on(e)
	asked := make(chan string, 64)
	e.connections.http = httpxtest.InProcess(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.URL.Path + " " + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		_, _ = fmt.Fprint(w, "{}")
	}))
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"ada", "bo"} {
		if err := sink.Record(t.Context(), "CONNECTION_TEAM_TALK__LOUNGE__TOKEN__"+strings.ToUpper(who), "token-of-"+who); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.refreshSecrets(t.Context())
	e.epoch.current.Store(loungeCompany(t, e, onLounge, moduletest.Lounge))
	e.notify.accounts = notify.Accounts{"team_talk": {"ada": {IDs: []string{"u-ada"}}}} // Bo's is not read yet
	e.refreshParties(t.Context(), e.Company())
	e.applyChatStatus(t.Context(), e.Company())
	t.Cleanup(func() { e.stopNotifications(context.Background()) })
	return e, asked
}

// loungeTrigger is a message in a thread there, as its parser stamps one.
func loungeTrigger(connection string) *events.Event {
	ev := events.New(types.ExternalNotification{NotificationSource: connection, Body: "look", Metadata: map[string]string{
		notify.TransportField: connection, notify.ChannelField: "C-1", notify.MessageIDField: "2.5",
		notify.ThreadField: "2.0", notify.ThreadAnchorField: "2.0",
	}}, events.TraceContext{})
	ev.Source = "notify." + connection
	return ev
}

// next is what the app is asked next.
func next(t *testing.T, asked <-chan string) string {
	t.Helper()
	select {
	case got := <-asked:
		return got
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("the app was asked nothing")
		return ""
	}
}

// A TURN THAT A MESSAGE THERE WOKE IS SHOWN THERE, by the agent's own account, for as long
// as it goes on, and what was said before it is read there.
//
// Mutations: build no driver over the connection; leave it out of the readers.
func TestATurnIsShownAtTheConnectionTheCompanyTalksOn(t *testing.T) {
	t.Parallel()
	e, asked := loungeEngine(t, asktest.Program{"chat_thread": func(_ context.Context, q asktest.Question) (any, error) {
		return map[string]any{"messages": []any{map[string]string{"id": "2.0", "by": "u-7", "text": "The build is red."}}}, nil
	}})
	s := e.beginWorkingStatus(t.Context(), "ada", "turn-1", []*events.Event{loungeTrigger("team_talk")})
	if s == nil {
		t.Fatal("nothing shows there that the agent works")
	}
	if got := next(t, asked); got != "/working token-of-ada" {
		t.Errorf("it is shown by %q", got)
	}
	endWorkingStatus(t.Context(), s, false)
	if got := next(t, asked); got != "/idle token-of-ada" {
		t.Errorf("it is taken away by %q", got)
	}
	thread := notify.Thread{Backend: "team_talk", Channel: "C-1", Root: "2.0"}
	if got, ok := e.ChatThreads().ReadThread(t.Context(), "ada", thread); !ok || len(got.Messages) != 1 || got.Messages[0].Text != "The build is red." {
		t.Errorf("before it was said %+v (%v)", got, ok)
	}
	if s := e.beginWorkingStatus(t.Context(), "ada", "turn-2", []*events.Event{loungeTrigger("another")}); s != nil {
		t.Error("a message of another app is shown there")
	}
}

// THE CHAT IS THE REVISION'S: an apply that changes nothing of it keeps what is shown, and
// another version of the module, other words or another chat each count from then on.
func TestTheConnectedChatFollowsTheAppliedRevision(t *testing.T) {
	t.Parallel()
	e, _ := loungeEngine(t, nil)
	first := e.notify.chatStatus
	if first == nil {
		t.Fatal("nothing shows there that an agent works")
	}
	apply := func(rest, definition string) *notify.StatusDriver {
		t.Helper()
		e.applyChatStatus(t.Context(), loungeCompany(t, e, rest, definition))
		return e.notify.chatStatus
	}
	if apply(onLounge, moduletest.Lounge) != first {
		t.Error("an apply that changed nothing of it took down what a running turn shows")
	}
	second := apply(onLounge, strings.Replace(moduletest.Lounge, "every: 45s", "every: 30s", 1))
	if second == nil || second == first {
		t.Error("another version of the module shows what the one before did")
	}
	if got := apply("chat: {typing_status: addressed}\n"+onLounge, moduletest.Lounge); got == nil || got.Mode() != notify.StatusAddressed {
		t.Error("the company's typing status does not count there")
	}
	for name, rest := range map[string]string{
		"with the connection gone": "",
		"with no chat":             "chat: {backend: none}\n" + onLounge,
	} {
		if apply(onLounge, moduletest.Lounge) == nil {
			t.Fatal("the company is on the chat again, and nothing shows it")
		}
		if got := apply(rest, moduletest.Lounge); got != nil || e.notify.connectedChat != nil {
			t.Errorf("%s an agent is still shown there, or a thread read", name)
		}
	}
	shows := strings.Index(moduletest.Lounge, "\njobs:\n")
	quiet := moduletest.Lounge[:shows] + "\njobs: {chat: {thread: {by: program}}}\n"
	if got := apply(onLounge, quiet); got != nil || e.notify.connectedChat == nil || !e.notify.connectedChat.Reads() {
		t.Error("an app that shows nothing has an indicator, or its threads are not read")
	}
}

// AN AGENT CAN REPORT THERE ONCE ITS ACCOUNT IS KNOWN: before, or with none, it has nothing
// to post with, and a promise to do so would be nobody's to keep.
//
// Mutation: offer it to everybody of a company that is on the chat.
func TestWhoCanPostAtTheConnectionTheCompanyTalksOn(t *testing.T) {
	t.Parallel()
	e, _ := loungeEngine(t, nil)
	on := func() []string {
		var out []string
		for _, who := range []string{"ada", "bo", "cy", "nobody"} {
			out = append(out, liveChannels{engine: e}.ChatOf(who))
		}
		return out
	}
	if got, want := on(), []string{"team_talk", "", "", ""}; !slices.Equal(got, want) {
		t.Errorf("ada, bo, cy and nobody can post on %q, want %q", got, want)
	}
	e.epoch.current.Store(loungeCompany(t, e, "chat: {backend: chatlet}\n", moduletest.Lounge))
	if got := (liveChannels{engine: e}).ChatOf("ada"); got != chatlet.Source {
		t.Errorf("with the engine's own chat ada can post on %q", got)
	}
	e.epoch.current.Store(loungeCompany(t, e, "chat: {backend: none}\n"+onLounge, moduletest.Lounge))
	if got := (liveChannels{engine: e}).ChatOf("ada"); got != "" {
		t.Errorf("with no chat ada can post on %q", got)
	}
}
