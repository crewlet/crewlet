package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/redeliver"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/setup"
)

// programmedDesk is the desk whose company a program of its own looks at, and which
// answers one of its tools.
var programmedDesk = strings.NewReplacer(
	"hosts:", "program: {protocol: 1}\nhosts:",
	`  check:
    get: "{company.url}/api/team"
    expires: key.ends_at
    keeps: {team: team.name}
`, "  check: {by: program}\n",
	"    team: {label: Team}\n", "",
).Replace(moduletest.Desk) + `  tidy:
    about: Close what nobody answers.
    args: {days: {about: How long nobody answered, kind: number}}
    by: program
    writes: true
`

// standInHost is a node's host of programs in which Go functions stand for them.
type standInHost struct {
	asktest.Program

	mu       sync.Mutex
	prepared []host.Program // for somebody who waited
	ahead    []host.Program // before anybody did
	comes    error          // what preparing one comes to
	holds    int64
	closed   bool
}

func (s *standInHost) Prepare(_ context.Context, p host.Program) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepared = append(s.prepared, p)
	return s.comes
}

func (s *standInHost) PrepareAhead(_ context.Context, p host.Program) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ahead = append(s.ahead, p)
	return s.comes
}

func (s *standInHost) Holds() int64 { return s.holds }

func (s *standInHost) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

// did is what it was told to compile ahead, and whether it was ended.
func (s *standInHost) did() ([]host.Program, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ahead), s.closed
}

// on puts the stand-in in the place of e's own.
func (s *standInHost) on(e *Engine) { e.programs = func() programHost { return s } }

// WHOEVER NEEDS A MODULE'S PROGRAM ASKS THE SAME ONE: the pass, a sync a person starts
// and an agent's tool, so what it remembered at one is there at the next, and a wait the
// vendor asked for holds for all of them.
func TestWhateverNeedsAModulesProgramAsksTheOne(t *testing.T) {
	t.Parallel()
	var sent []string
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Api-Key")+r.Header.Get("Authorization"))
		if r.URL.Path == "/api/me" {
			fmt.Fprint(w, `{"id": "u-ada"}`)
			return
		}
		fmt.Fprint(w, `{"tickets": 3}`)
	}))
	defer vendor.Close()
	settings := fmt.Sprintf(`integrations: {desk: {settings: {url: %q, key: "${DESK_KEY}"}}}
roles: [{name: Ada, integrations: {desk: {enabled: true}}}]
`, vendor.URL)
	e := connectedEngine(t, settings)
	(&standInHost{Program: asktest.Program{
		"company": func(ctx context.Context, q asktest.Question) (any, error) {
			reply, err := q.Get(ctx, vendor.URL+"/api/tickets", "company")
			if err != nil {
				return nil, err
			}
			if err := q.Calls.Write(ctx, "seen", json.RawMessage(reply.Body)); err != nil {
				return nil, err
			}
			return map[string]any{"found": []map[string]string{{"kind": "coverage_partial", "title": "Old tickets", "said": "Three wait"}}}, nil
		},
		"tool": func(ctx context.Context, q asktest.Question) (any, error) {
			var asked struct{ Args json.RawMessage }
			seen, err := q.Calls.Read(ctx, "seen")
			if err = errors.Join(err, q.Into(&asked)); err != nil {
				return nil, err
			}
			_, err = q.Send(ctx, protocol.Request{Method: "DELETE", URL: vendor.URL + "/api/tickets", As: "agent"})
			return map[string]any{"output": map[string]any{"seen": seen, "asked": asked.Args}}, err
		},
	}}).on(e)
	runs(t, e, settings, programmedDesk)
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sink.Record(t.Context(), "MODULE_DESK__TOKEN__ADA", "pat-ada"), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	if err := e.fileModuleTools(t.Context(), e.Company()); err != nil {
		t.Fatal(err)
	}

	pass, _ := e.connectionPass("desk")
	findings, err := pass.Run(t.Context(), setup.PassInput{WebhookBase: "https://crewlet.example.com"})
	if err != nil || len(findings) != 1 || findings[0].Title != "Old tickets" {
		t.Errorf("the card says %+v, %v", findings, err)
	}
	_, call := uses(t, e, "ada")
	if res := call("desk_tidy", `{"days": 30}`); res.Failed || !strings.Contains(res.Output, `\"seen\":{\"tickets\":3}`) ||
		!strings.Contains(res.Output, `\"asked\":{\"days\":30}`) {
		t.Errorf("the tool answers %+v, and neither what the look had seen nor what it was asked", res)
	}
	if want := []string{"GET /api/tickets sk-1", "GET /api/me Bearer pat-ada", "DELETE /api/tickets Bearer pat-ada"}; !slices.Equal(sent, want) {
		t.Errorf("the desk was sent %q, want %q", sent, want)
	}

	c, err := e.connection("desk")
	if err != nil {
		t.Fatal(err)
	}
	by, err := e.moduleSender(c)
	if err != nil {
		t.Fatal(err)
	}
	if reads, _ := e.seatReads("desk", e.Company().Config).(connection.Reads); by.asker == nil || reads.Asker != by.asker {
		t.Error("a sync a person starts asks a program that knows nothing of the last time")
	}

	// A CHANGE NOBODY SAVED is judged by the connection it would make, and one that
	// leaves the connection alone by the one that runs.
	draft := revised(t, e, strings.Replace(settings, "Ada", "Adah", 1), programmedDesk).Config
	if reads, _ := e.seatReads("desk", draft).(connection.Reads); reads.Asker != by.asker || reads.Sender != by.caller {
		t.Error("a change of something else has an asker and a sender of its own")
	}
	draft = revised(t, e, strings.Replace(settings, vendor.URL, "https://another.example.com", 1), programmedDesk).Config
	if reads, _ := e.seatReads("desk", draft).(connection.Reads); reads.Asker == nil || reads.Asker == by.asker || reads.Sender == by.caller {
		t.Error("another address of the desk is judged by what the one that runs says")
	}
}

