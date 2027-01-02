// Package harness drives a harness the operator already pays a
// subscription for, headless, behind [llm.Provider]: a seat's phase as the
// harness's own loop over the seat's tools, and a text function as one answer.
//
// It is the backend of every phase but one: the reviewer and the side passes
// call [Provider.Complete] on this host, with the harness's own shell and
// file tools denied by its profile. A seat's EXECUTOR
// is not a call through it — it is the same harness's own agentic run in a box
// (internal/sandbox/executor), which reads this entry's identity from here
// ([Provider.Harness], [Provider.ModelArgument], the Sandbox* environment and
// credentials) and, at launch, whether the entry sits out
// ([Provider.SittingOut]).
//
// WHICH HARNESSES is the profile table's answer, not this comment's —
// [harnessprofile.BuiltinNames] reads the shipped table and config's tests hold it
// to the agent names a document may write. A
// prose list here would be a second copy of that answer with nothing checking
// it, and it already went stale by three.
//
// The harness holds the operator's OAuth login, so Crewlet never sees a password
// and never re-implements a vendor's auth. What makes this more than "shell
// out to a harness" is three problems it has to solve first, and each is a file
// here:
//
//   - SHARED MEMORY. A harness keeps sessions, history, todos and project notes
//     under one home, so seven seats on one subscription would read each
//     other's transcripts. Every call runs in its own seat home with HOME,
//     the XDG variables and the vendor's own relocation variable pointed
//     inside it, in an empty per-call working directory, with an ALLOWLISTED
//     environment rather than the engine's — see workspace.go and env.go.
//
//   - A LOOP OF ITS OWN. A seat's phase hands the harness its tools as one MCP
//     server ([llm.ToolHost]), served for the run alone on a socket the
//     relay reaches, and the harness calls them natively, asking its model again
//     and again until it answers or the engine ends the run. So the engine
//     sees the calls and nothing between them: the harness's own record — its
//     stream, or a file it writes — is read as it goes for each model request,
//     its prose and its cost, and handed to the host; a refreshed login is
//     carried back at each call; and a model call made inside one of the
//     run's calls runs on the run's slot — see toolrun.go, record.go and
//     slots.go. A harness whose loop runs in a server of its own (OpenCode 2.1)
//     has that server started first and waited for until it has the tools,
//     and the run is its client — see serve.go. A text function — no tools —
//     is one prompt in and one answer out, as it always was.
//
//   - VENDOR DRIFT. These flags and JSON shapes change between releases, so
//     every profile field is data an operator can replace from YAML rather
//     than a Go literal that needs a Crewlet release — see [harnessprofile].
//
// WHAT THE VENDOR SAID IS THE ACCOUNT'S, NOT THE ENTRY'S (ADR-0069). A sit-out,
// the readiness verdict and the last answer and refusal are kept per sign-in
// ([SignInID]) in one node-wide registry ([Plans]) that outlives every apply,
// so a rebuilt entry on the same account keeps its window, a new credential
// starts clean, and entries on one credential pause together: see plans.go.
//
// The backend obeys the same two rules as every other member of this
// contract: it does not retry, and it classifies a failure no further than a
// coarse kind. The one classification that is genuinely its own is a SPENT
// SUBSCRIPTION, read from the harness's own report of a run that gave no answer:
// a status in one of its events, else a vendor's verbatim sentinel, with the
// reset instant it carries. Never by keyword, which is how the same recognition
// was got wrong twice before, and never from what the model said (see
// [classifyMarkers]).
//
// # Constraints a change must keep
//
// Building a provider writes nothing, so `crewlet validate` is not a write to
// the host: the workspace is a process-wide map and a configured bundle is
// restored by [RestoreConfiguredBundle], never by New.
//
// A harness that started is never fatal. run's error means only that none did;
// everything that happened to one that ran is a result its caller classifies
// (exec.go).
//
// A call handed a key runs in a key home of its seat AND entry, never seeded
// with the login and never carried back from: a harness may keep the key in its
// login file, where another entry's call would sign in with it (see
// [Workspace.AcquireForKey]).
//
// A harness that keeps a daemon for its home's calls
// ([harnessprofile.HomeDaemon]) runs one call per home, and its daemon ends with
// the call that started it ([Workspace.stopDaemon]).
//
// A bench is never shared with the fleet: each peer learns a spent plan from
// its own calls once per window, and a coordination read in front of every
// call would put the store under every turn.
//
// A harness that reports no usage is charged four characters a token, which
// doctor says; cache reads and writes are summed back into the input.
package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

var log = logging.Get("llm.harness")

// providerName is what a classified failure calls this backend.
const providerName = "harness"

// Config is one harness provider entry, fully resolved.
//
// Resolved, not referenced: Token and APIKey hold values, never "${VAR}".
// Tier B stores its references verbatim so an exported revision carries no
// secrets, and resolution happens once, here, where the provider is built.
type Config struct {
	// Key is the providers.llm key, for log lines and error messages.
	Key string
	// Model is passed to the harness's model flag. Empty means the harness's own
	// default, and a profile with no model flag requires it to be empty.
	Model string
	// Effort is the reasoning effort passed through the profile's effort args.
	// Empty passes none, and the harness runs at its own default.
	Effort string
	// Workflows is the entry's `workflows`: its executor runs may start the
	// harness's own multi-agent workflows ([Provider.Workflows]).
	Workflows bool
	// AutoMode is whether the entry has auto mode on (config.LLMProvider.AutoModeOn): its
	// executor runs work in the harness's own ([Provider.AutoMode]).
	AutoMode bool
	// Harness names the built-in profile.
	Harness string
	// StateDir is the resolved state directory. The harness keeps its login and
	// its per-seat homes under <StateDir>/<Agent> ([Shared]), so entries on
	// one directory share a login only when they drive one harness.
	StateDir string
	// Overrides are the operator's profile edits.
	Overrides map[string]any
	// Timeout caps one stretch of the model's own work: a text function's
	// whole call, and on a run with tools each stretch with none of the
	// seat's tools in flight — see [stretch].
	Timeout time.Duration
	// MaxConcurrent caps this provider's simultaneous processes — see
	// slots.go for the calls made inside a run's own tool calls.
	MaxConcurrent int
	// Env is extra child environment, already ${VAR}-resolved.
	Env map[string]string
	// EnvReferences is, by Env's variable, what each ${VAR} of its value resolved
	// to: a secret whatever the variable is named ([Provider.EnvReferences]). Read
	// where Env is, since a later reading could find another value.
	EnvReferences map[string][]string
	// Auth is the resolved credential material and the mode that decides
	// which of it reaches the child.
	Auth Auth
	// CredentialBundle is a resolved bundle from `crewlet llm export`,
	// restored into a credential directory holding no login, or over a login
	// installed before it ([Provider.RestoreBundle]), so a container rebuilt
	// on every deploy comes up already authenticated. Kept, not restored, by
	// [New]: [Provider.RestoreConfiguredBundle] is the restore, made by
	// whoever builds the entry to run it.
	CredentialBundle string
	// Plans is the node's registry of sign-ins, which the entry's sit-outs
	// and readiness are kept in ([Plans]): the engine creates one for the
	// process and hands it to every build, so a rebuilt entry with the same
	// sign-in finds the windows its predecessor was sitting out. Nil gives
	// the entry a registry of its own, under a random key: what a `crewlet
	// llm` command, which builds one entry to report on it, needs.
	Plans *Plans
	// CredentialBundleConfigured is whether CredentialBundle came from
	// auth.credential_bundle rather than the conventional
	// CREWLET_LLM_CLI_<KEY>_CREDENTIALS ([harnessprofile.BundleVarName]), for the lines that
	// tell an operator what retires it ([Provider.LogoutNotice]) — the same
	// split [Auth.TokenConfigured] makes for the token.
	CredentialBundleConfigured bool
}

