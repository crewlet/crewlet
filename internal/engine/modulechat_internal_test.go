package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/statelog"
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

// connectsLounge is the part of a company's document that connects it to the made-up chat, and
// onLounge one that has it talk there.
const (
	connectsLounge = "integrations: {team_talk: {module: lounge}}\n"
	onLounge       = connectsLounge + "chat: {backend: team_talk}\n"
)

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
	e.notify.accounts = notify.Accounts{"team_talk": {"ada": {IDs: []string{"u-ada"}, On: true}}} // Bo's is not read yet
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

// WHETHER THE COMPANY HAS EMAIL REACHES WHAT IS READ THERE, from each revision: whom another of its agents wrote for
// can then not be told ([notify.Message.WorkingForUntold]).
//
// Mutation: make its chats without a word of its email.
func TestAConnectedChatKnowsWhetherTheCompanyHasEmail(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	e, _ := loungeEngine(t, asktest.Program{"chat_thread": func(context.Context, asktest.Question) (any, error) {
		return map[string]any{"messages": []any{map[string]string{"id": "2.0", "by": "u-bo", "text": "The build is red."}}}, nil
	}})
	e.notify.accounts = notify.Accounts{"team_talk": {"ada": {IDs: []string{"u-ada"}}, "bo": {IDs: []string{"u-bo"}}}}
	for _, on := range []bool{false, true, false} {
		c := loungeCompany(t, e, onLounge, moduletest.Lounge)
		c.Config.Email.Enabled = on
		e.refreshParties(t.Context(), c)
		e.applyChatStatus(t.Context(), c)
		got, ok := e.ChatThreads().ReadThread(t.Context(), "ada", notify.Thread{Backend: "team_talk", Channel: "C-1", Root: "2.0"})
		if !ok || len(got.Messages) != 1 || got.Messages[0].WorkingForUntold != on {
			t.Errorf("with email %v ada reads what Bo wrote as %+v (%v)", on, got, ok)
		}
	}
}

// AN AGENT IS SHOWN AT WORK WHEREVER THE MESSAGE CAME FROM, and what was said before is read
// there: at the engine's own chat and at each app that people talk on, whichever of them the
// company named as its chat, or none.
//
// Mutations: show it on the company's own chat alone; build one driver for all.
func TestATurnIsShownOnTheChatItsMessageCameFrom(t *testing.T) {
	t.Parallel()
	const two = "integrations: {team_talk: {module: lounge}, guests: {module: lounge}}\n"
	for name, c := range map[string]struct {
		rest string
		on   []string
	}{
		"on Chatlet":                 {two, []string{chatlet.Source, "guests", "team_talk"}},
		"on one of the two":          {two + "chat: {backend: guests}\n", []string{"guests", "team_talk"}},
		"on no chat of its own":      {two + "chat: {backend: none}\n", []string{"guests", "team_talk"}},
		"on Chatlet, with one alone": {connectsLounge, []string{chatlet.Source, "team_talk"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, asked := loungeEngine(t, nil)
			e.SetChatLive(t.Context(), newRecordingHub())
			e.applyChatStatus(t.Context(), loungeCompany(t, e, c.rest, moduletest.Lounge))
			if got := slices.Sorted(maps.Keys(e.notify.chatStatuses)); !slices.Equal(got, c.on) {
				t.Errorf("an agent is shown at work on %q, want %q", got, c.on)
			}
			reads := []string{}
			for _, chat := range e.notify.chats {
				if chat.Reads() {
					reads = append(reads, chat.ThreadBackend())
				}
			}
			if want := slices.DeleteFunc(slices.Clone(c.on), func(on string) bool { return on == chatlet.Source }); !slices.Equal(reads, want) {
				t.Errorf("threads are read at %q, want %q", reads, want)
			}
			s := e.beginWorkingStatus(t.Context(), "ada", "turn-1", []*events.Event{loungeTrigger("team_talk")})
			if s == nil {
				t.Fatal("nothing shows at the connection that the agent works on its message")
			}
			if got := next(t, asked); got != "/working token-of-ada" {
				t.Errorf("it is shown by %q", got)
			}
			endWorkingStatus(t.Context(), s, false)
		})
	}
}

