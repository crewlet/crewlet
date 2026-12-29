package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// WHERE AN ASKER MAY PROMISE TO REPORT A DECISION is the chart's, read from the
// epoch current when the tool runs: the channels are the ones a unit declares,
// once each, two units that share a room on a vendor's chat among them. Which chat a
// seat can post on is [TestWhoCanPostAtTheConnectionTheCompanyTalksOn]'s and
// [TestTheEnginesOwnChatIsEveryAgentSeats]'.
func TestTheChannelDirectoryIsTheUnitsChannels(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.epoch.current.Store(loungeCompany(t, e, onLounge+`
units:
  - name: Engineering
    channel: engineering
    children:
      - name: Platform
      - name: Release
        channel: releases
      - name: Launch
        channel: releases
`, moduletest.Lounge))
	if got := (liveChannels{engine: e}).UnitChannels(); !slices.Equal(got, []string{"engineering", "releases"}) {
		t.Errorf("the declared channels are %v, want engineering and releases once each", got)
	}
	if got := (liveChannels{engine: &Engine{}}).ChatOf("dev"); got != "" {
		t.Errorf("a node with no company can post on %q", got)
	}
}

// THE ENGINE'S OWN CHAT IS ONE EVERY AGENT SEAT CAN POST ON, with no bot to
// hold: on a Chatlet company a seat posts as itself, discharging its inform with
// its own chat tools, which deliver to Chatlet's source. A person has no turn to
// hold open, and a company with no chat offers none.
func TestTheEnginesOwnChatIsEveryAgentSeats(t *testing.T) {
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
	own := roomsNode(t)
	own.epoch.current.Store(companyFor(t, strings.Replace(doc, "CHAT", "chatlet", 1)))
	directory := liveChannels{engine: own}
	if got := directory.ChatOf("dev"); got != chatlet.Source {
		t.Errorf("an agent seat of a Chatlet company can post on %q, want "+
			"the engine's own chat", got)
	}
	if got := directory.ChatOf("ana"); got != "" {
		t.Errorf("a person can promise an inform on %q — a person has no turn "+
			"to hold open until the post is made", got)
	}

	none := &Engine{}
	none.epoch.current.Store(companyFor(t, strings.Replace(doc, "CHAT", "none", 1)))
	if got := (liveChannels{engine: none}).ChatOf("dev"); got != "" {
		t.Errorf("a company with no chat offers %q", got)
	}
}