// Provider is a harness behind the language-model contract.
type Provider struct {
	key    string
	model  string
	effort string
	// workflows and autoMode are [Config.Workflows] and [Config.AutoMode].
	workflows bool
	autoMode  bool
	harness   string
	profile   harnessprofile.Profile
	ws        *Workspace
	env       map[string]string
	// envReferences is [Config.EnvReferences].
	envReferences map[string][]string
	auth          Auth
	timeout       time.Duration

	// routes is the env's routes, read once by [New] ([readRoutes]): what
	// [Provider.EntryID] is built from.
	routes map[string]string

	// termGrace is how long every child this provider starts has to exit once
	// signalled — always [termGrace]. A field rather than the constant at each
	// exec so that one value reaches all of them, and so the suite can watch a
	// stubborn child be killed at a grace it can afford to wait out.
	termGrace time.Duration

	// bundle is [Config.CredentialBundle], which
	// [Provider.RestoreConfiguredBundle] restores, and bundleConfigured
	// [Config.CredentialBundleConfigured].
	bundle           string
	bundleConfigured bool

	// slots caps concurrent child processes. A buffered channel rather
	// than a semaphore type because acquisition has to be selectable
	// against the caller's context: a seat whose turn was cancelled while
	// queueing must not go on to launch a process nobody is waiting for.
	slots chan struct{}

	// plans is the node's registry of sign-ins ([Config.Plans]), and plan
	// the [Plan] of the sign-in the entry last read itself to call as
	// (planOf), under planMu: what the entry's sit-outs and readiness are
	// kept in ([Provider.Plan]).
	plans  *Plans
	planMu sync.Mutex
	plan   *Plan
	planOf SignInID

	// zone is the time zone every child this provider starts is handed as
	// TZ ([childZone]), and so the zone a reset the harness names with no zone
	// of its own is read in.
	zone *time.Location

	// janitor empties the captures something still held at their child's
	// end until it lets go: one per provider, ready as it is.
	janitor childrun.Janitor
	// hooks are a run's seams; nil is the platform. The suite's alone.
	hooks *runHooks

	// pages reads the engine's web fetch's pages; nil is the process's reader
	// ([publicPages]). The suite's alone.
	pages pageReader

	// toldUnread is where an address that names no host stands, once logged
	// ([Provider.openGate]): the entry's, whichever of its runs met it.
	toldUnread *sync.Map

	// box is where the provider's runs go, nil for this machine ([Provider.Boxed]), and
	// boxNeeds what it has to have for them.
	box      *Box
	boxNeeds BoxNeeds

	// now is the clock the bench is read against — time.Now, and a fixed
	// clock in the suite, which has to watch a window end without waiting
	// a minute for it — and the one a run's record reader dates each
	// request by ([llm.Turn.Seen]).
	now func() time.Time
}

var _ llm.Provider = (*Provider)(nil)

// stateSetting names what an operator sets to move where this provider's
// children write their output, for an error that has to say it.
func (p *Provider) stateSetting() string {
	return fmt.Sprintf("providers.llm.%s.state_dir", p.key)
}

// New builds a harness provider.
//
// Like every other backend, it builds even when no login is present: the call
// then fails with the vendor's own "not authenticated", which names the harness
// and is exactly what `crewlet llm doctor` explains. A constructor that
// refused to exist would take the whole company down at boot over one
// provider's credentials.
func New(cfg Config) (*Provider, error) {
	profile, err := harnessprofile.Load(cfg.Harness, cfg.Overrides)
	if err != nil {
		return nil, err
	}
	// Config refuses the same shape (on every write and at apply), so a
	// document that reaches here with it was never validated — a caller
	// building the provider from code.
	if cfg.Model != "" && !profile.TakesModel() {
		return nil, fmt.Errorf(
			"harness %q: no model_args element of the %q harness carries {model}, so model %q "+
				"would be ignored — remove it, or declare overrides.model_args with {model}",
			cfg.Key, cfg.Harness, cfg.Model)
	}
	routes, err := readRoutes(cfg.Key, profile, cfg.Env)
	if err != nil {
		return nil, err
	}
	if cfg.StateDir == "" {
		return nil, fmt.Errorf("harness %q: state_dir is empty — it is derived per "+
			"provider key at config load, so an empty one means the derivation was skipped", cfg.Key)
	}
	ws, err := Shared(cfg.StateDir, cfg.Harness, profile)
	if err != nil {
		return nil, err
	}
	slots := cfg.MaxConcurrent
	if slots <= 0 {
		slots = 1
	}
	plans := cfg.Plans
	if plans == nil {
		plans = NewPlans(nil)
	}
	_, zone := childZone()
	p := &Provider{
		plans:            plans,
		zone:             zone,
		key:              cfg.Key,
		bundle:           cfg.CredentialBundle,
		bundleConfigured: cfg.CredentialBundleConfigured,
		model:            cfg.Model,
		effort:           cfg.Effort,
		workflows:        cfg.Workflows,
		autoMode:         cfg.AutoMode,
		harness:          cfg.Harness,
		profile:          profile,
		ws:               ws,
		env:              cfg.Env,
		envReferences:    cfg.EnvReferences,
		routes:           routes,
		auth:             cfg.Auth,
		timeout:          cfg.Timeout,
		termGrace:        termGrace,
		slots:            make(chan struct{}, slots),
		toldUnread:       &sync.Map{},
		now:              time.Now,
	}
	if p.timeout <= 0 {
		return nil, fmt.Errorf("harness %q: timeout is zero — a harness call with no "+
			"wall-clock cap holds a seat forever", cfg.Key)
	}
	// THE BUNDLE IS NOT RESTORED HERE. Building a provider is what
	// `crewlet validate` does to a document, and a constructor that wrote a
	// login into the state directory — under the shared login's lock, which
	// can wait out another writer — would make validating a document a write
	// to the host and a wait nobody's context bounds. The restore is
	// [Provider.RestoreConfiguredBundle], called with a context by the engine
	// as it builds an epoch to run and by the `crewlet llm` commands.
	return p, nil
}

// ReadsImages reports whether this provider's calls take images beside the
// prompt ([harnessprofile.ImageInput]).
func (p *Provider) ReadsImages() bool { return p.profile.ImageInput != nil }

// Model is the configured model identity.
func (p *Provider) Model() string { return p.model }

// Key is the providers.llm key the entry was built under.
func (p *Provider) Key() string { return p.key }

// ModelArgument is the model exactly as this entry's runs on this host hand it
// to the harness ([harnessprofile.Profile.ModelArgument]) — what the executor's run of
// the same harness in a box is handed too, so the two name one model.
func (p *Provider) ModelArgument() string { return p.profile.ModelArgument(p.model) }

// Effort is the entry's reasoning effort, empty for the harness's default. An
// executor run of the same harness in a box is handed it too.
func (p *Provider) Effort() string { return p.effort }

// Workflows is whether the entry turns on its harness's own multi-agent
// workflows, for the executor runs launched on it alone; a call on this host
// never starts one.
func (p *Provider) Workflows() bool { return p.workflows }

