package engine

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// restartLineCode is [nativeCleanupCompany] hosting its code: a revision that turns on
// the one service a running node can't start.
const restartLineCode = nativeCleanupCompany + `
code:
  backend: gitlet
`

// restartLineNoneOfOurs is [nativeCleanupCompany] on none of Worklet, Doclet and Chatlet,
// each of which a running node turns off and on by itself.
const restartLineNoneOfOurs = nativeCleanupCompany + `
tracker:
  backend: none
knowledge:
  backend: none
chat:
  backend: none
`

// GITLET ALONE WAITS FOR A RESTART, either way; the line says which of the two the node
// does meanwhile, and only one turned ON is named to a reader, who is refused it: one
// turned off is still served. Unset reads as none.
//
// Mutation: compare the backends' names, and unset to none asks for a restart; name a
// Gitlet turned off as waiting, and the dashboard hides one that the node still serves.
func TestOnlyGitletWaitsForARestart(t *testing.T) {
	t.Parallel()
	hosts := &config.Company{Code: config.Code{Backend: config.CodeGitlet}}
	for _, tc := range []struct {
		name      string
		built     config.CodeBackend
		activated *config.Company
		says      []string
		waits     []string
	}{
		{"turned on", config.CodeNone, hosts, []string{"without Gitlet (code.backend: none) and cannot serve it",
			"to serve code.backend: gitlet"}, []string{"code"}},
		{"turned off", config.CodeGitlet, &config.Company{}, []string{"with Gitlet (code.backend: gitlet) and keeps serving it",
			"to serve code.backend: none"}, nil},
		{"as built, with Gitlet", config.CodeGitlet, hosts, nil, nil},
		{"as built, unset", config.CodeNone, &config.Company{}, nil, nil},
		{"as built, none", config.CodeNone, &config.Company{Code: config.Code{Backend: config.CodeNone}}, nil, nil},
		{"the other three moved", config.CodeNone, &config.Company{
			Tracker:   config.Tracker{Backend: config.TrackerNone},
			Knowledge: config.Knowledge{Backend: config.KnowledgeNone},
			Chat:      config.Chat{Backend: config.ChatNone},
		}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, switched := codeSwitched(tc.built, tc.activated)
			if switched != (tc.says != nil) {
				t.Fatalf("a switch = %t (%+v), want %t", switched, s, tc.says != nil)
			}
			for _, want := range tc.says {
				if !strings.Contains(s.detail(), want) {
					t.Errorf("the line reads %q, want it to say %q", s.detail(), want)
				}
			}
			e := &Engine{}
			if got := e.AwaitingRestart(tc.activated); got != nil {
				t.Errorf("a node with no runtime yet waits for a restart to serve %v", got)
			}
			e.remote.Store(&remoteNative{built: tc.built})
			if got := e.AwaitingRestart(tc.activated); !slices.Equal(got, tc.waits) {
				t.Errorf("awaiting a restart: %v, want %v", got, tc.waits)
			}
		})
	}
}

