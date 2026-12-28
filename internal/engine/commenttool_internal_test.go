package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/config"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/toolname/toolnametest"
)

// sweptTrackers is what a company's document says of each tracker it can run
// on: Worklet, Jira and none.
var sweptTrackers = map[config.TrackerBackend]struct{ tracker, integration string }{
	config.TrackerWorklet: {tracker: "tracker: {backend: worklet}\n"},
	config.TrackerJira: {tracker: "tracker: {backend: jira}\n",
		integration: "  jira:\n    url: https://acme.atlassian.net\n    token: \"${JIRA_ORG_TOKEN}\"\n"},
	config.TrackerNone: {tracker: "tracker: {backend: none}\n"},
}

// sweptCompany is a company on tracker whose one agent seat, web, runs in a
// container on claude-code, falling back where fallsBack to opencode, and is
// managed by ana, a person, who so leads it. It is on the made-up robots,
// which take grants beside a level, and Meta Ads at read.
func sweptCompany(tracker config.TrackerBackend, fallsBack bool) string {
	on := sweptTrackers[tracker]
	chain, fallback := "zulu", ""
	if fallsBack {
		chain, fallback = "[zulu, oc]", "    oc:\n      harness: opencode\n      model: openrouter/qwen\n      run_in: container\n"
	}
	return `
name: Acme
modules:
  robots: {source: ghcr.io/acme/crewlet-robots, version: 1.0.0, digest: "` + moduletest.Digest + `"}
` + on.tracker + `providers:
  sandbox: {fake: true}
  llm:
    zulu:
      harness: claude-code
      model: claude-sonnet-5
      run_in: container
` + fallback + `integrations:
` + on.integration + `  robots: {}
  meta_ads:
    enabled: true
    app_id: "987654321012345"
    app_secret: ${META_ADS_APP_SECRET}
    business_id: "1234567890"
    ad_accounts: ["act_1112223333"]
    read_token: ${META_ADS_READ_TOKEN}
roles:
  - name: Ana
    handle: ana
    kind: human
    manages: [web]
    contact:
      atlassian_account_id: acc-ana
  - name: Web
    handle: web
    llm: ` + chain + `
    integrations:
      robots: {enabled: true, scope: [acme-prod]}
      meta_ads: {enabled: true, level: read, ad_accounts: ["act_1112223333"]}
`
}

// sweptPages is the one page the data node holds, p1, which a page comment
// names.
type sweptPages struct{ estate.PageReader }

func (sweptPages) Get(context.Context, string, statelog.Freshness) (doclet.Detail, error) {
	return doclet.Detail{Page: doclet.Page{ID: "p1", Title: "Runbook"}}, nil
}

// sweptArtifact is the one artifact the data node holds, web's own, which an
// artifact comment names.
var sweptArtifact = artifacts.IDFor("swept")

// sweptArtifacts is the data node's artifacts, [sweptArtifact] alone.
type sweptArtifacts struct{ estate.ArtifactsReader }

func (sweptArtifacts) Artifact(_ context.Context, id artifacts.ID, _ statelog.Freshness) (
	artifactsdomain.Head, statelog.Position, error) {
	if id != sweptArtifact {
		return artifactsdomain.Head{}, statelog.Position{}, artifactsdomain.ErrNotFound
	}
	head := artifactsdomain.Head{ID: id, Label: id.Label(), Kind: artifacts.KindHTML, Title: "Release notes",
		Owner: "web", OwnerKind: iam.ActorAgent, HeadNumber: 1, Status: artifactsdomain.StatusLive}
	return head, statelog.Position{}, nil
}

// sweptRouter is [routerTo] a data node serving [sweptPages] and [sweptArtifacts].
func sweptRouter(t *testing.T) *estate.Router {
	t.Helper()
	return routerTo(t, estate.Backend{Pages: sweptPages{}, Artifacts: estate.ArtifactsHalf{Reader: sweptArtifacts{}}})
}