// AutoMode is whether the entry has its harness hold back a step nobody asked for or
// allowed, for the executor runs launched on it alone: a call on this host is handed
// none of the harness's own tools, so it takes no step to hold back.
func (p *Provider) AutoMode() bool { return p.autoMode }

// Profile is the resolved profile, for `crewlet llm doctor`.
func (p *Provider) Profile() harnessprofile.Profile { return p.profile }

// Workspace is this provider's harness's share of its state directory, which every
// entry on the same directory and harness shares.
func (p *Provider) Workspace() *Workspace { return p.ws }

// Harness is which harness this provider drives — its profile name, which is also
// the key the in-box runner registry is keyed on ([sandbox.Manager.RunnerFor]):
// an executor run reuses the runner for the same binary rather than a second
// way to invoke it, so this one name answers both "which harness" and "which
// runner".
func (p *Provider) Harness() string { return p.harness }

// AuthMode is how this entry signs its harness in ([Auth.Mode]), for a caller that
// has to tell an operator which credential to supply: of the variables the
// engine hands the harness, api-key reads only the key and inherit-env only the
// engine's own environment, so a remedy written for a subscription — mint a
// token into the secret store — is one the entry would never read
// ([Provider.ModeSignIn]). The credential files are seeded under every mode.
func (p *Provider) AuthMode() AuthMode {
	if p.auth.Mode == "" {
		return AuthSubscription
	}
	return p.auth.Mode
}

// String identifies the provider in a log line.
func (p *Provider) String() string {
	return fmt.Sprintf("%s/%s/%s", providerName, p.harness, p.model)
}

// routeFor picks the channel one call's system prompt takes
// ([harnessprofile.Profile.RouteFor]); a call with NO system prompt takes a
// seat's route whatever its kind: the appending channel, so the harness's own
// prompt stays in force.
//
// A side pass's system prompt is the whole instruction, hence the replacing
// channel; with none there is nothing to put in the vendor's place. A channel
// whose file carries policy is passed on every call
// ([harnessprofile.SystemPromptFile]), and its replacing form would render an
// EMPTY system prompt, which Kimi Code refuses ("Missing prompt body", exit 1,
// on 2.7.2). Every caller sends one today; this holds the next
// that does not.
func (p *Provider) routeFor(req llm.Request) harnessprofile.Route {
	if system, _ := SplitSystem(req); system == "" {
		return p.profile.RouteFor(true)
	}
	return p.profile.RouteFor(req.Agent)
}

// toolsNote is what [withHarnessNote] adds on a call with tools: [harnessToolsNote] and
// the profile's own sentence ([harnessprofile.MCP.PromptLine]). NOTHING IN A BOX, where
// the harness's own tools are there to be used beside the engine's.
func (p *Provider) toolsNote() string {
	switch {
	case p.box != nil:
		return ""
	case p.profile.MCP == nil || p.profile.MCP.PromptLine == "":
		return harnessToolsNote
	}
	return harnessToolsNote + " " + p.profile.MCP.PromptLine
}

// Complete runs one harness invocation and reads its answer. An entry its
// harness last reported spent is NOT called while it sits out
// ([Provider.SittingOut]): the call fails at once as a rate limit, naming the
// instant, so the chain moves on without a process launched to relearn it.
// Checked on arrival and once the call holds a slot, since one that queued may
// have waited out the very call that sat the entry out. What the call met is
// remembered for [Provider.Unready].
//
// A CALL ITS CALLER CANCELLED FAILED AS A CANCELLATION, however it surfaced
// (exit 143, held output, a wait for a slot or home). Decided here once, from
// the caller's context: a cancellation and a crash end the process alike
// ([llm.KindCancelled]).
func (p *Provider) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	began := p.signInRead()
	comp, err := p.complete(ctx, req)
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		comp, err = nil, p.fail(llm.KindCancelled, fmt.Errorf("the call was cancelled before "+
			"the %s harness answered: %w", p.harness, context.Cause(ctx)))
	}
	p.remember(err)
	if err == nil {
		p.answered(p.now(), began)
	}
	return comp, err
}