// WHERE AN AGENT IS SHOWN IS THE REVISION'S: an apply that changes nothing of a connection keeps
// what is shown there, whatever else it changes, and another version of the module, other words
// or no connection each count from then on.
//
// Mutations: rebuild every driver where one changed; leave up what a driver that is replaced shows.
func TestTheConnectedChatFollowsTheAppliedRevision(t *testing.T) {
	t.Parallel()
	e, asked := loungeEngine(t, nil)
	first := shownOn(e, "team_talk")
	if first == nil {
		t.Fatal("nothing shows there that an agent works")
	}
	apply := func(rest, definition string) *notify.StatusDriver {
		t.Helper()
		e.applyChatStatus(t.Context(), loungeCompany(t, e, rest, definition))
		return shownOn(e, "team_talk")
	}
	if apply(onLounge, moduletest.Lounge) != first {
		t.Error("an apply that changed nothing of it took down what a running turn shows")
	}
	if apply("integrations: {team_talk: {module: lounge}, guests: {module: lounge}}\n", moduletest.Lounge) != first {
		t.Error("another chat, connected beside it, took down what a running turn shows")
	}
	if e.beginWorkingStatus(t.Context(), "ada", "turn-1", []*events.Event{loungeTrigger("team_talk")}) == nil {
		t.Fatal("nothing shows there that ada works")
	}
	up := next(t, asked)
	second := apply(onLounge, strings.Replace(moduletest.Lounge, "every: 45s", "every: 30s", 1))
	if second == nil || second == first {
		t.Error("another version of the module shows what the one before did")
	}
	if down := next(t, asked); up != "/working token-of-ada" || down != "/idle token-of-ada" {
		t.Errorf("a turn's indicator went up by %q, and by %q with the driver that showed it", up, down)
	}
	if got := apply("chat: {typing_status: addressed}\n"+connectsLounge, moduletest.Lounge); got == nil || got.Mode() != notify.StatusAddressed {
		t.Error("the company's typing status does not count there")
	}
	if got := apply("", moduletest.Lounge); got != nil || len(e.notify.chats) != 0 {
		t.Error("with the connection gone an agent is still shown there, or a thread read")
	}
	shows := strings.Index(moduletest.Lounge, "\njobs:\n")
	quiet := moduletest.Lounge[:shows] + "\njobs: {chat: {thread: {by: program}}}\n"
	if got := apply(onLounge, quiet); got != nil || len(e.notify.chats) != 1 || !e.notify.chats[0].Reads() {
		t.Error("an app that shows nothing has an indicator, or its threads are not read")
	}
}

// AN AGENT CAN REPORT THERE ONCE ITS ACCOUNT IS ON: before, or with none, it has nothing to
// post with, and a promise to do so would be nobody's to keep.
//
// Mutation: offer it to everybody of a company that is on the chat; or to whoever is known there.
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
	e.notify.accounts = notify.Accounts{"team_talk": {"ada": {IDs: []string{"u-ada"}, On: true}, "bo": {IDs: []string{"u-bo"}}}}
	e.refreshParties(t.Context(), e.Company())
	if got, want := on(), []string{"team_talk", "", "", ""}; !slices.Equal(got, want) {
		t.Errorf("with Bo's app made and not let in, they can post on %q, want %q", got, want)
	}
	e.mode = statelog.ModeNormal
	e.native.Store(&native{})
	e.epoch.current.Store(loungeCompany(t, e, connectsLounge, moduletest.Lounge))
	if got := (liveChannels{engine: e}).ChatOf("ada"); got != chatlet.Source {
		t.Errorf("with the engine's own chat, beside the connection, ada can post on %q", got)
	}
	e.epoch.current.Store(loungeCompany(t, e, "chat: {backend: none}\n"+connectsLounge, moduletest.Lounge))
	if got := (liveChannels{engine: e}).ChatOf("ada"); got != "" {
		t.Errorf("with no chat ada can post on %q", got)
	}
}

// LINKS TO MESSAGES ARE DRAWN IN THE WORKSPACE THAT THE PROGRAM KEPT, the company's chat or
// not. None is while no agent has one, and none where it kept another site.
//
// Mutation: leave the chat's out of [Engine.ModuleLinks].
func TestLinksToMessagesAreDrawnWhereAnAgentIs(t *testing.T) {
	t.Parallel()
	e, _ := loungeEngine(t, asktest.Program{})
	e.modules = &modulekeep.Packages{Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	e.epoch.current.Store(loungeCompany(t, e, connectsLounge, moduletest.LoungeLinked()))
	for _, kept := range []struct{ site, host string }{
		{"", ""},
		{"https://evil.example.net/", ""},
		{"https://acme-team.lounge.example.com/", "acme-team.lounge.example.com"},
	} {
		if kept.site != "" {
			sink, err := e.SetupSink(testParty)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(sink.Record(t.Context(), "CONNECTION_TEAM_TALK__LOUNGE__SITE__BO", kept.site), sink.Flush(t.Context())); err != nil {
				t.Fatal(err)
			}
			e.refreshSecrets(t.Context())
		}
		var want []ModuleLinks
		if kept.host != "" {
			at := "https://" + kept.host + "/archives"
			want = []ModuleLinks{{Title: "Acme Lounge", Base: at, Forms: []module.Form{{Address: at + "/{channel}/{message}", Shown: "Message in " + kept.host}}}}
		}
		if got := e.ModuleLinks(t.Context()); !reflect.DeepEqual(got, want) {
			t.Errorf("with %q kept, links are drawn as\n%+v\nwant\n%+v", kept.site, got, want)
		}
	}
}
