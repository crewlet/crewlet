package engine

import (
	"context"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/slack"
)

// A TURN THAT A SLACK MESSAGE WOKE IS SHOWN IN SLACK, and what was said before it is read
// there: Slack's transport is among the surfaces a turn is handed. What a turn does with
// them is the same on every chat, and is told on the made-up one ([indicating],
// [threadedEngine]).
//
// Mutations: leave the transport out of [Engine.Status]; out of [Engine.ChatThreads].
func TestASlackMessagesTurnIsShownAndReadInSlack(t *testing.T) {
	t.Parallel()
	shown := make(chan struct{}, 8)
	client := httpxtest.InProcess(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/assistant.threads.setStatus":
			shown <- struct{}{}
		case "/api/conversations.replies":
			_, _ = w.Write([]byte(`{"ok":true,"messages":[{"user":"U0ANA","ts":"1.0","text":"The build is red."}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"user_id":"U0BOT","team_id":"T0ACME"}`))
	}))
	transport, err := slack.NewTransport(slack.TransportOptions{HTTP: client, Config: slack.Config{
		Status: notify.StatusAlways, Seats: []slack.SeatConfig{{Handle: "swe", Token: "xoxb-swe"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := transport.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transport.Stop(context.Background()) })
	e := &Engine{}
	e.notify.slack = transport

	ev := events.New(types.ExternalNotification{NotificationSource: slack.Backend, Body: "look", Metadata: map[string]string{
		notify.TransportField: slack.Backend, notify.ChannelField: "C0ENG", notify.MessageIDField: "1.2", notify.ThreadField: "1.0",
	}}, events.TraceContext{})
	s := e.beginWorkingStatus(t.Context(), "swe", "turn-1", []*events.Event{ev})
	if s == nil {
		t.Fatal("nothing shows in Slack that the agent works")
	}
	<-shown
	endWorkingStatus(t.Context(), s, false)
	thread := notify.Thread{Backend: slack.Backend, Channel: "C0ENG", Root: "1.0"}
	if got, ok := e.ChatThreads().ReadThread(t.Context(), "swe", thread); !ok || len(got.Messages) != 1 || got.Messages[0].Text != "The build is red." {
		t.Errorf("before it was said %+v (%v)", got, ok)
	}
}