// complete is one call, as [Provider.Complete] describes it.
func (p *Provider) complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	if err := p.SittingOut(); err != nil {
		return nil, err
	}
	if req.Tools != nil && p.profile.MCP == nil {
		// The operator's to fix, and the same on every attempt: the
		// profile says nothing about how this harness is handed an MCP server,
		// so a seat's phase on it would run with none of its tools.
		return nil, p.fail(llm.KindFatal, fmt.Errorf("the %q profile has no mcp block, so its "+
			"harness cannot be handed a seat's tools — declare providers.llm.%s.overrides.mcp, or "+
			"run seats on another entry and keep this one for text functions", p.harness, p.key))
	}
	if req.Tools == nil && p.box != nil {
		return nil, p.fail(llm.KindFatal, errors.New("a run in a box is one with the engine's tools, and this call has none"))
	}
	if len(req.Images) > 0 && p.profile.ImageInput == nil {
		return nil, p.fail(llm.KindFatal, fmt.Errorf("%w: the %q profile declares no "+
			"image_input", llm.ErrNoImages, p.harness))
	}
	seat := llm.SeatOf(ctx)
	callID := CallOf(ctx)

	// THE SYSTEM PROMPT ON THE CHANNEL THIS KIND OF CALL TAKES: beside the
	// harness's own for a seat at work, in place of it for a text function —
	// see [Provider.routeFor]. Lifted before the transcript is rendered, so
	// it is never both.
	route := p.routeFor(req)
	if route.KeepsDefault {
		req = withHarnessNote(req, p.toolsNote())
	}
	if p.profile.FetchesThroughProxy() {
		req = withWebNote(req)
	}
	var system string
	if route.Channel.Declared() {
		system, req = SplitSystem(req)
	}
	if bound := route.Channel.File; bound != nil && bound.MaxBytes > 0 && system != "" {
		if n := len(bound.Render(system)); n > bound.MaxBytes {
			return nil, p.fail(llm.KindOversize, fmt.Errorf("the call's standing instructions are %d bytes "+
				"in %s, past the %d the %s harness keeps whole (%s.file.max_bytes); shorten the seat's "+
				"prompt or policies, or put this phase on an entry with another harness",
				n, bound.FileName(), bound.MaxBytes, p.harness, route.Field))
		}
	}
	prompt, err := RenderPrompt(req)
	if err != nil {
		return nil, p.fail(llm.KindFatal, err)
	}

	slot, err := p.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer slot.release()
	// AGAIN, NOW THAT THE SLOT IS HELD. A call that queued behind a full
	// entry passed the check above before the sit-out existed, so when the
	// calls ahead of it report the spent plan it would otherwise take its
	// slot, check out a home and start a whole harness only to hear the same
	// sentence — and every call behind it would wait for that too. Refused
	// here, the queue drains at once, each call handing its slot to the next
	// through the release deferred above. The check at the top stays: it
	// spares a call that arrives during a sit-out the render and the queue.
	if sitting := p.SittingOut(); sitting != nil {
		return nil, sitting
	}

	checkout, err := p.checkOut(ctx, seat, callID)
	if err != nil {
		// CLASSIFIED, not fatal outright: a seat's generation runs the harness
		// itself now, so what failed may be a slow host or an unusable
		// login rather than this host's filesystem — see
		// [acquireFailureKind].
		return nil, p.fail(acquireFailureKind(err), err)
	}
	defer func() {
		// WITHOUT THE CALL'S CANCELLATION: a release is a teardown, and a
		// call that ended because its context was cancelled still has a
		// login the harness may have refreshed to write back. Bounded by the
		// export's own timeout rather than by nothing.
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		if err := checkout.Release(context.WithoutCancel(ctx)); err != nil {
			// Logged, not returned: the completion already happened
			// and failing it over a cleanup would throw away work the
			// operator paid for. A login that could not be carried out
			// is kept in the home, and the next generation to open —
			// this seat's next call, or any seat's first — carries it
			// out before it seeds — see [Workspace.Acquire].
			log.WarnContext(ctx, "harness_release_failed", "provider", p.key, "seat", seat, "error", err)
		}
	}()

	if err = p.stateSignIn(ctx, checkout); err != nil {
		return nil, p.fail(llm.KindFatal, err)
	}

	gate, err := p.openGate(ctx, seat, checkout)
	if err != nil {
		return nil, p.fail(llm.KindFatal, err)
	}
	defer gate.close()

	given, dir := childEnv(p.profile, checkout, p.callEnv(), p.auth), checkout.Work
	var boxed *boxedRun
	if p.box != nil {
		dir = p.box.Files.Dir
		if boxed, err = p.inBox(checkout, gate, given); err != nil {
			return nil, p.fail(llm.KindFatal, &NoBoxError{Cause: err})
		}
	}
	in := invocation{
		binary:  p.profile.Binary,
		args:    p.argv(req.Tools != nil),
		dir:     dir,
		env:     gate.environ(given),
		timeout: p.timeout,
		grace:   p.termGrace,
		failOn:  p.profile.FailureMarkers,
		// THE CALL'S OWN DIRECTORY, whose output files are unlinked before
		// the harness starts, so its listing — the harness's project root —
		// still holds nothing but its marker.
		outDir:  checkout.Work,
		setting: p.stateSetting(),
		// A text function's stdout is a line stream when its profile prints
		// JSONL; a run with tools is told its route's by serveTools.
		lineStream: p.profile.EffectiveOutput() == harnessprofile.OutputJSONL,
		box:        boxed,
		hooks:      p.hooks,
		janitor:    &p.janitor,
	}
	in.args = append(in.args, checkout.says...)
	if len(req.Images) > 0 {
		in.args = append(in.args, p.profile.ImageInput.Args...)
	}
	// Streamed only for a JSONL profile, where each event's text IS a
	// fragment of the answer. The other two output modes are extracted
	// from the WHOLE of stdout — a fenced block, one JSON document — so
	// there is no faithful incremental view of them, and forwarding raw
	// lines would stream a banner and a half-written fence as though they
	// were what the model said. A run with tools streams what its record
	// reader reads instead — see [Provider.serveTools].
	if req.Tools == nil && req.Streaming() && p.profile.EffectiveOutput() == harnessprofile.OutputJSONL {
		in.onLine = func(line string) {
			doc, ok := decodeObject(strings.TrimSpace(line))
			if !ok {
				return
			}
			// The bool is deliberately dropped HERE and only here:
			// a stream is many events and most of them carry no
			// text path at all, so "did this one event match" is
			// not the question. Whether the PROFILE matches is
			// decided once, over the whole stream, by extract.
			//
			// The SAME event filter the extractor applies, so a
			// stream is streamed as it will be read: a profile that
			// takes its answer from one terminal event delivers it
			// in one delta at the end rather than pushing a tool's
			// output through as though the model had said it.
			chunk, _ := textOf(p.profile, doc)
			req.Send(llm.Delta{Content: chunk})
		}
	}
	if observe := lineObserverOf(ctx); observe != nil && in.lineStream {
		// A SEARCH RUN READS ITS RESULTS off the same lines ([Provider.Search]).
		streamed := in.onLine
		in.onLine = func(line string) {
			observe(line)
			if streamed != nil {
				streamed(line)
			}
		}
	}
	// THE CALL'S OWN SESSION, named so the usage command below can ask
	// about it afterwards — see [harnessprofile.Profile.SessionArgs]. After the
	// model arguments for the same reason they precede everything else: a
	// harness taking its prompt on argv reads the first non-flag argument.
	var session string
	if len(p.profile.SessionArgs) > 0 {
		session = newSessionID()
		for _, arg := range p.profile.SessionArgs {
			in.args = append(in.args, strings.ReplaceAll(arg, "{session}", session))
		}
	}
	// A USAGE REPORT THE HARNESS WRITES ITSELF, for a vendor whose one-shot
	// surface prints the answer and nothing else. Appended before the
	// system and prompt arguments for the same reason the model flag is:
	// a harness taking its prompt on argv reads the first non-flag argument,
	// so nothing may come after it.
	var usagePath string
	if len(p.profile.UsageFileArgs) > 0 {
		usagePath = filepath.Join(checkout.Work, usageFileName)
		for _, arg := range p.profile.UsageFileArgs {
			in.args = append(in.args, strings.ReplaceAll(arg, "{usage_file}", usagePath))
		}
	}
	// THE HARNESS'S OWN LOG, of this run alone, read as the run goes: see
	// [harnessprofile.LimitLog].
	var logArgs []string
	in.spent, logArgs = spentLogIn(p.profile, checkout.Work)
	in.args = append(in.args, logArgs...)
	// THE SEAT'S TOOLS, served for this run alone, and the harness told how to
	// reach them — before the system prompt and the prompt, as the model is.
	// Closed on every way out, BEFORE the checkout is released (deferred
	// earlier, so run later): the release waits for the calls still running,
	// and a refreshed login's carry works in the home.
	var tools *toolRun
	if req.Tools != nil {
		tools, err = p.serveTools(ctx, req, checkout, slot, &in, session, system+prompt)
		if err != nil {
			return nil, err
		}
		defer tools.close()
	}
	// EVERY CALL WHERE THE FILE CARRIES POLICY, not only the calls that
	// have something to put in it — see [harnessprofile.SystemPromptFile]. A
	// channel that is a vendor agent file declares that harness's tool denial in
	// the same file, so skipping it on a request with no system prompt
	// would hand the vendor's default agent, and every tool it has, to
	// exactly the calls that would never notice. A file that would hold the
	// system prompt and nothing else is written only when there is one
	// ([harnessprofile.SystemPromptFile.CarriesPolicy]): a harness that reads it on
	// every run still reads an empty one, and passing no channel is what an
	// empty system prompt means everywhere else ([SplitSystem]).
	if ch := route.Channel; system != "" || ch.File.CarriesPolicy() {
		// One shape or the other — the profile validator refuses a
		// channel that declares both.
		switch {
		case ch.Env != "":
			//nolint:govet // shadow: scoped to this block; see .golangci.yml
			pair, err := systemEnv(ch, system, checkout.Work)
			if err != nil {
				return nil, p.fail(llm.KindFatal, err)
			}
			// APPENDED, so it wins: the child env is assembled from the
			// allowlist and the profile's own config_env above, and the
			// last assignment of a name is the one exec applies.
			in.env = append(in.env, pair)
		case len(ch.Args) > 0 || ch.File.ReadAlways():
			//nolint:govet // shadow: scoped to this block; see .golangci.yml
			args, err := systemArgs(ch, system, checkout.Work)
			if err != nil {
				return nil, p.fail(llm.KindFatal, err)
			}
			in.args = append(in.args, args...)
		}
	}
	// THE PROMPT LAST, and after the system args for the same reason the
	// profile puts the model flag before it: a harness taking its prompt on
	// argv reads the first non-flag argument, so anything appended after it
	// is read as part of the prompt.
	switch p.profile.EffectivePromptMode() {
	case harnessprofile.PromptArgv:
		// PromptArgs and then the prompt, ADJACENT and last: a harness that
		// takes its prompt as a flag's value needs the two together, and
		// anything appended between them becomes the prompt instead.
		in.args = append(in.args, p.profile.PromptArgs...)
		in.args = append(in.args, prompt)
	case harnessprofile.PromptFile:
		// Only the flag and the PATH go on argv; the transcript itself
		// stays in the per-call working directory at 0600.
		rendered, writeErr := promptArgs(p.profile.PromptArgs, prompt, checkout.Work)
		if writeErr != nil {
			return nil, p.fail(llm.KindFatal, writeErr)
		}
		in.args = append(in.args, rendered...)
	default:
		in.stdin = prompt
		if len(req.Images) > 0 {
			in.stdin, err = imageMessage(p.profile.ImageInput.Format, prompt, req.Images)
			if err != nil {
				return nil, p.fail(llm.KindFatal, err)
			}
		}
	}

	// A SERVE LIFECYCLE'S SERVER, started now that everything the run writes
	// into its working directory is there — see [toolRun.up]. Its end ends
	// the run, through the context the run is made under.
	runCtx := ctx
	if tools != nil {
		var up bool
		runCtx, up, err = tools.up(ctx, p, &in)
		if err != nil {
			return nil, err
		}
		if !up {
			// The host ended the run before the harness's server was up:
			// nothing ran, and nothing was spent.
			return &llm.Completion{Model: p.model}, nil
		}
	}
	// A TEXT FUNCTION'S RECORD, followed for the reports its profile reads
	// there ([harnessprofile.EventsInRecord]); a run with tools follows its own.
	endRecord := func() string { return "" }
	if tools == nil {
		endRecord = followRecordEvents(p.profile, checkout, session)
	}
	started := time.Now()
	res, err := run(runCtx, in)
	record := endRecord()
	if err != nil {
		// NO HARNESS RAN, which is all run's error ever says: the binary is
		// missing or not executable here, the host would not give it output
		// files (no room on state_dir's volume, a filesystem without locks per
		// open file) or a process. That is this host's fault, the one exec failure
		// the next member is no answer to, so it is fatal. A harness that DID run
		// comes back as a result whatever happened to it, and [completion]
		// classifies it by what that was.
		if boxed != nil {
			return nil, p.fail(llm.KindFatal, &NoBoxError{Cause: err})
		}
		return nil, p.fail(llm.KindFatal, fmt.Errorf("%w: %w", llm.ErrNotRunnable, err))
	}
	log.DebugContext(ctx, "harness_call", "provider", p.key, "agent", p.harness, "model", p.model,
		"seat", seat, "exit", res.ExitCode, "elapsed_ms", time.Since(started).Milliseconds())
	connected := false
	if tools != nil {
		// THE RECORD WHOLE, THEN THE RUN RELEASED: every request the record
		// showed is told before the host's server for the run is retired,
		// which waits for every call still running on it.
		tools.ran(ctx, res)
		connected = tools.finish()
		if boxed != nil {
			boxed.prose.flush()
		}
		reportOffered(ctx, tools.reader.offeredTools())
		record = tools.events.text()
	}
	res.record = record

	// READ BEFORE THE CHECKOUT IS RELEASED, which removes the directory.
	// A missing or unreadable report is not an error: the vendor writes it
	// "even when the run fails", so its absence says the run did not get
	// that far — and failing a completion that the model answered, over a
	// count, would throw away work the operator paid for. The counts then
	// fall back to whatever stdout said, which for such a harness is an
	// estimate.
	var usageDoc string
	if usagePath != "" {
		raw, readErr := os.ReadFile(usagePath) //nolint:gosec // rooted in the per-call dir
		switch {
		case os.IsNotExist(readErr):
		case readErr != nil:
			log.WarnContext(ctx, "harness_usage_file_unreadable", "provider", p.key,
				"agent", p.harness, "path", usagePath, "error", readErr)
		case strings.TrimSpace(string(raw)) == "":
			// Written and empty is not "the run did not get that far": the
			// vendor began its report and wrote nothing into it, and what
			// is read below could not tell this from no file at all.
			log.WarnContext(ctx, "harness_usage_file_unreadable", "provider", p.key,
				"agent", p.harness, "path", usagePath, "error", "the file is empty")
		default:
			usageDoc = string(raw)
		}
	}

	// A USAGE REPORT ASKED FOR AFTERWARDS, for a vendor that does not print all
	// the counts ([harnessprofile.Profile.UsageArgs]). Asked whatever the
	// outcome, since a refused call may still have spent tokens; one that
	// cannot be had leaves the counts to stdout rather than failing an answer.
	// Run in the call's directory, before the checkout is released.
	//
	// A RUN WITH TOOLS ASKS ON EVERY OUTCOME, a timeout or host stop included,
	// past the cancellation that may have ended it (bounded by the command's
	// own timeout): the report is the one count of what the phase spent before
	// being cut. It may ask through its harness's server
	// ([harnessprofile.MCP.UsageArgs]) while still up, not once a cut-short
	// run took it down.
	if len(p.profile.UsageArgs) > 0 && (!res.timedOut || tools != nil) {
		args := make([]string, 0, len(p.profile.UsageArgs))
		for _, arg := range p.profile.UsageArgs {
			args = append(args, strings.ReplaceAll(arg, "{session}", session))
		}
		env := gate.environ(childEnv(p.profile, checkout, p.env, p.auth))
		ask := true
		reportCtx := ctx
		if tools != nil {
			reportCtx = context.WithoutCancel(ctx)
			if len(p.profile.MCP.UsageArgs) > 0 {
				args, env, ask = tools.usageCommand(p, session, env)
			}
		}
		if ask {
			report, reportErr := p.runAuxiliary(reportCtx, auxiliary{
				args: args, dir: checkout.Work, outDir: checkout.Work, env: env})
			switch {
			case reportErr != nil:
				log.WarnContext(ctx, "harness_usage_report_failed", "provider", p.key,
					"agent", p.harness, "error", reportErr)
			case strings.TrimSpace(report) == "":
				// A command that succeeded and printed nothing reported
				// nothing, and the empty string handed on below reads as no
				// report at all — so this is the one place that can say so.
				log.WarnContext(ctx, "harness_usage_report_failed", "provider", p.key,
					"agent", p.harness, "error", fmt.Sprintf("%s %s exited 0 and printed nothing",
						p.profile.Binary, strings.Join(args, " ")))
			default:
				usageDoc = report
			}
		}
	}

	if tools != nil {
		return p.toolCompletion(ctx, res, usageDoc, tools, connected)
	}
	return p.completion(ctx, system+prompt, res, usageDoc)
}

