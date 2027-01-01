package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
)

// The made-up chat of [moduletest.Lounge] for a test whose subject is what a chat's message
// does here, and not how a company comes to be on one ([loungeEngine] is for that): the
// seat swe is on it, as the account u-swe.

// lounge is the name it is connected under, and so the source of its events.
const lounge = "lounge"

// loungeConnection is the connection to it. It panics where the module's file can't be
// read, as [loungeRouted] does where the file routes nothing: half of who calls them holds
// no test to fail.
var loungeConnection = sync.OnceValue(func() *connection.Connection {
	d, err := module.Parse([]byte(moduletest.Lounge))
	if err != nil {
		panic(err)
	}
	return &connection.Connection{Name: lounge, Ref: module.Ref{Installed: lounge}, Module: d, Made: true}
})

// loungeInbound is what it contributes to the inbound edge of o's company, as
// [Engine.moduleParsers] builds it.
func loungeInbound(o *org.Organization) (notify.Parser, notify.Prompt) {
	return moduleInbound(o, lounge, loungeConnection().Module)
}

// moduleInbound is the same for the module d, connected under name.
func moduleInbound(o *org.Organization, name string, d *module.Definition) (notify.Parser, notify.Prompt) {
	fleet := coordmem.NewFleet()
	parser, prompt, err := notify.NewModule(notify.ModuleOptions{
		Connection: name, Definition: d,
		Follows: fleet, Counter: fleet, Claims: fleet, Org: o,
		Setting: func(context.Context, string) (string, bool, error) { return "", false, nil },
	})
	if err != nil {
		panic(err)
	}
	return parser, prompt
}

// loungePrompt is its prompt, which asks nothing of the company.
func loungePrompt() notify.Prompt {
	_, prompt := loungeInbound(&org.Organization{})
	return prompt
}

// loungeRouted is what its parser makes of a delivery that wakes swe, and swe alone.
func loungeRouted(delivery map[string]any) notify.Routed {
	return moduleRouted(lounge, loungeConnection().Module, delivery)
}

// moduleRouted is the same for the module d, connected under name.
func moduleRouted(name string, d *module.Definition, delivery map[string]any) notify.Routed {
	o := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE", DeclaredHandle: "swe"}}}
	o.Normalize()
	parties := partyRegistry(o)
	parties.SetAccounts(notify.Accounts{name: {"swe": {IDs: []string{"u-swe"}, On: true}}})
	parser, _ := moduleInbound(o, name, d)
	raw, err := json.Marshal(delivery)
	if err != nil {
		panic(err)
	}
	routed, err := parser.Parse(context.Background(), types.RawWebhook{BodyRaw: raw}, parties)
	if err != nil || len(routed) != 1 || routed[0].To.Handle != "swe" {
		panic(fmt.Sprintf("%s is routed to %+v (%v), want swe alone", raw, routed, err))
	}
	return routed[0]
}

// loungeMessage is a delivery that names swe in the channel C0ENG: by whom, and what they
// said.
func loungeMessage(id, from, said string) map[string]any {
	return map[string]any{"type": "message", "id": id, "named": []string{"u-swe"}, "from": from, "text": said,
		"channel": "C0ENG", "message": id}
}

// loungeEvent is the event of a delivery that wakes swe, stamped as the parser and the service stamp it.
func loungeEvent(delivery map[string]any) *events.Event {
	in := loungeRouted(delivery).Inbound
	ev := events.New(types.ExternalNotification{
		NotificationSource: in.Source, SourceEventType: in.EventType,
		Sender: in.Sender, Subject: in.Subject, Body: in.Body, Metadata: in.Metadata,
		SubjectIsLabel: loungePrompt().SubjectIsLabel(in),
	}, events.TraceContext{})
	ev.Source = "notify." + in.Source
	return ev
}

// loungeChat is the chat as a turn of swe's meets it: it shows there that swe works, by
// requests that client takes, and reads there what p hands over. emails says that the
// company has email, and beside swe the agents named are on it.
func loungeChat(t *testing.T, client *http.Client, p asktest.Program, emails bool, beside ...string) *connection.Chat {
	t.Helper()
	c := loungeConnection()
	stored := func(_ context.Context, agent, place string) (any, bool, error) {
		return "token-of-" + agent, place == "agent.token", nil
	}
	sender, err := call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: stored, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	asker, err := ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Program: host.Program{Module: lounge},
		Runner: p, Sender: sender, Stored: stored})
	if err != nil {
		t.Fatal(err)
	}
	var agents []deliver.Agent
	for _, handle := range append([]string{"swe"}, beside...) {
		agents = append(agents, deliver.Agent{Handle: handle, IDs: []string{"u-" + handle}, On: true})
	}
	return connection.NewChat(c, connection.ChatOptions{Sender: sender, Asker: asker, Email: emails,
		Agents: func() ([]deliver.Agent, bool) { return agents, true }})
}

// saidInThread is a program that hands over messages as what was said in every thread.
func saidInThread(messages ...ask.ChatMessage) asktest.Program {
	return asktest.Program{string(ask.DoChatThread): func(context.Context, asktest.Question) (any, error) {
		return ask.ChatThreadAnswer{Messages: messages}, nil
	}}
}
