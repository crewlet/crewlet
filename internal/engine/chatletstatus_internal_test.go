package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
)

// THE ENGINE'S OWN CHAT'S WORKING INDICATOR, from the company's setting to the
// hub a person's screen reads it from: a hub implementing [notify.StatusPoster]
// shows nothing unless a driver is built over it, so these cases start at the
// company and the engine's own entry points and end at what the hub was asked
// to show.

// recordingHub is the process's live hub as the engine sees it: an applier
// observer it does not exercise here, and a poster that records what it was
// asked to show.
type recordingHub struct {
	mu      sync.Mutex
	raised  []string
	cleared int
	// posted is closed and replaced on every raise, so a waiter that took it
	// under the same lock as its snapshot cannot miss the next one.
	posted chan struct{}
}

func newRecordingHub() *recordingHub { return &recordingHub{posted: make(chan struct{})} }

var _ ChatLive = (*recordingHub)(nil)

func (*recordingHub) Applied([]chatlet.Applied)       {}
func (*recordingHub) Reread()                         {}
func (*recordingHub) ServesSockets() bool             { return true }
func (*recordingHub) StatusBackend() string           { return chatlet.Source }
func (*recordingHub) SupportsStatusText() bool        { return true }
func (*recordingHub) StatusRefresh() time.Duration    { return time.Minute }
func (*recordingHub) AddressRule() notify.AddressRule { return chatlet.AddressRule() }
func (h *recordingHub) ClearStatus(context.Context, string, string, string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cleared++
	return true
}

func (h *recordingHub) SetStatus(_ context.Context, post notify.StatusPost) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.raised = append(h.raised, post.Handle+" in "+post.Channel+": "+post.Text)
	close(h.posted)
	h.posted = make(chan struct{})
	return true
}

// awaitRaise waits for the hub to have been asked to show something.
func (h *recordingHub) awaitRaise(t *testing.T) []string {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		h.mu.Lock()
		raised, posted := append([]string(nil), h.raised...), h.posted
		h.mu.Unlock()
		if len(raised) > 0 {
			return raised
		}
		select {
		case <-posted:
		case <-deadline:
			t.Fatal("the hub was never asked to show the seat working")
		}
	}
}

// forget drops what was shown, so the next wait is for what comes after.
func (h *recordingHub) forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.raised = nil
}

func (h *recordingHub) clears() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cleared
}

// chatletCompany is a company on the engine's own chat with this
// `typing_status`, empty taking the default.
func chatletCompany(typing config.WorkingStatus) *Company {
	return &Company{Config: &config.Company{Name: "Acme",
		Chat: config.Chat{Backend: config.ChatChatlet, TypingStatus: typing}}}
}

// chatletTrigger is one message in a Chatlet room, stamped the way the chat
// parser stamps what it routes.
func chatletTrigger(addressed bool) *events.Event {
	meta := map[string]string{
		notify.TransportField: chatlet.Source,
		notify.ChannelField:   "room-1",
		notify.MessageIDField: "msg-1",
		notify.ThreadField:    "",
	}
	meta[notify.ThreadAnchorField] = notify.Anchor(meta)
	// WHY IT REACHED THE SEAT is what [chatlet.AddressRule] reads: a mention
	// obliges an answer, a room-wide address does not.
	meta[notify.FollowReasonField] = string(chatlet.ReasonCollective)
	if addressed {
		meta[notify.FollowReasonField] = string(chatlet.ReasonMention)
	}
	ev := events.New(types.ExternalNotification{
		NotificationSource: chatlet.Source, SourceEventType: "post",
		Sender: "ana", Subject: "#launch", Body: "can you look at this",
		Metadata: meta,
	}, events.TraceContext{})
	ev.Source = "notify." + chatlet.Source
	return ev
}