// newSessionID mints the id [harnessprofile.Profile.SessionArgs] names a call's
// session with: 32 lowercase hexadecimal characters from crypto/rand.
//
// RANDOM rather than derived from the seat and the call, because the id is the
// key a usage command looks the call up by in a database every concurrent
// call of the seat shares — and a retried call that reused its predecessor's
// id would continue that session, carrying the failed attempt's transcript
// into the retry and its counts into the retry's bill.
func newSessionID() string {
	var raw [16]byte
	// crypto/rand.Read never fails on the platforms this builds for (it
	// panics rather than return an error since Go 1.24), so there is no
	// error to handle.
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// argv is the invocation's arguments: the profile's completion argv (its tool
// route's for a run with tools, rendered by [Provider.serveTools]), its
// sign-in's flag, then the model and its effort, then in argv mode the prompt,
// which the caller appends.
func (p *Provider) argv(tools bool) []string {
	complete := p.profile.CompleteArgs
	if m := p.profile.MCP; tools && m != nil && len(m.CompleteArgs) > 0 {
		complete = m.CompleteArgs
	}
	args := append([]string(nil), complete...)
	// THE SIGN-IN'S OWN FLAG, where the profile names one: read off the home
	// the call runs in, the key home or the login's ([Provider.signsInWithKey]).
	if p.signsInWithKey() {
		args = append(args, p.profile.KeyArgs...)
	} else {
		args = append(args, p.profile.SubscriptionArgs...)
	}
	if p.model != "" && !p.modelInEnv() {
		model := p.profile.EffortModel(p.model, p.effort)
		for _, arg := range p.profile.ModelArgs {
			args = append(args, strings.ReplaceAll(arg, "{model}", model))
		}
	}
	return append(args, p.profile.EffortArgs(p.effort)...)
}

// callEnv is the operator's env for a call, with the effort's variables over it,
// and the model where the harness reads it beside its key ([Provider.modelInEnv]).
func (p *Provider) callEnv() map[string]string {
	effort := p.profile.EffortEnv(p.effort)
	inEnv := p.model != "" && p.modelInEnv()
	if len(effort) == 0 && !inEnv {
		return p.env
	}
	out := maps.Clone(p.env)
	if out == nil {
		out = make(map[string]string, len(effort)+1)
	}
	maps.Copy(out, effort)
	if inEnv {
		out[p.profile.APIKeyModelEnv] = p.profile.EffortModel(p.model, p.effort)
	}
	return out
}

// modelInEnv reports whether the call's model goes in the profile's
// api_key_model_env rather than on model_args: under auth.mode api-key, where
// the key the harness is signed in by is part of a model of its own
// ([harnessprofile.Profile.APIKeyModelEnv]).
func (p *Provider) modelInEnv() bool {
	return p.profile.APIKeyModelEnv != "" && p.auth.Mode == AuthAPIKey
}

// completion turns a finished invocation into an answer or a classified
// failure. Its context is only for logging: an EMPTY answer is a real outcome,
// not an error (see the fall-through below), and this is where the token
// counts that explain it are in hand.
//
// sent is everything the engine handed the harness (the system prompt on its
// channel and the rendered prompt), read only for the estimate a harness that
// reports no usage is charged. The system prompt is in it because a budget
// charged for the transcript alone undercounts every call by the largest
// stable thing in it; a vendor's own system prompt, which the engine never
// sees, is not.
func (p *Provider) completion(
	ctx context.Context, sent string, res *rawResult, usageDoc string,
) (*llm.Completion, error) {
	p.observeLimits(res.Stdout, p.now())
	if hit, ok := p.spentPlan(res.spentLine); ok {
		return nil, p.classified(ctx, hit, hit.Said)
	}
	if res.timedOut {
		return nil, p.fail(llm.KindTimeout, fmt.Errorf(
			"the harness did not answer within %s — raise timeout_seconds if this model "+
				"legitimately reasons for longer:\n%s", p.timeout, tail(res.Stderr)))
	}

	// A RUN THE ENGINE ENDED OVER ITS OUTPUT IS NOT AN ANSWER. Its stdout past
	// its bound, or either stream that ran that far ahead of the engine's
	// reading, ended the run where it stood, and everything below would then
	// parse whatever was kept and hand it back as a completion — a
	// half-written envelope, a JSON body missing its close, a report cut
	// mid-sentence — with nothing downstream able to tell it from a model
	// that simply stopped there. BEFORE the markers and the exit status: the
	// engine's SIGKILL is the exit, and read as the harness's own it would be
	// a failure the harness never had. Refused as a SERVER failure so the
	// fallback chain may try another member and the credential is not
	// benched: nothing about the prompt was rejected.
	if res.Cut != nil {
		err := fmt.Errorf("the %s harness's output is incomplete: %w", p.harness, res.Cut)
		// ONLY AN ANSWER PAST ITS BOUND says what the harness printed. A
		// volume that refused the room ahead, or a reading that fell behind,
		// says nothing about it, and the cut's own words name the remedy.
		if res.Cut.Why == childrun.CutBound {
			err = fmt.Errorf("%w. No completion comes near %d bytes, so the harness printed "+
				"something besides one: run `crewlet llm doctor %s` to see what, or point this "+
				"provider at a model that streams less", err, childrun.MaxOutput, p.key)
		}
		return nil, p.fail(llm.KindServer, err)
	}

	out := extract(p.profile, res.Stdout)
	// Whether the harness said the run FAILED — a non-zero exit, or its own flag
	// at the profile's error_paths. It decides where a marker may stand, and
	// that the call is refused below rather than answered.
	failed := res.ExitCode != 0 || out.failed
	// The harness's own report wins over stdout: a profile names one only when
	// its vendor puts the counts nowhere else. A report that ARRIVED and could
	// not be read is said out loud, because the counts then fall back to an
	// estimate on every call until somebody notices the budget figures are
	// made up.
	//
	// NOT FOR A RUN THE HARNESS SAID FAILED, which is refused below and charged
	// nothing. A vendor's report of a failed run may hold no counts by design
	// (Hermes 0.23.3 writes 0 and null for a refused key or a spent plan), and
	// warning of drift then names the profile as broken exactly when the
	// operator is reading the log for the refusal.
	if outcome := out.applyUsageReport(p.profile, usageDoc); outcome.unreadable() && !failed {
		fallback := "an estimate, four characters a token"
		if out.reported {
			fallback = "the counts stdout reported"
		}
		log.WarnContext(ctx, "harness_usage_report_unreadable", "provider", p.key,
			"agent", p.harness, "source", usageSource(p.profile), "reason", outcome.String(),
			"input_paths", harnessprofile.PathList(p.profile.Usage.Input),
			"output_paths", harnessprofile.PathList(p.profile.Usage.Output),
			"counts_from", fallback)
	}

	if out.unasked {
		return nil, p.unaskedRun(res, out.says)
	}

	// A spent subscription is checked BEFORE the exit code, which says that the
	// run failed and not why. THE HARNESS'S OWN WORDS, NEVER THE MODEL'S
	// ([ownWords]), and read whether or not the text paths resolve: a spent
	// plan read as a server fault or as drift sits nothing out, and every call
	// starts the harness to hear it again. All of stdout is handed over beside
	// them for the harness's structured events, which are decoded and never
	// searched as text ([classifyEvents], [harnessprofile.MarkerScopeEvents]).
	said, printed := ownWords(p.profile, out, failed, res.Stdout)
	if hit, ok := classifyMarkers(p.profile, harnessOutput{
		said: said, printed: printed, stdout: res.Stdout, stderr: res.Stderr, record: res.record, failed: failed,
		answered: res.answered(out.text, failed), at: p.now(), zone: p.zone,
	}); ok {
		return nil, p.classified(ctx, hit, hit.Said)
	}

	// A RUN THE HARNESS SAYS FAILED, FOR NO REASON A PROFILE RECOGNISES, IS A
	// SERVER FAILURE (an overload or 5xx after its own retries, a crash, words
	// no marker knows). FATAL fits only a call the engine cannot make at all
	// ([llm.KindFatal]); the next chain member is another login, vendor or
	// binary and does not share this outage. Nothing is repeated by the walk:
	// the calls a run made are on its session's record, which the next member
	// continues from (internal/providers/llm/chain).
	//
	// NOT BENCHED: only a spent plan sits the entry out ([Provider.bench]),
	// because only it is known to last; a failure the next call may not meet
	// must not hold every seat on the node off a working entry.
	if failed {
		what := failedRun(p.harness, res.ExitCode, out.says)
		return nil, p.fail(llm.KindServer, fmt.Errorf("%s:\n%s", what,
			tail(nonEmpty(res.Stderr, out.text, res.Stdout))))
	}
	// A RUN NOT SEEN TO ITS END IS A SERVER FAILURE TOO, whatever it printed.
	// A stdout something the harness left running still held a grace after it
	// was done was cut there, so no reading can be shown to be the whole
	// answer (the refusal a clipped stdout gets above); a wait that failed is
	// a harness that did not finish. Neither is a call the engine could not
	// make, so the chain may carry it on, and nothing says it lasts, so
	// nothing is sat out. Read as [run] errors they were fatal and stopped the
	// walk at the head with a whole answer on stdout.
	//
	// After the markers, which classify on what the vendor SAID: a spent plan
	// reported on a stdout a helper then held is still a spent plan.
	if why := res.Unfinished(); why != "" {
		return nil, p.fail(llm.KindServer, fmt.Errorf("the %s harness exited 0, but %s:\n%s",
			p.harness, why, tail(nonEmpty(res.Stderr, res.Stdout))))
	}
	if strings.TrimSpace(res.Stdout) == "" {
		// Exit zero and nothing on stdout AT ALL — no envelope, no
		// banner, no prose. Checked before the two cases below because
		// neither can say anything true about output that does not
		// exist: there is no shape for a path to miss and no field to
		// find empty. Not a fatal request problem — nothing about the
		// prompt was refused — so the chain is free to try another
		// member, and the entry is not benched.
		return nil, p.fail(llm.KindServer, fmt.Errorf(
			"the %s harness exited 0 but printed nothing at all%s",
			p.harness, stderrDetail(res.Stderr)))
	}
	if !out.located {
		// THE PROFILE HAS DRIFTED FROM THE HARNESS. The output parsed, but
		// no text path resolved to a string, so this build cannot tell which
		// part of it is the model's reply and has none to give. Handing stdout
		// back as the reply would speak it as the agent: the tool loop appends
		// it, the reviewer judges on it, the dashboard prints it as the seat's
		// words. The shape belongs in THIS message, where the person who can
		// fix it is the only reader.
		//
		// Its own kind, because no vendor failed: the chain may try another
		// member and the credential is not benched.
		return nil, p.fail(llm.KindProfileDrift, fmt.Errorf(
			"the %s harness's output parsed, but none of the text_paths this profile "+
				"looks in resolved (%s) — the profile no longer matches the "+
				"installed harness, so nothing it printed can be read as the model's "+
				"reply. Run `crewlet llm doctor %s` and set "+
				"providers.llm.%s.overrides.text_paths. It printed:\n%s",
			p.harness, harnessprofile.PathList(p.profile.TextPaths), p.key, p.key, tail(res.Stdout)))
	}
	// LOCATED AND EMPTY IS AN ANSWER OF NOTHING, NOT A FAULT. The harness
	// exited 0, reported no error, and the text path resolved to an empty
	// string, as for a model that spent its whole output budget on hidden
	// reasoning. That is a MODEL outcome, and [llm.Provider] forbids a backend
	// deciding what a failure means beyond a coarse kind: it is a Completion
	// with empty Content, which the tool loop corrects, rather than an outage
	// of a harness that demonstrably answered.
	//
	// Falls through rather than returning early so the round is charged: an
	// empty answer costs tokens, with the vendor's real usage attached below.
	comp := &llm.Completion{
		Model:      p.model,
		Content:    out.text,
		StopReason: llm.StopEnd,
	}
	if out.reported {
		// InputTokens is ALWAYS the full prompt count, cache included —
		// the contract's rule, and what keeps it a correct budget figure
		// whatever the cache did. CacheRead and CacheWrite break the same
		// total down for cost reporting; adding them again double-counts,
		// which is why a vendor whose input count already holds them says
		// so ([harnessprofile.UsagePaths.InputIncludesCache]).
		comp.InputTokens = p.profile.Usage.PromptTokens(out.input, out.cacheRead, out.cacheWrite)
		// Reasoning a harness reports apart from its output is billed as
		// output, so it is charged as output — see [harnessprofile.UsagePaths].
		comp.OutputTokens = out.output + out.reasoning
		comp.CacheRead = out.cacheRead
		comp.CacheWrite = out.cacheWrite
	} else {
		comp.InputTokens = EstimateTokens(sent)
		comp.OutputTokens = EstimateTokens(out.text)
	}

	if strings.TrimSpace(comp.Content) == "" {
		// Warned rather than returned, because nothing above this frame
		// can reconstruct WHY: the output token count is the evidence
		// that the model worked and said nothing (a thinking-only round
		// bills hundreds), and the text paths are the evidence a reader
		// needs if it turns out to be profile drift after all. Same
		// shape as agent/prefetch's own answered-nothing warning.
		log.WarnContext(ctx, "harness_answered_nothing", "provider", p.key,
			"agent", p.harness, "model", p.model, "text_paths", harnessprofile.PathList(p.profile.TextPaths),
			"output_tokens", comp.OutputTokens, "reported_usage", out.reported)
	}
	return comp, nil
}

// classifyMarkers recognises a spent subscription or an expired login in a
// harness's own words: a sentinel the vendor emits VERBATIM, dated where it
// carries the reset. A FUNCTION OF THE PROFILE, so shipped sentinels can be
// checked against real output without a provider.
//
// A RUN THAT ANSWERED SAYS NOTHING OF ITS SIGN-IN: its words are the model's,
// what it wrote on stderr it went on past, and every vendor measured fails the
// run its plan refuses (docs/concepts/llm-backends.md, "What a sentinel may
// be"). Of a run that gave none, only what the harness itself said counts
// ([ownWords]). Structured reports ([classifyEvents]) come first and THE RUN'S
// LAST WORD DECIDES. A limit is then dated ([dateLimit]).
func classifyMarkers(p harnessprofile.Profile, out harnessOutput) (markerHit, bool) {
	hit, ok := classifyEvents(p, out)
	if !ok {
		hit, ok = classifyReport(p, out)
	}
	if ok && hit.Kind == llm.KindRateLimit {
		hit = dateLimit(p, hit, out)
	}
	return hit, ok
}

// classifyReport is [classifyMarkers]' recognition of a limit or a login by
// the profile's sentinels, in the places its scope names.
func classifyReport(p harnessprofile.Profile, out harnessOutput) (markerHit, bool) {
	scope := p.EffectiveMarkerScope()
	if scope == harnessprofile.MarkerScopeEvents {
		return classifyFailureEvents(p, out.stdout)
	}
	if out.answered {
		return markerHit{}, false
	}
	haystacks := []haystack{{text: out.stderr, source: sourceStderr}}
	if scope == harnessprofile.MarkerScopeStdoutAndStderr {
		haystacks = []haystack{{text: out.said, source: sourceFailedRun}, {text: out.stderr, source: sourceStderr},
			{text: out.events, source: sourceEvent}, {text: out.printed, source: sourceFailedRun, mixed: true}}
	}
	for _, marker := range p.LimitMarkers {
		for _, hay := range haystacks {
			if line, said, ok := hay.find(marker.Sentinel); ok {
				return markerHit{Kind: llm.KindRateLimit, Reset: resetAt(line, marker.Reset, out.at, out.zone),
					Window: p.ReadsLimitWindow(line), Said: said, Source: hay.source}, true
			}
		}
	}
	for _, marker := range p.AuthMarkers {
		for _, hay := range haystacks {
			if _, said, ok := hay.find(marker.Sentinel); ok {
				return markerHit{Kind: llm.KindAuth, Said: said, Source: hay.source}, true
			}
		}
	}
	return markerHit{}, false
}

// ownWords is what the HARNESS said on a text function's stdout. said is its alone,
// a line for each thing: the fields of its own failure events
// ([harnessprofile.MCP.FailureEvents]) and an event it flagged failed that the
// profile does not name. printed is what its model's words may stand in too: a line
// of the stream that is no JSON, and all of any other output, which tells no words
// apart (Hermes 0.23.3 says there why a run failed, on exit 2).
//
// NOTHING OF A RUN IT DID NOT REPORT FAILED: a failure event is then one it went on
// past, and a harness that no longer takes its format flag prints an answer as text.
func ownWords(p harnessprofile.Profile, out extracted, failed bool, stdout string) (said, printed string) {
	if !failed {
		return "", ""
	}
	if p.EffectiveOutput() != harnessprofile.OutputJSONL || p.MCP == nil || len(p.MCP.FailureEvents) == 0 {
		return "", nonEmpty(out.text, stdout)
	}
	var own, text []string
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		doc, isEvent := decodeObject(line)
		if !isEvent {
			// JSON of a shape this build reads no event in may hold the model's words.
			if line != "" && !strings.ContainsAny(line[:1], "{}[]\"") {
				text = append(text, line)
			}
			continue
		}
		if event := failureEvent(p, doc); event != nil {
			for _, field := range event.Fields {
				own = append(own, fieldText(doc, field))
			}
		} else if firstBool(doc, p.ErrorPaths) {
			own = append(own, line)
		}
	}
	return strings.Join(own, "\n"), strings.Join(text, "\n")
}