// A DISCONNECT HAS THE PROGRAM TAKE ITS WEBHOOK AWAY while there is still a key to sign
// that with, and where the vendor won't, nothing the engine keeps is gone either.
func TestADisconnectTakesAProgramsWebhookAway(t *testing.T) {
	t.Parallel()
	var sent []string
	vendor := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		sent = append(sent, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Api-Key")+" "+string(body))
	}))
	defer vendor.Close()
	settings := fmt.Sprintf(`integrations: {desk: {settings: {url: %q, key: "${DESK_KEY}"}}}`+"\n", vendor.URL)
	e := connectedEngine(t, settings)
	e.webhookBase = "https://crewlet.example.com"
	held := true // by somebody the vendor asks first
	(&standInHost{Program: asktest.Program{
		"company": func(context.Context, asktest.Question) (any, error) { return ask.CompanyAnswer{}, nil },
		"webhook": func(ctx context.Context, q asktest.Question) (any, error) {
			var about ask.WebhookQuestion
			if err := q.Into(&about); err != nil {
				return nil, err
			}
			r := protocol.Request{Method: "DELETE", URL: vendor.URL + "/api/hooks", As: "company", Body: []protocol.Piece{{Text: about.Address}}}
			switch {
			case about.Want == ask.WantKept:
				r.Method, r.Body = "PUT", append(r.Body, protocol.Piece{Text: " "},
					protocol.Piece{Secret: &protocol.Secret{Place: "company.signing_secret", In: protocol.InForm}})
			case held:
				return ask.WebhookAnswer{Refused: &ask.Refused{Said: "An owner has to let it go."}}, nil
			}
			_, err := q.Send(ctx, r)
			return ask.WebhookAnswer{}, err
		},
	}}).on(e)
	const steps, register = "  steps:\n    - Under **Webhooks**, add the address with the signing secret.\n", "  register: {by: program}\n"
	if !strings.Contains(programmedDesk, steps) {
		t.Fatal("the desk has other steps")
	}
	runs(t, e, settings, strings.Replace(programmedDesk, steps, register, 1))

	const signer, address = "MODULE_DESK__SIGNING_SECRET", "https://crewlet.example.com/webhooks/desk"
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	// WHO KEEPS THE ADDRESS CURRENT is what a moved public address goes by.
	if passes := e.connectionPasses(nil); len(passes) != 1 || passes[0].Ingress != integration.IngressEngine {
		t.Errorf("the engine looks after %+v, and the program keeps this address", passes)
	}
	pass, _ := e.connectionPass("desk")
	findings, err := pass.Run(t.Context(), setup.PassInput{WebhookBase: e.webhookBase, Sink: sink, By: testParty})
	secret, _ := e.LookupSecret(signer)
	if err != nil || len(findings) > 0 || len(secret) < 40 || !slices.Equal(sent, []string{"PUT /api/hooks sk-1 " + address + " " + secret}) {
		t.Fatalf("the desk was sent %q for a secret of %d characters: %+v, %v", sent, len(secret), findings, err)
	}

	down := pass.(setup.Teardowner)
	_, err = down.Teardown(t.Context(), setup.TeardownInput{By: testParty})
	e.refreshSecrets(t.Context())
	if now, _ := e.LookupSecret(signer); err == nil || !strings.Contains(err.Error(), "An owner has to let it go") || now != secret {
		t.Errorf("a webhook that stays leaves the secret %q, and says %v", now, err)
	}
	stays, _ := integration.ObserveTeardown(integration.State{}, "desk", err, time.Now())
	if want := "Acme Desk's webhook is still there: An owner has to let it go. Look at Acme Desk, then disconnect again."; stays.LastProblem != want {
		t.Errorf("the page says %q, want %q", stays.LastProblem, want)
	}
	held, sent = false, nil
	if _, err = down.Teardown(t.Context(), setup.TeardownInput{By: testParty}); err != nil {
		t.Fatal(err)
	}
	e.refreshSecrets(t.Context())
	if now, _ := e.LookupSecret(signer); now != "" || !slices.Equal(sent, []string{"DELETE /api/hooks sk-1 " + address}) {
		t.Errorf("the desk was sent %q, and the engine holds the secret %q", sent, now)
	}
}