// routerTo is a stateless node's router to one data node serving backend, over
// one broker.
func routerTo(t *testing.T, backend estate.Backend) *estate.Router {
	t.Helper()
	broker := memory.NewBroker()
	start := func() *memory.Queue {
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatalf("start: %v", err)
		}
		t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
		return q
	}
	envelopes := routerEnvelopes(t)
	stop, err := estate.Serve(t.Context(), start(), estate.ServerOptions{
		Held: signedasktest.Uncounted, Incarnation: testBoot("data-1"), Envelopes: envelopes,
		Local: &servedEstate{backend: backend},
	})
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	router, err := estate.NewRouter(estate.RouterOptions{
		Queue: start(), Placement: wholeEstate{roster: staticRoster{node: "data-1"}}, Git: noGitletNodes{},
		Self: "agent-1", Session: estate.NewSession(), Timing: estate.Production(), Envelopes: envelopes,
	})
	if err != nil {
		t.Fatalf("estate router: %v", err)
	}
	return router
}

// handedRun is the first executor run a runner hands its launcher, which
// launches nothing.
type handedRun struct {
	mu  sync.Mutex
	req *runner.AgentRunRequest
}

func (h *handedRun) LaunchExecutor(_ context.Context, req runner.AgentRunRequest) (runner.Launched, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.req == nil {
		h.req = &req
	}
	return runner.Launched{}, errSweptRunNotLaunched
}

// handed is the run the runner handed, nil before it handed one.
func (h *handedRun) handed() *runner.AgentRunRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.req
}

// errSweptRunNotLaunched is the runner's launch refused: the case launches
// what it was handed itself.
var errSweptRunNotLaunched = errors.New("the case launches the run itself")

// sweptBox is what a swept run's box asks of the work its agent leaves running
// ([sandbox.HoldAsker]): whether the runner it is launched on asks, and whether
// the seat's chain holds, after that member, one whose runner does; and the
// conversation its turn serves, none unless set.
type sweptBox struct {
	asks, laterAsks bool
	conversation    string
}

// sweptRun is web's executor run on its company's tracker, launched by a
// stateless node equipped as a node is: the run's request as the box got it,
// and a client on its tool bridge.
type sweptRun struct {
	job sandbox.RunRequest
	box *mcp.ClientSession
}