// harnessOutput is what one finished run gives [classifyMarkers] to read.
type harnessOutput struct {
	// said is what the harness itself said on stdout ([ownWords]): never the
	// model's answer, nor what a tool returned.
	said string
	// printed is what a failed run printed that may be its model's words as well as
	// its harness's ([ownWords]).
	printed string
	// stdout is the whole of it, which only the events scope reads, and only
	// as decoded events.
	stdout string
	// stderr is the harness's own diagnostic channel.
	stderr string
	// events is the failure events of a run with tools, by the profile's
	// fields, one a line ([harnessprofile.MCP.FailureEvents]).
	events string
	// record is the harness's record's reports of how the run ended, one a
	// line ([rawResult.record]): read only as decoded events, by the limit and
	// sign-in events looked for there.
	record string
	// failed is the harness's own word that the run failed: a non-zero exit, or
	// the flag at the profile's error_paths.
	failed bool
	// answered is whether the run ended on words of its model's
	// ([rawResult.answered]), and so on a sign-in that works.
	answered bool
	// at is when the run ended: what a reset the vendor names as a time of
	// day, or as a delay, is read against.
	at time.Time
	// zone is the zone the harness ran in, which a reset it names with no zone
	// of its own is read in ([childZone]); nil reads UTC.
	zone *time.Location
}