// A PROGRAM THAT MAKES AN AGENT'S APP IS TOLD WHERE THE APP'S EVENTS GO, which is what it
// makes the app with, and where people come back to where it sends any. It is told of no
// address the module's agents do not have, nor on a node that no vendor could reach: the app
// is then made without.
func TestAProgramIsToldWhereAnAppsEventsGo(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	e.externalBase = "https://crewlet.example.com"
	var told ask.Addresses
	(&standInHost{Program: asktest.Program{"change": func(_ context.Context, q asktest.Question) (any, error) {
		var about ask.ChangeQuestion
		err := q.Into(&about)
		told = about.Addresses
		return ask.ChangeAnswer{}, err
	}}}).on(e)
	const public, back = "https://hooks.example.com", "https://crewlet.example.com/trips/desk"
	visited := strings.Replace(moduletest.Apps(), "    rotates: true\n",
		"    rotates: true\n    trips: {create: {by: program, label: Create the robot at Acme}}\n", 1)
	for _, c := range []struct {
		public, definition string
		want               ask.Addresses
	}{
		{"", moduletest.Apps(), ask.Addresses{}},
		{public, moduletest.Apps(), ask.Addresses{Webhook: public + "/webhooks/desk/ada"}},
		{public, moduletest.Robots, ask.Addresses{}},
		{"", visited, ask.Addresses{Back: back}},
		{public, visited, ask.Addresses{Back: back, Webhook: public + "/webhooks/desk/ada"}},
	} {
		told, e.webhookBase = ask.Addresses{Webhook: "nothing, and was not asked"}, c.public
		runs(t, e, deskAgents+"integrations: {desk: {}}\n", c.definition)
		desk, err := e.connection("desk")
		if err != nil {
			t.Fatal(err)
		}
		by, err := e.moduleSender(desk)
		if err != nil {
			t.Fatal(err)
		}
		_, err = by.asker.Change(t.Context(), ask.ChangeQuestion{Change: "create", Steps: 1, Agent: ask.Member{Agent: ask.Agent{Handle: "ada"}}},
			func(context.Context, string, string, string) error { return nil })
		if err != nil || told != c.want {
			t.Errorf("reached at %q, the program is told %+v, want %+v (%v)", c.public, told, c.want, err)
		}
	}
}