// A CHATLET TURN RAISES ITS INDICATOR ON THE HUB AND CLEARS IT.
func TestAChatletTurnShowsItsSeatWorkingOnTheHub(t *testing.T) {
	t.Parallel()
	hub := newRecordingHub()
	e := &Engine{}
	e.SetChatLive(t.Context(), hub)
	e.applyChatStatus(t.Context(), chatletCompany(""))
	t.Cleanup(func() { e.stopNotifications(context.Background()) })

	s := e.beginWorkingStatus(t.Context(), "swe", "turn-1",
		[]*events.Event{chatletTrigger(false)})
	if s == nil {
		t.Fatal("a Chatlet turn raised no indicator — nothing drives the hub")
	}
	if raised := hub.awaitRaise(t); raised[0] == "" {
		t.Errorf("the hub was asked to show %v", raised)
	}
	endWorkingStatus(t.Context(), s, false)
	if hub.clears() == 0 {
		t.Error("the ended turn left its indicator up on the hub")
	}
}

// THE MODE IS `chat.typing_status`, read rather than assumed: under
// `addressed` a message nobody asked this seat raises nothing, and one that
// asked it does.
func TestTheChatletIndicatorFollowsTheCompanysTypingStatus(t *testing.T) {
	t.Parallel()
	hub := newRecordingHub()
	e := &Engine{}
	e.SetChatLive(t.Context(), hub)
	e.applyChatStatus(t.Context(), chatletCompany(config.StatusAddressed))
	t.Cleanup(func() { e.stopNotifications(context.Background()) })

	if s := e.beginWorkingStatus(t.Context(), "swe", "turn-1",
		[]*events.Event{chatletTrigger(false)}); s != nil {
		t.Error("under `addressed`, a message nobody asked this seat raised the indicator")
	}
	s := e.beginWorkingStatus(t.Context(), "swe", "turn-2",
		[]*events.Event{chatletTrigger(true)})
	if s == nil {
		t.Fatal("under `addressed`, a message that asked this seat raised nothing")
	}
	endWorkingStatus(t.Context(), s, false)
}

// THE COMPANY'S OWN WORDS ARE SHOWN ON ITS OWN CHAT, as they are on a vendor's,
// and an apply that changes them reaches the next turn.
//
// Mutations: build the driver without the phrases, and the hub shows a built-in
// line; compare the mode alone when an apply decides whether to rebuild it, and
// the second company still says the first one's.
func TestTheChatletIndicatorSaysTheCompanysPhrases(t *testing.T) {
	t.Parallel()
	hub := newRecordingHub()
	e := &Engine{}
	e.SetChatLive(t.Context(), hub)
	t.Cleanup(func() { e.stopNotifications(context.Background()) })
	for i, words := range []string{"is on it...", "is at the drawing board..."} {
		c := chatletCompany("")
		c.Config.Chat.StatusPhrases.Execute = []string{words}
		e.applyChatStatus(t.Context(), c)
		s := e.beginWorkingStatus(t.Context(), "swe", fmt.Sprint("turn-", i),
			[]*events.Event{chatletTrigger(false)})
		if s == nil {
			t.Fatal("a Chatlet turn raised no indicator")
		}
		raised := hub.awaitRaise(t)
		if got := raised[len(raised)-1]; !strings.HasSuffix(got, words) {
			t.Errorf("the hub shows %q, want the company's own %q", got, words)
		}
		endWorkingStatus(t.Context(), s, false)
		hub.forget()
	}
}

// SLACK SHOWS IT WHEN AND IN THE WORDS THE COMPANY SAYS, as Chatlet does: one
// setting for whichever chat it is on.
//
// Mutations: run Slack in the default mode; leave the company's words out.
func TestSlacksIndicatorIsTheCompanysToo(t *testing.T) {
	t.Parallel()
	got := slackConfig(config.Chat{TypingStatus: config.StatusAddressed,
		StatusPhrases: config.StatusPhrases{Execute: []string{"is on it..."}}}, nil)
	if got.Status != notify.StatusAddressed {
		t.Errorf("Slack shows an agent working %q, want the company's `addressed`", got.Status)
	}
	if words := got.Phrases.Pick("execute", "turn-1", 0); words != "is on it..." {
		t.Errorf("Slack says %q, want the company's own words", words)
	}
}