// A REVISION THAT TURNS GITLET ON SAYS IT WAITS FOR A RESTART, at EVERY
// activation that still asks for it (a re-activation is the operator asking
// again), and at none once a revision agrees with the runtime. One that moves the
// other three says nothing: the node serves it already.
//
// AND ON A NODE WITH NO INBOUND EDGE: the line is about the runtime, not the
// edge, and a maintenance-mode node starts none, so the line must be said
// ahead of the parsers' swap, whose return on a missing edge would swallow it.
//
// NOT PARALLEL: it swaps the process-wide logger, which this package otherwise
// leaves at its boot default.
func TestTheRestartLineIsSaidAtAnActivation(t *testing.T) {
	logs := &stopLineBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	booted := parseCompany(t, nativeCleanupCompany)
	if booted.CodeBackendFor() != config.CodeNone {
		t.Fatalf("the premise: the node boots on code.backend %q, want none",
			booted.CodeBackendFor())
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: booted, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })

	at := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	apply := func(doc string, at time.Time) {
		t.Helper()
		status, applied, err := e.Apply(t.Context(), parseCompany(t, doc), at)
		if err != nil || status != configplane.StatusOK {
			t.Fatalf("Apply = (%s, %v, %v), want ok", status, applied, err)
		}
	}

	apply(restartLineNoneOfOurs, at.Add(-time.Minute))
	if lines := restartLines(t, logs); len(lines) != 0 {
		t.Fatalf("a revision turning Worklet, Doclet and Chatlet off said %v, want no restart line", lines)
	}
	apply(restartLineCode, at)
	lines := restartLines(t, logs)
	if len(lines) != 1 {
		t.Fatalf("a revision turning Gitlet on said %d restart lines, "+
			"want exactly 1: %v", len(lines), lines)
	}
	for key, want := range map[string]string{
		"field": "code.backend", "running": "none", "activated": "gitlet",
	} {
		if got := lines[0][key]; got != want {
			t.Errorf("the restart line's %s = %v, want %q", key, got, want)
		}
	}
	if lines[0]["level"] != "WARN" {
		t.Errorf("the restart line is at %v, want WARN: a revision the node does "+
			"not serve is something an operator has to act on", lines[0]["level"])
	}

	// A LATER ACTIVATION OF THE SAME DOCUMENT is asked again, and is still
	// not served.
	apply(restartLineCode, at.Add(time.Minute))
	if got := len(restartLines(t, logs)); got != 2 {
		t.Errorf("a second activation of the same switch said %d lines in all, want 2", got)
	}

	// AND A REVISION BACK ON WHAT THE RUNTIME SERVES says nothing.
	apply(nativeCleanupCompany, at.Add(2*time.Minute))
	if got := len(restartLines(t, logs)); got != 2 {
		t.Errorf("a revision agreeing with the runtime said a restart line: %d in all, "+
			"want still 2", got)
	}

	// A NODE WITH NO INBOUND EDGE, which a maintenance-mode node is
	// ([Engine.startInbound]), met through APPLY so a stage order that skipped
	// the line on such a node is caught too.
	quiet, _ := aNodeInMode(t, statelog.ModeMaintenance)
	if quiet.inboundStarted() {
		t.Fatal("the premise: a maintenance-mode node started its inbound edge")
	}
	applyOK(t, quiet, restartLineCode)
	if quiet.inboundStarted() {
		t.Fatal("the premise: an apply in a maintenance mode started the inbound edge")
	}
	if got := len(restartLines(t, logs)); got != 3 {
		t.Errorf("a node with no inbound edge said %d restart lines in all, want 3: "+
			"the line belongs to the runtime, not to the edge", got)
	}
}

// A NODE WITH NO RUNTIME SAYS NOTHING, and the apply that gives it one says
// nothing either.
//
// A data node runs a native runtime for every company it holds, whatever its
// backends, since its rows still name objects the collector keeps
// ([Engine.startNativeCollector]); so the only node with no runtime has no
// company yet, and its first apply's `native` stage builds one from the
// revision being applied ([Engine.startNativeFor]). The two agree by
// construction, so a line there would ask for a needless restart. Once the
// runtime exists the line is live: a later revision turning Gitlet on or off is said.
//
// NOT PARALLEL, for [TestTheRestartLineIsSaidAtAnActivation]'s reason.
func TestTheApplyThatStartsTheRuntimeSaysNothing(t *testing.T) {
	logs := &stopLineBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	for _, tc := range []struct {
		name               string
		first, then        string
		running, activated string
	}{
		{"a first company that hosts no code", restartLineNoneOfOurs, restartLineCode, "none", "gitlet"},
		{"a first company that hosts its code", restartLineCode, restartLineNoneOfOurs, "gitlet", "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSandboxNode(t, nil)
			if _, runs := e.runtimeBuilt(); runs {
				t.Fatal("the premise: a node booted on no company runs a native runtime")
			}
			before := len(restartLines(t, logs))

			// THE FIRST COMPANY: the runtime is built from this revision,
			// so it agrees with it.
			applyOK(t, e, tc.first)
			built, runs := e.runtimeBuilt()
			if want := parseCompany(t, tc.first).CodeBackendFor(); !runs || built != want {
				t.Fatalf("the node's first apply built it for code.backend %q (runs %v), want the runtime that "+
					"revision chose, %q", built, runs, want)
			}
			if lines := restartLines(t, logs)[before:]; len(lines) != 0 {
				t.Errorf("the apply that started the runtime said %d restart lines, want none: "+
					"it built the runtime from the very revision it applied: %v", len(lines), lines)
			}

			// THE CONTROL: the line is live on this node now.
			applyOK(t, e, tc.then)
			lines := restartLines(t, logs)[before:]
			if len(lines) != 1 || lines[0]["field"] != "code.backend" ||
				lines[0]["running"] != tc.running || lines[0]["activated"] != tc.activated {
				t.Errorf("a revision moving the code said %v, want one code.backend line, %s to %s",
					lines, tc.running, tc.activated)
			}
		})
	}
}

// restartLines is every `native_backend_needs_restart` record written so far.
func restartLines(t *testing.T, logs *stopLineBuffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, record := range logs.records(t) {
		if record["msg"] == "native_backend_needs_restart" {
			out = append(out, record)
		}
	}
	return out
}