// A MODULE'S ADDRESSES ARE CAUGHT UP ON WITH THE VENDORS': the company's, and that of each
// agent that is on, can sign in, and whose deliveries this node could prove. Its program is
// asked about each with where this deployment takes them.
func TestAModulesAddressesAreCaughtUpOn(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	e.webhookBase = "https://hooks.example.com"
	var asked []string
	(&standInHost{Program: asktest.Program{"missed": func(_ context.Context, q asktest.Question) (any, error) {
		var about ask.MissedQuestion
		err := q.Into(&about)
		asked = append(asked, about.Address)
		return ask.MissedAnswer{Tries: []ask.Try{}}, err
	}}}).on(e)
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sink.Record(t.Context(), "MODULE_DESK__HOOK", "s-0"), sink.Record(t.Context(), "MODULE_DESK__HOOK__ADA", "s-1"),
		sink.Record(t.Context(), "MODULE_DESK__TOKEN__ADA", "t-1"), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	e.refreshSecrets(t.Context())
	for definition, want := range map[string][]string{
		moduletest.Apps(): {"https://hooks.example.com/webhooks/desk", "https://hooks.example.com/webhooks/desk/ada"},
		strings.Replace(moduletest.Apps(), "  missed: {by: program, horizon: 72h}\n", "", 1): nil,
		moduletest.Robots: nil,
	} {
		runs(t, e, "roles: [{name: Ada, integrations: {desk: {enabled: true}}}, {name: Sam}]\nintegrations: {desk: {}}\n", definition)
		asked = nil
		for _, target := range e.catchUpTargets(t.Context()) {
			if _, err := target.Failed(t.Context()); err != nil {
				t.Error(err)
			}
		}
		if !slices.Equal(asked, want) {
			t.Errorf("the program is asked about %q, want %q", asked, want)
		}
	}
	// NOTHING IS ASKED FOR AGAIN where nothing outside reaches this deployment.
	runs(t, e, "integrations: {desk: {}}\n", moduletest.Apps())
	if got := e.catchUpTargets(t.Context()); len(got) != 1 {
		t.Fatalf("the premise: there are %d addresses, and the company has one", len(got))
	}
	e.webhookBase = ""
	if got := e.catchUpTargets(t.Context()); len(got) != 0 {
		t.Errorf("with no public address, the targets were %v", got)
	}
}

// WHAT CHANGED AT THE VENDOR AS A DELIVERY WAS SENT AGAIN IS THERE FOR THE NEXT PASS: the
// round is nobody's pass, and its node seals it all the same and reads it from then on.
func TestWhatSendingAgainChangedIsSealed(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	e.webhookBase = "https://hooks.example.com"
	(&standInHost{Program: asktest.Program{"resend": func(context.Context, asktest.Question) (any, error) {
		return ask.ResendAnswer{Keep: map[string]string{"woken": "2026-12-27T05:00:00Z"}}, nil
	}}}).on(e)
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sink.Record(t.Context(), "MODULE_DESK__HOOK", "s-0"), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	const hook, woken = "    hook: {", "    woken: {label: Switched on, by: program}\n"
	runs(t, e, "integrations: {desk: {}}\n", strings.Replace(moduletest.Apps(), hook, woken+hook, 1))
	targets := e.catchUpTargets(t.Context())
	if len(targets) != 1 {
		t.Fatalf("there are %d addresses, and the company has the only one", len(targets))
	}
	if err := targets[0].Redeliver(t.Context(), redeliver.Failure{Attempt: "12"}); err != nil {
		t.Error(err)
	}
	if at, there := e.LookupSecret("MODULE_DESK__WOKEN"); !there || at != "2026-12-27T05:00:00Z" {
		t.Errorf("the next pass reads %q, %t", at, there)
	}
}

