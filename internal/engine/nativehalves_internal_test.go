package engine

import (
	"context"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// EVERY READER OF WHICH SERVICES A COMPANY USES AGREES, though a data node holds all
// three: each asks [Engine.halvesAtStart] or [Engine.usedHalves], never whether a
// reader is there. Readers that disagree hand tools for a service that seat admission
// does not wait on. So this walks every company a runtime is started for, on a data
// node and on one without `data`, and asks each reader: the operator's seams and
// writers, the seats' tools, the duties, the indexes, the knowledge searcher and the
// skill source.
//
// Mutation: have any of them ask whether the node holds the service.
func TestEveryReaderOfTheNativeHalvesAgrees(t *testing.T) {
	t.Parallel()
	router := halvesRouter(t)
	own := ownRuntime
	company := &Company{Org: &org.Organization{}, Config: &config.Company{
		Knowledge: config.Knowledge{Backend: config.KnowledgeDoclet},
	}}
	for _, tc := range []struct {
		name          string
		native        *native
		remote        *remoteNative
		tracker, wiki bool
		// chat is the company running Chatlet, whose seams the seats are
		// handed.
		chat bool
		// code is the company hosting its repositories in the engine.
		code bool
		// walk is the skill walk the node takes, by the method's name, or
		// "" where it reads no Doclet skills at all.
		walk string
	}{
		{name: "a data node hosting code beside both halves", native: codeRuntime(own(true, true)),
			tracker: true, wiki: true, code: true, walk: "walkDocletSkills"},
		{name: "a data node hosting code alone", native: codeRuntime(own(false, false)), code: true},
		{name: "a node without data hosting code alone",
			remote: &remoteNative{built: builtWith{code: config.CodeGitlet}}, code: true},
		{name: "a node running no native runtime"},
		{name: "a data node running both halves", native: own(true, true),
			tracker: true, wiki: true, walk: "walkDocletSkills"},
		{name: "a data node running the tracker alone", native: own(true, false),
			tracker: true},
		{name: "a data node running the knowledge base alone", native: own(false, true),
			wiki: true, walk: "walkDocletSkills"},
		{name: "a data node on vendors for both", native: own(false, false)},
		{name: "a data node running chat beside both halves", native: chatRuntime(own(true, true)),
			tracker: true, wiki: true, chat: true, walk: "walkDocletSkills"},
		{name: "a data node running chat alone", native: chatRuntime(own(false, false)), chat: true},
		{name: "a node without data running both halves",
			remote:  &remoteNative{built: onOurs(true, true, false)},
			tracker: true, wiki: true, walk: "walkRemoteSkills"},
		{name: "a node without data running the tracker alone",
			remote: &remoteNative{built: onOurs(true, false, false)}, tracker: true},
		{name: "a node without data running the knowledge base alone",
			remote: &remoteNative{built: onOurs(false, true, false)}, wiki: true, walk: "walkRemoteSkills"},
		{name: "a node without data on vendors for both", remote: &remoteNative{}},
		{name: "a node without data running chat alone",
			remote: &remoteNative{built: onOurs(false, false, true)}, chat: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{router: router, mode: statelog.ModeNormal}
			e.epoch.current.Store(company)
			if tc.native != nil {
				e.native.Store(tc.native)
			}
			if tc.remote != nil {
				e.remote.Store(tc.remote)
			}

			reads := OperatorNative(e)
			if reads.Tracker != tc.tracker || reads.Wiki != tc.wiki {
				t.Errorf("the operator is handed tracker=%v wiki=%v, want %v/%v",
					reads.Tracker, reads.Wiki, tc.tracker, tc.wiki)
			}
			_, tasks := OperatorWorkWriter(e)
			_, pages := OperatorPageWriter(e)
			_, rooms := OperatorChatWriter(e)
			if tasks != tc.tracker || pages != tc.wiki || rooms != tc.chat || WorkSearcher(e) != nil != tc.tracker {
				t.Errorf("the operator writes to the tracker = %v, the knowledge base = %v and the chat = %v and "+
					"searches the tracker = %v, want %v, %v, %v and %v", tasks, pages, rooms, WorkSearcher(e) != nil,
					tc.tracker, tc.wiki, tc.chat, tc.tracker)
			}
			if reader, writer := e.usedTracker(); reader != nil != (tc.tracker && tc.native != nil) || writer != nil != (reader != nil) {
				t.Errorf("the engine's duties work in the tracker = %v and write there = %v", reader != nil, writer != nil)
			}
			if _, ok := OperatorCode(e); ok != tc.code {
				t.Errorf("Gitlet is served = %v, want %v", ok, tc.code)
			}
			work, pageTools, roomTools := e.workDeps(company), e.pageDeps(company), e.chatDeps(company)
			if work.Reader != nil != tc.tracker || pageTools.Reader != nil != tc.wiki || roomTools.Reader != nil != tc.chat {
				t.Errorf("an agent has the tracker's tools = %v, the knowledge base's = %v and the chat's = %v, "+
					"want %v, %v and %v", work.Reader != nil, pageTools.Reader != nil, roomTools.Reader != nil,
					tc.tracker, tc.wiki, tc.chat)
			}
			if got := e.Knowledge() != nil; got != tc.wiki {
				t.Errorf("a knowledge searcher handed out = %v, want %v", got, tc.wiki)
			}
			src := e.skillSource(company)
			switch {
			case tc.walk == "" && (src.Walk != nil || src.Unreadable == ""):
				t.Errorf("the skills are walked (%v) with no reason given (%q), "+
					"on a node that runs no Doclet",
					src.Walk != nil, src.Unreadable)
			case tc.walk != "" && (src.Walk == nil || !strings.Contains(
				runtime.FuncForPC(reflect.ValueOf(src.Walk).Pointer()).Name(), tc.walk)):

				t.Errorf("the skills are walked by %v, want %s", walkName(src.Walk), tc.walk)
			}
		})
	}
}