// launchSwept launches web's executor run on tracker: the node is a stateless
// one reaching a data node for the company's native halves (startRemote), its
// epoch equipped by [Engine.equip], so the seat holds exactly the tools a node
// gives it; the turn is told its access as the dispatch tells it
// ([Engine.capabilityFor]); its runner builds the executor's request over the
// seat's registry ([Engine.seatRegistry]); and that request is launched in a
// container box whose browser is ready, on the seat's first member, whose
// runner asks what becomes of the work its agent leaves running as box says,
// on a bridge the case dials.
func launchSwept(t *testing.T, tracker config.TrackerBackend, box sweptBox) sweptRun {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: server.URL})
	var serving atomic.Pointer[http.ServeMux]
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serving.Load().ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", bridge.Handler())
	mux.Handle(mcpbridge.BrowserPattern, bridge.BrowserHandler())
	serving.Store(mux)

	cfg, err := config.ParseCompanyDocument([]byte(sweptCompany(tracker, box.laterAsks)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Robots}); err != nil {
		t.Fatalf("the robots: %v", err)
	}
	c, err := NewCompany(cfg)
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	if got := c.Config.TrackerBackendFor(); got != tracker {
		t.Fatalf("the premise: the company runs %s, want %s", got, tracker)
	}
	seat := c.Org.AgentSeatByHandle("web")
	seat.Sandbox = &org.RoleSandbox{Browser: true}
	c.Config.Providers.Sandbox = localCatalogue("")
	members := []phase.Entry{{Key: "zulu", Provider: harnessProvider(t,
		chainMember{key: "zulu", agent: "claude-code", model: "claude-sonnet-5", runIn: config.PlacementContainer})}}
	refusals := []phase.Entry{{Key: "zulu", Provider: refusingProvider{}}}
	if box.laterAsks {
		members = append(members, phase.Entry{Key: "oc", Provider: harnessProvider(t,
			chainMember{key: "oc", agent: "opencode", model: "openrouter/qwen", runIn: config.PlacementContainer})})
		refusals = append(refusals, phase.Entry{Key: "oc", Provider: refusingProvider{}})
	}
	launchable, err := phase.NewRegistry(members)
	if err != nil {
		t.Fatalf("phase registry: %v", err)
	}
	c.Models = launchable
	e, runners := launchRigRunners(t, c, bridge)
	// META ADS' KEYS ANSWER, so what refuses a call on it is the call itself.
	e.environ = config.MapSource{"META_ADS_APP_SECRET": "app-secret", "META_ADS_READ_TOKEN": "read-token"}
	(&standInHost{}).on(e)
	jobs := runners["claude-code"]
	jobs.HoldAsks, runners["opencode"].HoldAsks = box.asks, box.laterAsks
	provider, err := c.catalogue.Provider(sandbox.Container)
	if err != nil {
		t.Fatalf("the container cell's provider: %v", err)
	}
	provider.(*sandbox.FakeProvider).Made = func(made *sandbox.FakeSandbox) {
		made.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if cmd == boxhelper.EnsureCommand(made.Home()) {
				return sandbox.ExecResult{Stdout: shellword.LoginAnswer(ensureReady(browser.ExpectedChromiumVersion, "expected"))}, nil
			}
			return sandbox.ExecResult{}, nil
		}
	}

	// A NODE WITHOUT `data`, its halves the company's: what equip registers
	// is then the router's tools for what the company runs, and no other.
	e.router, e.mode = sweptRouter(t), statelog.ModeNormal
	e.backends.Fleet, e.backends.Coord = coordmemory.NewFleet(), coordmemory.New()
	// AND TAKING UPLOADS, as every node with its stores does, so the
	// artifact tools are among what it registers.
	objects, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	e.objects, e.leaseTTL, e.incarnation = &objectStore{store: objects}, 45*time.Second, "agent-1:1"
	if err := e.startRemote(c); err != nil {
		t.Fatalf("startRemote: %v", err)
	}
	if err := e.equip(t.Context(), c); err != nil {
		t.Fatalf("equip: %v", err)
	}

	// ITS ACCOUNT AT THE ROBOTS ACTIVE, as a sync records it, so its line says
	// how a permission they refuse is asked for.
	ledger, err := e.seatAccessReads()
	if err != nil {
		t.Fatalf("the seat access ledger: %v", err)
	}
	if err := ledger.Put(t.Context(), seataccess.Record{Kind: "robots", Handle: "web",
		Lanes: map[seataccess.Lane]seataccess.LaneRecord{"robots": {
			Observed: seataccess.Observed{Exists: true, Enabled: true}}}}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	turnID := uuid.NewString()
	told := e.capabilityFor(t.Context(), c, "web", turnID, "", time.Time{}, types.AsksNobody(box.conversation, nil))
	refusing, err := phase.NewRegistry(refusals)
	if err != nil {
		t.Fatalf("phase registry: %v", err)
	}
	// THE RUNNER LAUNCHES NOTHING, on a model that refuses: what it hands
	// its launcher is launched below, on the harness the seat runs on.
	c.Models = refusing
	handed := &handedRun{}
	l := launcherOn(e, c, seat, turnID)
	l.turn.ConversationKey = box.conversation
	r, err := c.RunnerFor(t.Context(), "web", e.seatRegistry(c, "web"), RunnerInput{Fleet: e.FleetTime(),
		Turn: runner.Turn{RunID: turnID, ConversationKey: box.conversation, Context: l.turn},
		Task: "check the release page", Reply: turn.NoReply(), Launcher: handed, Sessions: testSessions(t),
		Access: told.access})
	if err != nil {
		t.Fatalf("RunnerFor: %v", err)
	}
	_, _, _ = r.Execute(t.Context(), 1, "", nil)
	c.Models = launchable
	run := handed.handed()
	if run == nil {
		t.Fatal("the runner handed its launcher no run")
	}

	req := *run
	req.Surface, req.Fence = req.Surface.ForTurn(l.turn), e.seatFence("web")
	if _, err := l.LaunchExecutor(t.Context(), req); err != nil {
		t.Fatalf("LaunchExecutor: %v", err)
	}
	started := jobs.Started()
	if len(started) != 1 {
		t.Fatalf("%d jobs started, want 1", len(started))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	client, err := mcp.NewClient(&mcp.Implementation{Name: "coding-agent", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: started[0].MCPServers[config.ToolServerName].URL,
			HTTPClient: httpxtest.Pool(t)}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return sweptRun{job: started[0], box: client}
}

// section is the part of text under heading up to the next heading of its
// level, "" where text has none.
func section(text, heading string) string {
	_, under, found := strings.Cut(text, heading+"\n")
	if !found {
		return ""
	}
	under, _, _ = strings.Cut(under, "\n## ")
	return heading + "\n" + under
}

// lineWith is the line of text holding words, "" where none does.
func lineWith(text, words string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, words) {
			return line
		}
	}
	return ""
}