// AN APPLY THAT CHANGES THE MODE TAKES EFFECT, one that changes nothing keeps
// the driver — and its live indicators — and one that leaves Chatlet takes
// the indicator away.
func TestTheChatletIndicatorFollowsTheAppliedRevision(t *testing.T) {
	t.Parallel()
	hub := newRecordingHub()
	e := &Engine{}
	e.SetChatLive(t.Context(), hub)
	e.applyChatStatus(t.Context(), chatletCompany(config.StatusAddressed))
	t.Cleanup(func() { e.stopNotifications(context.Background()) })
	first := e.notify.chatletStatus

	e.applyChatStatus(t.Context(), chatletCompany(config.StatusAddressed))
	if e.notify.chatletStatus != first {
		t.Error("an apply that changed nothing the indicator reads rebuilt its " +
			"driver, which takes down every indicator a running turn holds")
	}

	e.applyChatStatus(t.Context(), chatletCompany(config.StatusAlways))
	if got := e.notify.chatletStatus.Mode(); got != notify.StatusAlways {
		t.Errorf("after a revision set `typing_status: always` the driver is %q", got)
	}

	vendor := chatletCompany("")
	vendor.Config.Chat.Backend = config.ChatVendor
	e.applyChatStatus(t.Context(), vendor)
	if e.notify.chatletStatus != nil {
		t.Error("a company that left Chatlet kept a Chatlet indicator driver")
	}
	if s := e.beginWorkingStatus(t.Context(), "swe", "turn-1",
		[]*events.Event{chatletTrigger(true)}); s != nil {
		t.Error("a company off Chatlet raised a Chatlet indicator")
	}
}

// NO HUB, NO DRIVER: a process that handed the engine no live half has nowhere
// to show an indicator, and a driver over a nil poster would be a feature that
// reports itself on and does nothing.
func TestANodeWithNoHubBuildsNoChatletIndicator(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.applyChatStatus(t.Context(), chatletCompany(""))
	if e.notify.chatletStatus != nil {
		t.Error("an engine with no hub built a Chatlet indicator driver")
	}
}

// THE HUB ARRIVES AFTER THE BOOT COMPANY, AND ATTACHING IT BUILDS THE DRIVER:
// [New] runs [Engine.startNotifications] before the process can attach its
// hub, so otherwise the boot company shows no seat working until its first
// apply, which on a company nobody edits is never. And a REPLACED hub takes its
// driver with it: one left over the old hub raises indicators no socket sees.
//
// Mutation: drop the applyChatStatus call from SetChatLive, and the boot
// company has no driver; drop the attachment from the comparison that keeps a
// driver, and the replaced hub keeps the old one's.
func TestAttachingAHubBuildsTheBootCompanysIndicator(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.epoch.current.Store(chatletCompany(""))
	// THE BOOT: startNotifications' own call, with no hub yet.
	e.applyChatStatus(t.Context(), e.Company())
	if e.notify.chatletStatus != nil {
		t.Fatal("an engine with no hub yet built a Chatlet indicator driver")
	}
	t.Cleanup(func() { e.stopNotifications(context.Background()) })

	first := newRecordingHub()
	e.SetChatLive(t.Context(), first)
	if e.notify.chatletStatus == nil {
		t.Fatal("attaching the hub after the boot built no indicator for the boot " +
			"company, so its seats show nothing until its first apply")
	}
	s := e.beginWorkingStatus(t.Context(), "swe", "turn-1",
		[]*events.Event{chatletTrigger(false)})
	if s == nil {
		t.Fatal("a Chatlet turn raised no indicator on the attached hub")
	}
	first.awaitRaise(t)
	endWorkingStatus(t.Context(), s, false)

	second := newRecordingHub()
	was := e.notify.chatletStatus
	e.SetChatLive(t.Context(), second)
	if e.notify.chatletStatus == was {
		t.Fatal("a replaced hub kept the driver built over the old one")
	}
	s = e.beginWorkingStatus(t.Context(), "swe", "turn-2",
		[]*events.Event{chatletTrigger(false)})
	if s == nil {
		t.Fatal("a Chatlet turn raised no indicator on the replacing hub")
	}
	second.awaitRaise(t)
	endWorkingStatus(t.Context(), s, false)

	e.SetChatLive(t.Context(), nil)
	if e.notify.chatletStatus != nil {
		t.Error("a detached hub left its indicator driver behind")
	}
}