// packageOf is the desk's package with definition, in a node's folder, as the settings
// name it.
func packageOf(t *testing.T, p *modulekeep.Packages, definition string, program []byte) config.Module {
	t.Helper()
	archive, err := pack.Write(pack.Files{Definition: []byte(definition), Program: program,
		Licence: []byte("MIT License\n"), Logo: []byte("<svg/>"), Readme: []byte("# Desk\n")})
	if err != nil {
		t.Fatal(err)
	}
	digest, d, _, err := p.Add(archive)
	if err != nil {
		t.Fatal(err)
	}
	return config.Module{Source: "ghcr.io/acme/crewlet-desk", Version: d.Version, Digest: digest}
}

// heldRows is the company's list of packages, which has every one already.
type heldRows struct {
	modulekeep.Rows
	held []string
}

func (h *heldRows) HoldModule(_ context.Context, _ artifactsdomain.Call, hash objstore.Hash) (artifactsdomain.Written, error) {
	h.held = append(h.held, "sha256:"+string(hash))
	return artifactsdomain.Written{}, nil
}

// wasm is the start of a WebAssembly file, which is what tells a package's program.
var wasm = []byte("\x00asm\x01\x00\x00\x00")

// A MODULE WHOSE PROGRAM CAN NEVER RUN HERE IS NOT INSTALLED, and whoever installs it
// reads why. One this node could not try for a reason of its own is, and so is one the
// company has already, which nobody waits for again.
func TestAModuleWhoseProgramCannotRunIsNotInstalled(t *testing.T) {
	t.Parallel()
	rows := &heldRows{}
	packages := &modulekeep.Packages{Dir: t.TempDir(), Rows: rows}
	m := packageOf(t, packages, programmedDesk, wasm)
	silent := packageOf(t, packages, moduletest.Desk, nil)
	unloadable := &host.RunError{Module: "desk", Reason: host.Unloadable, Why: "it needs threads,\nwhich no program has"}
	for name, tc := range map[string]struct {
		comes          error
		module         config.Module
		runs           bool // the company has it already
		prepared, kept int
		says           string
	}{
		"one that never runs":           {comes: unloadable, module: m, prepared: 1, says: "its program can't run on this node, so nothing was changed: it needs threads, which no program has"},
		"one that runs":                 {module: m, prepared: 1, kept: 1},
		"a node that could not try":     {comes: errors.New("the disk is full"), module: m, prepared: 1, kept: 1},
		"one that takes its time":       {comes: &host.RunError{Reason: host.NotReady}, module: m, prepared: 1, kept: 1},
		"one the company has already":   {comes: unloadable, module: m, runs: true, kept: 1},
		"a module that brings no other": {comes: unloadable, module: silent, kept: 1},
	} {
		rows.held = nil
		s := &standInHost{comes: tc.comes}
		e := &Engine{modules: packages}
		s.on(e)
		if tc.runs {
			e.epoch.current.Store(&Company{Config: &config.Company{Modules: map[string]config.Module{"desk": tc.module}}})
		}
		err := e.Installs().Keep(t.Context(), map[string]config.Module{"desk": tc.module})
		if len(s.prepared) != tc.prepared || len(rows.held) != tc.kept {
			t.Errorf("%s: %d prepared and %d kept", name, len(s.prepared), len(rows.held))
		}
		if tc.says == "" && err != nil || tc.says != "" && (!errors.Is(err, config.ErrModuleUnavailable) || !strings.Contains(err.Error(), tc.says)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A MODULE NEVER KEEPS A NODE FROM STARTING, nor from taking a revision on: where its
// memory holds no line for the programs beside what it cannot do without, it keeps none
// and is no larger than it was; with the memory for it, it keeps one.
func TestAModulesProgramNeverKeepsANodeFromStarting(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: programmedDesk}); err != nil {
		t.Fatal(err)
	}
	boot := &config.Bootstrap{}
	starts := func(e *Engine, mib int) error {
		return e.floorsOn(boot, e.budgetNode(boot), nodememory.Memory{Bytes: int64(mib) << 20}, false)
	}
	node := func(mib int) *Engine {
		return &Engine{boot: boot, profile: boot.Profile(""), cores: 2, gitMemory: func() (nodememory.Memory, error) {
			return nodememory.Memory{Bytes: int64(mib) << 20}, nil
		}}
	}
	least := sort.Search(64<<10, func(mib int) bool { return starts(node(mib), mib) == nil })
	if least < 1<<10 || starts(node(least), least) != nil {
		t.Fatalf("the premise: a node with no company starts from %d MiB", least)
	}
	for mib, keeps := range map[int]bool{least: false, least + 2<<10: true} {
		e := node(mib)
		e.holdCompanyWork(boot, cfg)
		if err := starts(e, mib); err != nil || e.budgetNode(boot).Programs != keeps {
			t.Errorf("at %d MiB, %d past the least, it keeps a line for them: %v; its start says %v", mib, mib-least,
				e.budgetNode(boot).Programs, err)
		}
	}

	e := node(least)
	e.holdCompanyWork(boot, &config.Company{})
	lines := e.budgetNode(boot).Of(int64(least)<<20, 0)
	e.boxMemory.Store(&boxMemory{memory: int64(least) << 20, engine: lines.Kept() - lines.Boxes})
	if err := e.boxesWanted(t.Context(), cfg); err != nil {
		t.Errorf("a revision with the first program is refused: %v", err)
	}
}

// WHAT PROGRAMS TAKE OF A NODE THAT KEEPS NO LINE FOR THEM IS NOT FREE for its boxes'
// runs, though it reads as the engine's own use; on one that does, the line was never
// the boxes'.
func TestWhatProgramsTakeIsNotFreeForRuns(t *testing.T) {
	t.Parallel()
	const gib = int64(1 << 30)
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: programmedDesk}); err != nil {
		t.Fatal(err)
	}
	for line, want := range map[int64]int64{0: gib, gib: 0} {
		budget := sandbox.NewBoxBudget(sandbox.BoxRoom{Memory: 8 * gib, CPU: 8000}, nil)
		r, _ := besideRigCapped(t, 2, func(_ *routerRig, opts *sandbox.CoordinatorOptions) { opts.BoxBudget = budget })
		r.e.epoch.current.Store(&Company{Config: cfg})
		(&standInHost{holds: gib}).on(r.e)
		// The engine has two of the four it keeps, and the programs their one.
		kept := &boxMemory{engine: 4*gib + line, programs: line, room: budget.Room()}
		own := 3 * gib
		r.e.boxMemory.Store(kept)
		r.e.tellRoom(machine.Reading{Memory: &machine.Memory{Available: kept.room.Memory + kept.engine - own},
			Crewlet: &machine.Crewlet{Engine: machine.Share{Memory: &own}, Runs: &machine.Together{}}})
		if got := budget.Others().Memory; got != want {
			t.Errorf("with a line of %d the programs have %d of the boxes' room, want %d", line, got, want)
		}
	}
}