// The texts the sweep holds to the tools a run is offered, by where the run
// reads them.
const (
	sweptAccess     = "Your access's opening"
	sweptGrant      = "Your access's line on the robots"
	sweptEscalation = "the escalation section"
	sweptAsk        = "the ask section"
	sweptBrowser    = "the browser paragraph"
	sweptWork       = "the section on work still running"
)

// namesUnlisted is each place in said that names a tool of universe the run is
// not listed, the place's own tool aside: a description, an argument or a
// refusal may name the tool it is.
func namesUnlisted(universe, listed []string, said map[string]string) []string {
	var out []string
	for where, text := range said {
		for _, word := range strings.FieldsFunc(text, func(r rune) bool {
			return r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9')
		}) {
			if slices.Contains(universe, word) && !slices.Contains(listed, word) && !strings.HasPrefix(where, word+"'s ") {
				out = append(out, where+" names "+word)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// A RUN OF A TURN AN EMAIL STARTED READS NO WAY TO ASK A PERSON in anything its launch hands
// it, on a seat that holds every way: neither in the contract, nor beside its access, nor
// among its own instructions, nor beside its browser. Each says what to do instead. One
// text that still sent it to a person would have it spend its calls on refusals.
//
// Mutations, each red: launch it with the turn's conversation left off; compose its access
// as any other turn's; leave the contract's word on parking.
func TestARunOfAnEmailsTurnReadsNoWayToAskAPerson(t *testing.T) {
	t.Parallel()
	run := launchSwept(t, config.TrackerWorklet, sweptBox{conversation: bob.Login})
	read := strings.Join([]string{run.job.System, run.job.Brief, run.job.FreshBrief, run.job.RefusedBrief}, "\n")
	for _, never := range []string{builtin.AskAndWaitTool, builtin.RequestAccessTool, "a person's answer",
		"Ask the person who decides", "ask an administrator", "ask one for more", "ask them"} {
		if line := lineWith(read, never); line != "" {
			t.Errorf("the run reads %q: %s", never, line)
		}
	}
	for _, instead := range []string{"nobody is asked in it", "Nobody is asked for more in this work",
		"nobody is asked in this work", "Ask nobody to take it"} {
		if !strings.Contains(read, instead) {
			t.Errorf("the run does not read %q:\n%s", instead, run.job.System)
		}
	}
}

// A RUN IS TOLD OF COMMENT_ON_WORK_ITEM AND REQUEST_ACCESS ONLY WHERE ITS
// COMPANY RUNS WORKLET, which alone offers them, and of no tool it is not
// listed (ADR-0214). A browser seat's run, launched by a node equipped as every
// node is, of a company on Jira or none reads neither in any text it is handed,
// any tool its bridge lists, or the refusal of a call that asks a person,
// withdraws, offers a grant or reaches above its level; it reads what it holds
// instead. A Worklet run reads each in each place that names it, every section
// held apart. No run reads there any declared tool it is not listed.
//
// Mutations, each red: name either tool in any of those places whatever the
// offer; or name it for no tools, and a Worklet run is not told; name an
// operator's tool, list_work_views or restore_work_item, to a seat.
func TestARunIsToldOfTheCommentAndAccessToolsOnlyWhereItsCompanyRunsWorklet(t *testing.T) {
	t.Parallel()
	for tracker := range sweptTrackers {
		t.Run(string(tracker), func(t *testing.T) {
			t.Parallel()
			onWorklet := tracker == config.TrackerWorklet
			run := launchSwept(t, tracker, sweptBox{})
			access := section(run.job.System, "## Your access")
			said := map[string]string{
				"the run's standing instructions": run.job.System, "the run's brief": run.job.Brief,
				"the run's fresh brief": run.job.FreshBrief, "the run's brief on a refused resume": run.job.RefusedBrief,
				sweptAccess:     lineWith(access, "What you can reach with your own credentials now."),
				sweptGrant:      lineWith(access, "- Acme Robots (acme-prod): "),
				sweptEscalation: section(run.job.System, "## When a decision is not yours to make"),
				sweptAsk:        section(run.job.System, "## When you need a person's answer"),
				sweptBrowser:    lineWith(run.job.System, "can take control of your browser"),
			}
			for _, skill := range run.job.Skills {
				said["the skill "+skill.Name] = skill.Description + "\n" + skill.Body
			}
			for _, where := range []string{sweptAccess, sweptGrant, sweptAsk, sweptBrowser} {
				if said[where] == "" {
					t.Fatalf("the premise: the run reads no %s:\n%s", where, run.job.System)
				}
			}
			if (said[sweptEscalation] != "") != onWorklet {
				t.Fatalf("the premise: a run of a company on %s reads the escalation section: %v", tracker,
					said[sweptEscalation] != "")
			}

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			listed, err := run.box.ListTools(ctx, nil)
			if err != nil {
				t.Fatalf("list tools: %v", err)
			}
			var names []string
			for _, tool := range listed.Tools {
				names = append(names, tool.Name)
				schema, err := json.Marshal(tool.InputSchema)
				if err != nil {
					t.Fatal(err)
				}
				said[tool.Name+"'s description"], said[tool.Name+"'s arguments"] = tool.Description, string(schema)
			}
			for _, tool := range []string{builtin.AskAndWaitTool, builtin.CommentOnPageTool, builtin.WithdrawAskTool,
				builtin.CommentOnArtifactTool, "meta_ads_read", builtin.WaitForBrowserTool} {
				if !slices.Contains(names, tool) {
					t.Fatalf("the premise: the run's bridge lists no %s: %v", tool, names)
				}
			}
			for _, tool := range []string{builtin.CommentOnWorkTool, builtin.RequestAccessTool} {
				if slices.Contains(names, tool) != onWorklet {
					t.Fatalf("the premise: a run of a company on %s is listed %s: %v", tracker, tool, !onWorklet)
				}
			}
			for tool, args := range map[string]map[string]any{
				builtin.CommentOnPageTool: {"page": "p1", "body": "@ana can you sign this off?", "asks": true},
				builtin.WithdrawAskTool:   {"reason": "The work moved on."},
				builtin.CommentOnArtifactTool: {"artifact": sweptArtifact.String(), "body": "@ana which colour?",
					"asks": true},
				builtin.AskAndWaitTool: {"question": "Which release goes out?", "context": "Both are ready.",
					"to": "requester", "branch": "wip/release", "recommended": "hold", "rationale": "Nothing presses.",
					"role": "release owner", "options": []any{
						map[string]any{"id": "grant-admin", "label": "Admin", "detail": "Ship it as an admin."},
						map[string]any{"id": "hold", "label": "Hold", "detail": "Ship it next week."}}},
				"meta_ads_read": {"operation": "campaign.update"},
			} {
				res, err := run.box.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
				if err != nil {
					t.Fatalf("call %s: %v", tool, err)
				}
				if !res.IsError {
					t.Fatalf("the premise: %s answered %q, want it refused", tool, boxText(res))
				}
				said[tool+"'s refusal"] = boxText(res)
			}
			for tool, refused := range map[string]string{
				builtin.CommentOnPageTool:     "`asks` is true and this names a person (",
				builtin.CommentOnArtifactTool: "`asks` is true and this names a person (",
				builtin.AskAndWaitTool:        "which only an access request the engine builds may use",
				"meta_ads_read":               "is operate-class, which meta_ads_read does not make",
			} {
				if !strings.Contains(said[tool+"'s refusal"], refused) {
					t.Fatalf("the premise: %s was not refused as the case asks: %q", tool, said[tool+"'s refusal"])
				}
			}

			for _, tool := range []string{builtin.CommentOnWorkTool, builtin.RequestAccessTool} {
				var named []string
				for where, text := range said {
					if strings.Contains(text, tool) {
						named = append(named, where)
					}
				}
				slices.Sort(named)
				if !onWorklet && len(named) != 0 {
					t.Errorf("a run of a company on %s, offered no %s, is told of it in %v", tracker, tool, named)
				}
			}
			if named := namesUnlisted(toolnametest.Names(t), names, said); len(named) != 0 {
				t.Errorf("a run of a company on %s is told of tools it is not listed: %v", tracker, named)
			}
			told := map[string][]string{
				builtin.CommentOnWorkTool: {sweptEscalation, sweptAsk, sweptBrowser,
					builtin.AskAndWaitTool + "'s description", builtin.CommentOnPageTool + "'s description",
					builtin.WithdrawAskTool + "'s description", builtin.CommentOnPageTool + "'s refusal",
					builtin.CommentOnArtifactTool + "'s refusal", "meta_ads_read's refusal"},
				builtin.RequestAccessTool: {sweptAccess, sweptGrant, builtin.AskAndWaitTool + "'s refusal",
					"meta_ads_read's refusal"},
			}
			instead := map[string]string{
				sweptAccess:  "ask one for more in a message.",
				sweptGrant:   "ask an administrator for that one permission in a message; never ask",
				sweptAsk:     "ask whoever owes it with a message,",
				sweptBrowser: "To have one act in it, ask them with a message, then wait",
				builtin.AskAndWaitTool + "'s refusal": "give the option another id, or ask an administrator " +
					"for access in a message",
				"meta_ads_read's refusal": ", in words: they set it under Settings",
				builtin.CommentOnPageTool + "'s refusal": "A comment here asks agents only: ask a person in a " +
					"message, or with `" + builtin.AskAndWaitTool + "`",
				builtin.CommentOnArtifactTool + "'s refusal": "A comment here asks agents only: ask a person in a " +
					"message, or with `" + builtin.AskAndWaitTool + "`",
			}
			if onWorklet {
				for tool, wheres := range told {
					for _, where := range wheres {
						if !strings.Contains(said[where], tool) {
							t.Errorf("a run of a company on Worklet is not told of %s in %s:\n%s", tool, where,
								said[where])
						}
					}
				}
				return
			}
			for where, want := range instead {
				if !strings.Contains(said[where], want) {
					t.Errorf("a run of a company on %s is not told what it holds in %s, %q:\n%s", tracker, where,
						want, said[where])
				}
			}
		})
	}
}

// boxText is a call's answer as the box reads it.
func boxText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

// A RUN IS TOLD OF FINISH_RUN ONLY WHERE ITS BRIDGE LISTS IT (ADR-0214), where
// the box it is launched in asks (ADR-0213), though every executor's surface
// holds the tool and its seat's chain may hold a member whose box asks. A
// browser seat's run on a box that asks is listed it, reads what to do with it
// in its standing instructions and ask_and_wait's description, and is told in
// its question's answer that work still running holds the run open; on one that
// never asks, nothing it is handed says either.
//
// Mutations, each red: render the bridge's descriptions among the surface's
// active names, or put the surface's offer on a call in place of what the
// bridge lists; write any of those texts whatever the run is listed; list the
// tool, or write the section, wherever the seat's chain holds a box that asks.
func TestARunIsToldOfFinishRunOnlyWhereItsBridgeListsIt(t *testing.T) {
	t.Parallel()
	for name, box := range map[string]sweptBox{
		"a box that asks":       {asks: true},
		"a box that never asks": {},
		"a box that never asks, on a chain whose next member's does": {laterAsks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := launchSwept(t, config.TrackerWorklet, box)
			said := map[string]string{
				"the run's standing instructions": run.job.System, "the run's brief": run.job.Brief,
				"the run's fresh brief": run.job.FreshBrief, "the run's brief on a refused resume": run.job.RefusedBrief,
				sweptWork: section(run.job.System, "## Work still running when you finish"),
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			listed, err := run.box.ListTools(ctx, nil)
			if err != nil {
				t.Fatalf("list tools: %v", err)
			}
			var names []string
			for _, tool := range listed.Tools {
				names = append(names, tool.Name)
				schema, err := json.Marshal(tool.InputSchema)
				if err != nil {
					t.Fatal(err)
				}
				if tool.Name != builtin.FinishRunTool {
					said[tool.Name+"'s description"], said[tool.Name+"'s arguments"] = tool.Description, string(schema)
				}
			}
			if slices.Contains(names, builtin.FinishRunTool) != box.asks {
				t.Fatalf("the premise: a run on %s is listed %s: %v", name, builtin.FinishRunTool, !box.asks)
			}
			res, err := run.box.CallTool(ctx, &mcp.CallToolParams{Name: builtin.AskAndWaitTool, Arguments: map[string]any{
				"question": "Which release goes out?", "context": "Both are ready.", "to": "requester",
				"branch": "wip/release", "recommended": "hold", "rationale": "Nothing presses.", "role": "approver",
				"options": []any{map[string]any{"id": "ship", "label": "Ship", "detail": "Ship it now."},
					map[string]any{"id": "hold", "label": "Hold", "detail": "Ship it next week."}}}})
			if err != nil || res.IsError {
				t.Fatalf("the premise: ask_and_wait answered %q (%v), want the question recorded", boxText(res), err)
			}
			said[builtin.AskAndWaitTool+"'s answer"] = boxText(res)
			for where, words := range map[string]string{
				sweptWork: "`" + builtin.FinishRunTool + "`",
				builtin.AskAndWaitTool + "'s description": "`" + builtin.FinishRunTool + "`",
				builtin.AskAndWaitTool + "'s answer":      "at once while work still running holds it open",
			} {
				if strings.Contains(said[where], words) != box.asks {
					t.Errorf("a run on %s is told %q in %s: %v, want %v:\n%s", name, words, where, !box.asks,
						box.asks, said[where])
				}
			}
			if box.asks {
				return
			}
			var named []string
			for where, text := range said {
				if strings.Contains(text, builtin.FinishRunTool) || strings.Contains(text, "still running holds") {
					named = append(named, where)
				}
			}
			slices.Sort(named)
			if len(named) != 0 {
				t.Errorf("a run on %s, listed no %s, is told of it in %v", name, builtin.FinishRunTool, named)
			}
		})
	}
}
