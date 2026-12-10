package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/decision"
)

// WHERE AN ASKER MAY PROMISE TO REPORT A DECISION is the chart's, read from the
// epoch current when the tool runs: a chat surface counts for a seat only when
// the company runs it AND the seat holds a bot on it — each alone admits a
// promise nobody can keep — and the channels are the ones a unit declares,
// once each.
func TestTheChannelDirectoryIsTheChartsSurfacesAndUnitChannels(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.epoch.current.Store(companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    gateway:
      model: sonnet
integrations:
  slack: {}
units:
  - name: Engineering
    channel: engineering
    children:
      - name: Platform
      - name: Release
        channel: releases
    roles:
      - name: Dev
        handle: dev
        integrations:
          slack:
            enabled: false
            bot_token: ${DEV_SLACK_BOT}
            signing_secret: ${DEV_SLACK_SIGNING}
      - name: Ops
        handle: ops
`))
	directory := liveChannels{engine: e}
	if got := directory.ChatSurfaces("dev"); !slices.Equal(got, []decision.InformSurface{decision.InformSlack}) {
		t.Errorf("dev can post on %v, want slack alone", got)
	}
	if got := directory.ChatSurfaces("ops"); len(got) != 0 {
		t.Errorf("ops holds no bot and can post on %v", got)
	}
	if got := directory.ChatSurfaces("nobody"); len(got) != 0 {
		t.Errorf("a handle the chart does not hold can post on %v", got)
	}
	if got := directory.UnitChannels(); !slices.Equal(got, []string{"engineering", "releases"}) {
		t.Errorf("the declared channels are %v, want engineering and releases once each", got)
	}
	if got := (liveChannels{engine: &Engine{}}).ChatSurfaces("dev"); got != nil {
		t.Errorf("a node with no company can post on %v", got)
	}

	// The company's half: a bot on a surface the company does not declare has
	// no transport to post through.
	undeclared := &Engine{}
	undeclared.epoch.current.Store(companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    gateway:
      model: sonnet
roles:
  - name: Dev
    handle: dev
    integrations:
      slack:
        enabled: true
        bot_token: ${DEV_SLACK_BOT}
        signing_secret: ${DEV_SLACK_SIGNING}
`))
	if got := (liveChannels{engine: undeclared}).ChatSurfaces("dev"); len(got) != 0 {
		t.Errorf("dev can post on %v, though the company declares no slack", got)
	}
}

// THE ENGINE'S OWN CHAT IS A SURFACE EVERY AGENT SEAT CAN POST ON, with no bot
// to hold: on a Chatlet company a seat posts as itself, discharging its inform
// with its own chat tools. A person has no turn to hold open, and a company
// without Chatlet offers no such surface.
func TestTheEnginesOwnChatIsEveryAgentSeatsSurface(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    gateway:
      model: sonnet
chat:
  backend: CHAT
units:
  - name: Engineering
    channel: engineering
    roles:
      - name: Dev
        handle: dev
      - name: Ana
        handle: ana
        kind: human
`
	chatlet := &Engine{}
	chatlet.epoch.current.Store(companyFor(t, strings.Replace(doc, "CHAT", "chatlet", 1)))
	directory := liveChannels{engine: chatlet}
	if got := directory.ChatSurfaces("dev"); !slices.Equal(got,
		[]decision.InformSurface{decision.InformChat}) {
		t.Errorf("an agent seat of a Chatlet company can post on %v, want "+
			"the engine's own chat", got)
	}
	if got := directory.ChatSurfaces("ana"); len(got) != 0 {
		t.Errorf("a person can promise an inform on %v — a person has no turn "+
			"to hold open until the post is made", got)
	}

	none := &Engine{}
	none.epoch.current.Store(companyFor(t, strings.Replace(doc, "CHAT", "none", 1)))
	if got := (liveChannels{engine: none}).ChatSurfaces("dev"); len(got) != 0 {
		t.Errorf("a company with no chat surface offers %v", got)
	}
}