// A COMPANY'S PROGRAMS ARE COMPILED AS IT IS TAKEN ON, each from the package its
// settings name, and an engine that stops ends what runs them.
func TestAModulesProgramIsReadyBeforeItIsAsked(t *testing.T) {
	t.Parallel()
	packages := &modulekeep.Packages{Dir: t.TempDir()}
	program := append(slices.Clone(wasm), "of the desk"...)
	cfg := &config.Company{Modules: map[string]config.Module{
		"desk":   packageOf(t, packages, programmedDesk, program),
		"silent": packageOf(t, packages, strings.Replace(moduletest.Desk, "name: desk", "name: silent", 1), nil),
	}}
	if err := cfg.AttachModules(t.Context(), packages); err != nil {
		t.Fatal(err)
	}
	e, s := &Engine{modules: packages}, &standInHost{comes: errors.New("the disk is full")}
	s.on(e)
	e.prepareModules(cfg)
	e.stopPrograms()
	if len(s.ahead) != 1 || s.ahead[0].Module != "desk" || !s.closed {
		t.Fatalf("prepared %+v, closed %v", s.ahead, s.closed)
	}
	file, err := s.ahead[0].Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(file); err != nil || string(got) != string(program) {
		t.Errorf("its file holds %q, %v", got, err)
	}
	if d, _ := cfg.Module("desk"); s.ahead[0].SHA256 != d.Program.SHA256 || s.ahead[0].Protocol != protocol.Version {
		t.Errorf("it is named %s, protocol %d", s.ahead[0].SHA256, s.ahead[0].Protocol)
	}
	(&Engine{}).stopPrograms() // one a failed boot left without a host
}