// haystack is one text of the harness's a sentinel may be found in.
type haystack struct {
	text   string
	source markerSource
	// mixed says that its model's words may stand in it too, so a match is shown by
	// the sentinel alone: whose the rest of the line is, nothing tells.
	mixed bool
}

// find is the line sentinel stands on, which says when a limit lifts and which it
// is, and what of that line is shown; false where the text does not hold it.
func (h haystack) find(sentinel string) (line, said string, ok bool) {
	idx := strings.Index(h.text, sentinel)
	if idx < 0 {
		return "", "", false
	}
	line = lineAt(h.text, idx)
	if h.mixed {
		return line, sentinel, true
	}
	return line, line, true
}

// markerSource is where a sentinel matched — the evidence that the vendor,
// and not the model, said it.
type markerSource string

const (
	// sourceFailedRun is the stdout of a run that failed, as far as it is the
	// harness's own ([harnessOutput.said], [harnessOutput.printed]).
	sourceFailedRun markerSource = "failed-run"
	// sourceStderr is the harness's stderr.
	sourceStderr markerSource = "stderr"
	// sourceEvent is one of the harness's own failure events, under
	// [harnessprofile.MarkerScopeEvents] or, for a failed run with tools, by the
	// profile's [harnessprofile.MCP.FailureEvents].
	sourceEvent markerSource = "event"
	// sourceLog is the log the harness writes of a run
	// ([harnessprofile.LimitLog]).
	sourceLog markerSource = "log"
)