// walkName names a skill walk for a failure message.
func walkName(walk any) string {
	if walk == nil || reflect.ValueOf(walk).IsNil() {
		return "nothing"
	}
	return runtime.FuncForPC(reflect.ValueOf(walk).Pointer()).Name()
}

// halvesRouter is an estate router over an in-memory queue, for a case that
// asks which seams a node hands out rather than what they answer.
func halvesRouter(t *testing.T) *estate.Router {
	t.Helper()
	q := memory.NewBroker().Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	router, err := estate.NewRouter(estate.RouterOptions{
		Self: "data-self", Queue: q, Placement: twoDataNodes{}, Git: noGitletNodes{},
		Session: estate.NewSession(), Timing: estate.Production(), Envelopes: routerEnvelopes(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	return router
}

// onOurs is what a runtime keeps of a company that uses these of Worklet, Doclet and
// Chatlet when it starts ([native.built]).
func onOurs(tracker, wiki, chat bool) (b builtWith) {
	if tracker {
		b.tracker = config.TrackerWorklet
	}
	if wiki {
		b.knowledge = config.KnowledgeDoclet
	}
	if chat {
		b.chat = config.ChatChatlet
	}
	return b
}

// ownRuntime is a data node's runtime as its build makes it ([Engine.startNative]):
// every service's reader and writer, whatever the company that starts it uses.
func ownRuntime(tracker, wiki bool) *native {
	return &native{built: onOurs(tracker, wiki, false), itemSearch: &worklet.Searcher{},
		trackerReader: &worklet.Reader{}, writer: &worklet.Writer{},
		pageReader: &doclet.Reader{}, pages: &doclet.Store{}, searcher: &doclet.Searcher{},
		chatReader: &chatlet.Reader{}, chat: &chatlet.Store{}}
}

// chatRuntime is n started for a company that uses Chatlet too.
func chatRuntime(n *native) *native {
	n.built.chat = config.ChatChatlet
	return n
}

// codeRuntime is n built for a company that hosts its repositories in the
// engine (`code.backend: gitlet`).
func codeRuntime(n *native) *native {
	n.built.code = config.CodeGitlet
	return n
}

// A NODE IN A MODE THAT PUBLISHES NOTHING HANDS OUT NO WRITER, WHATEVER IT
// HOLDS, and goes on serving its reads. The mode promises the node starts
// nothing that writes ([statelog.MaintenanceMode.Publishes]), and a write it
// routes to a data node is one it starts: a node without `data` would stream an
// upload into the object store before a data node refused its row, leaving an
// object the collector, stood down in the mode, cannot free. Writers reach
// every surface through [Engine.writers] or the seams for a record that names its
// service itself ([Engine.trackerUsedOrNot]), so each is asked of both kinds of
// node in every mode, normal included as the control.
func TestANodeInAMaintenanceModeHandsOutNoWriterWhateverItHolds(t *testing.T) {
	t.Parallel()
	router := halvesRouter(t)
	for _, mode := range statelog.MaintenanceModes {
		for _, shape := range []struct {
			name   string
			own    *native
			remote *remoteNative
		}{
			{name: "a data node", own: ownRuntime(true, true)},
			{name: "a node without data", remote: &remoteNative{built: onOurs(true, true, false)}},
		} {
			t.Run(string(mode)+"/"+shape.name, func(t *testing.T) {
				t.Parallel()
				e := &Engine{router: router, mode: mode}
				if shape.own != nil {
					e.native.Store(shape.own)
				}
				if shape.remote != nil {
					e.remote.Store(shape.remote)
				}
				writes := mode.Publishes()

				// THE READS ARE SERVED IN EVERY MODE — and the premise that
				// this node runs both halves at all.
				if reads := OperatorNative(e); !reads.Tracker || !reads.Wiki {
					t.Fatalf("the operator is handed tracker=%v wiki=%v reads, want "+
						"both in every mode", reads.Tracker, reads.Wiki)
				}
				_, tasks := e.trackerUsedOrNot()
				_, rooms := e.chatUsedOrNot()
				if tasks != writes || rooms != writes {
					t.Errorf("a record of Worklet's is written = %v and one of Chatlet's = %v, want %v",
						tasks, rooms, writes)
				}
				if tracker, wiki, _ := e.writers(e.halvesAtStart()); tracker != writes || wiki != writes {
					t.Errorf("the seats are handed tracker tools = %v and knowledge-base tools = %v, want %v",
						tracker, wiki, writes)
				}
				if _, ok := OperatorWorkWriter(e); ok != writes {
					t.Errorf("the operator's surfaces are handed the tracker's writer "+
						"= %v, want %v", ok, writes)
				}
				if _, ok := OperatorPageWriter(e); ok != writes {
					t.Errorf("the operator's surfaces are handed the knowledge base's "+
						"writer = %v, want %v", ok, writes)
				}
			})
		}
	}
}

// EVERY FIRST-PARTY SOURCE THE ENGINE ROUTES IS ONE IT DECLARES, AND NO OTHER.
//
// The notification service passes a delivery from an undeclared first-party
// source to a peer as a newer build's (notify.DeferNewerSource), and
// acknowledges one from a declared source this company does not run. So one
// routed and not declared circles its group for ten minutes, then waits in the
// dead letters for a build that already runs; one declared and never routed is
// a newer build's acknowledged away. Read off a node that runs no half, since
// every node routes them all ([TestANodeBuiltBeforeAMoveWakesTheAgents]).
//
// Mutation: leave a source out of declaredInboundSources, or add one no parser
// routes, and the two sets differ.
func TestEveryFirstPartySourceTheEngineRoutesIsDeclared(t *testing.T) {
	t.Parallel()
	var routed []string
	parsers, _ := (&Engine{}).nativeParsers(&Company{Config: &config.Company{}})
	for _, p := range parsers {
		routed = append(routed, p.Source())
	}
	slices.Sort(routed)
	declared := slices.Sorted(slices.Values(declaredInboundSources()))
	if !slices.Equal(routed, declared) {
		t.Errorf("the engine routes the first-party sources %v and declares %v", routed, declared)
	}
}