// WHAT A NODE KEEPS FOR ITS COMPANY'S PROGRAMS, FOR ASK CREWLET'S BOX OR FOR EMAIL REFUSES
// THAT COMPANY NOTHING. Each is told apart as the node is sized, beside what its runs take,
// so a later revision and a move of the files are judged without it, as a node that has no
// room for it starts.
func TestWhatANodeKeepsForItsCompanysOwnRefusesNothing(t *testing.T) {
	t.Parallel()
	boot, cfg := testBootstrap(t), parseCompany(t, boxCompanyDoc("direct", ""))
	e := &Engine{boot: &boot, profile: boot.Profile("node-a"), cores: 4, gitCores: 2}
	e.companyWork.Store(&companyWork{runs: cfg.HostRuns(), programs: true, assistant: true, email: 1 << 30})
	n := e.budgetNode(&boot)
	run, _ := n.BoxFloor()
	if !n.Programs || !n.Assistant || n.Email == 0 || run == 0 {
		t.Fatalf("a node whose company makes runs on it, brings programs, asks questions and has email is sized for %+v", n)
	}
	lines, git, err := e.linesOn(&boot, n, nodememory.Memory{Bytes: 64 << 30}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.limitMemory(&boot, git); err != nil {
		t.Fatal(err)
	}
	kept := *e.boxMemory.Load()
	if lines.Programs == 0 || kept.programs != lines.Programs || lines.Assistant == 0 || kept.assistant != lines.Assistant ||
		lines.Email != 1<<30 || kept.email != lines.Email {
		t.Fatalf("of lines of %d, %d and %d for them the node says %d, %d and %d", lines.Programs, lines.Assistant, lines.Email,
			kept.programs, kept.assistant, kept.email)
	}

	// Each on the least memory it does with where no line is kept for them.
	revised := kept
	revised.memory = kept.engine - kept.programs - kept.assistant - kept.email + run
	e.boxMemory.Store(&revised)
	if err := e.boxesWanted(t.Context(), cfg); err != nil {
		t.Errorf("a revision is refused for it: %v", err)
	}
	nats := config.StoreObjects{Backend: config.ObjectBackendNATS}
	without := e.budgetWith(nats)
	without.Programs, without.Assistant, without.Email = false, false, 0
	e.boxMemory.Store(&boxMemory{memory: nodeFloor(t, without), programs: kept.programs, assistant: kept.assistant, email: kept.email})
	if err := e.memoryHolds(nats); err != nil {
		t.Errorf("a move of the files is refused for it: %v", err)
	}
}

// AN ENGINE COMPILES THE PROGRAMS OF THE COMPANY IT TAKES ON, before anything asks one,
// and none of them outlives it.
func TestAnEngineReadiesItsCompanysProgramsAndEndsThem(t *testing.T) {
	t.Parallel()
	s, r := &standInHost{}, newDrainRig(t)
	r.programs = func() programHost { return s }
	e := r.start(t)
	cfg, err := config.ParseCompanyDocument([]byte(companyWithoutSandboxDoc + moduletest.Installed))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: programmedDesk}); err != nil {
		t.Fatal(err)
	}
	next, err := NewCompanyWith(cfg, e.resolver())
	if err != nil {
		t.Fatal(err)
	}
	e.followCompany(t.Context(), next)
	e.preparing.Wait()
	if prepared, closed := s.did(); len(prepared) != 1 || prepared[0].Module != "desk" || closed {
		t.Errorf("it compiled %+v as it took the company on, and ended them: %v", prepared, closed)
	}
	e.Stop(context.WithoutCancel(t.Context()))
	if _, closed := s.did(); !closed {
		t.Error("it stopped, and its programs run on")
	}
}