// markerHit is what a matched sentinel tells the caller.
//
// Said is the load-bearing field and the reason this is a struct. The
// classification used to be reported with [firstLine] over the whole
// haystack, which is the vendor's own sentence for a harness that prints prose —
// and the FIRST EVENT of a stream for a harness that prints JSONL. A muse-code
// rate limit read `run.lifecycle.started`: correctly classified, and useless
// to the operator who has to act on it.
type markerHit struct {
	Kind llm.ErrorKind
	// Reset is when the vendor said the limit lifts, zero where it named no
	// instant ([resetAt]).
	Reset time.Time
	// Said is the line the sentinel matched on — the vendor's own words,
	// in the place the vendor put them — or the sentinel alone where that line
	// may be the model's ([haystack.find]).
	Said string
	// Source is where it matched, which is why it counts as the vendor's.
	Source markerSource
	// Window is which limit a rate limit is, and Of the models a model's own is
	// of, as the vendor's report names them ([dateLimit]).
	Window llm.LimitWindow
	Of     string
}

// lineAt returns the line of s containing byte offset idx, trimmed.
func lineAt(s string, idx int) string {
	start := strings.LastIndexByte(s[:idx], '\n') + 1
	end := strings.IndexByte(s[idx:], '\n')
	if end < 0 {
		return strings.TrimSpace(s[start:])
	}
	return strings.TrimSpace(s[start : idx+end])
}

// fail wraps an error as a classified provider failure.
func (p *Provider) fail(kind llm.ErrorKind, err error) error { return p.failure(kind, err) }

// failure is [Provider.fail] as its concrete type, for a caller that adds to
// it.
func (p *Provider) failure(kind llm.ErrorKind, err error) *llm.Error {
	return &llm.Error{Kind: kind, Provider: providerName + "/" + p.harness, Model: p.model,
		Key: p.key, Harness: p.harness, Subscription: p.AuthMode() == AuthSubscription, Err: err}
}

// firstLine is the first non-empty line across the given texts, for a failure
// message that names the vendor's own sentence rather than its whole reply.
func firstLine(texts ...string) string {
	for _, text := range texts {
		for line := range strings.SplitSeq(text, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				return trimmed
			}
		}
	}
	return "no output"
}

// stderrDetail appends a harness's stderr to a message, or nothing when it wrote
// none.
//
// A trailing empty ":" after a sentence that already said what went wrong is
// how a message stops reading like one — and stderr is genuinely absent on the
// paths that use this, because a harness that exits 0 usually says nothing there.
func stderrDetail(stderr string) string {
	if strings.TrimSpace(stderr) == "" {
		return ""
	}
	return " It wrote on stderr:\n" + tail(stderr)
}

// nonEmpty is the first of the given strings with content.
func nonEmpty(candidates ...string) string {
	for _, c := range candidates {
		if strings.TrimSpace(c) != "" {
			return c
		}
	}
	return ""
}
