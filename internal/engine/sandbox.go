package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	corev1 "k8s.io/api/core/v1"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/providers/llm"
	llmchain "github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/schedule"
	seatpkg "github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/tracing"
	"github.com/crewlet/crewlet/internal/words"
)

// The sandbox's engine-side wiring: which concrete thing satisfies which seam.
//
// The manager and its provider are built from providers.sandbox and swapped on
// an apply, like the LLM providers beside them. The coordinator and the waiter
// are NOT: they hold the busy set and the poll loop, which are facts about
// this PROCESS rather than about a config revision — rebuilding them on an
// apply would forget which seats are mid-run and start a second poll loop
// against the same rows. So they are built ONCE, by the first company that
// reaches a sandbox cell — at boot, or at whichever apply brings one — and
// every later revision only swaps the manager under them.

// buildSandbox constructs the manager for a company, or nil when no seat's
// executor reaches a box.
//
// Nil is an ordinary outcome only for a company with no agent seat that can
// launch one — config refuses an agent seat with an executor and no
// providers.sandbox — and, until its first entry, for one with no models. A cell
// that only this machine cannot have is built, its boxes refused
// ([sandbox.NoCell]); what no node could build fails the apply.
//
// fake is the engine's double ([fakeCell]); owner names this node's boxes
// ([boxOwners]); uses keeps what kubernetes boxes used.
func buildSandbox(c *config.Company, env *config.Resolver, otel *sandbox.OtelReceiver,
	fake fakeCell, homes sandbox.HomeMeter, owner boxOwners, uses sandbox.KubeUses,
	activated time.Time) (*sandbox.Manager, error) {
	spec := c.Providers.Sandbox
	if spec == nil || !spec.Enabled() {
		return nil, nil
	}
	// ONLY THE CELLS THE COMPANY ACTUALLY REACHES, from the same computation
	// validation reads. Building the whole catalogue eagerly constructed a
	// container backend for a company whose seats all run direct, and failed
	// the apply demanding an image the validator had just refused as a field
	// nothing would read.
	providers, err := buildSandboxProviders(spec, env, c.SandboxPlacements(), fake.boxes, homes, owner, uses,
		activated)
	if err != nil {
		return nil, err
	}
	if len(providers) == 0 {
		return nil, nil
	}
	runners := sandboxRunners()
	if spec.Fake {
		runners = fakeRunners(fake.play)
	}
	// BESIDE THE BOXES, under the root this revision's local cells make them in.
	kept, err := sandbox.NewKeptFiles(boxStateDir(c), owner.host.id)
	if err != nil {
		return nil, err
	}
	return sandbox.NewManager(sandbox.ManagerOptions{
		Providers:               providers,
		DefaultPlacement:        sandbox.Placement(spec.RunIn()),
		Runners:                 runners,
		HostGrace:               spec.HostGrace(),
		DefaultPauseTTL:         secondsPtr(spec.PauseTTL()),
		DefaultMaxTurns:         spec.MaxTurns(),
		AttributeCommits:        spec.AttributesCommits(),
		DefaultSetup:            setupSteps(spec.Setup),
		Telemetry:               otel,
		KeptBoxesMaxBytes:       spec.Local.KeptBoxesBudget(),
		KeptBoxesOutageMaxBytes: spec.Local.KeptBoxesOutageBudget(),
		KeptBoxes:               kept,
	})
}

// sandboxRunners is every harness this build can drive in a box: the runners
// registered ([executor.Registered]), the one list `crewlet llm doctor` and
// config read too (executor.Names, config.ExecutorHarnesses), held together by
// the executor's own test, so config never passes a chain the engine refuses at
// the seat's first launch.
func sandboxRunners() map[string]sandbox.Runner {
	runners := map[string]sandbox.Runner{}
	for _, h := range executor.Registered() {
		runners[h.Name()] = executor.New(h)
	}
	return runners
}

// Every runner [sandboxRunners] registers is offered for a save as its job
// works; whether its harness takes one is its own Saves.
var _ sandbox.SessionSaver = (*executor.Runner)(nil)

// fakePlayer is what a `providers.sandbox.fake` run does: called once per run
// with the request it was started with, answering its result. See
// [sandbox.FakeRunner.Player].
type fakePlayer = func(ctx context.Context, req sandbox.RunRequest) sandbox.Result

// fakeCell is the double as one engine holds it: what its runs do, and one
// provider per cell that every catalogue an apply builds hands its boxes to.
//
// BUILT ONCE PER ENGINE, as a real box outlives a manager swap (a local box is
// a directory, a container or pod lives outside the process): a double minted
// per apply forgot every box a live run was in, so the next apply made each
// one "gone". Per engine, never a package global: two engines in one process
// are two hosts, and a host never reaches another's boxes.
type fakeCell struct {
	play  fakePlayer
	boxes map[config.Placement]*sandbox.FakeProvider
}

// newFakeCell is the double for an engine whose fake runs play play.
func newFakeCell(play fakePlayer) fakeCell {
	boxes := make(map[config.Placement]*sandbox.FakeProvider, len(config.Placements))
	for _, placement := range config.Placements {
		boxes[placement] = sandbox.NewFakeProvider()
	}
	return fakeCell{play: play, boxes: boxes}
}

// fakeRunners is every runner [sandboxRunners] registers, as the in-process
// double, each playing its runs with play.
//
// THE SAME NAMES, because the double stands in for the box and not for the
// choice of harness: a fake company's executor chains pick their member exactly as
// a real one's do, and only what the run does differs. And A RUN THAT
// FINISHES, because a double whose job never ended would park every turn of a
// demonstration company for good — the double's own runner is what completes
// it ([demoRun], unless a test scripts the run).
func fakeRunners(play fakePlayer) map[string]sandbox.Runner {
	if play == nil {
		play = demoRun
	}
	real := sandboxRunners()
	runners := make(map[string]sandbox.Runner, len(executor.Names()))
	for _, name := range executor.Names() {
		runner := sandbox.NewFakeRunner(name)
		runner.Player = play
		// WHAT THE HARNESS'S RUNNER STATES, so a fake run is read as its harness's is.
		runner.Thread = sandbox.ThreadTraitsOf(real[name])
		if r, ok := real[name].(*executor.Runner); ok {
			runner.NotesOff, runner.Fresh = r.NotesOffWhy(), r.StartsFresh()
			runner.DeferAt = r.DefersMCPAt()
		}
		runners[name] = runner
	}
	return runners
}

// demoRun is what a demonstration company's run does: nothing, and its report
// says so. The turn then collects a run that submitted nothing, and is judged
// on that record like any run that ended without saying what it did.
func demoRun(_ context.Context, _ sandbox.RunRequest) sandbox.Result {
	return sandbox.Result{
		Success: true,
		Text: "This run was played by providers.sandbox.fake, the in-process " +
			"double: no harness ran and no tool was called.",
	}
}

// buildSandboxProviders turns the catalogue into one backend per placement the
// company reaches (`local:` serves direct and container, `kubernetes:` the
// kubernetes cell, and the double every cell).
//
// THE CLOSED SET AND THIS FUNCTION ARE THE SAME LIST, asserted by a test: a
// default naming a backend with no case here validates cleanly and fails at the
// first launch.
//
// ONE LOCAL BACKEND PER PLACEMENT, not one shared: a single instance would
// have to be told which cell it serves on every call, a block-wide mode in
// disguise.
func buildSandboxProviders(spec *config.SandboxProvider, env *config.Resolver, reached map[config.Placement]string,
	doubles map[config.Placement]*sandbox.FakeProvider, homes sandbox.HomeMeter, owner boxOwners,
	uses sandbox.KubeUses, activated time.Time) (map[sandbox.Placement]sandbox.Provider, error) {
	built := make(map[sandbox.Placement]sandbox.Provider, len(reached))
	// WALKED IN THE CLOSED SET'S ORDER, not the map's: a map iterates
	// randomly, and an error naming whichever backend happened to come
	// first would differ between two runs of the same broken config.
	for _, placement := range config.Placements {
		if _, want := reached[placement]; !want {
			continue
		}
		provider, err := buildSandboxProvider(spec, env, placement, doubles[placement], homes, owner, uses, activated)
		if err != nil {
			return nil, err
		}
		built[sandbox.Placement(placement)] = provider
	}
	return built, nil
}

// activated is the instant the revision was activated ([Company.ActivatedAt]),
// which a kubernetes home's claim records beside its setup key.
func buildSandboxProvider(spec *config.SandboxProvider, env *config.Resolver, placement config.Placement,
	double *sandbox.FakeProvider, homes sandbox.HomeMeter, owner boxOwners, uses sandbox.KubeUses,
	activated time.Time) (sandbox.Provider, error) {
	if spec.Fake {
		// The in-process double, for a deployment demonstrating the flow
		// without a real box. Named in config rather than inferred, so
		// nobody runs one by accident — and it answers every placement,
		// so a demonstration config differs from a real one in exactly
		// one line. The engine's own, never a fresh one ([fakeCell]).
		if double == nil {
			return nil, fmt.Errorf("engine: no double for run_in %q to hand the fake sandbox's boxes to", placement)
		}
		return double, nil
	}
	switch placement {
	case config.PlacementDirect, config.PlacementContainer:
		return sandbox.NewLocal(localOptions(spec, env, placement, homes, owner.host.id))
	case config.PlacementKubernetes:
		if owner.fleet == "" {
			return nil, errors.New("providers.sandbox.kubernetes: this node has no name unique to its fleet " +
				"to make boxes under, since it has none of the fleet's keys to derive one from")
		}
		api, err := kubeAPI()
		if err != nil {
			// A MACHINE OUTSIDE THE CLUSTER, which the company is no less for.
			return sandbox.NoCell(fmt.Errorf("providers.sandbox.kubernetes: %w", err)), nil
		}
		opts := kubeOptions(spec.Kubernetes, owner.fleet, spec.HostGrace())
		opts.API, opts.Uses, opts.Activated, opts.Admit = api, uses, activated, owner.admit
		boxes, err := sandbox.NewKubeBoxes(opts)
		switch {
		case err != nil:
			return nil, err
		case opts.StorageClass == "":
			return boxes, nil
		}
		homes, err := sandbox.NewKubeHomes(boxes)
		if err != nil {
			return nil, err
		}
		return homes, nil
	default:
		// UNREACHABLE THROUGH A PARSED CONFIG, because the closed set and
		// this switch are the same list.
		//
		// Answered rather than panicked: an embedder building a spec by
		// hand is a caller, not an operator to be crashed at.
		return nil, fmt.Errorf("providers.sandbox: %q is not one of %s",
			placement, words.Or(config.Placements))
	}
}

// kubeAPI is the client of the cluster the engine runs in, through its pod's
// own service account; a suite stands its own cluster in.
var kubeAPI = sandbox.NewKubeAPI

// kubeOptions maps the kubernetes block onto the backend's options.
func kubeOptions(k *config.KubernetesSandbox, owner string, grace time.Duration) sandbox.KubeBoxesOptions {
	tolerations := make([]corev1.Toleration, 0, len(k.Tolerations))
	for _, t := range k.Tolerations {
		tolerations = append(tolerations, corev1.Toleration{Key: t.Key, Operator: corev1.TolerationOperator(t.Operator),
			Value: t.Value, Effect: corev1.TaintEffect(t.Effect)})
	}
	return sandbox.KubeBoxesOptions{
		Namespace: k.Namespace, Image: k.Image, RuntimeClass: k.RuntimeClass,
		NodeSelector: k.NodeSelector, Tolerations: tolerations,
		DefaultSize:   sandbox.KubeSize{CPUMillicores: k.DefaultSize.CPUMillicores, MemoryMiB: k.DefaultSize.MemoryMiB},
		Ceiling:       sandbox.KubeSize{CPUMillicores: k.Ceiling.CPUMillicores, MemoryMiB: k.Ceiling.MemoryMiB},
		MaxRunSeconds: k.MaxRunSeconds, Owner: owner, HostGrace: grace,
		StorageClass: k.StorageClass, HomeBytes: k.HomeSize(),
	}
}

// localOptions maps the local block onto the backend's options for one cell,
// with the manager's host grace as the orphan reaper's cutoff
// ([sandbox.LocalOptions.HostGrace]), so the two never disagree.
//
// runtime_env IS RESOLVED HERE, at the edge, as an MCP server's `env:` is
// ([resolveServer]): Tier B stores its references verbatim, so a backend handed
// the block's map would put the literal "${SSH_AUTH_SOCK}" into the runtime's
// environment, and the sandbox package must not be able to read the secret
// store to do better.
func localOptions(spec *config.SandboxProvider, env *config.Resolver, placement config.Placement,
	homes sandbox.HomeMeter, engine sandbox.EngineID) sandbox.LocalOptions {
	local := spec.Local
	return sandbox.LocalOptions{
		Placement:  sandbox.Placement(placement),
		StateDir:   local.StateDir,
		Engine:     engine,
		Image:      local.Image,
		Runtime:    string(local.Runtime),
		Network:    local.Network,
		RunArgs:    local.RunArgs,
		RuntimeEnv: resolveMap(env, local.RuntimeEnv),
		HostGrace:  spec.HostGrace(),
		Homes:      homes,
	}
}

// resolveMap expands every ${VAR} in a config map.
func resolveMap(env *config.Resolver, in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = env.Value(v)
	}
	return out
}

// setupSteps converts the PROVIDER-WIDE steps a `providers.sandbox` block
// declares, which are settings and therefore config's.
//
// A translation rather than a shared type, so the sandbox package does not
// import the config package: a setup step is a runtime instruction, and
// keeping the two apart is what lets the sandbox layer be tested with a step
// built in a test rather than a YAML document parsed into one. The values are
// carried VERBATIM — what a step's file and env become is decided at launch,
// by [Engine.runEnvironment].
func setupSteps(steps []config.SandboxSetupStep) []sandbox.SetupStep {
	if len(steps) == 0 {
		return nil
	}
	out := make([]sandbox.SetupStep, 0, len(steps))
	for _, s := range steps {
		out = append(out, sandbox.SetupStep{
			Name: s.Name, Files: s.Files, Commands: s.Commands,
			Env: s.Env, OptionalKeys: s.OptionalKeys, Brief: s.Brief,
			TimeoutSeconds: s.Timeout(), EveryBox: s.EveryBox,
		})
	}
	return out
}

// seatSetupSteps converts a SEAT's own steps, which ride the org chart.
//
// TWO CONVERTERS BECAUSE THERE ARE TWO SOURCES, and only one thing about them
// could drift — what an unset timeout means — which is why that rule is
// [org.SetupTimeout] and neither of these states it. Everything else here is
// field-for-field and the compiler checks it.
func seatSetupSteps(steps []org.SandboxSetupStep) []sandbox.SetupStep {
	if len(steps) == 0 {
		return nil
	}
	out := make([]sandbox.SetupStep, 0, len(steps))
	for _, s := range steps {
		out = append(out, sandbox.SetupStep{
			Name: s.Name, Files: s.Files, Commands: s.Commands,
			Env: s.Env, OptionalKeys: s.OptionalKeys, Brief: s.Brief,
			TimeoutSeconds: org.SetupTimeout(s.TimeoutSeconds), EveryBox: s.EveryBox,
		})
	}
	return out
}

// runEnv is one launch's environment and provisioning, read through this
// node's resolver by the rule every tool server's values are
// ([resolveServer]): every reference resolved, or why the run lacks it.
type runEnv struct {
	// env is the run environment the box's setup commands and its harness
	// are handed — the engine's own facts and the configuration's —
	// before the LLM credentials and the telemetry are laid over it.
	env map[string]string

	// defaults is the integrations' box settings no layer above sets, each
	// resolved: laid beneath the entry's env too, and never judged as a
	// sign-in ([newExecutorEnv]).
	defaults map[string]string

	// credentials is the seat's own integration credentials the engine sets
	// in its box ([seataccess.BoxSet.Credentials]), each resolved: laid over
	// every other layer, never judged as a sign-in, and never under a name
	// the harness signs in by ([newExecutorEnv]).
	credentials map[string]string

	// homePaths is each of the integrations' variables that names the box's own
	// home, such as one pointing at a file of theirs
	// ([seataccess.BoxFile.PathEnv]), and that no layer above sets: its value
	// cut where the home stands, which the launch joins on lowest of all.
	// homeCredentials is those of them that carry a credential, which no layer
	// sets instead.
	homePaths       map[string][]string
	homeCredentials []string

	// gitHosts are the hosts that the box's git signs in to with one of the
	// integrations' files ([seataccess.BoxFile.Git]).
	gitHosts []sandbox.GitHost

	// left is why an integration put nothing in the box, by its kind: what an
	// agent still has to be given there ([seataccess.BoxFill.Left]).
	left map[integration.Kind]string

	// tools is the names of env that hand a tool in the box one of the
	// seat's own vendor credentials ([config.Company.SeatCredentialVariables]),
	// a command line's token variable set to the seat's sealed token: in the box like the
	// rest of env, and never judged as a sign-in ([newExecutorEnv]).
	tools []string

	// absent is the names the seat's own layers set that resolved to nothing,
	// each to whether it may (optional_keys): declared all the same where a
	// sign-in is judged ([agentSignInOf]). None of those tools would name.
	absent map[string]bool

	// setup is the provider-wide steps then the seat's own, every file's
	// body read as the content it is.
	setup []sandbox.SetupStep

	// secrets is what of env and setup sits in a credential position by
	// where it came from: every value a reference resolved to — the
	// engine's own identity facts aside — and every setup file whose body
	// was one reference whole ([sandbox.Given.Secrets],
	// [launchSecrets]).
	secrets []string

	// gap is what of either resolved to nothing and is not declared
	// optional, judged against the integrations minting it — nil when
	// nothing. keys and files name where it sits, for a log line.
	gap         *credentialMissing
	keys, files []string

	// facts is what of the engine's own facts — the seat's email, a
	// reference that resolved to nothing — the run starts without, judged
	// as gap is; facted names them. Never part of gap: no layer can declare
	// a fact optional, and code work does not stop for a commit address.
	facts  *credentialMissing
	facted []string
}

// declaredLayer is one name a launch's own layers set: its declared value,
// unresolved, and what declared it.
type declaredLayer struct {
	value, path, where string
	optional, fact     bool
}

// declaredEnv is every name a launch's own layers set, each with the value and
// the layer that win it, later winning: identity, setup steps, the seat's env,
// less the names an integration's credential takes. THE ONE MERGE:
// [Engine.runEnvironment] resolves on top of it, and a judgment of what a run
// gets ([Engine.vendorMemory]) reads it, so neither keeps an order of its own.
// It mints and resolves nothing.
func declaredEnv(seat *org.Role, settings *org.RoleSandbox, defaults []sandbox.SetupStep,
	boxDefaults []seataccess.BoxDefault) map[string]declaredLayer {
	merged := map[string]declaredLayer{}
	if handle := seat.Handle(); handle != "" {
		merged["CREWLET_AGENT_HANDLE"] = declaredLayer{value: handle, path: "role.handle", fact: true}
	}
	if email := seat.Email; email != "" {
		merged["CREWLET_AGENT_EMAIL"] = declaredLayer{value: email, path: "role.email", fact: true}
	}
	for i, step := range boxSetup(defaults, settings) {
		where := stepOptionalKeys(step.Name, i < len(defaults))
		for key, value := range step.Env {
			merged[key] = declaredLayer{value: value, path: step.Name + ".env." + key, where: where,
				optional: slices.Contains(step.OptionalKeys, key)}
		}
	}
	if settings != nil {
		for key, value := range settings.Env {
			merged[key] = declaredLayer{value: value, path: "role.sandbox.env." + key,
				where: "role.sandbox.optional_keys", optional: slices.Contains(settings.OptionalKeys, key)}
		}
	}
	// THE INTEGRATIONS' CREDENTIALS TAKE THEIR NAMES from every layer above.
	for _, d := range boxDefaults {
		if d.Credential {
			delete(merged, d.Env)
		}
	}
	return merged
}

// resolvedValues is each name of a [declaredEnv] whose references all resolve
// on resolver, with its value resolved: the names a launch resolving on it
// puts in the box, and their values ([Engine.runEnvironment]). A name that
// resolves to nothing is left out, as the launch leaves it out (its gap, or
// quietly under optional_keys), and is one of absent, to whether it may
// ([runEnv]'s).
func resolvedValues(resolver *config.Resolver,
	merged map[string]declaredLayer) (values map[string]string, absent map[string]bool) {

	values, absent = make(map[string]string, len(merged)), map[string]bool{}
	for key, l := range merged {
		switch {
		case len(resolver.Missing(l.value)) == 0:
			values[key] = resolver.Value(l.value)
		case !l.fact:
			absent[key] = l.optional
		}
	}
	return values, absent
}

// runEnvironment is one launch's environment and provisioning: the setup steps
// and the run environment. Nil-safe on the seat's settings and on c.
//
// The engine adds no credential but the integrations' ([seataccess.BoxSet.Credentials]),
// which win a name over any layer ([BoxCredentialWarnings]). The layers'
// precedence is [declaredEnv]'s, resolved here. Gitlet access (ADR-0093) joins
// the LAUNCH's environment once the store names the job.
//
// RESOLVED EXACTLY ONCE, here, over values ([Engine.launchValues]): Tier B keeps
// references verbatim, and resolving at load too would mangle a literal ${...} in a
// secret. An unresolved reference is a gap unless `optional_keys` lists it; an
// identity fact is left out and SAID. NEW MAPS, never the steps' own.
func (e *Engine) runEnvironment(ctx context.Context, c *Company, seat *org.Role,
	settings *org.RoleSandbox, defaults []sandbox.SetupStep, boxDefaults []seataccess.BoxDefault,
	values launchValues) runEnv {

	resolver, mint := values.env, values.mint
	setup := boxSetup(defaults, settings)

	// THE LAYERS, each value with what declared it, and the integrations'
	// credential files their paths from every step.
	merged := values.declared
	owned := map[string]bool{}
	for _, d := range boxDefaults {
		if d.File != nil && d.File.Credential() {
			owned[boxPath(d.File.Path)] = true
		}
	}

	gap := refGap{env: resolver, mint: mint}
	facts := refGap{env: resolver, mint: mint}
	var mine map[string]string
	if c != nil {
		mine = c.Config.SeatCredentialVariables(seat.Handle())
	}
	out := runEnv{env: make(map[string]string, len(merged)), absent: map[string]bool{}}
	for _, key := range slices.Sorted(maps.Keys(merged)) {
		l := merged[key]
		missing := resolver.Missing(l.value)
		switch {
		case len(missing) == 0:
			out.env[key] = resolver.Value(l.value)
			if !l.fact {
				out.secrets = append(out.secrets, referencedValues(resolver, l.value)...)
			}
			if namesAny(l.value, mine) {
				out.tools = append(out.tools, key)
			}
		case l.fact:
			facts.hold(key, missing, false, "")
			out.facted = append(out.facted, l.path)
		default:
			if !namesAny(l.value, mine) {
				out.absent[key] = l.optional
			}
			if gap.hold(key, missing, l.optional, l.where) {
				out.keys = append(out.keys, l.path)
			}
		}
	}
	// GIT'S COUNTED ENTRIES CLOSE UP over one left out: with a hole in them git
	// refuses every command, and the run goes on without that entry alone.
	moved := sandbox.CloseGitEntries(out.env, func(name string) bool { _, declared := merged[name]; return declared })
	for i, key := range out.tools {
		if to, ok := moved[key]; ok {
			out.tools[i] = to
		}
	}

	out.setup = make([]sandbox.SetupStep, len(setup))
	for i, step := range setup {
		out.setup[i] = step
		if len(step.Files) == 0 {
			continue
		}
		where := stepOptionalKeys(step.Name, i < len(defaults))
		files := make(map[string]string, len(step.Files))
		for _, path := range slices.Sorted(maps.Keys(step.Files)) {
			if owned[boxPath(path)] {
				continue
			}
			body := step.Files[path]
			content, unresolved := secrets.ReadContent(body, resolver.LookupOK)
			if name, whole := envref.Whole(body); whole && content == "" {
				// SET TO NOTHING READS AS NOTHING, as an env value does:
				// an empty credential file is no credential.
				unresolved = name
			}
			if unresolved == "" {
				files[path] = content
				if _, whole := envref.Whole(body); whole {
					// THE REFERENCE'S VALUE, byte for byte: a deploy key, a
					// token file. A body written in the document is its
					// own words, expanded in the box from the environment.
					out.secrets = append(out.secrets, content)
				}
				continue
			}
			if gap.hold(path, []string{unresolved}, slices.Contains(step.OptionalKeys, path), where) {
				out.files = append(out.files, step.Name+":"+path)
			}
		}
		out.setup[i].Files = files
	}

	// THE SEAT'S OWN CREDENTIALS, kept apart for the launch to lay over the
	// rest, scrubbed, and a gap where one does not resolve, as the line a
	// person once wrote for it was: waiting while its integration mints it.
	for _, d := range boxDefaults {
		if !d.Credential {
			continue
		}
		fill := d.Value.Fill(resolver.LookupOK)
		if out.leaves(d.Kind, fill) {
			continue
		}
		if len(fill.Missing) > 0 {
			if gap.hold(d.Env, fill.Missing, false, "") {
				out.keys = append(out.keys, "integrations."+string(d.Kind)+"."+d.Env)
			}
			continue
		}
		out.secrets = append(out.secrets, fill.Secrets...)
		if len(fill.Text) > 1 {
			out.homeCredentials = append(out.homeCredentials, d.Env)
			out.atHome(d.Env, fill.Text)
			continue
		}
		if out.credentials == nil {
			out.credentials = map[string]string{}
		}
		out.credentials[d.Env] = fill.Whole()
	}

	// THE INTEGRATIONS' BOX DEFAULTS, kept apart from the run's own: a name any
	// layer here sets is that layer's, and one that does not resolve is left
	// out and said like an identity fact, never a gap.
	for _, d := range boxDefaults {
		if _, set := merged[d.Env]; set || d.File != nil || d.Credential {
			continue
		}
		fill := d.Value.Fill(resolver.LookupOK)
		if out.leaves(d.Kind, fill) {
			continue
		}
		if len(fill.Missing) > 0 {
			facts.hold(d.Env, fill.Missing, false, "")
			out.facted = append(out.facted, "integrations."+string(d.Kind))
			continue
		}
		if len(fill.Text) > 1 {
			out.atHome(d.Env, fill.Text)
			continue
		}
		if out.defaults == nil {
			out.defaults = map[string]string{}
		}
		out.defaults[d.Env] = fill.Whole()
	}

	// AND THEIR FILES, written ahead of every step as one of their own, never
	// into the environment, so none is judged as a sign-in. A setting file at
	// a path a step writes is that step's, a credential file the
	// integration's ([suppliedFiles]), and a file whose reference does not resolve is
	// left out and said as a default is; the poll writes a rewritten one
	// once its credential is issued ([Engine.refreshTokenFiles]).
	var supplied map[string]string
	for _, d := range suppliedFiles(setup, boxDefaults) {
		fill := d.File.Content.Fill(resolver.LookupOK)
		if out.leaves(d.Kind, fill) {
			continue
		}
		// ITS VARIABLE, OR GIT, NAMES A FILE THE BOX HOLDS: one written here, or a
		// rewritten one the poll writes once issued. A name a layer sets is its.
		held := len(fill.Missing) == 0 || d.File.Rewritten
		if _, set := merged[d.File.PathEnv]; d.File.PathEnv != "" && !set && held {
			out.atHome(d.File.PathEnv, []string{"", "/" + d.File.Path})
		}
		if d.File.Git != nil && held {
			out.signsGitIn(c, seat, d.Kind, d.File.Path, d.File.Git, resolver.LookupOK)
		}
		if len(fill.Missing) > 0 {
			facts.hold(d.File.Path, fill.Missing, false, "")
			out.facted = append(out.facted, "integrations."+string(d.Kind))
			continue
		}
		if supplied == nil {
			supplied = map[string]string{}
		}
		supplied[d.File.Path] = fill.Whole()
		out.secrets = append(out.secrets, fill.Secrets...)
	}
	for _, host := range out.gitHosts {
		if supplied == nil {
			supplied = map[string]string{}
		}
		path, identity := host.Identity()
		supplied[path] = identity
	}
	if supplied != nil {
		out.setup = append([]sandbox.SetupStep{{Name: integrationFilesStep, Files: supplied, Credentials: true,
			Brief: sandbox.GitHostsBrief(out.gitHosts)}}, out.setup...)
	}

	out.gap = gap.missing(seat.Handle(), "the run")
	out.facts = facts.missing(seat.Handle(), "the run")
	var held []*credentialMissing
	for _, m := range []*credentialMissing{out.gap, out.facts} {
		if m != nil {
			held = append(held, m)
		}
	}
	states := e.mintingStates(ctx, held)
	out.gap, out.facts = out.gap.judged(states), out.facts.judged(states)
	return out
}

// atHome sets one of the integrations' variables that names the box's home.
func (r *runEnv) atHome(name string, text []string) {
	if r.homePaths == nil {
		r.homePaths = map[string][]string{}
	}
	r.homePaths[name] = text
}

// leaves reports a value its integration leaves out, and keeps why where there
// is a reason to say.
func (r *runEnv) leaves(kind integration.Kind, fill seataccess.BoxFill) bool {
	if fill.Left == "" {
		return len(fill.Text) == 0 && len(fill.Missing) == 0
	}
	if r.left == nil {
		r.left = map[integration.Kind]string{}
	}
	r.left[kind] = fill.Left
	return true
}

// logLeft says which integrations put nothing in the box, and what each waits
// for. NEVER A GAP: the agent's row there asks for it, and its other work goes on.
func (r runEnv) logLeft(ctx context.Context, seat string) {
	for _, kind := range slices.Sorted(maps.Keys(r.left)) {
		log.InfoContext(ctx, "sandbox_integration_left_out", "seat", seat, "integration", string(kind),
			"detail", "the run starts without what "+string(kind)+" puts in the box: "+r.left[kind])
	}
}

// integrationFilesStep names the setup step a launch writes the integrations'
// box files in ([seataccess.BoxFile]), ahead of every step a person writes.
const integrationFilesStep = "integration-files"

// suppliedFiles are the files among defaults ([seataccess.BoxDefault.File])
// the box is given: every credential file, which is the integration's, and
// every setting file whose path no step among steps writes, which is then the
// person's. ONE ANSWER for the launch that writes them and the poll that keeps
// the rewritten ones current.
func suppliedFiles(steps []sandbox.SetupStep, defaults []seataccess.BoxDefault) []seataccess.BoxDefault {
	written := map[string]bool{}
	for _, step := range steps {
		for path := range step.Files {
			written[boxPath(path)] = true
		}
	}
	var out []seataccess.BoxDefault
	for _, d := range defaults {
		if d.File != nil && (d.File.Credential() || !written[boxPath(d.File.Path)]) {
			out = append(out, d)
		}
	}
	return out
}

// boxPath is path as a box writes it, relative to its home: `~/` names the
// home in every cell, so `~/.npmrc` and `.npmrc` are one file.
func boxPath(path string) string { return strings.TrimPrefix(path, "~/") }

// boxSetup is the setup steps one seat's box is provisioned with: the
// provider-wide ones, then the seat's own. ONE COMPOSITION for the launch and
// for the poll that keeps a running box's issued credentials current
// ([Engine.refreshRunTokens]), so the files one provisions are the files the
// other keeps.
func boxSetup(defaults []sandbox.SetupStep, settings *org.RoleSandbox) []sandbox.SetupStep {
	setup := slices.Clone(defaults)
	if settings != nil {
		setup = append(setup, seatSetupSteps(settings.Setup)...)
	}
	return setup
}

// stepOptionalKeys is where a setup step's optional keys are declared, for a
// sentence: a provider-wide step's or the seat's own.
func stepOptionalKeys(step string, providerWide bool) string {
	if providerWide {
		return fmt.Sprintf("the optional_keys of providers.sandbox.setup step %q", step)
	}
	return fmt.Sprintf("the optional_keys of role.sandbox.setup step %q", step)
}

// logGap writes what a run's environment lacks, by the story a tool server's
// gap is told by: waiting for provisioning is info, and the rest a warning.
// what says what becomes of the run. PATHS, KEYS AND VARIABLES ONLY, never a
// value, which may embed a partial secret, or a file's body, which is a
// credential more often than not.
func (r runEnv) logGap(ctx context.Context, seat, what string) {
	if r.gap == nil {
		return
	}
	attrs := []any{"seat", seat}
	if len(r.keys) > 0 {
		attrs = append(attrs, "keys", r.keys)
	}
	if len(r.files) > 0 {
		attrs = append(attrs, "files", r.files)
	}
	attrs = append(attrs, r.gap.logAttrs()...)
	attrs = append(attrs, "detail", what+": "+r.gap.reason())
	if r.gap.waiting() || r.gap.reading() {
		log.InfoContext(ctx, "sandbox_env_unresolved", attrs...)
		return
	}
	log.WarnContext(ctx, "sandbox_env_unresolved", attrs...)
}

// logFacts writes what of the engine's own facts a run that starts goes
// without, on the line and at the level [runEnv.logGap] writes the gap at,
// so a setup recipe that read an empty commit address has a line saying why.
func (r runEnv) logFacts(ctx context.Context, seat string) {
	if r.facts == nil {
		return
	}
	attrs := append([]any{"seat", seat, "keys", r.facted}, r.facts.logAttrs()...)
	attrs = append(attrs, "detail", "the run starts without the engine's own "+
		plural(r.facted, "fact", "facts")+" from "+asWritten(r.facted)+": "+r.facts.reason())
	if r.facts.waiting() || r.facts.reading() {
		log.InfoContext(ctx, "sandbox_env_unresolved", attrs...)
		return
	}
	log.WarnContext(ctx, "sandbox_env_unresolved", attrs...)
}

func seconds(v float64) time.Duration { return time.Duration(v * float64(time.Second)) }

// secondsPtr carries an OPTIONAL number of seconds through as a duration,
// keeping nil distinct from zero.
//
// The distinction is the whole point at the two call sites that need it: a
// pause TTL of 0 means "never pause" and an absent one means "take the
// engine default", and every layer that collapsed the two re-applied a
// default over a setting an operator had deliberately chosen.
func secondsPtr(v *float64) *time.Duration {
	if v == nil {
		return nil
	}
	d := seconds(*v)
	return &d
}

// sandboxAccountant post-charges a collected launch against the shared
// counters.
//
// The charge happens AFTER the spend, so it cannot refuse: a refusal cannot
// un-spend a run, and recording it keeps the meter true when the cap binds.
// Hence [coord.Budgets.PostCharge], never the gate, whose refusal would stamp
// the seat's window as turning a round away for a charge nobody was deciding.
//
// The run is counted in the windows of COLLECTION on the company's clock. Once
// per launch ([sandbox.PendingRun.Charge]) and a charge that reached the
// company but not the seat ([coord.SeatUncountedError]) are the coordinator's.
type sandboxAccountant struct {
	budgets postCharger

	// basis reads, off the epoch LIVE at charge time rather than the one
	// the turn was pinned to, the ceilings the run is measured against and
	// the clock its windows are cut on: this charge lands after a run that
	// may have taken hours, and the caps the company is running under now
	// are the ones it should be measured against.
	basis func(agentID string) budgetBasis

	// clock is the fleet's time a run's windows are cut on,
	// [Engine.budgetClock].
	clock func() fleettime.Clock
}

// postCharger is the slice of the fleet's counters the accountant calls.
type postCharger interface {
	PostCharge(ctx context.Context, seat string, tokens int, windows coord.Windows) (coord.Spend, error)
	PostChargeSeat(ctx context.Context, seat string, tokens int, windows coord.Windows) (coord.Usage, error)
}

// Charge post-charges a collected run's share, and reports whether it took a
// counter past a ceiling. The error is the counter's own, a
// [coord.SeatUncountedError] included, for the coordinator to record.
//
// A later share of a launch counts IN THE WINDOWS ITS FIRST CHARGE COUNTED IN
// (in), so a share charged past midnight counts in yesterday on both counters.
// A share the company already holds is charged to the seat alone (seatOnly), and
// only the seat's ceilings can then say it went over: the company's counter was
// not read, and reading it to answer a log line would be a second round trip for
// a figure nothing acts on.
func (a sandboxAccountant) Charge(ctx context.Context, agentID, _ string, tokens int,
	in []sandbox.BudgetWindow, seatOnly bool) ([]sandbox.BudgetWindow, bool, error) {
	if a.budgets == nil || tokens <= 0 {
		return in, false, nil
	}
	basis := a.basis(agentID)
	scope := coord.AgentScope(agentID)
	windows := coord.WindowsAt(a.clock(), basis.zone)
	if len(in) > 0 {
		named, err := windowsNamed(in, basis.zone)
		if err != nil {
			return in, false, err
		}
		windows = named
	}
	counted := budgetWindows(windows)
	if seatOnly {
		seat, err := a.budgets.PostChargeSeat(ctx, scope, tokens, windows)
		if err != nil {
			return counted, false, err
		}
		return counted, overAnyCap(seat, basis.seat), nil
	}
	spend, err := a.budgets.PostCharge(ctx, scope, tokens, windows)
	if err != nil {
		return counted, false, err
	}
	return counted, overAnyCap(spend.Org, basis.org) || overAnyCap(spend.Agent, basis.seat), nil
}

// Day is the label of the day agentID's charge made now counts in, by the cut
// [sandboxAccountant.Charge] makes.
func (a sandboxAccountant) Day(agentID string) string {
	return coord.WindowsAt(a.clock(), a.basis(agentID).zone)[0].Label
}

// budgetWindows is windows by their labels, as a row keeps them.
func budgetWindows(windows coord.Windows) []sandbox.BudgetWindow {
	out := make([]sandbox.BudgetWindow, len(windows))
	for i, w := range windows {
		out[i] = sandbox.BudgetWindow{Period: w.Period, Label: w.Label}
	}
	return out
}

// windowsNamed is the windows a row's labels name, cut in loc: the label is the
// window's identity, so a zone moved since names the same windows. An error
// names a row that does not hold one label per period, in order.
func windowsNamed(in []sandbox.BudgetWindow, loc *time.Location) (coord.Windows, error) {
	var windows coord.Windows
	if len(in) != len(windows) {
		return windows, fmt.Errorf("engine: a launch's charge names %d windows, want one per period", len(in))
	}
	for i, p := range period.Periods {
		if in[i].Period != p {
			return windows, fmt.Errorf("engine: a launch's charge names %q where %q belongs", in[i].Period, p)
		}
		w, err := period.Parse(p, in[i].Label, loc)
		if err != nil {
			return windows, fmt.Errorf("engine: a launch's charge names a window no calendar holds: %w", err)
		}
		windows[i] = w
	}
	return windows, nil
}

// overAnyCap reports whether a counter has spent past any window's ceiling.
func overAnyCap(u coord.Usage, caps coord.Caps) bool {
	for p, ceiling := range caps {
		if u.In(p).Used > ceiling {
			return true
		}
	}
	return false
}

// resumer re-enters a suspended turn on this node.
//
// It is the coordinator's one seam into the agent layer, and the direction
// matters: the sandbox package holds the state as an OPAQUE blob and this
// decodes it, so the wire format's shape stays in the agent layer that
// understands it.
type resumer struct{ engine *Engine }

var _ sandbox.Resumer = (*resumer)(nil)

// Resume re-enters the suspended turn a completion or an answer names.
//
// NO PANIC LEAVES THIS FRAME, for the reason [Dispatcher.Dispatch] gives: an
// unrecovered one skips the coordinator's revert and settle, stranding the row
// in resumed while a completion is redelivered and refused.
//
// A PANIC AFTER THE TURN BEGAN ENDS THE TURN ON THE EXECUTOR LOG: the frame that
// owes the end is what panicked, so it is owed here, failed ([panickedEnding]).
// One BEFORE the turn began is the coordinator's to announce as a loss
// ([sandbox.CoordinatorOptions.TurnLost]).
func (r *resumer) Resume(ctx context.Context, req sandbox.ResumeRequest) error {
	return r.engine.resumeGuarded(ctx, req, r.resume)
}

// resumeGuarded is [resumer.Resume] over the resume body run: run guarded
// ([Engine.guardResume]), and a panic once its turn began ended on the executor
// log as failed ([panickedEnding]).
func (e *Engine) resumeGuarded(ctx context.Context, req sandbox.ResumeRequest,
	run func(context.Context, sandbox.ResumeRequest) error) error {

	var began atomic.Bool
	if begin := req.Begin; begin != nil {
		req.Begin = func(ctx context.Context, carry sandbox.ResumeCarry) error {
			if err := begin(ctx, carry); err != nil {
				return err
			}
			began.Store(true)
			return nil
		}
	}
	err := e.guardResume(ctx, req.Run, func() error { return run(ctx, req) })
	var panicked *turn.PanicError
	if began.Load() && errors.As(err, &panicked) {
		e.oweExecutorEnd(ctx, req.Run, panickedEnding(panicked), sandbox.EndFacts{})
	}
	return err
}

// panickedEnding is how a resumed turn that panicked once it had begun ended:
// failed, saying it panicked and with what — redacted, since a panic's value
// can quote what a tool or a box said, and fit as the log keeps it
// ([executorkeep.Excerpt]). The stack stays in the log.
func panickedEnding(panicked *turn.PanicError) executorkeep.Ending {
	return executorkeep.Ending{Outcome: executorkeep.OutcomeFailed,
		Failure: executorkeep.Excerpt(fmt.Sprintf("the resumed turn panicked and was abandoned: %v",
			panicked.Value), executorkeep.FailureMaxBytes)}
}

// resume is [resumer.Resume]'s body, separated so the recovery around it is
// one deferred call.
func (r *resumer) resume(ctx context.Context, req sandbox.ResumeRequest) error {
	state, ok, err := execstate.Decode(req.Run.ExecuteState)
	if err != nil {
		// A RETIRED STATE NO LIVE NODE READS IS SETTLED: no build ever will.
		unresumable, judgeErr := r.engine.retiredState(ctx, err)
		if judgeErr != nil {
			log.WarnContext(ctx, "sandbox_parked_run_unjudged", "turn_id", req.Run.TurnID,
				"error", judgeErr.Error(), "detail", "whether any build can resume this run "+
					"could not be read, so the resume goes back to be tried again")
		}
		if unresumable != nil {
			return unresumable
		}
		// A VERSION THIS BUILD DOES NOT READ is a ROUTING failure, not a run
		// failure: a peer on the version that wrote it can resume this, so
		// the completion must go back rather than be settled here. Bytes
		// that are no state at all are met again on every node.
		if errors.Is(err, execstate.ErrUnknownVersion) {
			return fmt.Errorf("%w: %w", sandbox.ErrResumeElsewhere, err)
		}
		return fmt.Errorf("%w: %w", sandbox.ErrResumeUnavailable, err)
	}
	if !ok {
		return fmt.Errorf("%w: run %s has no parked turn state",
			sandbox.ErrResumeUnavailable, req.Run.TurnID)
	}
	if req.Asked != nil {
		// AN ANSWER TO A QUESTION ABOUT A FINISHED ITEM IS MOOT: the run is
		// settled and the reply goes back to the seat as the message it is.
		finished, err := r.engine.itemFinished(ctx, req.Run)
		if err != nil {
			return fmt.Errorf("%w: %w", sandbox.ErrResumeUnavailable, err)
		}
		if finished != nil {
			return finished
		}
	}
	// ONE EPOCH for the whole resume: the seat checked here, the organization
	// it belongs to, and the company the resumed turn then runs in (see
	// [resumeInput.Company]). A second read of the engine's company is a
	// different epoch once an apply lands in between, and a seat this check
	// found could be gone from it, which fails the run with "not an agent seat"
	// instead of routing the completion to a node that has the seat.
	company := r.engine.Company()
	if company == nil {
		// A node with no applied revision has no seat to resume into, and
		// a peer that has one can. Read through a nil company this was a
		// nil dereference.
		return fmt.Errorf("%w: this node has no applied company to resume run %s into",
			sandbox.ErrResumeElsewhere, req.Run.TurnID)
	}
	seat := company.Org.AgentSeatByHandle(req.Run.AgentHandle)
	if seat == nil {
		// The seat is gone from this epoch — decommissioned, or this node
		// is on a revision that never had it. Either way the resume belongs
		// somewhere else.
		return fmt.Errorf("%w: seat %q is not in this node's company",
			sandbox.ErrResumeElsewhere, req.Run.AgentHandle)
	}
	return r.engine.resumeTurn(ctx, resumeInput{
		Company:      company,
		Run:          req.Run,
		Bridged:      req.Bridged,
		BridgedRead:  req.BridgedRead,
		Leads:        req.Leads,
		State:        state,
		Turn:         resumedTurn(req.Run, seat, company.Org, r.engine.rowHolds(req.Run)),
		Answer:       req.Answer,
		Success:      req.Success,
		Trigger:      req.Trigger,
		Account:      accountOf(req),
		InputTokens:  req.InputTokens,
		OutputTokens: req.OutputTokens,
		CacheRead:    req.CacheReadTokens,
		CacheWrite:   req.CacheWriteTokens,
		SpendGap:     req.SpendGap,
		Begin:        req.Begin,
		Parked:       req.Parked,
		Ended:        req.Ended,
		Asked:        req.Asked,
		Lost:         req.Lost,
	})
}

// runAccount is what a resume carries of the collected run's delivery: the
// refs its report named and what its push record says it pushed — the
// resumed executor's phase record lists both ([runRecordOf]). Zero when a
// person's answer resumed a parked clarification: nothing was collected. The
// run's cost is on its launch's own `executor_collected` record instead — see
// [sandbox.ResumeRequest.DeliveredRefs].
type runAccount struct {
	// DeliveredRefs are what the run reported, and RefsElided how many more
	// than it lists — see [sandbox.ResumeRequest.DeliveredRefsElided].
	DeliveredRefs []string
	RefsElided    int
	// Pushed, PushedElided and PushedUnread are what the run's push record
	// says it moved on Gitlet, as the record carries them — see
	// [sandbox.ResumeRequest.Pushed].
	Pushed       []types.PushedRefRecord
	PushedElided int
	PushedUnread string
}

// accountOf is req's account of the run it collected.
func accountOf(req sandbox.ResumeRequest) runAccount {
	return runAccount{
		DeliveredRefs: req.DeliveredRefs, RefsElided: req.DeliveredRefsElided,
		Pushed: sandbox.PushedRecords(req.Pushed), PushedElided: req.PushedElided,
		PushedUnread: req.PushedUnread,
	}
}

// runRecordOf is the record the resumed executor's phase carries of the run
// it collected: which box did the work, under which entry — off the run's own
// row, because this process may not be the one that launched it, and it is
// the only thing that can say a phase ran in a sandbox rather than in this
// process's own tool loop — and its account of what it delivered.
//
// ONE FUNCTION FROM THE ROW AND THE ACCOUNT TO THE RECORD, so a field the
// account gains reaches the record or fails a test here
// (TestAResumedRecordCarriesTheRunsWholeAccount) rather than a reader of the
// dashboard.
func runRecordOf(run sandbox.PendingRun, account runAccount) runner.RunRecord {
	record := runner.RunRecord{
		Harness:   run.Harness,
		SandboxID: run.SandboxID,
		// AND WHICH ENTRY RAN IT, as the launch recorded the member it
		// picked: the executor's record and its spend are charged to
		// that entry and model, which a fallback makes other than the
		// chain's head, and which the chain resolved now could name
		// differently again.
		ProviderKey:   run.Launch.ProviderKey,
		Model:         run.Launch.Model,
		LaunchID:      run.LaunchID,
		LaunchSeq:     run.LaunchSeq,
		DeliveredRefs: account.DeliveredRefs,
		RefsElided:    account.RefsElided,
		Pushed:        account.Pushed,
		PushedElided:  account.PushedElided,
		PushedUnread:  account.PushedUnread,
		// AND THE REPLIES ITS ROUND'S QUESTIONS GOT THAT WERE REFUSED as too
		// large to hand the run, for the round's reviewer, which reads the
		// round from its calls and finds none of them there (ADR-0114).
		RefusedReplies: refusedRepliesOf(run.RoundRefusals),
	}
	// AND WHO HELD ITS BROWSER IN THE ROUND, which none of the run's calls
	// show: while they held it, the agent's browser tools did nothing there
	// apart from a call the agent had started before the take reached its box.
	holds, dropped := run.RoundBrowserHolds()
	for _, h := range holds {
		record.BrowserHolds = append(record.BrowserHolds, turn.BrowserHold{Seat: h.Seat, From: h.From, To: h.To,
			EndedBy: h.EndedBy, Result: h.Result})
	}
	record.BrowserHoldsDropped = dropped
	// AND WHAT WENT WRONG IN THE ROUND'S OWN STEPS, every job's of it, which no
	// call of the run's shows either.
	record.Steps, record.StepsDropped = run.StepsOfRound()
	return record
}

// refusedRepliesOf is the round's refused replies as the runner carries them to
// its reviewer: figures alone, as the row keeps them.
func refusedRepliesOf(refusals []sandbox.RoundRefusal) []turn.RefusedReply {
	if len(refusals) == 0 {
		return nil
	}
	out := make([]turn.RefusedReply, 0, len(refusals))
	for _, r := range refusals {
		out = append(out, turn.RefusedReply{Messages: r.Messages, Bytes: r.Bytes, MaxBytes: r.MaxBytes})
	}
	return out
}

// resumedTurn is the turn a parked run is re-entered as.
//
// THE SAME RUN AND UNIT OF WORK the suspended turn had, read off the row, so its
// writes stay idempotent against the first half's trigger. THE START, NOT WHERE
// THE RESUMED HALF MINTS: every attempt decides that afresh against its own
// clock ([Engine.describeResume], [rebaseFor]). The SAME HOLDS, read off the row
// with its writer attached ([Engine.rowHolds]), so a new hold is on the row
// before its request.
func resumedTurn(run sandbox.PendingRun, seat *org.Role, organization *org.Organization,
	holds *turnctx.Holds) *turnctx.Turn {
	return &turnctx.Turn{
		RunID: run.TurnID, WorkKey: run.WorkKey, WorkSince: run.WorkSince, WakeIDs: run.WakeIDs,
		Seat: seat, Org: organization,
		Depth: run.DelegationDepth, Chain: run.DelegationChain,
		Holds: holds,
	}
}

// parkedRunContext is the context a parked run's turn runs under on this node:
// the resume that collects it, and a run taken over while it works
// ([Engine.reopenAgentRun]).
//
// ITS TRACE, continued from the ids on the run's row — the suspended span
// reconstructed as a remote parent, since no span survives a suspend — and
// ITS SEAT, bound for every model call the turn makes ([llm.WithSeat]) exactly
// as the dispatch path binds it for a fresh turn. A harness keeps a home of
// its own per seat — its transcripts, its sign-in — and a call that names no
// seat runs in the one home every unbound call shares: a resumed turn's
// executor and its reviewer both did, beside each
// other's transcripts and on whichever login that home last held.
func parkedRunContext(ctx context.Context, run sandbox.PendingRun) context.Context {
	ctx = tracing.WithRemote(ctx, events.TraceContext{TraceID: run.TraceID, SpanID: run.SpanID})
	return llm.WithSeat(ctx, run.AgentHandle)
}

// guardResume runs one resume, abandoning it if it panics.
//
// It publishes the unhandled-exception guard itself because the frame that
// would have, the resumed turn's own telemetry, is what did not run: without
// it the seat renders as whatever it was last doing rather than its failure. The run's
// own row names the seat.
func (e *Engine) guardResume(ctx context.Context, run sandbox.PendingRun, resume func() error) (err error) {
	defer func() {
		if panicked := turn.Recovered(panics.ScopeTurn, recover()); panicked != nil {
			err = e.resumePanicked(ctx, run, panicked)
		}
	}()
	return resume()
}

// resumePanicked is [Engine.guardResume]'s recovery.
func (e *Engine) resumePanicked(ctx context.Context, run sandbox.PendingRun, panicked *turn.PanicError) error {
	log.ErrorContext(ctx, "sandbox_resume_panicked", "turn_id", run.TurnID,
		"seat", run.AgentHandle, "panic", panicked.Value, "stack", panicked.Stack)
	role, agentID := run.Role, run.AgentID
	if live, id := seatIdentity(e.Company(), run.AgentHandle); live != "" {
		role = live
		if id != "" {
			agentID = id
		}
	}
	trace := events.TraceContext{TraceID: run.TraceID, SpanID: run.SpanID}
	if breach := panicBreach(role, agentID, run.TurnID, run.WorkKey, run.EmailsHeld(), trace, panicked); breach != nil {
		e.observe(ctx, breach)
	}
	return fmt.Errorf("%w (%s): %w", sandbox.ErrResumeAbandoned, turn.AbandonedPanicked, panicked)
}

// resumeInput is one re-entry, assembled.
type resumeInput struct {
	// Company is the epoch the resume was admitted under: the one whose
	// organization holds Turn's seat. The resumed turn runs in it rather than
	// reading the engine's company again, because that read is the NEXT epoch
	// once an apply lands between the two, and the seat the admission found
	// may not be in it.
	Company *Company
	Run     sandbox.PendingRun
	// Bridged is the run's bridged tool log as the resume read it
	// ([sandbox.ResumeRequest.Bridged]), or as its ending did on a stopped
	// turn's close ([sandbox.RunCalls]); empty on a reopening.
	Bridged sandbox.BridgeLog
	// BridgedRead is that read ([sandbox.ResumeRequest.BridgedRead]).
	BridgedRead sandbox.LogRead
	// Leads is the turn's leads as the coordinator read them for the resume
	// ([sandbox.ResumeRequest.Leads]), or said it could not
	// ([sandbox.TurnLeads.Unread]); zero on a close or a reopening, which
	// tells no lead.
	Leads sandbox.TurnLeads

	// AtWork is a reopening's: the run still works, so no segment of its turn
	// runs yet ([Engine.reopenAgentRun]).
	AtWork bool

	State   execstate.State
	Turn    *turnctx.Turn
	Answer  string
	Success bool
	Trigger *events.Event

	// Account is what the collected run delivered, for the resumed phase's
	// own event — see [runAccount].
	Account runAccount

	// InputTokens and OutputTokens are the resumed job's tokens, which this
	// segment's charge to the turn's work item includes — see
	// [sandbox.ResumeRequest.InputTokens].
	InputTokens  int
	OutputTokens int
	// CacheRead and CacheWrite are InputTokens' cached share — see
	// [sandbox.ResumeRequest.CacheReadTokens].
	CacheRead  int
	CacheWrite int
	// SpendGap is how those figures fall short of what the job spent
	// ([sandbox.ResumeRequest.SpendGap]).
	SpendGap types.SpendGap

	// Begin is the coordinator's commit, called once the segment is certain
	// to run and before any of it does, with what the segment does with the
	// round of the job it resumes from — see [sandbox.ResumeRequest.Begin].
	// Nil commits nothing.
	Begin func(ctx context.Context, carry sandbox.ResumeCarry) error
	// Parked is told the instant of a completion that left the turn parked — see
	// [sandbox.ResumeRequest.Parked].
	Parked func(dated time.Time)

	// Ended is how the collected run's harness said it ended, verbatim — see
	// [sandbox.ResumeRequest.Ended] and [Engine.noteRunEnded].
	Ended sandbox.RunEnding

	// Asked is the question a person's answer resumes the run from, which
	// the turn carries the run on with — see [sandbox.ResumeRequest.Asked].
	Asked *sandbox.AskedRun

	// Lost is the loss a lost job's round is carried on from — see
	// [sandbox.ResumeRequest.Lost].
	Lost *sandbox.LostRun

	// Rotated is set by the resume itself, never by the collection: the
	// run ended refused on a sign-in replaced while it ran, so the turn
	// carries its round on once with the new one ([Engine.signInReplaced]).
	Rotated *runner.Rotated

	// Refused is set by the resume itself too: the session the run continued
	// was refused, its request by its provider or its resume by its harness, or
	// no longer fits its model, so the turn carries its round on once in a fresh
	// session ([sessionRefused]).
	Refused *runner.Refused

	// Limited is set by the resume too: the run met its model's limit before
	// any work, so the turn carries its round on once, fresh, on the next
	// member ([limitedBeforeWork]).
	Limited *runner.Limited
}

// resumeTurn re-enters a suspended turn.
//
// THE SAME TURN, not a new one: same id, trigger and ledger. Everything LIVE
// (budget meter, phase recorder, config pin) is rebuilt, since it belongs to the
// node doing the resuming.
//
// The turn pins the epoch live AT RESUME, not the one it suspended under: a run
// parked for days would otherwise re-enter a revision since deleted. The
// accepted cost, a turn seeing a config change across its suspension, is why
// suspension is a phase boundary rather than a mid-round pause.
func (e *Engine) resumeTurn(ctx context.Context, in resumeInput) error {
	// A SUSPEND IS A RETURN, AND A SPAN CANNOT SURVIVE IT. The suspending
	// phase's span ended when that phase returned; the process may have
	// exited, the seat may have moved node, and days may have passed. So the
	// resume does not continue a span — it RECONSTRUCTS the suspended one as
	// a remote parent from the ids on the run's own row, and opens a new
	// span beneath it. That is the honest shape: two spans in one trace,
	// with the wait between them visible as the gap it actually is. Every
	// run carries ids: the launch takes them from the active span, minting
	// a fresh trace when there is none. And the seat is bound, as the
	// dispatch path binds it — see [parkedRunContext].
	ctx = parkedRunContext(ctx, in.Run)
	ctx, span := tracing.Start(ctx, "engine", "agent.turn.resume",
		attribute.String("crewlet.seat", in.Turn.Handle()),
		attribute.String("crewlet.turn_id", in.Run.TurnID),
		// The unit of work beside the run, so the two halves of a
		// suspended turn answer the same trace query as the dispatch
		// span that started it.
		attribute.String("crewlet.work_key", in.Run.WorkKey))
	defer span.End()

	// THE INDICATOR A RESUMED TURN SHOWS comes from one of two places, never both
	// ([Engine.resumeWorkingStatus] owns the order). REJOIN FIRST: a BOX'S
	// COMPLETION resume has nothing to raise from, since the suspended half's
	// keepAlive left the hold up under this turn id and the row has no chat
	// metadata (partition keys are not channel addresses). BEGIN FROM THE TRIGGER
	// WHERE NO HOLD IS LEFT: a PERSON'S ANSWER, whose park released the hold and
	// whose answer is an ordinary chat message. Nil where neither holds: the old
	// indicator lapses on the backend's expiry; nothing here invents a thread.
	status, rejoined := e.resumeWorkingStatus(ctx, in.Turn.Handle(), in.Run.TurnID, in.Trigger)
	// TRUE UNTIL THE TURN ACTUALLY RUNS, BUT ONLY ON ONE OF THE TWO ROUTES.
	// Every early return is a RETRY, and the claim reverts to its source status:
	//   - A BOX'S COMPLETION comes round again and nothing else could re-raise the
	//     indicator, so it is KEPT.
	//   - A PERSON'S ANSWER goes back to owing its resume. Nothing is working, and
	//     an indicator would tell the one person who could move it that the run is
	//     busy with their reply. So it is CLEARED, only here: the coordinator's
	//     revert reports no stop since on the completion route the box still
	//     works ([sandbox.Coordinator.unclaim]).
	// THE ANSWER IS NOT LOST: it is recorded first and retried
	// ([sandbox.Coordinator.TryResumeFromAnswer]), never run as an ordinary turn.
	working := rejoined
	defer func() { endWorkingStatus(ctx, status, working) }()

	company := in.Company
	if company == nil {
		// Not a second read of the epoch, which is the one thing this
		// must not do (see [resumeInput.Company]). Handed back rather
		// than settled: a caller that assembled a resume without its
		// epoch is a defect here. A defect of this build, which every
		// node of it meets, so it is no resume another node can make
		// ([sandbox.ErrResumeElsewhere]), and the give-up counts it.
		return fmt.Errorf("%w: run %s was handed to resumeTurn without the "+
			"company its seat was resolved in", sandbox.ErrResumeUnavailable, in.Run.TurnID)
	}
	// THE REVISION THIS SEGMENT RELAUNCHES ON, for as long as it runs: a
	// reader asking this node what a relaunch of the turn is launched on is
	// answered from it, not from the revision an apply since put live
	// ([Engine.relaunchCompany]).
	e.resumedSegments.Store(in.Run.TurnID, company)
	defer e.resumedSegments.CompareAndDelete(in.Run.TurnID, company)
	// BEFORE ANYTHING THIS SEGMENT LAUNCHES: a run that ended on its
	// vendor's spent plan sits its entry out here, on the node whose launch
	// the turn's next run is — see [Engine.noteRunEnded].
	spent := e.noteRunEnded(ctx, company, in.Run, in.Ended)
	in.Rotated = e.signInReplaced(ctx, company, in)
	in.Refused = sessionRefused(ctx, in)
	in.Limited = limitedBeforeWork(ctx, in, spent)
	// A COMPLETION'S MODELS ARE ASKED HERE, its job collected and charged and
	// its box asleep, and before anything of its turn runs: a limit its
	// review's chain already knows refuses it, which the coordinator holds on
	// this node, and parks its seat on that limit, a sit-out this very run's
	// ending may just have started. A RETRY, like every early return below.
	// An answer's were asked at its gate, before its claim, with nothing to
	// collect. See [Engine.collectedRefusal].
	if in.Asked == nil {
		if refusal, refused := e.collectedRefusal(ctx, company, in.Turn.Handle()); refused {
			return &sandbox.TurnRefused{Refusal: refusal}
		}
	}
	// THE TURN'S NOTES AS ITS RUN'S RECORD HOLDS THEM NOW, under the same
	// claim: the read that collected the job settled its hooks' serves after
	// the claim read the row ([runSteers.claimedNotes]). One place for every
	// road here: a completion, the cap's collection, a parked job's answer, a
	// lost carry. A RETRY, like every early return below.
	claimed, err := e.runSteers.claimedNotes(ctx, in.Run)
	if err != nil {
		return err
	}
	// AND WHOSE WORDS STAND IN ITS CONVERSATION BY NOW, where that is an
	// email's (emailwords.go). A RETRY too.
	if in.Run, err = e.wordsSince(ctx, claimed); err != nil {
		return err
	}
	// THE TURN'S NOTES ARE ON ITS RUN'S RECORD, which this segment claimed:
	// taken there, pinned to the claim — the job it collects, the resumed
	// status and the lease the claim stamped — and carried from there, every
	// note the turn read before this segment included. A note sent while the
	// run worked or waited on its question was held there for exactly this.
	// Closed on every way out: each return below is a retry, and the view
	// it follows the record by must not outlive the attempt. Before the
	// runner's input, whose launcher seals a relaunch's brief from it. See
	// runsteer.go.
	source := e.runSteers.source(ctx, in.Run,
		sandbox.Fence{Owner: in.Run.Owner, Epoch: in.Run.OwnerEpoch})
	defer source.Close(ctx)
	input, tel, err := e.parkedTurnRunner(ctx, company, in, source)
	if err != nil {
		// A RETRY, like every early return here: nothing ran, and the
		// coordinator hands its claim back so the next attempt judges the
		// rebase again against its own clock.
		return err
	}
	resumedReply := input.Reply
	if source != nil {
		input.Steer = source
	}
	// The working indicator's phase updates, on the same terms as the
	// dispatch path: the resumed segment opens its phases like any other, and
	// a reader watching the thread should see them move when the box's answer
	// lands.
	input.OnPhase = func(ph phase.Phase) { status.Phase(ph.String()) }
	input.Resume = runnerResume(in, e.runSteers.carried(in.Run), sandbox.NewCallSeal(e.cipher), e.leads)
	// AND THE MESSAGE HEARD IN A MEET THE RUN WAITED IN, opened.
	e.runSteers.openHeard(in.Run.TurnID, in.Asked, input.Resume.Asked)
	// AND EVERY WAKE A CONTINUATION OF THE RUN'S SESSION MAY HOLD, off the same
	// record: each one read, and each its job was served and never read.
	// A meet's message is told with how its meet stands by now.
	input.Resume.Wakes = e.meetsNow(ctx, in.Run, e.runSteers.carriedWakes(in.Run))
	r, err := company.RunnerFor(ctx, in.Turn.Handle(), e.seatRegistry(company, in.Turn.Handle()), input)
	if err != nil {
		return err
	}
	// THE SEGMENT IS NOW CERTAIN TO RUN, and the coordinator records that
	// before any of it does — for a person's recorded answer, that THIS TURN
	// TOOK IT, and that the delivery which carried it is worked
	// ([sandbox.ResumeRequest.Begin]). The row is all the seat's next holder
	// can read if this process stops from here on, and it is what tells a
	// reply a turn has used from one nobody ever got to, which goes back to
	// the seat; the completion ledger is what drops the delivery if it comes
	// round to that holder unacknowledged. A commit that cannot be made is a
	// RETRY like every return above: nothing has run, and a turn run without
	// it would be read after a crash as one that never got the answer — and
	// the reply handed back to the seat a second time.
	if in.Begin != nil {
		// AND WHAT THE TURN DOES WITH THE ROUND OF THE JOB IT RESUMES FROM, as
		// its runner decides it ([runner.Resume.CarriesOn]): for every reader
		// of whether a relaunch would continue the job's session while the
		// turn runs ([sandbox.LaunchRecord.ResumeCarry]).
		carry := sandbox.ResumeCollects
		if input.Resume.CarriesOn() {
			carry = sandbox.ResumeCarriesOn
		}
		if beginErr := in.Begin(ctx, carry); beginErr != nil {
			return beginErr
		}
	}
	// THE SEGMENT IS ON THE RECORD ONCE IT IS CERTAIN TO RUN, and not a
	// line earlier — which is where the dispatch path's start differs, and
	// has to. Every return above is a RETRY OF THIS SAME RUN: the
	// coordinator reverts its claim and the resume comes round again under
	// the same turn id. Announced before them, a runner that could not be
	// built would leave a start nothing closes, and closing it with a
	// completion would record as ended a run that is still parked. From
	// here every path publishes the completion below, so each start this
	// frame makes is paired. A resume gathers no context of its own, so
	// nothing slow is being skipped by waiting.
	abandon := e.publishTurnStarted(ctx, tel, in.Run.DelegationDepth, in.Run.DelegationChain, true)
	defer abandon()
	// AND WHAT IT HOLDS, answered for by this node while the segment runs,
	// as on the dispatch path — the row carries them too. See codeholds.go.
	defer e.turnHolds.running(tel.holds)()
	// THE TURN'S OWN DEADLINE, off the park: the cap bounds the turn a fire
	// started, so the round this segment collects always runs and no round
	// after it starts once that instant has passed ([turn.Settings.Deadline]).
	res, err := turn.Run(ctx, r, company.TurnSettings(tel.deadline, e.FleetTime()),
		resumeInputFor(in, resumedReply))
	// WHAT ITS RELAUNCH WAS TOLD OF ITS SEAT may have held more, which every record below says.
	tel.emails = tel.emails.With(r.EmailsHeld())
	// A SEGMENT THAT ENDED THE TURN — finished, or stopped by a person — is
	// remembered here as ended, so a note that reaches this node after the
	// run's record is gone is told the turn is over rather than nothing. One
	// that suspended again leaves the record as the turn's notes' home, and
	// one that broke is a retry of this same segment.
	if !res.Suspended && (err == nil || turn.Stopped(err)) {
		e.steers.remember(in.Run.TurnID, steerSeat{agent: in.Run.AgentID, handle: in.Run.AgentHandle})
	}
	// THE TURN RAN, so from here the indicator follows what it concluded
	// rather than the retry rule above: a resumed turn that suspended AGAIN
	// keeps it, because the same box is still working.
	working = res.Suspended
	// A SEGMENT THAT WORKED ends the seat's run of failures that will
	// repeat, as a dispatched turn that worked does ([Engine.failureCleared]):
	// its models answered, so a refused credential before it and one after it
	// are not the same failure twice in a row.
	if err == nil {
		e.failureCleared(in.Turn.Handle())
	}
	// HOW A SEGMENT THAT BROKE GOES ON, decided once and BEFORE its completion
	// is published, because the completion says whether the turn ended: see
	// [resumeFailure].
	var fate resumeFailure
	if err != nil {
		fate = e.judgeResumeFailure(ctx, company, in, res, err)
	}
	// THE SEGMENT'S CHARGE, decided once for the suspension below and the
	// charge after the completion — see turnspend.go.
	spend := r.Spend()
	charge := tel.chargeFor(spend, res, err, time.Now().UTC())
	// A SEGMENT THAT BROKE WITHOUT ENDING ITS TURN is published as one that
	// did not end it ([types.AgentTurnCompleted.Suspended]): its run is
	// handed back, held or refused to wait, and the same turn id completes
	// again when its completion comes round. Published as an end, every
	// retry of one resume was a turn that ended and failed: a seat whose
	// review could not reach its model read "Not on a turn. Its last turn
	// failed" while its run still waited, and the Turns axis counted
	// hundreds of ended turns over a list of two.
	published := res
	if err != nil && !fate.endsTurn() {
		published.Suspended = true
	}
	charge.dated = e.endSegment(ctx, tel, spend, published, err, charge)
	if published.Suspended && in.Parked != nil {
		// WHATEVER ENDS THE TURN NOW is dated after this record, the coordinator's
		// own ending of a resume that broke included.
		in.Parked(charge.dated)
	}
	// stopped settles the resumed turn as a person's stop ended it: said
	// (agent_turn_stopped, under the pause that stopped it), its end owed on
	// the run's record for the run's ending to record on the executor log,
	// and the run settled rather than reverted (below).
	//
	// UNLESS THE STOP WAS DECIDED ON THE RUN this segment's relaunch was
	// launching ([stoppedByRun]): that stop's own ending owes the turn's end,
	// from the run's record, once this frame has returned and the stop's read
	// has kept the relaunched job's session
	// ([sandbox.CoordinatorOptions.CloseStopped]); owed here as well, the end
	// was recorded twice.
	stopped := func(stop error, why string) error {
		pause, _ := stopOf(stop)
		role, agentID := seatIdentity(company, in.Turn.Handle())
		e.observe(ctx, turnStoppedEvent(in.Turn.Handle(), role, agentID,
			in.Run.TurnID, in.Run.WorkKey, tel.emailsHeld(), pause, tracing.TraceOf(ctx)))
		if !stoppedByRun(stop) {
			e.oweExecutorEnd(ctx, in.Run, stoppedEnding(res, resumedReply, stop), stopFacts(stop))
		}
		return fmt.Errorf("%w (%s): %w", sandbox.ErrResumeAbandoned, why, stop)
	}
	// A LAUNCH THIS SEGMENT'S FENCE REFUSED once its record was written is
	// this segment's to end, which the ways out below do: no other frame
	// takes it off ([Engine.abandonedLaunches]).
	defer e.abandonedLaunches.Delete(in.Run.TurnID)
	if err != nil {
		// A STOP DECIDES IT FIRST: a person stopped the resumed turn, or the
		// seat while the segment met a wait ([Engine.judgeResumeFailure]). It
		// is settled as stopped rather than reverted.
		if fate.stop != nil {
			return stopped(fate.stop, fate.stopWhy)
		}
		// A BUDGET THAT REFUSES THE SEGMENT HOLDS IT, before anything decides
		// it is lost ([Engine.judgeResumeFailure] says why it comes ahead of
		// the abandon).
		if fate.held != nil {
			working = false
			return fate.held
		}
		if fate.abandon != "" {
			// The same decision the dispatcher makes on the other path
			// (see (*Dispatcher).abandon), from the same rule, taken here
			// in this subsystem's own vocabulary: the coordinator reads
			// the sentinel and leaves the claim taken, so the completion
			// is not redelivered into a conversation a retry must not
			// re-enter.
			//
			// The indicator comes down with it: the run is settled,
			// the box reclaimed and the record deleted, so nothing is
			// coming back for this turn — and the executor log is told
			// how it ended.
			e.oweExecutorEnd(ctx, in.Run, abandonedEnding(res, resumedReply, fate.abandon, err),
				sandbox.EndFacts{})
			return fmt.Errorf("%w (%s): %w", sandbox.ErrResumeAbandoned, fate.abandon, err)
		}
		// A RUN WHOSE ENDING IS DECIDED, or whose record is gone, ends the
		// turn here, as one abandoned, and settles rather than reverts
		// ([Engine.judgeResumeFailure]).
		if fate.runEnded {
			e.oweExecutorEnd(ctx, in.Run, abandonedEnding(res, resumedReply,
				"its relaunch failed, and its run was ended with it", err), sandbox.EndFacts{})
			return fmt.Errorf("%w (the resumed turn's relaunch failed and its run was ended with it): %w",
				sandbox.ErrResumeAbandoned, err)
		}
		// Reverted, so the turn is not over, and BOTH KINDS OF RESUME COME BACK
		// rather than wait for a signal. A BOX'S COMPLETION is NAK'd by the
		// control-topic handler and redelivered on the broker's backoff until its
		// delivery budget is spent. A PERSON'S ANSWER is recorded on the run, so
		// the revert leaves it owed its resume and the coordinator retries it,
		// bounded by [sandbox.MaxAnswerAttempts] and pause_ttl_seconds, then lets
		// it go (a chat reply to the ordinary route, an answer by turn spent as
		// declined). The delivery that carried it is never handed back; it was
		// spent when the answer was recorded. Same retry rule as the seed above.
		working = rejoined
		// UNLESS WHAT BROKE IT IS A WAIT: every model at a usage limit
		// before this attempt wrote anything — the reviewer's, or every
		// executor member the relaunch could pick sitting out. The turn
		// gate's own condition ([Engine.seatCannotRun]), found a round
		// later, and handed back as its refusal is: a completion is
		// acknowledged and kept until the condition clears, and an answer
		// waits for it uncharged. As a failure, a completion was NAKed
		// into the same limit until its delivery budget ran out, and an
		// answer spent its attempts on a wait. (A spent window was held
		// above, before the abandon.)
		if refusal, refused := e.resumeRefusal(err); refused {
			// AND THE SEAT IS PARKED ON IT, as a dispatch that met it
			// parks it: its one steady condition and its chain's probe,
			// whose release re-fires this resume (providerpark.go).
			e.parkResumeOnLimit(ctx, in.Turn.Handle(), err)
			return &sandbox.TurnRefused{Cause: err, Refusal: refusal}
		}
		// AND A FAILURE A RETRY CANNOT CURE PAUSES THE SEAT on its second time in
		// a row, as on the dispatch path (ADR-0117), which shares the seat's run
		// of failures: every model of the review's chain refused its credential,
		// say. A resume is where this meets a seat most often (the run's review
		// is the turn's next model call); unpaused, the completion was
		// redelivered about a second apart for the half hour of the give-up
		// while every screen drew the seat as working. Paused, the seat says
		// why, and the completion is kept for the lift and held at the turn gate
		// meanwhile ([Engine.failurePauseRefusal]).
		reason, paused, holdErr := e.failureHold(ctx, in.Turn.Handle(), err)
		if holdErr != nil {
			log.WarnContext(ctx, "seat_failure_pause_not_taken", "seat", in.Turn.Handle(),
				"error", holdErr.Error(), "detail", "the resumed turn met a failure that will "+
					"repeat and the seat could not be paused on it; the resume is retried")
		}
		if paused {
			return &sandbox.TurnRefused{Cause: err, Refusal: sandbox.Refusal{Condition: waitPause, Reason: reason}}
		}
		return err
	}
	// A resumed turn that suspended AGAIN persists its new conversation the
	// same way the first one did — the coordinator sees the row back in
	// running and leaves the box for the next completion — and keeps its
	// indicator on the same terms, off the ROW rather than off the intent.
	if res.Suspended {
		// ITS MESSAGES WERE SETTLED by the segment they started.
		parked, _, parkErr := e.persistSuspension(ctx, r, in.Run.TurnID, tel, charge, nil)
		if turn.Stopped(parkErr) {
			// A PERSON STOPPED THE RUN IT RELAUNCHED, between the launch and
			// the park: closed by the park it refused, as on the dispatch
			// path, and settled as a stopped resumed turn is (above).
			working = false
			pause, _ := stopOf(parkErr)
			role, agentID := seatIdentity(company, in.Turn.Handle())
			e.observe(ctx, turnStoppedEvent(in.Turn.Handle(), role, agentID,
				in.Run.TurnID, in.Run.WorkKey, tel.emailsHeld(), pause, tracing.TraceOf(ctx)))
			// Not parked after all: the run it relaunched is ended, and so
			// is the turn. Its end is that stop's own ending's, which records
			// it from the run's record once its read has kept the relaunched
			// job's session ([sandbox.CoordinatorOptions.CloseStopped]).
			res.Suspended = false
			return fmt.Errorf("%w (a person stopped the run the resumed turn relaunched): %w",
				sandbox.ErrResumeAbandoned, parkErr)
		}
		if errors.Is(parkErr, errTurnTooLong) {
			// ITS RUN IS ENDED, and with it the turn, as a loss of that run.
			working = false
			res.Suspended = false
			return fmt.Errorf("%w: %w", sandbox.ErrResumeAbandoned, parkErr)
		}
		if errors.Is(parkErr, seatpkg.ErrSeatMoved) {
			e.closeMovedAtPark(ctx, tel, charge, parkErr, false)
		}
		working = stillWorking(parked, parkErr)
	}
	// A SEGMENT THAT PARKED AGAIN owes no end here: [Engine.recordResume]
	// leaves a suspended result to the segment that ends the turn.
	e.recordResume(ctx, in, res, resumedReply)
	return nil
}

// parkedTurnRunner is the runner a parked run's turn is rebuilt with on this
// node, for the resume ([Engine.resumeTurn]) and a run taken over while it works
// ([Engine.reopenAgentRun]).
//
// ONE CONSTRUCTION for both: a box's call after a recovery and the resumed
// turn's calls are the same turn's and must agree on everything a call reads;
// agreeing by copy drifted once. The results are named so a failure answers
// their zero values; every RunnerInput literal carries the seat's fence
// (internal/seat's TestEveryConfigThatCanCarryTheSeatFenceDoes). Every error is
// a RETRY: nothing has run. notes is the segment's notes on the run's record,
// which later iterations' launcher seals briefs from ([agentLauncher.notes]).
func (e *Engine) parkedTurnRunner(ctx context.Context, company *Company, in resumeInput, notes *rowSource,
) (input RunnerInput, tel turnTelemetry, err error) {
	// AND EVERY WAKE ITS RUN READ: the turn answers those too (wakeitem.go). A RUN
	// STILL AT WORK is held to them as it submits ([RunnerInput.Joined]): fixed here,
	// one it hands back later would bind it still.
	owes := e.runSteers.turnReply
	if in.AtWork {
		owes = resumeReply
	}
	resumedReply, err := owes(in.Run)
	if err != nil {
		return input, tel, err
	}
	tel, err = e.describeResume(ctx, company, in)
	if err != nil {
		return input, tel, err
	}
	// THE COUNTER AS THE RUN LEFT IT, read once before anything is sent:
	// the run was post-charged a moment ago, and a window it took past its
	// ceiling refuses every call this segment would make. Before the turn
	// identity, which carries it to every auxiliary call the segment makes
	// ([turnTelemetry.budget]).
	tel.budget = e.resumeMeterFor(ctx, company, in.Turn.Handle())
	turnIdentity := tel.runnerTurn(company, in.Run.DelegationDepth,
		in.Run.DelegationChain, resumeTask(in), resumedReply, e.WithheldContacts())
	refusedIn := in.Run.Launch.RelaunchRefusedIn
	return RunnerInput{
		Task:  resumeTask(in),
		Fleet: e.FleetTime(),
		// THE RUNNER NEEDS IT TOO, not just the loop. This field reaches
		// runner.Config.Reply, which is what submit_work's own citation
		// check reads — so a resumed turn with this unset accepted
		// `no_action` on a turn somebody was waiting on, and accepted a
		// citation naming any surface at all, before the loop's later
		// checks ever ran.
		Reply: resumedReply,
		// AND WHAT JOINS ITS RUN, the one at work or the turn's next.
		Joined: e.runSteers.joinedTo(in.Run.TurnID),
		// AND THE READ OF A PICKUP'S ANSWER, from the turn's first launch,
		// which no write of the turn precedes: its row keeps that instant
		// across every relaunch (ADR-0122).
		PickupAnswer: e.pickupAnswerFor(in.Run.AgentHandle, in.Run.CreatedAt),
		HandOver:     e.takeOverCheck(in.Run.AgentHandle, in.Run.TurnID),
		TaskLeft:     e.taskLeftFor(in.Run.AgentHandle, in.Run.TurnID, in.Run.WorkItem, takenUpAt(in.Run), in.Run.WakeIDs),
		Publisher:    e.backends.Queue,
		Turn:         turnIdentity,
		Sessions:     e.sessions,
		Metrics:      e.metrics,
		// THE LAUNCHER, for the turn's LATER iterations rather than this
		// one: this segment collects the run the turn parked on, and a turn
		// its reviewer sends back launches its next run from here — on
		// whichever member of the pinned chain can take it then. With the
		// window the run's last relaunch was refused below its floor in, off
		// its job's record, so this segment's relaunch waits for its brief's
		// room no longer than that window ([agentLauncher.continuedFloor]).
		Launcher: e.agentRunFor(company, in.Turn.Handle(), turnIdentity.Context, nil, nil,
			nil, launchMessages{}, notes, &refusedIn),
		Budget: tel.budget.budget(),

		// THE SAME FENCE THE DISPATCH PATH GETS, and a parked run needs it
		// more than a fresh turn does: its turn was parked across a launch
		// that may have taken an hour, and the node that picks it up is
		// not always the node that parked it. The grant it closes on is the
		// one THIS node holds now — which is the correct anchor, since that
		// is what this node is admitted for.
		Fence: e.seatFence(in.Turn.Handle()),
		// THE SKILL REGISTRY, which the resume's call site once omitted.
		// With nil Skills the runner's guardFor returns nil, so the
		// load-before-use gate was disarmed for every resumed turn: a seat
		// could call a tool whose required skill it had never loaded, on the
		// one path where nobody would notice — and the RunnerFor sites must
		// agree or a turn changes shape by being resumed.
		Skills: e.skills,
	}, tel, nil
}

// heldByBudget is a resumed segment's error as the hold it is, where the seat's
// budget refused it ([toolloop.ErrBudgetExhausted]) and one of its windows is
// still refusing or starved ([Engine.budgetHold]); nil for every other error
// and for a window that has since turned over.
//
// HELD AGAINST THE FLOOR THE LAUNCH WAS REFUSED BELOW ([floorOf],
// [launchFloor.tokens]), not the static floor alone: a window with room for the
// static floor would release a resume into the same refusal below a larger
// one. The hold names the window it was refused in ([sandbox.Refusal.Window]),
// so the next relaunch waits for its floor no longer than that window.
func (e *Engine) heldByBudget(ctx context.Context, company *Company, handle string, err error) *sandbox.HeldError {
	if !errors.Is(err, toolloop.ErrBudgetExhausted) {
		return nil
	}
	refusal, held := e.budgetHold(ctx, company, handle, err)
	if !held {
		return nil
	}
	return &sandbox.HeldError{Refusal: refusal, Err: err}
}

// roundTellings is the tellings of bridged's round among tellings
// ([sandbox.BridgeLog.Told]), as the runner credits them.
func roundTellings(bridged sandbox.BridgeLog, tellings []sandbox.CallTelling) []runner.Telling {
	var out []runner.Telling
	for _, t := range bridged.Told(tellings) {
		out = append(out, runner.Telling{Appended: t.Appended, Place: t.Place, Hook: t.Hook})
	}
	return out
}

// runnerResume is the collection a resumed segment's runner takes, read off the
// run's row and the resume's own input: what the run did, where, under which
// entry, and what carries it on. steered is every note the turn has read
// ([runSteers.carried]).
//
// seal opens a held call's arguments and seals its result (ADR-0077): nil on a
// node without the fleet keyring's cipher, where a held call is not made. leads
// opens the run's leads the coordinator read beside its row ([resumeLeads]):
// nil reads each as a lead that cannot be read here.
func runnerResume(in resumeInput, steered []steer.Read, seal *sandbox.CallSeal,
	leads *sandbox.LeadSeal) *runner.Resume {

	return &runner.Resume{
		State: in.State, Answer: in.Answer,
		// WHICH SESSION THE JOB'S BOX SAID IT STARTED, off the job's own
		// record: every guard the resume rebuilds from State — the
		// collection's, a relaunch carrying the round on, a send-back that
		// continues the job's session — holds the skills its launch armed only
		// where the box took that session up ([runner.Resume.Continued]).
		Continued: in.Run.Launch.SessionStart == sandbox.SessionStartContinued,
		// HOW THE JOB'S HARNESS ENDED, off the job's own record, as it
		// says it: a relaunch carrying its round on in its box tells the
		// session there that it was cut off — or may have been, where the
		// record says nothing — every call of the round and every note the
		// turn has read, and arms its guard without the job's own loads,
		// unless its harness ended its own run ([runner.Resume.HarnessEnd]).
		HarnessEnd: in.Run.Launch.HarnessEnd,
		// AND THE CALLS OF ITS OWN TOOLS IT WAS CUT OFF IN, as the job's final
		// capture read them ([runner.Resume.OwnCalls]).
		OwnCalls: in.Run.CutOffCalls(),
		// AND THE READS THE BRIEF ITS RUN READ COUNTED WITHOUT LISTING THEM,
		// off the job's own record by that brief: the copy of its session in
		// its box holds them only as that count, so a relaunch carrying the
		// round on in that box tells them ([runner.Resume.Owed]).
		Owed: in.Run.Launch.OmittedCalls(),
		// AND THE LATE CALLS IT COUNTED SO, which that copy is credited no
		// telling of ([runner.Resume.LateOwed]).
		LateOwed: in.Run.Launch.LateOmittedCalls(),
		// AND THE LATE CALLS OF THE LOG'S ROUND A JOB'S SESSION TOOK, off the
		// row: a continuation of a session holding one is not told it again
		// ([runner.Resume.Tellings]).
		Tellings: roundTellings(in.Bridged, in.Run.Steer.Tellings),
		// AND WHAT THE COPY IN ITS BOX CARRIED, off the job's own record as the
		// read that collected it measured its newest request, or as the record
		// carried it along the copy's lineage: a relaunch carrying the round on
		// in that box is held to it with its brief, beside the job's newest
		// capture's measure ([runner.Resume.ContextTokens]).
		ContextTokens: in.Run.Launch.Context.ContextTokens(),
		// AND WHAT ITS HARNESS ESTIMATES THAT COPY'S NEXT REQUEST AT, off the
		// same record, never carried along the copy's lineage: what that
		// relaunch is held to in place of the measure where it holds a figure
		// ([runner.Resume.NextRequest]).
		NextRequest: in.Run.Launch.NextRequest(),
		// AND WHAT ITS HARNESS COUNTS THAT COPY AT, as the read that
		// collected the job found it, with that count's anchor, and the restart
		// the job's launch handed it, which the copy's own and a capture of the
		// job are compared with: whether the session reaches a relaunch's first
		// request whole is judged by them ([runner.Resume.Count],
		// [runner.Resume.BasisRestart]).
		Count: in.Run.Launch.ResumedCount, CountAnchor: in.Run.Launch.CountAnchor,
		BasisRestart: in.Run.Launch.RestartBasis(),
		// AND THE TURN'S LEADS AS THE RESUME READ THEM BESIDE ITS ROW, opened,
		// those its job's brief told marked: a relaunch continuing that job's
		// session where it may lack the brief tells them again
		// ([runner.Resume.Leads]), with how many earlier ones are not kept,
		// past the bound or because the store could not give them back; and
		// where it could not, the ones the job's brief told by their numbers,
		// for that relaunch to hand on unread.
		Leads: resumeLeads(in.Run, in.Leads, seal, leads), LeadsCut: in.Leads.Cut,
		LeadsUnread: unreadLeads(in.Run, in.Leads),
		// AND WHERE THE TURN BEGAN, the session its conversation's last turn
		// left as the turn's row froze it, which a task lead told again says.
		Base: frozenBase(in.Run),
		// WHICH BOX DID THE WORK, and what it delivered — see
		// [runRecordOf].
		Run: runRecordOf(in.Run, in.Account),
		// THE RUN'S OWN TOOL CALLS, off its durable log. The executor called
		// them over the bridge, possibly in another process, so this list is
		// the only record of what the phase did, its submission included.
		Bridged: bridgedCalls(in.Bridged.Calls),
		// AND THE CALLS IT HELD IN FLIGHT AS IT WAS READ, each its identity
		// and an outcome not known: counted by the turn's call log, listed in
		// the round's record and told to a run that carries the round on
		// ([runner.Resume.Unfinished]).
		Unfinished: unfinishedCalls(in.Bridged.InFlight),
		// AND WHAT THE LOG COUNTS WITHOUT LISTING, by identity, which the
		// turn's call log is seeded with beside them: the round's calls it
		// dropped.
		Elided: identitiesOf(in.Bridged.Unlisted()),
		// AND HOW MANY OF THE DROPPED WERE LATE, which a continuation is
		// told past whatever its save point: no save point holds a late
		// call, and a dropped one keeps no mark.
		LateElided: in.Bridged.LateElided,
		// AND WHERE A PERSON'S ANSWER CUT THE ROUND, as the log recorded it
		// when the job carried on by that answer opened: no submission
		// made before it is the round's.
		Answered: in.Bridged.AnsweredThrough,
		// AND WHAT THE READ SAW, which every relaunch hands its launch: the
		// opening marks late every call the log took after it, or carries it
		// into a new round ([sandbox.LaunchRequest.BriefRead]).
		BridgedRead: in.BridgedRead,
		// AND A PERSON'S ANSWER, which carries the run on rather than
		// reporting it (see [runner.Asked]), or the loss of its job with its
		// host, which carries its round on ([runner.Lost]).
		Asked: runnerAsked(in.Asked, seal),
		Lost:  runnerLost(in.Lost),
		// A REFUSAL ON A REPLACED SIGN-IN CARRIES THE ROUND ON, once. See
		// [Engine.signInReplaced].
		Rotated: in.Rotated,
		// A CONTINUED SESSION REFUSED CARRIES THE ROUND ON, once, in a fresh
		// one; a provider's refusal past that is the round's ending. See
		// [sessionRefused].
		Refused:        in.Refused,
		RequestRefused: refusedSaid(in),
		// A LIMIT MET BEFORE ANY WORK CARRIES THE ROUND ON, once, on the next
		// member. See [limitedBeforeWork].
		Limited: in.Limited,
		// AND EVERY NOTE THE TURN HAS READ, off the record every read is
		// written on: the briefs', the run's own and earlier reviews'.
		Steered: steered,
		// AND EVERY NOTE ITS BRIDGE SERVED A HARNESS, read since or waiting
		// still: a continued session may show one the record says it had not
		// read ([servedNotes]). Final for the segment: no poll serves a run
		// once its claim has moved it on.
		Served: servedNotes(in.Run),
	}
}

// resumeLeads is the turn's leads read beside run's row ([sandbox.TurnLeads]),
// opened in order ([runner.ResumeLead]): those the job's brief told marked, as
// the job's record says by their numbers ([sandbox.LaunchRecord.ToldLeads]),
// and a held lead's result opened from the seal its row put on it
// ([sandbox.CallSeal.OpenKept]). One that does not open
// here is kept as a lead that cannot be read, by its kind, job and round, and
// why: NEVER DROPPED, so a brief that tells it again says a message is missing
// rather than leave the run to think none was. One under a key this node lacks,
// or of a kind this build does not know, is this node's fact and logged at
// warning; one that does not open under a key it holds is the record's, and
// logged at error. A held lead whose result does not open is told as a call made
// whose result cannot be read here.
func resumeLeads(run sandbox.PendingRun, read sandbox.TurnLeads, seal *sandbox.CallSeal,
	leads *sandbox.LeadSeal) []runner.ResumeLead {

	if len(read.Kept) == 0 {
		return nil
	}
	told := map[int]bool{}
	for _, mark := range run.Launch.ToldLeads() {
		told[mark] = true
	}
	out := make([]runner.ResumeLead, 0, len(read.Kept))
	for _, kept := range read.Kept {
		lead, err := openLead(run.TurnID, kept, leads)
		if err != nil {
			lead = sandbox.Lead{Kind: kept.Kind, Job: kept.Job, Seq: kept.Seq, Round: kept.Round, Unread: err.Error()}
			if errors.Is(err, sandbox.ErrLeadUnopened) {
				log.Error("sandbox_lead_unopened", "turn_id", run.TurnID, "launch_id", kept.Job,
					"kind", string(kept.Kind), "error", err.Error())
			} else {
				log.Warn("sandbox_lead_unread", "turn_id", run.TurnID, "launch_id", kept.Job,
					"kind", string(kept.Kind), "error", err.Error())
			}
		}
		resumed := runner.ResumeLead{Lead: lead, Told: told[kept.Appended]}
		if answer := lead.Answer; answer != nil && answer.Held != nil && answer.Held.Result != nil {
			result, err := seal.OpenKept(run.TurnID, *answer.Held.Result)
			if err != nil {
				log.Error("held_call_result_unopened", "turn_id", run.TurnID, "held_call", answer.Held.HeldID,
					"tool", answer.Held.Tool, "error", err.Error())
			} else {
				resumed.Result = &result
			}
		}
		out = append(out, resumed)
	}
	return out
}

// unreadLeads is the leads the brief of run's job told, by their numbers
// ([sandbox.LaunchRecord.ToldLeads]), where the resume could not read the
// run's leads at all ([sandbox.TurnLeads.Unread]): none where it read them,
// whatever they held, since those it told are among them, marked.
//
// THE CHAIN OUTLIVES A READ THAT FAILED. A continuation of a session that may
// lack its brief tells those leads again and hands them on for the next job to
// mark, so a continuation of THAT session tells them in turn. Read, they ride
// the leads ([runner.ResumeLead.Told]); unread, the relaunch says them as not
// kept and hands their numbers on ([runner.Resume.LeadsUnread]), so the next
// read that answers tells them rather than leave a session told nothing.
func unreadLeads(run sandbox.PendingRun, read sandbox.TurnLeads) []int {
	if !read.Unread {
		return nil
	}
	return run.Launch.ToldLeads()
}

// openLead is kept opened under leads ([sandbox.LeadSeal.Open]), refused where
// this node holds no seal to open one with.
func openLead(turnID string, kept sandbox.KeptLead, leads *sandbox.LeadSeal) (sandbox.Lead, error) {
	if leads == nil {
		return sandbox.Lead{}, fmt.Errorf("%w: this node holds no seal to open a lead with",
			sandbox.ErrLeadKeyUnknown)
	}
	return leads.Open(turnID, kept)
}

// frozenBase is the session run's conversation's last turn left, as the turn's
// row froze it ([sandbox.PendingRun.Base]), in the runner's terms: nil where the
// turn continues none.
func frozenBase(run sandbox.PendingRun) *runner.BaseBasis {
	if run.Base == nil || run.Base.Session == nil {
		return nil
	}
	return baseBasis(*run.Base.Session, 0).Base
}

// runnerAsked is the coordinator's account of an answered question in the
// runner's terms, nil for a resume no answer drove: a held call's arguments
// opened from their seal where no attempt has marked it yet, and its mark and
// result read and written through the claim ([heldCommit]).
func runnerAsked(asked *sandbox.AskedRun, seal *sandbox.CallSeal) *runner.Asked {
	if asked == nil {
		return nil
	}
	out := &runner.Asked{
		Question: asked.Question, Answer: asked.Answer, Chosen: asked.Chosen, By: asked.By,
		ByKind: asked.ByKind, Branch: asked.Branch, SessionID: asked.SessionID, BoxKept: asked.BoxKept,
		Label: asked.Label, Withdrawn: asked.Withdrawn, Waited: asked.Waited, Called: asked.Called,
		CallsReturned: asked.CallsReturned, Prompt: asked.Prompt, Stands: asked.Stands,
	}
	if m := asked.Meet; m != nil {
		// UNOPENED UNTIL THE RESUME OPENS IT with the run steers
		// ([runSteers.openHeard]), which this mapping does not hold.
		out.Meet = &runner.MeetHeard{Meet: m.Meet, Mail: m.Mail, Unread: m.Unread, Unopened: m.Heard != nil}
	}
	if refused := asked.Refused; refused != nil {
		// A REFUSAL, NEVER AN EMPTY ANSWER: the run is told the reply did
		// not reach it, with its figures, in the engine's words (ADR-0114).
		out.Refused = &runner.RefusedReply{Messages: refused.Messages(), Bytes: refused.Bytes,
			MaxBytes: refused.MaxBytes}
	}
	if held := asked.Held; held != nil {
		call := held.Call
		out.Held = &runner.HeldCall{Tool: call.Tool, Server: call.Server, Digest: call.Digest,
			Choice: held.Choice, Approver: held.By, HeldID: call.ID, Fixed: call.Fixed, Binding: call.Binding,
			Commit: heldCommit{held: held, seal: seal}}
		// A CALL AN EARLIER ATTEMPT MARKED KEEPS ITS ARGUMENTS SEALED: it is
		// answered from its mark and never made again
		// ([runner.HeldCommit.Marked]), so nothing would run them, and a seal
		// this node cannot open is no reason to say anything about a call it
		// will not make.
		// A FIXED CALL'S DENIAL IS RECORDED by its tool too, from the same
		// arguments, so they are opened for a deny as well.
		if (sandbox.HeldMakes(held.Choice) || call.Fixed) && !call.Calling() {
			args, err := seal.OpenRawArguments(held.TurnID, call)
			if err != nil {
				// NEVER MADE WITH ARGUMENTS NOBODY APPROVED: a seal this
				// node cannot open leaves the call unmade, and the run is
				// told so.
				log.Error("held_call_arguments_unopened", "turn_id", held.TurnID,
					"held_call", call.ID, "tool", call.Tool, "error", err.Error())
				out.Held.Unopened = "its arguments could not be opened on the node carrying the " +
					"run on, so the engine could not make the call as it was approved; call it " +
					"again to ask afresh"
			}
			out.Held.Args = args
		}
	}
	return out
}

// heldCommit is [runner.HeldCommit] over the claim's read of the held call and
// its writes ([sandbox.HeldResume]), and the fleet keyring's seal, which the
// result is sealed under on the row and opened from for a later attempt.
type heldCommit struct {
	held *sandbox.HeldResume
	seal *sandbox.CallSeal
}

// Marked answers a held call an earlier attempt at the same answer marked, off
// the row as the claim read it ([sandbox.HeldResume.Call]); see
// [runner.HeldCommit].
func (h heldCommit) Marked(ctx context.Context) (runner.HeldPrior, bool) {
	if !h.held.Call.Calling() {
		return runner.HeldPrior{}, false
	}
	return h.prior(ctx, h.held.Call), true
}

// Begin marks the held call; see [runner.HeldCommit].
func (h heldCommit) Begin(ctx context.Context) (runner.HeldPrior, error) {
	call, first, err := h.held.Mark(ctx)
	switch {
	case err != nil:
		return runner.HeldPrior{}, err
	case first:
		return runner.HeldPrior{First: true}, nil
	}
	return h.prior(ctx, call), nil
}

// prior is how call stood, some earlier attempt having marked it: what it
// returned, opened from its seal, where that attempt recorded it, and that
// result as the row sealed it, which the answer's lead keeps whether or not it
// opens here ([runner.HeldPrior.Kept]).
func (h heldCommit) prior(ctx context.Context, call sandbox.HeldCall) runner.HeldPrior {
	if !call.Made() {
		return runner.HeldPrior{}
	}
	kept := call.Kept()
	result, err := h.seal.OpenResult(h.held.TurnID, call)
	if err != nil {
		// RECORDED, AND UNREADABLE HERE: the call was made, and what it
		// returned cannot be handed over. The run is told it was made, and
		// whether the tool reported a failure — off the call's entry the
		// result was recorded with, which is what the round's log lists of it
		// — never as a call whose result is unknown, which it is not: a later
		// attempt at the answer tells the call by this lead alone, the list of
		// the round's calls leaving it out (runner.HeldPrior.Unread). Never
		// made again.
		log.ErrorContext(ctx, "held_call_result_unopened", "turn_id", h.held.TurnID,
			"held_call", call.ID, "tool", call.Tool, "error", err.Error())
		return runner.HeldPrior{Made: true, Unread: true,
			Result: sandbox.HeldResult{Failed: call.Call != nil && call.Call.Failed}, Kept: kept}
	}
	return runner.HeldPrior{Made: true, Result: result, Kept: kept}
}

// Record seals and records what the held call returned, and the call itself as
// a call of its run's round, as the surface that made it answered it (its
// arguments and their digest withheld, as the held call's were), answering the
// result as it sealed it, which the answer's lead keeps whether or not the
// row's write lands; see [runner.HeldCommit].
func (h heldCommit) Record(ctx context.Context, result sandbox.HeldResult,
	answered toolloop.ToolResult) (sandbox.HeldKept, error) {

	sealed, err := h.seal.SealResult(h.held.TurnID, h.held.Call, result)
	if err != nil {
		return sandbox.HeldKept{}, err
	}
	return sandbox.KeptAs(h.held.Call, sealed), h.held.Record(ctx, sandbox.HeldMade{Result: sealed,
		Call: sandbox.BridgeCall{
			Name: h.held.Call.Tool, Failed: answered.Failed,
			Origin: answered.Origin, Server: answered.Server, Source: answered.Source,
			Refusal: string(answered.Refusal()),
		}})
}

// runnerLost is the coordinator's account of a lost job in the runner's terms,
// nil for a resume no loss drove.
func runnerLost(lost *sandbox.LostRun) *runner.Lost {
	if lost == nil {
		return nil
	}
	return &runner.Lost{Why: lost.Why, BoxKept: lost.BoxKept, Losses: lost.Losses, Limit: lost.Limit}
}

// noteRunEnded sits out the entry a collected run launched on, where the run
// ended on its vendor's report of a spent plan or a rate limit
// ([harness.Provider.RunEnded]), on this node in the epoch the resumed turn's
// launches pick their member from. HERE, BECAUSE NOTHING ELSE SEES IT: a box's
// run never passes the entry's runs on this host, the one path that benched an
// entry, so a send-back would relaunch into the plan just spent.
//
// THE ENDING IS THE SIGN-IN'S THE RUN LAUNCHED WITH, never the entry's current
// one: recorded on the entry, a refusal on a revoked token became the NEW
// sign-in's failure (a false `llm_sign_in_refused`). Such an ending records
// nothing ([Engine.signInReplaced] carries the run on).
func (e *Engine) noteRunEnded(ctx context.Context, c *Company, run sandbox.PendingRun, ended sandbox.RunEnding) bool {
	if c == nil || c.Models == nil || run.Launch.ProviderKey == "" ||
		(ended.Text == "" && ended.Error == "" && ended.Event == "" && ended.Limits == "") {
		return false
	}
	provider, ok := c.Models.Provider(run.Launch.ProviderKey)
	if !ok {
		return false
	}
	agent, isHarness := provider.(*harness.Provider)
	if !isHarness {
		return false
	}
	if run.Launch.SignInID == sandbox.NoSignIn {
		// NO SIGN-IN OF THE ENTRY'S RAN IT, so its refusal says nothing of one.
		return false
	}
	if launched := run.Launch.SignInID; launched != "" && launched != string(agent.SignInID()) {
		log.InfoContext(ctx, "executor_run_ended_on_a_replaced_sign_in",
			"turn_id", run.TurnID, "seat", run.AgentHandle,
			"provider_key", run.Launch.ProviderKey,
			"detail", "the run ran on a sign-in its entry no longer uses; how it ended is "+
				"recorded on none the entry signs in with now")
		return false
	}
	if !agent.RunEnded(ctx, harness.RunEnd{Error: ended.Error, Failed: !ended.Success, Event: ended.Event,
		Limits: ended.Limits, NoLimit: ended.NoLimitExit, At: ended.At}) {
		return false
	}
	log.InfoContext(ctx, "executor_run_spent_its_entry",
		"turn_id", run.TurnID, "seat", run.AgentHandle,
		"provider_key", run.Launch.ProviderKey,
		"detail", "the run ended on its vendor's limit report; the entry sits out on "+
			"this node, so the turn's next launch takes the next member that can run")
	return true
}

// limitedBeforeWork decides whether a collected run is carried on because it
// met its model's limit before any work: its ending sat its entry out (spent),
// it made no tool call and wrote no output, and it is not itself such a
// relaunch (once per round). The relaunch takes the next member not sitting
// out; every member sitting out parks the seat.
func limitedBeforeWork(ctx context.Context, in resumeInput, spent bool) *runner.Limited {
	run := in.Run
	if !spent || in.Asked != nil || in.Lost != nil || in.Rotated != nil || in.Refused != nil ||
		run.Launch.FollowUp == sandbox.FollowUpLimitedBeforeWork ||
		len(in.Bridged.Calls) > 0 || in.Ended.Wrote {
		return nil
	}
	log.InfoContext(ctx, "run_relaunched_after_limit", "turn_id", run.TurnID, "seat", run.AgentHandle,
		"provider_key", run.Launch.ProviderKey, "launch_id", run.LaunchID,
		"detail", "the run met its model's limit before any work; the round is carried on once, "+
			"fresh, on the next member that is not sitting out")
	return &runner.Limited{BoxKept: run.SandboxID != ""}
}

// recordResume owes a finished resumed turn's end on its run's record, for the
// executor log once the captures settle ([Engine.oweExecutorEnd]), under the
// conversation the answer was matched on, never the partition beside it. How it
// ended ([endingOf]; not the reviewer's last word, which reads `done` after the
// loop overrode it) is what the conversation's next turn is told. A turn that
// suspended again owes nothing.
//
// A REPLY THE RECORD DOES NOT SHOW IS NOT KNOWN TO BE MISSING where a call has
// an unknown outcome ([sandbox.BridgeLog.InFlight], [ledger.Call.Unfinished],
// [ledger.Elided.Unfinished]): it may be the reply, so the end says delivery is
// unknown, never that the turn did not reply.
func (e *Engine) recordResume(ctx context.Context, in resumeInput, res turn.Result, reply turn.Reply) {
	if !res.Suspended {
		e.oweExecutorEnd(ctx, in.Run, resumedEnding(in, res, reply),
			sandbox.EndFacts{Answered: e.runSteers.answeredWakes(in.Run, res.Answered)})
	}
}

// resumedEnding is how a finished resumed turn ended ([endingOf]), its delivery
// read as unknown where the record shows no reply beside a call whose outcome
// nobody knows ([unfinishedIn]).
func resumedEnding(in resumeInput, res turn.Result, reply turn.Reply) executorkeep.Ending {
	ending := endingOf(res, reply)
	if !ending.Delivered && unfinishedIn(in) {
		ending.DeliveryUnknown = true
	}
	return ending
}

// unfinishedIn reports whether a call of in's turn has an outcome nobody knows:
// one the log it resumes from held in flight as it was read, or one a closed
// round's record lists so ([ledger.Call.Unfinished]) or counts so in the tally
// of the calls it does not list ([ledger.Elided.Unfinished]) — where a park
// past its share folded the round's calls (internal/agent/execstate).
func unfinishedIn(in resumeInput) bool {
	if len(in.Bridged.InFlight) > 0 {
		return true
	}
	return slices.ContainsFunc(in.State.Iterations, func(it ledger.Iteration) bool {
		return slices.ContainsFunc(it.Calls, func(c ledger.Call) bool { return c.Unfinished }) ||
			slices.ContainsFunc(it.Elided, func(e ledger.Elided) bool { return e.Unfinished > 0 })
	})
}

// resumeTask is the brief the resumed turn re-enters with.
//
// Taken from the STATE rather than rebuilt from the trigger: the trigger may
// no longer be readable days later, and the task the turn was working on is a
// fact the suspension already captured, as the model read it, with somebody
// else's words in it fenced. EVERY PARKED RUN'S STATE CARRIES IT
// (runner.Runner.recordAgentSuspension), so the row's description is never
// read in its place: that is the turn's ask in a person's words, with no
// fence ([sandbox.PendingRun.TaskDescription]), and a model handed it as its
// brief would read somebody else's words bare.
func resumeTask(in resumeInput) string {
	return in.State.Task
}

// resumeInputFor renders a parked run coming back as the loop's own
// [turn.Input].
//
// A NAMED MAPPING, as [turnInputFor] is on the dispatch path: every field is one
// the resumed loop cannot derive and each degrades SILENTLY without. No History
// re-fires the deliveries of rounds closed before the box; no Reply skips every
// delivery gate; no Round hands the turn a fresh `max_iterations` and
// re-numbers rounds already published. Three come off the parked row, so
// nothing else can notice one missing.
func resumeInputFor(in resumeInput, reply turn.Reply) turn.Input {
	return turn.Input{
		RunID:   in.Run.TurnID,
		Depth:   in.Run.DelegationDepth,
		Reply:   reply,
		History: in.State.Iterations,
		Resume:  true,
		Round:   in.State.Round,
	}
}

// resumeReply is the delivery obligation a parked run comes back with.
//
// OFF THE ROW, and it cannot come from anywhere else. The resumed turn never
// sees the trigger that raised the obligation, and the event that carries the
// completion here is the run FINISHING rather than the ask, so [ReplyFor] over
// it would answer "nobody is waiting" for every turn somebody is waiting on.
// A value this build does not recognise is refused rather than defaulted, as a
// ROUTING failure a peer can get past ([sandbox.ErrResumeElsewhere]); an absent
// one, which no build writes, as one no peer gets past
// ([sandbox.ErrResumeUnavailable]). The package doc's "A resume another node or
// build can make" says why.
func resumeReply(run sandbox.PendingRun) (turn.Reply, error) {
	reply := turn.ParseReply(run.Reply).WithAlso(run.ReplyAlso)
	if !reply.Valid() {
		routed := sandbox.ErrResumeElsewhere
		if run.Reply == "" {
			routed = sandbox.ErrResumeUnavailable
		}
		return turn.Reply{}, fmt.Errorf(
			"%w: run %s carries reply %q with further answers %s, which is not one of %q, %q or %q",
			routed, run.TurnID, run.Reply, words.And(run.ReplyAlso),
			turn.ReplyNone, turn.ReplyTool, turn.ReplyMeet)
	}
	return reply, nil
}

// persistSuspension writes a turn's parked state to its row, which OPENS the run to the
// completion poll ([sandbox.StatusLaunching] is polled by nobody), and reports whether the
// turn is coming back. EVERY FAILURE FAILS THE RUN: a stateless row cannot be resumed.
//
// resumable is false where the run is settled, and owed is a park the store has yet to
// answer ([sandbox.ParkOwed]), of a turn that comes back. An error is a person's stop, which
// closed the turn; [errTurnTooLong], which gives its messages up; or [seatpkg.ErrSeatMoved],
// for the seat's next holder ([seatLeft]). What the turn did and was asked rides along
// ([execstate.State]).
//
// settle settles the turn's messages once an owed park is answered, for what ended the turn,
// nil where it comes back, until it answers nil itself. Nil where no message waits on it.
func (e *Engine) persistSuspension(ctx context.Context, r *runner.Runner, turnID string,
	tel turnTelemetry, charge segmentCharge, settle func(ctx context.Context, ended error) error,
) (resumable, owed bool, _ error) {
	rt := e.sandbox.Load()
	if rt == nil {
		// No store and no coordinator: nothing recorded the run, nothing
		// polls it, and nothing will ever resume this turn.
		return false, false, nil
	}
	suspension, ok := r.Suspended()
	if !ok {
		_, err := e.failSuspension(ctx, rt, turnID, tel, charge, parkedJob{}, "sandbox_suspension_missing",
			"the turn suspended but recorded no conversation", nil)
		return false, false, err
	}
	job := parkedJob{launch: suspension.LaunchID, fence: suspension.Fence}
	suspension.State.Written, suspension.State.WrittenMany = tel.written.Items()
	for _, c := range tel.written.Changes() {
		suspension.State.Committed = append(suspension.State.Committed, string(c))
	}
	suspension.State.Uncharged = charge.carry
	suspension.State.SoFar = charge.soFar
	// Where an interaction has the words already they are not kept again.
	suspension.State.Ask = tel.unspokenAsk()
	suspension.State.AskProvenance = tel.unspokenAskLabel()
	suspension.State.Interactions = tel.interactions
	suspension.State.Asked = tel.asked
	suspension.State.Deadline = tel.deadline
	// HELD TO ITS SHARE OF THE RUN'S ROW ([sandbox.ExecuteStateBytes]): the
	// closed rounds condensed where the state is past it — down to one count
	// of calls per tool for the lot — and a state still past it refused by
	// name rather than by the store, which would refuse this write and every
	// write of the row after it: only the turn's own context is ever past it.
	blob, condensed, err := execstate.EncodeWithin(suspension.State, sandbox.ExecuteStateBytes)
	switch {
	case errors.Is(err, execstate.ErrTooLarge):
		ours, left := e.failSuspension(ctx, rt, turnID, tel, charge, job, "sandbox_suspension_too_large",
			"the parked turn state is past its share of the run's row: the turn's own context (its ask, its "+
				"trigger's words, its turn-start context and how its conversation's earlier turns ended) is "+
				"past it with every closed round folded into one count of calls per tool, which is the least "+
				"a park keeps of them", err)
		if !ours {
			return false, false, left
		}
		// NOT WORKED: its run ends unheard, and every redelivery would end here again. So
		// whoever wrote is told, once, and the turn ends as refused for good.
		e.tellTurnsConversation(ctx, turnID, tel.workKey, tel.workSince, tel.convKey, tooLongNotice)
		return false, false, fmt.Errorf("engine: %w: %w", errTurnTooLong, turn.ErrPermanent)
	case err != nil:
		_, err = e.failSuspension(ctx, rt, turnID, tel, charge, job, "sandbox_suspension_unserializable",
			"the parked turn state could not be serialized", err)
		return false, false, err
	case condensed.Any():
		log.InfoContext(ctx, "sandbox_suspension_condensed", "turn_id", turnID, "seat", tel.handle,
			"payloads_left_out", condensed.LeftOut, "texts_cut", condensed.Texts,
			"intents_cut", condensed.Intents, "tallies_folded", condensed.Identities,
			"rounds_calls_folded", condensed.Calls, "reviews_cut", condensed.Reviews,
			"rounds_dropped", condensed.Rounds, "bytes", len(blob),
			"detail", "the parked turn's closed rounds were condensed to fit its share of the run's "+
				"row; every call keeps its tool, its identity or its tool's count, and its outcome, and a "+
				"dropped round its calls by tool")
	}
	// THE RUN ONCE, the turn's messages until they are settled.
	told, ended := false, error(nil)
	late := func(trying context.Context, end sandbox.ParkEnd, cause error) error {
		if !told {
			told = true
			// WHAT THE FRAME OWES IN ITS TURN'S PLACE is not the try's to cut short.
			whole := context.WithoutCancel(trying)
			_, ended = e.parked(whole, rt, turnID, job, tel, charge, end, cause)
			if stop, stopped := stopOf(ended); stopped {
				// THE FRAME IS GONE, whose dispatcher would have said who stopped it.
				e.observe(whole, tel.stamp(turnStoppedEvent(tel.handle, tel.role, tel.agentID,
					turnID, tel.workKey, tel.emailsHeld(), stop, tel.trace)))
			}
		}
		if settle == nil {
			return nil
		}
		if unsettled := settle(trying, ended); unsettled != nil {
			return unsettled
		}
		e.handBackParked(rt, tel.handle, turnID)
		return nil
	}
	// The iteration rides BESIDE the blob: the coordinator files each
	// launch's own record under it and never decodes the state.
	end, cause := rt.coordinator.Park(ctx, sandbox.Park{
		Turn: turnID, Handle: tel.handle,
		Suspension: sandbox.Suspension{
			Launch: suspension.LaunchID, Fence: suspension.Fence,
			State: blob, Iteration: suspension.State.Round, At: charge.ended, Dated: charge.dated,
		},
		Late: late,
	})
	resumable, parkErr := e.parked(ctx, rt, turnID, job, tel, charge, end, cause)
	return resumable, end == sandbox.ParkOwed, parkErr
}

// parked settles what a turn's park came to ([sandbox.Coordinator.Park]), in the
// parking frame or, for one the store answered later, after it. Its answer is
// [Engine.persistSuspension]'s. A PARK STILL OWED is a turn coming back: its
// executor works, and this node writes the park until the store takes it. job is
// the one the park names.
func (e *Engine) parked(ctx context.Context, rt *sandboxRuntime, turnID string, job parkedJob, tel turnTelemetry,
	charge segmentCharge, end sandbox.ParkEnd, cause error,
) (bool, error) {
	switch end {
	case sandbox.ParkOwed:
		return true, nil
	case sandbox.ParkLeft:
		// THE SEAT MOVED UNDER THE SEGMENT: its holder found the run launching
		// and ends it, or has, so nothing is settled here.
		log.InfoContext(ctx, "sandbox_park_left_to_holder", "turn_id", turnID, "seat", tel.handle,
			"detail", "the seat, or the turn's run, is another launch's by now, so the parked turn's "+
				"run is its holder's to end")
		if cause == nil {
			return false, nil
		}
		// A COORDINATOR THAT STOPPED ON AN UNANSWERED WRITE leaves it to the next
		// holder as well, which finds the run parked or launching.
		if stop := e.closedByStop(ctx, rt, turnID, tel, charge); stop != nil {
			return false, stop
		}
		return false, seatLeft(cause)
	case sandbox.ParkRefused:
		_, err := e.failSuspension(ctx, rt, turnID, tel, charge, job, "sandbox_suspension_unwritable",
			"the parked turn state could not be written", cause)
		return false, err
	case sandbox.ParkDeclined:
		// THE RUN WAS ENDED UNDER ITS LAUNCH, by a person's stop, by the seat's next
		// holder, whose recovery ends every run still launching, or by this node.
		_, err := e.failSuspension(ctx, rt, turnID, tel, charge, job, "sandbox_suspension_not_launching",
			"the run was no longer launching when its conversation was written", nil)
		return false, err
	}
	// RUNNING NOW, and counted from now where its turn caps it, not from the
	// waiter's next pass ([sandbox.Waiter.Watch]).
	if w := e.sandboxWaiter.Load(); w != nil {
		w.Watch(ctx, turnID)
	}
	return true, nil
}

// closedByStop closes a turn whose run a person stopped before it could park, and answers
// that stop, nil where none explains it ([Engine.stoppedAtPark]). THE TURN IS STOPPED, not
// a suspension that failed: the stop has already reclaimed the box and announced the run,
// so the turn is closed here, for whichever frame was parking it, from what this segment's
// charge left unpaid ([Engine.closeStoppedAtPark]).
func (e *Engine) closedByStop(ctx context.Context, rt *sandboxRuntime, turnID string, tel turnTelemetry,
	charge segmentCharge) error {
	stop := e.stoppedAtPark(ctx, rt, turnID, tel.handle)
	if stop == nil {
		return nil
	}
	log.InfoContext(ctx, "sandbox_park_stopped", "turn_id", turnID, "seat", tel.handle,
		"detail", "a person stopped the seat's running work between the run's launch "+
			"and its park; the run is ended and its turn closed as stopped")
	e.closeStoppedAtPark(ctx, tel, charge, stop)
	return stop
}

// stoppedAtPark is the stop a person's pause made of a launch whose park was
// refused, or nil where no stop explains it.
//
// FROM THE STOP'S OWN DECISION, NEVER FROM THE PAUSE. A stop finishes in the
// time a box takes to die, which is often less than a turn takes to unwind to
// its park, and deletes the row as it goes; and the person can resume the seat
// before the park comes. Read off the pause then, the refused park was taken
// for a suspension with nowhere to go, nothing closed the turn, and its park
// was its last record — parked for good while its run read stopped. So the
// coordinator keeps the decision for this frame ([sandbox.Coordinator.LaunchStopped]),
// and the row still says so where the stop's ending is on it — a stop another
// node decided — naming who made it ([sandbox.PendingRun.Stop]).
func (e *Engine) stoppedAtPark(ctx context.Context, rt *sandboxRuntime, turnID, handle string) error {
	if stop, ok := rt.coordinator.LaunchStopped(turnID); ok {
		return &stopError{pause: pauseOfStop(stop), handle: handle}
	}
	if run, found, err := rt.pending.Get(ctx, turnID); err == nil && found &&
		run.Ending != nil && run.Stop != nil {
		return &stopError{pause: pauseOfStop(*run.Stop), handle: handle}
	}
	return nil
}

// errTurnTooLong is a turn whose own context is past what a run's record keeps of a
// parked turn ([sandbox.ExecuteStateBytes]), its run ended before it could be resumed.
var errTurnTooLong = errors.New("what the turn was asked is too long to keep while its run works")

// seatLeft is a refused park whose run is the seat's next holder's to end, or was ended by
// it, since this node no longer has the seat: nothing is said of the turn's messages here
// and none is given up, and they go back for that holder ([Dispatcher.Dispatch]). A stop
// decided on another node whose row is gone can't be told from that holder's own ending:
// its messages may be worked once more after the pause, which somebody sees and can stop
// again, where nobody sees a message that was lost.
func seatLeft(cause error) error {
	return fmt.Errorf("engine: the turn's run could not be parked: %w: %w", seatpkg.ErrSeatMoved, cause)
}

// parkedJob is the job a turn parks on, and the seat's lease it was launched under. The
// zero value is a turn that recorded no conversation, and so names neither.
type parkedJob struct {
	launch string
	fence  sandbox.Fence
}

// failSuspension settles a run whose suspension has nowhere to go, and says why, in
// the one voice all the failure paths share. SETTLED, NOT MARKED: the job executes in
// its box, and no recovery pass or poll reads a record that is not active, so one
// merely marked failed left the box running with nothing to reclaim it. The
// coordinator settles job, and only while it is still launching and this node has the
// seat it was launched under ([sandbox.Coordinator.FailRun]). ours is whether the turn
// was still this frame's to end, false where somebody else ended the run or launched the
// turn again; an error is a person's stop, or [seatLeft]'s, which is no failure.
func (e *Engine) failSuspension(ctx context.Context, rt *sandboxRuntime, turnID string, tel turnTelemetry,
	charge segmentCharge, job parkedJob, event, detail string, cause error) (ours bool, err error) {
	if stop := e.closedByStop(ctx, rt, turnID, tel, charge); stop != nil {
		return false, stop
	}
	ours, err = rt.coordinator.FailRun(ctx, tel.handle, turnID, job.launch, job.fence,
		charge.dated, types.ExecutorFailureSuspensionUnrecorded, detail)
	// ASKED AGAIN: a stop decided since is the run's ending, which the coordinator
	// answers as it does its own, and it left the turn to this frame.
	if stop := e.closedByStop(ctx, rt, turnID, tel, charge); stop != nil {
		return false, stop
	}
	if err != nil {
		log.InfoContext(ctx, "sandbox_park_left_to_holder", "turn_id", turnID, "seat", tel.handle,
			"refused", event, "detail", detail+"; the seat is no longer this node's, so the run and the "+
				"turn's messages are its next holder's")
		return false, seatLeft(err)
	}
	args := []any{"turn_id", turnID,
		"detail", detail + "; a run still launching cannot be resumed, so its box is reclaimed and the run ended"}
	if cause != nil {
		args = append(args, "error", cause)
	}
	log.ErrorContext(ctx, event, args...)
	return ours, nil
}

// launchHold is one executor launch's hand-off of its turn's code holds to the
// run row it opens ([agentLauncher]).
//
// THE SET IS SEALED FROM ITS READ TO THE ROW: the launch reads the set
// ([turnctx.Holds.Seal]) and hands it to the row it opens
// ([sandbox.LaunchRequest.CodeHolds]); a hold another call takes in between
// waits, and the row's writer attaches once the row exists
// ([sandbox.LaunchRequest.Opened], before any box), after which every hold is
// on the row before its request. A RELAUNCH reads the set unsealed (its reset
// unions it with the row's). A launch failing before the row existed unseals
// the set; one failing after detaches the writer, the row is abandoned and the
// turn holds in memory.
type launchHold struct {
	set     *turnctx.Holds
	pending sandbox.PendingStore
	turnID  string
	// ids is the set as the launch read it, which the row is opened with.
	ids []string
	// rowOpened reports the row's writer attached. Set by the launch's
	// Opened, which the coordinator calls inline on the launching
	// goroutine, before the launch returns.
	rowOpened bool
}

// launchHolds seals set for a launch of turnID's run on pending.
func launchHolds(set *turnctx.Holds, pending sandbox.PendingStore, turnID string) *launchHold {
	return &launchHold{set: set, pending: pending, turnID: turnID, ids: set.Seal()}
}

// opened attaches the row's writer, ending the seal: the launch's
// [sandbox.LaunchRequest.Opened].
func (h *launchHold) opened(string) {
	h.set.Attach(holdWriter(h.pending, h.turnID))
	h.rowOpened = true
}

// settle ends the seal of a launch that failed: unsealed where no row
// existed, detached where one was opened and is being abandoned. A launch that
// succeeded leaves the writer attached.
func (h *launchHold) settle(err error) {
	switch {
	case err == nil:
	case h.rowOpened:
		h.set.Detach()
	default:
		h.set.Unseal()
	}
}

// launchFence is the seat lease this node writes on a seat's behalf under: the
// run's row is stamped with it and every later write carries it
// ([sandbox.CoordinatorOptions.Lease]). The seat's next holder fences the row to
// its newer lease, and this node's writes are then refused. The owner is
// [seat.Host.Owner], which the acquisition recovers its runs under.
//
// THREE ANSWERS: the lease, held; the zero fence, held (an unfenced write), on a
// node with no seat host; and NOT HELD where the host does not hold the seat,
// for which every write is refused ([sandbox.ErrSeatNotHeld]). Not-held must not
// be the zero fence, which constrains nothing: a node that noticed it lost the
// seat would take a person's answer past its successor's fence. A node that has
// NOT noticed answers its old lease, which the successor's fence outranks.
func (e *Engine) launchFence(handle string) (sandbox.Fence, bool) {
	if e.node == nil {
		return sandbox.Fence{}, true
	}
	host := e.node.Host()
	epoch, held := host.EpochFor(handle)
	if !held {
		return sandbox.Fence{}, false
	}
	return sandbox.Fence{Owner: host.Owner(), Epoch: epoch}, true
}

// seatEpochOf is the epoch of the seat lease this node holds handle under, or
// zero where it holds none or runs no seat host: the epoch a turn segment
// stamps on its steps ([types.AgentTurnStarted.SeatEpoch]). Zero claims no
// tenure, and the live projection lets a step with none through.
func (e *Engine) seatEpochOf(handle string) int64 {
	if e.node == nil {
		return 0
	}
	epoch, held := e.node.Host().EpochFor(handle)
	if !held {
		return 0
	}
	return epoch
}

// sandboxTurnRef is what a detached run's durable row records about the turn
// that launched it: the resume, days later in another process, can recover none
// of it, and copies drift (one put the partition in both conversation fields,
// which compiles because both are strings).
//
// EVERY FACT OFF THE TURN'S OWN EPOCH, never the engine's current company: a
// company renamed by an apply mid-turn derives a DIFFERENT agent id for the same
// seat, splitting it in two on every surface grouping by id. The TRACE comes
// from the ACTIVE span so the box's spans nest under the call that started
// them; an empty trace id gets no telemetry token (RunEnv refuses to scope one).
func sandboxTurnRef(ctx context.Context, t *turnctx.Turn, role string) sandbox.TurnRef {
	runTrace := tracing.TraceOf(ctx)
	return sandbox.TurnRef{
		// The id is derived from the turn's PINNED organization, like every
		// other fact about the seat here. The engine's current company is
		// the next epoch once an apply lands mid-turn, and a renamed
		// company derives a different id for the same seat.
		TurnID: t.RunID, WorkKey: t.WorkKey, WorkSince: t.WorkSince, WakeIDs: t.WakeIDs,
		AgentID: t.AgentID(), AgentHandle: t.Handle(), Role: role,
		Depth: t.Depth, Chain: t.Chain,
		TraceID: runTrace.TraceID, SpanID: runTrace.SpanID,
		// BOTH CONVERSATION VALUES, field for field with [turnctx.Turn] so
		// a swapped pair reads as one. The row has carried a conversation
		// since it was written and nothing set it: with it empty a resumed
		// turn had no way to say where its answer belonged, and its rows on
		// the executor log named no conversation, so the conversation's next
		// turn neither continued its session nor was told how it ended.
		//
		// The conversation is where the resume reports and what admits a
		// person's answer; the partition states the batch this run was
		// launched from, which tells two runs parked on one direct message
		// apart ([sandbox.ConversationRef.Best]).
		PartitionKey:    t.PartitionKey,
		ConversationKey: t.ConversationKey,
		// The delivery obligation, so the resumed turn knows whether
		// anybody is waiting: it sees neither its trigger nor this frame,
		// and the row is the only place this can reach it from.
		Reply: t.Reply, ReplyAlso: t.ReplyAlso,
		// AND THE ITEM, for the same reason: the resumed turn is charged
		// to what this one was on, and has no trigger to resolve it from.
		WorkItem: t.WorkItem, Answered: slices.Clone(t.Answered),
		// AND WHO ASKED, which the park resolves a question addressed to
		// "the requester" against — see [sandbox.PendingRun.Requester].
		Requester: t.Requester, WorkingFor: t.WorkingFor,
		// OR THE CREDENTIAL that did, which a resumed segment's every call
		// is still bounded by — see [sandbox.PendingRun.RequesterLogin].
		RequesterLogin: t.RequesterLogin,
		RequesterApps:  slices.Clone(t.RequesterApps),
		// AND THE KIND OF CEILING it acts under, which tells a stranger's run
		// from the seat's own — see [sandbox.PendingRun.CeilingKind].
		CeilingKind: builtin.TurnCeilingKind(t, t.Handle()),
		// AND WHEN THE TURN'S CAP ENDS, for the poll to end a run that
		// outlasts it — see [sandbox.PendingRun.Deadline].
		Deadline: t.Deadline,
		// AND THE MEETS IT WAS STARTED IN, so their messages reach its run
		// as notes — see [sandbox.PendingRun.Meets].
		Meets: slices.Clone(t.Meets),
	}
}

// sandboxMCP renders the seat's SCOPED harness MCP surface.
//
// Only the servers role.sandbox.mcp.servers names, as a box has no per-tool
// control left; never one turned off ([config.MCPServer.IsEnabled]), not granted
// ([config.MCPServer.Grants]), at an address the engine would not dial
// ([config.MCPAddressProblem]) or with any tool held back
// ([config.MCPToolPolicy.AllowsEveryTool]): the box dials past the engine.
//
// RESOLVED HERE, for the scoped servers, with the seat's own inherited
// credentials, by the rule every server start passes ([resolveServer]): the
// harness cannot expand `${VAR}`. A SERVER WHOSE VALUE DOES NOT RESOLVE IS NOT
// OFFERED (an empty token acts as nobody); [Engine.sayServersWithheld] says it.
func sandboxMCP(
	ctx context.Context, env *config.Resolver, c *Company, seat *org.Role, settings *org.RoleSandbox,
	mint *seatMint,
) (map[string]sandbox.MCPServer, []*credentialMissing) {
	if len(settings.MCP.Servers) == 0 {
		return nil, nil
	}
	configured := make(map[string]*config.MCPServer, len(c.Config.MCPServers))
	for i := range c.Config.MCPServers {
		configured[c.Config.MCPServers[i].Name] = &c.Config.MCPServers[i]
	}
	var (
		servers  []sandbox.MCPServer
		scoped   = make([]string, 0, len(settings.MCP.Servers))
		withheld []*credentialMissing
		seen     = make(map[string]struct{}, len(settings.MCP.Servers))
	)
	for _, name := range settings.MCP.Servers {
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		server, known := configured[name]
		if !known {
			// LEFT IN THE SCOPE, so the renderer says what it says of a
			// name the company declares no server under.
			scoped = append(scoped, name)
			continue
		}
		if held := boxHolds(server, seat); held != nil {
			// OUT OF THE SCOPE TOO, unlike an unknown name: the renderer would
			// report one the company declares no server under, and this one is
			// declared and not the box's. Not resolved either.
			log.Log(ctx, held.level, held.event, "seat", seat.Handle(), "server", name,
				"detail", held.detail)
			continue
		}
		if mint.movedAway(name) {
			withheld = append(withheld, &credentialMissing{seat: seat.Handle(), server: name, moved: true})
			continue
		}
		values, missing := resolveServer(server, seat.Handle(), "", seat.MCPEnv[name], env, mint)
		if missing != nil {
			withheld = append(withheld, missing)
			continue
		}
		if server.Kind() == config.TransportHTTP {
			// THE ADDRESS AS THE BOX WOULD DIAL IT, refused by the rule
			// that keeps the engine's own child of the server from dialling
			// it ([serverSpec]); out of the scope, like a server turned off.
			if problem := config.MCPAddressProblem(values.url); problem != "" {
				log.WarnContext(ctx, "sandbox_mcp_server_refused", "seat", seat.Handle(), "server", name,
					"detail", "the executor is not given this server: its url "+problem)
				continue
			}
		}
		box := sandbox.MCPServer{
			Name: server.Name, Transport: sandbox.Transport(server.Kind()),
			Command: server.Command, Args: server.Args, URL: values.url,
			// For the run's brief to say: the box reaches this server past the
			// bridge, whose endpoint would say it as the server's instructions.
			Description: server.Description,
			// The company's cap on one call, held by the harness here as the
			// engine's own child of the server holds it.
			CallTimeout: cmp.Or(mcpTimeout(server.RequestTimeoutSeconds), mcp.DefaultRequestTimeout),
			// And its cap on the server's start.
			StartTimeout: cmp.Or(mcpTimeout(server.StartupTimeoutSeconds), mcp.DefaultStartupTimeout),
		}
		if server.Kind() == config.TransportHTTP {
			box.Headers = values.values
			// WHAT ITS URL'S REFERENCES RESOLVED TO, for the scrub of the
			// box's session: a secret kept in a URL's path is in the box's
			// MCP configuration as surely as a header is.
			box.Secrets = referencedValues(env, server.URL)
		} else {
			box.Env = values.values
		}
		servers = append(servers, box)
		scoped = append(scoped, name)
	}
	return sandbox.RenderMCP(servers, scoped), withheld
}

// serverHeld is why a box is not given a server its seat scopes, as the log
// says it.
type serverHeld struct {
	level         slog.Level
	event, detail string
}

// boxHolds is why server, which seat scopes, is kept from its box whatever its
// values resolve to, or nil where the box may have it.
func boxHolds(server *config.MCPServer, seat *org.Role) *serverHeld {
	limit := seat.LimitOn(server.Name)
	if !server.IsEnabled() {
		return &serverHeld{slog.LevelInfo, "sandbox_mcp_server_off",
			"the executor is not given this server: the company has turned it off, and an executor " +
				"launched once it is turned back on is given it"}
	}
	if limit.Off {
		// A limit on the way down to this seat keeps the listing for the day
		// it is lifted.
		return &serverHeld{slog.LevelInfo, "sandbox_mcp_server_limited",
			"the executor is not given this server: a limit turns it off for this seat (mcp_limits on " +
				"the seat or a unit above it), and an executor launched once the limit is lifted is given it"}
	}
	if !server.Grants(seat) {
		// Admission refuses the listing, so only a stored revision reaches here.
		return &serverHeld{slog.LevelWarn, "sandbox_mcp_server_not_granted",
			"the executor is not given this server: it is not granted to this seat " +
				"(mcp_servers[].access, or the integration lane for a server reading each agent's own credential)"}
	}
	if !server.Tools.AllowsEveryTool() || len(limit.Tools) > 0 {
		// A box reaches a server whole, so a level that holds a tool back, on
		// the server's entry or in a limit on the way down to this seat, could
		// not hold there. Only a stored revision, as above.
		return &serverHeld{slog.LevelWarn, "sandbox_mcp_server_levelled",
			"the executor is not given this server in its box: some of its tools are held back from this " +
				"agent (mcp_servers[].tools, or mcp_limits on the seat or a unit above it), and a box " +
				"reaches a server whole; the seat reaches its tools over the bridge, each at its level"}
	}
	if server.OAuth != nil {
		// A BOX CANNOT RENEW A SIGN-IN: it is handed a server's values once, at
		// its launch. Only a stored revision, as above.
		return &serverHeld{slog.LevelWarn, "sandbox_mcp_server_refused",
			"the executor is not given this server: it is signed in to with OAuth, and the box reaches " +
				"its tools through the bridge"}
	}
	return nil
}

// boxServers is the scoped MCP surface one executor's box is given
// ([sandboxMCP]), over the same values as the run's own environment
// ([Engine.launchValues]), and every server withheld for its credentials, for the
// launch to say ([Engine.sayServersWithheld]).
func (e *Engine) boxServers(
	ctx context.Context, c *Company, seat *org.Role, settings *org.RoleSandbox, values launchValues,
) (map[string]sandbox.MCPServer, []*credentialMissing) {
	servers, withheld := sandboxMCP(ctx, values.env, c, seat, settings, values.mint)
	// A SERVER A TOOL OF WHICH CHANGED is not the box's either (ADR-0078):
	// the run's facts at launch, not the configuration's, so outside
	// sandboxMCP, which decides from the revision alone.
	return e.withoutChangedServers(ctx, seat.Handle(), servers), withheld
}

// sayServersWithheld writes a line for each of withheld, the servers seat's box
// goes without for their credentials, at the level its story earns, as the seat's own
// child's is ([Engine.withheldForCredentials]): waiting for provisioning is info, and
// the rest a warning, since the run goes ahead without the server either way.
//
// NOTHING RESTARTS A BOX'S SERVERS, unlike a seat's own child, and the sentence
// says so: a server withheld from this run is offered to the first launch after
// what it waits for arrives ([credentialMissing.arrival]).
func (e *Engine) sayServersWithheld(ctx context.Context, seat *org.Role, withheld []*credentialMissing) {
	states := e.mintingStates(ctx, withheld)
	for _, missing := range withheld {
		missing = missing.judged(states)
		attrs := append([]any{"seat", seat.Handle(), "server", missing.server}, missing.logAttrs()...)
		if missing.waiting() {
			log.InfoContext(ctx, "sandbox_mcp_server_withheld", append(attrs,
				"detail", "the harness is not given this server for this launch: "+
					missing.reason()+"; a launch made once "+missing.arrival()+
					" is given it")...)
			continue
		}
		level := slog.LevelWarn
		if missing.reading() {
			level = slog.LevelInfo
		}
		log.Log(ctx, level, "sandbox_mcp_server_withheld", append(attrs,
			"detail", "the harness is not given this server: "+missing.reason())...)
	}
}

// pauseTTL reads the seat's override, distinguishing "inherit" from "never".
//
// UNSET MEANS INHERIT and an explicit zero means never pause — two genuinely
// different instructions, which is why both the config field and the manager's
// input carry a pointer rather than a sentinel number. A negative value never
// reaches here: role validation refuses it.
//
// NIL-SAFE, like [maxTurnsFor] and for the same seat: an executor is placed by
// its own providers.llm entry and runs in a box whether or not role.sandbox
// was ever written, and reading the override off a block that
// does not exist panicked that seat's first launch — after the bridge session
// was opened and before anything would have closed it.
func pauseTTL(settings *org.RoleSandbox) *time.Duration {
	if settings == nil || settings.PauseTTLSeconds == nil {
		return nil
	}
	d := seconds(*settings.PauseTTLSeconds)
	return &d
}

// seatSandbox is a seat's own box settings — `role.sandbox` — or nil for a seat
// with none, whose boxes take the catalogue's alone.
//
// KEYED ON THE HANDLE, which is unique by a runnable rule: two seats may share a
// display NAME, and matching on it would hand a seat its namesake's block (its
// setup steps, credentials and box).
//
// ONE LOOKUP, NOT A WALK OF THE DOCUMENT: the seat's [org.Role] holds the block,
// so this asks the running org through the lookup every layer resolves handles
// with. A stored revision carries no seats, so a document walk found nil for
// EVERY seat and silently disabled code work.
func seatSandbox(c *Company, handle string) *org.RoleSandbox {
	if c == nil || c.Org == nil {
		return nil
	}
	seat := c.Org.Role(handle)
	if seat == nil {
		return nil
	}
	return seat.Sandbox
}

// sandboxRuntime is this node's code-work machinery, published whole: the
// durable row store every detached run is recorded in, and the coordinator
// that drives those runs over it. See [Engine.sandbox].
type sandboxRuntime struct {
	pending     sandbox.PendingStore
	coordinator *sandbox.Coordinator
}

// sandboxManager is this node's current sandbox manager, or nil where no
// runtime has come up — read LIVE through the runtime, because the runtime
// may arrive by apply and every apply swaps the manager under its coordinator
// ([sandbox.Coordinator.SetManager]). The live-output reader and server take
// it as a function for that reason.
func (e *Engine) sandboxManager() *sandbox.Manager {
	rt := e.sandbox.Load()
	if rt == nil {
		return nil
	}
	return rt.coordinator.Manager()
}

// sandboxCoordinator is this node's coordinator, or nil where no runtime has
// come up — read live, as [Engine.sandboxManager] is, for the answerer of box
// reads, which is armed before any runtime may exist.
func (e *Engine) sandboxCoordinator() *sandbox.Coordinator {
	if rt := e.sandbox.Load(); rt != nil {
		return rt.coordinator
	}
	return nil
}

// startSandboxFor is [Engine.startSandbox] for the company a node boots on:
// its catalogue built, and the runtime brought up where it reaches a cell.
// An apply builds the catalogue itself, earlier, so that a revision whose
// catalogue cannot be built is refused before anything else moves.
func (e *Engine) startSandboxFor(ctx context.Context, c *Company) error {
	manager, err := buildSandbox(c.Config, e.resolver(), e.sandboxOtel, e.fake, homeMeter{metrics: e.metrics},
		e.boxOwner, e.kubeUses(), c.ActivatedAt)
	if err != nil {
		return err
	}
	// Pinned on the epoch it was built for, as an apply pins its own — see
	// [Company.catalogue].
	c.catalogue = manager
	if _, err = e.startSandbox(ctx, manager); err != nil {
		return err
	}
	manager.CollectHomes(homeOwners(c.Config))
	return nil
}

// startSandbox brings up this node's code-work machinery for the first company
// whose catalogue builds a manager, and reports whether this call did.
//
// ONCE PER PROCESS, from a boot or the first apply that reaches a sandbox cell,
// so an unconfigured node still gains code work. Afterwards a revision only
// swaps the manager ([Engine.Apply]'s `sandbox` stage). A NIL MANAGER IS NOT A
// START. SPLIT FROM THE POLL on boot: the coordinator must exist before any seat
// takes a turn, and the poll needs the node. On an apply the node exists, so
// this starts the poll too and PREPARES THE HELD SEATS, which took their leases
// before there was a control topic ([Engine.prepareHeldSeats]).
func (e *Engine) startSandbox(ctx context.Context, manager *sandbox.Manager) (bool, error) {
	if manager == nil {
		return false, nil
	}
	rt, err := e.publishSandbox(manager)
	if err != nil || rt == nil {
		return false, err
	}
	log.Info("sandbox_enabled", "placements", manager.Placements(),
		"default_run_in", string(manager.DefaultPlacement()))
	if e.node == nil {
		// BOOT: the node, the poll and every seat come after this.
		return true, nil
	}
	if err := e.startSandboxWaiter(ctx); err != nil {
		return true, err
	}
	e.startBoxMeter(ctx)
	e.prepareHeldSeats(ctx, rt)
	return true, nil
}

// publishSandbox builds this process's runtime over manager and publishes it;
// nil where one is published already. PUBLISHED BEFORE THE SEATS ARE PREPARED
// ([Engine.startSandbox]), so a seat acquired from then on prepares itself.
//
// BUILT AND PUBLISHED UNDER ONE LOCK, never built to lose a race: a coordinator
// holds the process's taker lease from construction
// ([sandbox.CoordinatorOptions.Incarnation]), so a second beside the published
// one would claim the same lease and, stopped as the CAS loser, give it back
// under the published one's keeps, which waiting nodes would read as a taker gone.
func (e *Engine) publishSandbox(manager *sandbox.Manager) (*sandboxRuntime, error) {
	e.sandboxStart.Lock()
	defer e.sandboxStart.Unlock()
	if e.sandbox.Load() != nil {
		return nil, nil
	}
	rt, err := e.buildSandboxRuntime(manager)
	if err != nil {
		return nil, err
	}
	e.sandbox.Store(rt)
	return rt, nil
}

// buildSandboxRuntime builds the machinery [Engine.startSandbox] publishes.
func (e *Engine) buildSandboxRuntime(manager *sandbox.Manager) (*sandboxRuntime, error) {
	if e.backends == nil || e.backends.Fleet == nil {
		// A detached run's RECORD is what survives the turn that starts
		// it, so a node with no coordination store cannot offer code work
		// at all. Refused loudly rather than degraded: a sandbox whose
		// runs vanish is worse than no sandbox, because the box keeps
		// running and holding its node with nobody to collect it.
		//
		// The FLEET's store, not this node's: a run is recovered by
		// whichever node owns its seat next, and that node is not
		// reliably the one that launched it.
		return nil, fmt.Errorf("providers.sandbox needs a coordination store: a detached " +
			"run's state is a fleet record, and without one a seat handoff orphans every box")
	}
	return e.sandboxRuntimeOn(e.noteRuns(e.backends.Fleet), manager)
}

// noteRuns is the fleet's run records as this process serves notes off them and
// records them read, its clock named ([sandbox.CoordStore.OnIncarnation]).
func (e *Engine) noteRuns(runs coord.SandboxRuns) *sandbox.CoordStore {
	return sandbox.NewCoordStore(runs, e.FleetTime).OnIncarnation(e.incarnation)
}

// sandboxRuntimeOn is the machinery [Engine.buildSandboxRuntime] builds, over
// the given run store: the coordinator wired to this engine's every seam
// ([Engine.coordinatorOptions]).
func (e *Engine) sandboxRuntimeOn(pending sandbox.PendingStore, manager *sandbox.Manager) (*sandboxRuntime, error) {
	coordinator, err := sandbox.NewCoordinator(e.coordinatorOptions(pending, manager))
	if err != nil {
		return nil, err
	}
	return &sandboxRuntime{pending: pending, coordinator: coordinator}, nil
}

// coordinatorOptions is this engine's every seam as the sandbox coordinator is
// built on it ([Engine.sandboxRuntimeOn]), over the given run store and
// catalogue: a value of its own so what the coordinator is handed can be read
// whole, the taker lease it holds among it.
func (e *Engine) coordinatorOptions(pending sandbox.PendingStore, manager *sandbox.Manager) sandbox.CoordinatorOptions {
	opts := sandbox.CoordinatorOptions{
		Queue: e.backends.Queue, Pending: pending, Manager: manager,
		// The fleet's time a run's cap, a held call's lapse and a seat's
		// saves are judged on, read at each judgement.
		Fleet:       e.FleetTime,
		Mint:        e.mint,
		FailureKind: runner.ErrorKind,
		// A resume this node or its infrastructure failed is handed back
		// uncounted toward the give-up that ends a run, by the answer the
		// seat's deliveries are NAKed by ([nodesFailure]).
		NodesFailure:       nodesFailure,
		ResumableElsewhere: e.resumableElsewhere,
		// And one only an operator clears is said while the run waits for
		// one, by the one classification of conditions ([operatorsCondition]).
		OperatorsCondition: operatorsCondition,
		Resume:             &resumer{engine: e},
		Account:            e.sandboxAccountant(),
		// Who a parked question is put to, resolved against the live
		// chart at the park — see audience.go.
		Audience: audienceResolver{engine: e},
		// A person's answer is sealed onto the run it answers and opened
		// before a resume reads it — see [Engine.answers].
		Answers: e.answers,
		// And what carried each session of the run on, into the run's
		// leads, kept beside its record, for a later brief to tell again:
		// see [Engine.leads].
		Leads: e.leads,
		// What a run given repositories pushed to Gitlet is read from
		// its push rows when it is collected — see runpushes.go.
		Pushes: e.codeRunPushes(),
		// The per-run tool bridge dies with the run — see
		// [sandbox.CoordinatorOptions.Ended]. Idempotent, and reached
		// from every settle path, so a run that failed before it ever
		// had a box closes its session too.
		Ended: e.bridge.Close,
		// AND A JOB'S WITH THE JOB, its completion waiting for its turn or not:
		// by the job, so an earlier one's late completion leaves the tools of
		// the job working now alone. See [sandbox.CoordinatorOptions.JobOver].
		JobOver: e.bridge.CloseJob,
		// AND IS SERVED AGAIN wherever the run is taken over while its box
		// works: this node after a restart, or the seat's next holder —
		// see [sandbox.CoordinatorOptions.Recovered].
		Recovered: e.reopenAgentRun,
		// AND A JOB'S BRIDGE CONNECTION THIS NODE HOLDS is settled before its
		// row is read for collection (connectmarks.go).
		ConnectSettled: e.connectMarks.settle,
		// AND WHETHER A RUN THAT NEVER STARTED SAID WHY is the entry's own
		// classification of its ending, which a call's failure takes too.
		EndingKnown: e.endingKnown,
		Unresumable: e.parkedRunRecovered,
		// AND EVERY NOTE A PERSON SENT THE TURN THAT NO STEP REPORTED
		// READING is recorded by the ending, as the run's record knows it
		// (delivered where a later launch told it again, unconfirmed, missed
		// or expired), before the record goes. See runsteer.go.
		SteersEnded: e.runSteers.ended,
		// AND EVERY NOTE A HOOK'S SERVE HANDED OVER THAT ITS JOB'S SESSION
		// SHOWED IT TOOK is recorded delivered by every read of the job's box
		// that settles its serves. See runsteer.go.
		SteersConfirmed: e.runSteers.confirmed,
		// AND EVERY WAKE A JOB A RELAUNCH REPLACED NEVER READ is reported once
		// the relaunch's write removed it, its delivery left to a turn of its
		// own. See wakeitem.go.
		WakesEnded: e.runSteers.wakesEnded,
		// AND A RUN STILL IN A MEET LEAVES IT AS IT ENDS, the rest told by the
		// engine how it ended (meetclose.go).
		MeetsLeft: e.leaveRunMeets,
		// AND A RUN GOING ON IN A FRESH SESSION, said in each of its meets.
		FreshSession: e.sayRelaunched,
		// AND EVERY OTHER CONVERSATION WHOSE WAKE A STEP READ is named by the
		// turn's end, so its next turn continues the session the turn kept.
		// See wakeitem.go.
		Served: e.runSteers.served,
		// AND A MESSAGE THE ENDING GIVES BACK is not kept waiting on the
		// harness's own passes to their bound (wakegiveback.go).
		GivesBack: e.runSteers.givesBack,
		// AND A SEAT HOLDS UP TO ITS CAP OF RUNS, one per conversation
		// (ADR-0169).
		SeatCap: e.seatRunCap,
		// AND WHAT ITS NEXT TURN WOULD NEED of the node, where one could start
		// (turnroom.go).
		SeatStart: e.seatStart,
		// AND EVERY COLLECTION OF A RUN'S BOX HERE goes on from the node's
		// reading of the run (executortail.go).
		Readings: e.readingTaker(),
		// AND WHILE A RUN HOLDS A SEAT, the seat's held inbox is read and a
		// wake from the run's requester about its work handed to it. See
		// wakerouter.go.
		Busy: e.seatRunsMoved, MailBack: e.nudgeRouter,
		// A run that stops with a turn still suspended into it takes the
		// working indicator down with it, whichever way it stopped: the
		// agent is waiting on a person, or is never coming back at all,
		// and either way the turn does not return to say so. ONE
		// FUNCTION FOR EVERY REASON, because to the indicator they are
		// one fact — the frame that raised it has already returned. See
		// [sandbox.CoordinatorOptions.Stopped].
		Stopped: e.runStopped,
		// A HELD CALL PUT TO DELEGATES wakes them once it is parked, so
		// each finds it waiting (ADR-0125), and a run parked by
		// `wait_for_run` is watched until its run leaves (ADR-0176). See
		// delegated.go and runwaits.go.
		Parked:    e.runParked,
		WaitedFor: e.waitedFor,
		// A turn parked on a run a person stopped is closed on the record
		// as stopped, and its end recorded on the executor log, by
		// whichever node finishes the run's ending — see runstop.go.
		CloseStopped: e.closeStoppedTurn,
		// AND A TURN LOST WITH ITS RUN — the run's box gone, its
		// suspension never recorded, its tail abandoned — tells the
		// executor log how it ended, by whichever node finishes the run's
		// ending: no frame of that turn is left to.
		TurnLost: e.lostTurnEnding,
		// AND WHAT STARTED EACH PARKED TURN is marked worked before the seat's
		// inbox opens (parkwait.go).
		WakesWorked: e.wakesWorked,
		// EVERY LAUNCH'S HARNESS SESSION IS KEPT, and every turn's end
		// recorded, through the ESTATE ROUTER's executor writes — a seat's
		// box is wherever its seat runs, a seats-only node included, which
		// holds no log of its own — with the engine's policy, secrets,
		// minting and sealed upload beside them. See executorsession.go.
		Sessions: executorRecordsOf(e.executorLog, e.metrics),
		Keep:     executorKeep{engine: e},
		// AND EVERY TURN'S TAKE OF ITS SEAT'S HARNESS MEMORY, applied through the
		// same router. See harnessmemory.go.
		Memory: harnessMemoryOf(e),
		// AND A RELAUNCH CONTINUES THE TURN'S KEPT SESSION in whatever box it
		// gets, its row read through the same router's reads and its object
		// fetched through the same store. See executorrestore.go.
		Restore: executorRestore{engine: e},
		// AND WHETHER A MINTED SESSION'S ID IS ANY TURN'S, through the same reads.
		Holders: executorRestore{engine: e},
		// AND THE SEAT'S OTHER SESSIONS A HARNESS SEARCHING ITS STORE IS HANDED.
		Searches: executorRestore{engine: e},
		// A seat's inbox is held while one of its runs holds it or an
		// answer's resume is owed, and a retried resume asks the seat's
		// conditions first — see [seatHold] and [Engine.mayResumeAnswer].
		Hold:  seatHold{engine: e},
		Admit: e.mayResumeAnswer,
		// AND EVERY RESUME, on either route, is a turn this node admits
		// as it admits a mailbox's: the seat owned fresh, a slot under
		// node.max_concurrent, and no drain. See [Engine.admitResume].
		Gate: e.turnGate(),
		// AND EVERY READ OF ITS RUNS' BOXES, the ones that gate does not admit
		// included, holds one of as many collections as it runs turns. See
		// [sandbox.CoordinatorOptions.Collections].
		Collections: e.turns,
		// A recorded answer that leaves its run — taken by a turn, on the
		// inline attempt as on a retry, or handed back — is recorded as
		// worked in the same completion ledger the dispatcher records a
		// consumed answer in, at that moment, so the original delivery
		// coming round afterwards is dropped rather than run as a second
		// message. See [sandbox.CoordinatorOptions.Spent].
		Spent: e.spendAnswer,
		// And an answer by turn that comes round on the control topic after
		// it was spent is acknowledged without reaching its run, off the same
		// ledger. See [sandbox.CoordinatorOptions.WasSpent].
		WasSpent: e.answerWorked,
		// Every launch is stamped with the seat lease this node runs the
		// seat under, so the seat's next holder can fence this node off
		// the run. See [sandbox.CoordinatorOptions.Lease].
		Lease: e.launchFence,
		// AND WHETHER THAT LEASE CAN STILL BE PROVED, before a run that is over is
		// taken for one this node ended.
		Provable: e.seatProvable,
		// AND WHERE A BOX'S HOST IS, which a seat's new holder waits for to keep the box.
		BoxHost: e.boxHost,
		// AND WITH THIS NODE, whose host a direct or container box is on:
		// only this node touches such a box, a peer holding its seat asks
		// this one to read it, and this node tells the box's host when it
		// leaves one there — see sandboxhost.go.
		Node:  e.id,
		Boxes: e.boxReader(),
		Nudge: e.nudgeRun,
		// A job continued in its turn's kept box starts on current token
		// files: the hook the waiter runs on every poll, run once more
		// before the job, since no poll reached the box while it was
		// paused and no setup rewrites them (see
		// [sandbox.CoordinatorOptions.Refresh] and issued.go).
		Refresh: e.refreshRunTokens,
		// A final take's wait for spool room, and the room held, recorded in
		// the node's metrics. See spoolmeter.go.
		Spools: spoolMeter{metrics: e.metrics},
		// Each collected launch's verdict on its session, counted and judged
		// against session_carry. See sessionmeter.go.
		Carries: sessionMeter{metrics: e.metrics, objectives: e.objectives},
		// And each piece its reads of a box refused or did not show, counted
		// by why. See collectmeter.go.
		Collects: collectMeter{metrics: e.metrics},
		// And each release a harness's runs report, a new one of which is said to
		// have changed what this node runs on. See nodechanges.go.
		Releases: harnessReleases{engine: e},
		// And each turn's conversation told what its runs' sessions lost, on the
		// engine's own chat. See conversationnotice.go.
		Conversations: conversationNotice{engine: e},
		// Every collection of a run's box holds its weight of the node's
		// answer budget, beside its peers' payload answers (answermeter.go).
		AnswerBudget: e.answerBudget,
		// And every launch the engine weighed waits for its run's share of
		// the node's box line, sized once as the node started (boxbudget.go).
		BoxBudget: e.boxBudget(),
		// And each box a conversation's turn ends in is kept where it ran for
		// the conversation's next turn, recorded beside the boxes by the
		// manager ([buildSandbox]) and held to the conversation's head
		// (keptboxes.go, ADR-0204).
		KeptMeter: keptMeter{metrics: e.metrics},
		// And a kept box the budget evicts is sealed to move with its
		// conversation's next turn to whichever node runs it, where the
		// company's objects live in a bucket (boxarchives.go, ADR-0204).
		BoxArchives: boxArchives{engine: e},
		// As many restores at once as the node's memory lines count.
		Restores: e.restoresAtOnce,
	}
	if e.executorHeads != nil {
		opts.Heads = keptHeads{heads: e.executorHeads}
	}
	// ITS INCARNATION, whatever the lease store: the clock every instant this
	// process stamps on a run's row names, as the bridge and the call holder
	// name it (internal/sandbox's rowclock.go).
	opts.Incarnation = e.incarnation
	// AND THIS PROCESS'S TAKER LEASE, in the node's lease store beside its seats
	// and presence, under the ENGINE'S OWN incarnation minted once in [New] (the
	// node is built after this coordinator on boot), at the seat lease TTL so a
	// stopped process reads as gone as fast as its seats move
	// ([sandbox.CoordinatorOptions.TakerTTL]). Every capture names it, and one
	// another process left begun is settled from the executor log once that
	// lease lapses ([sandbox.SessionCapture.Taker]). Held until the last keep
	// ends ([Engine.stopSandbox]) and given back on the claim's context, which no
	// stop reaches, so through [holdLeases]. With no lease store captures name no
	// taker and are waited for by age ([sandbox.CoordinatorOptions.Incarnation]).
	if e.backends.Coord != nil {
		opts.TakerTTL = e.leaseTTL
		opts.Takers = holdLeases{Backend: e.backends.Coord, engine: e}
	}
	// AND THE FLEET'S LEDGER OF EACH SEAT'S SAVES, which a save of a running
	// job is charged against before its stamp: the whole company agrees on a
	// seat's allowance, so the coordination store keeps it
	// ([sandbox.CoordinatorOptions.Saves]). With none, no save is taken.
	if e.backends.Fleet != nil {
		opts.Saves = e.backends.Fleet
	}
	return opts
}

// spendAnswer records the deliveries a parked run's recorded answer arrived in
// as worked, for the coordinator ([sandbox.CoordinatorOptions.Spent]).
//
// THE DISPATCHER'S OWN RECORD OF A CONSUMED ANSWER, written to the same fleet
// completion ledger under the same keys ([Dispatcher.SpendAnswer]), so a
// copy of the delivery reaching the seat afterwards is dropped by the ledger
// check its route makes — the ordinary route's for a chat reply, and the
// answer-by-turn route's before it asks the coordinator — the one check that
// does not depend on the run still being there to recognise it.
func (e *Engine) spendAnswer(ctx context.Context, handle string, evs []*events.Event) {
	if e.dispatch == nil {
		return
	}
	e.dispatch.SpendAnswer(ctx, handle, evs)
}

// answerWorked reads the ledger [Engine.spendAnswer] writes, for the
// coordinator ([sandbox.CoordinatorOptions.WasSpent]).
func (e *Engine) answerWorked(ctx context.Context, handle string, ev *events.Event) bool {
	if e.dispatch == nil {
		return false
	}
	return e.dispatch.AnswerWorked(ctx, handle, ev)
}

// startSandboxWaiter starts this node's completion poll, once the node exists
// and a runtime does, and at most once: it drives the boxes this node launched,
// which no other node reaches ([sandbox.Waiter]).
func (e *Engine) startSandboxWaiter(ctx context.Context) error {
	rt := e.sandbox.Load()
	if rt == nil || e.sandboxWaiter.Load() != nil {
		return nil
	}
	interval := e.sandboxPollInterval
	duty, err := e.waiterDuty(interval)
	if err != nil {
		return err
	}
	opts := e.sandboxWaiterOptions(rt, interval)
	// THE LAUNCH-NODE WATCH, claimed each pass, with WHO IS STILL IN THE FLEET:
	// the one judge ends the runs of a node that left for good rather than
	// waiting on them for ever. The three are set together or not at all
	// ([sandbox.WaiterOptions.Roster]); none without a coordination store,
	// which is one node whose runs are all its own.
	if duty != nil {
		opts.ClaimDuty = sandbox.DutyFunc(duty)
		opts.DutyTTL = waiterDutyTTL(interval)
		opts.Roster, opts.SeatHolder = nodeRoster{e}, e.seatHolder
	}
	waiter, err := sandbox.NewWaiter(opts)
	if err != nil {
		return err
	}
	if e.sandboxWaiter.CompareAndSwap(nil, waiter) {
		waiter.Start(context.WithoutCancel(ctx))
	}
	return nil
}

// sandboxWaiterOptions is what this node's completion poll is built from,
// before the launch-node watch [Engine.startSandboxWaiter] adds. The refresh
// keeps a long run's issued tokens current in the files the run was
// provisioned with (issued.go), renewed by the poll that reaches the box and
// by nothing else.
func (e *Engine) sandboxWaiterOptions(rt *sandboxRuntime, interval time.Duration) sandbox.WaiterOptions {
	return sandbox.WaiterOptions{
		Queue: e.backends.Queue, Pending: rt.pending, Fleet: e.FleetTime, Mint: e.mint,
		// THE COORDINATOR'S CURRENT MANAGER, asked on every tick: an apply
		// swaps it, and the poll outlives every revision.
		Manager:  rt.coordinator.Manager,
		Node:     e.id,
		Interval: interval,
		Refresh:  e.refreshRunTokens,
		// AND WHERE THE REFRESH RECORDS EACH TOKEN BEFORE IT WRITES IT: the
		// job's sealed set beside its row, which every capture of the job's
		// session is scrubbed by (issued.go, "Recorded before it is written").
		Record: rt.coordinator.RecordHanded,
		// AND THE BOX HELD WHILE IT DOES, so the next launch in it waits.
		Hold: rt.coordinator.HoldBox,
		// AND EVERY BOX IT FINDS RUNNING IS OFFERED FOR A SAVE of its job's
		// session as it works: decided from the coordinator's memory and taken
		// on its lifetime, never the poll's ([sandbox.WaiterOptions.Save]).
		Save: rt.coordinator.SaveRunning,
		// AND EVERY JOB IT FOUND OVER THAT NOBODY COMES FOR has what it came to
		// saved, whose agent may start no turn yet: the coordinator's work too
		// ([sandbox.WaiterOptions.Keep]).
		Keep: rt.coordinator.KeepUnclaimed,
		// AND A HELD RUN NONE OF WHOSE REPORTS LANDS is over after its seat's
		// check interval, read at each judgement as its answers' is (runhold.go).
		HoldCheck: func(handle string) time.Duration { return holdCheckOf(e.Company(), handle) },
		// AND EVERY PASS RECOUNTS THE NODE'S BOX BUDGET from the runs it lists,
		// which a job found over gives its room back to (boxbudget.go there).
		Boxes: rt.coordinator,
		// AND EVERY RUN IT FINDS WORKING HAS ITS READING ADVANCED, so its
		// collection goes on from it (executortail.go).
		Readings: e.runReadings(),
		// AND NO PASS RECLAIMS A BOX KEPT for its conversation's next turn,
		// which the coordinator's own watch does (keptbox.go there).
		Kept: rt.coordinator,
	}
}

// stopSandbox halts the poll loop and the coordinator's own retries. The rows
// and the boxes are untouched: a detached run belongs to its row — an answer
// still owed its resume included — and the next owner of its seat recovers it,
// while a box on this host waits for this node's next start.
//
// AFTER THE DRAIN, the order [Engine.Stop] and [Engine.teardown] keep: the drain
// gives presence up first while turns finish and captures upload, and the taker
// lease is held through it, since a peer settles a capture whose taker's lease
// is gone. The stop lets running keeps end and releases the lease after the
// last ([sandbox.Coordinator.Stop]), through [holdLeases], one step of the
// allowance every lease give-back shares ([Engine.stopping]).
func (e *Engine) stopSandbox() {
	e.stopBoxMeter()
	if w := e.sandboxWaiter.Load(); w != nil {
		w.Stop()
	}
	if rt := e.sandbox.Load(); rt != nil {
		rt.coordinator.Stop()
	}
}

// sandboxSeatRuns is the inbox screening's two sandbox answers for a seat, read
// off the runtime live: whether its runs hold every slot of its cap, and
// whether one waits for an answer, in one read; no to both where there is no
// runtime, which is right for a node that has never run code.
func (e *Engine) sandboxSeatRuns(handle string) (atCap, awaitsAnswer bool) {
	rt := e.sandbox.Load()
	if rt == nil {
		return false, false
	}
	count := rt.coordinator.SeatCount(handle)
	return count.AtCap(), count.Awaiting > 0
}

// startsBeside reports whether handle's seat has a slot for a turn beside its
// runs, below its cap: never on a node with no runtime.
func (e *Engine) startsBeside(handle string) bool {
	rt := e.sandbox.Load()
	return rt != nil && !rt.coordinator.SeatCount(handle).AtCap()
}

// answerParkedRun offers a delivery to a parked executor, through the
// runtime current when it arrives; with none, nothing is parked here to take
// it.
func (e *Engine) answerParkedRun(ctx context.Context, handle string,
	reply sandbox.Reply) (sandbox.AnswerDisposition, error) {

	rt := e.sandbox.Load()
	if rt == nil {
		return sandbox.AnswerNotMine, nil
	}
	return rt.coordinator.TryResumeFromAnswer(ctx, handle, reply)
}

// seatHold is the seat-inbox hold the sandbox coordinator keeps while one of a
// seat's runs holds the seat, or is owed the resume of a recorded answer — see
// [sandbox.SeatHold] and [inbox.HoldSandbox].
//
// A HOLD, NOT A PARK: the mail waits with its order and its delivery count
// intact, on the broker or, in hand as the hold landed, on this node, where a
// park republished it onto the inbox it had just been fetched from, in a loop,
// for as long as the run held the seat.
type seatHold struct{ engine *Engine }

var _ sandbox.SeatHold = seatHold{}

func (h seatHold) Hold(ctx context.Context, handle string, at queue.Attachment) error {
	id, err := h.seatOf(handle)
	if err != nil {
		return err
	}
	return h.engine.takeInboxHold(ctx, id, at, string(inbox.HoldSandbox))
}

func (h seatHold) Release(ctx context.Context, handle string, at queue.Attachment) error {
	subject, group, err := h.inboxOf(handle)
	if err != nil {
		return err
	}
	return h.engine.backends.Queue.ResumeTopic(ctx, subject, group, at, string(inbox.HoldSandbox))
}

// Readmit hands back the seat's mail set aside under key, but except, freed by turn's run
// leaving it ([queue.EventQueue.Readmit]): seat_wake_readmitted names both. With
// no turn, whoever ended the wait says so ([Engine.handBackIntakes],
// [Engine.readmitHandedBack], [Engine.handBackAsked]).
func (h seatHold) Readmit(ctx context.Context, handle, key, turn string, except ...uuid.UUID) (int, error) {
	subject, group, err := h.inboxOf(handle)
	if err != nil {
		return 0, err
	}
	n, err := h.engine.backends.Queue.Readmit(ctx, subject, group, key, except...)
	if sandbox.IsMeetKey(key) {
		// ONCE THEY ARE BACK, and before the coordinator calls their wait over: until then the
		// router holds back what follows them ([Engine.routeMeets]).
		h.engine.seatRoute(handle).memo.meetsBack.Store(true)
	}
	detail := "the run they waited on left the seat; they run at the head of its inbox"
	if key == sandbox.AnyRunKey {
		detail = "a run of the seat stopped working; what the seat put off is weighed again, ahead of its other mail"
	}
	if n > 0 && turn != "" {
		log.InfoContext(ctx, "seat_wake_readmitted", "seat", handle, "key", key, "turn_id", turn,
			"deliveries", n, "detail", detail)
	}
	return n, err
}

// inboxOf is the inbox a hold on handle sits on, named by the seat's id — the
// coordinator keeps its holds by handle, and the broker names every mailbox by
// the id derived from it (ADR-0013).
//
// DERIVED rather than looked up in the roster ([Engine.seatID]), because a hold
// outlives a revision: a run that ends after an apply removed its seat must
// still release the hold it took, or a seat re-added under the same handle
// would find its inbox held for a run nobody is running.
func (h seatHold) inboxOf(handle string) (subject, group string, err error) {
	id, err := h.seatOf(handle)
	if err != nil {
		return "", "", err
	}
	return topics.AgentInbox(id), topics.AgentInboxGroup(id), nil
}

// seatOf is the id handle's inbox is named after, in the company this node
// runs: derived, for the reason [seatHold.inboxOf] gives.
func (h seatHold) seatOf(handle string) (uuid.UUID, error) {
	c := h.engine.Company()
	if c == nil || c.Org == nil {
		return uuid.Nil, fmt.Errorf("engine: this node runs no company, so seat %q "+
			"has no inbox to hold", handle)
	}
	id, ok := org.DeriveAgentID(c.Org.Name, handle)
	if !ok {
		return uuid.Nil, fmt.Errorf("engine: seat %q has no inbox subject", handle)
	}
	return id, nil
}

// holdSandboxSeat is the dispatcher's [Dispatcher.HoldSandbox]: it asks the
// coordinator current when the delivery arrives for the hold it keeps on a
// seat one of whose runs holds it. With no runtime nothing holds any seat.
func (e *Engine) holdSandboxSeat(ctx context.Context, handle string) {
	if rt := e.sandbox.Load(); rt != nil {
		rt.coordinator.HoldSeat(ctx, handle)
	}
}

// What a retried resume the seat's conditions refused waits on — the
// [sandbox.Condition] each refusal names, and the one each signal re-checks.
// See [Engine.mayResumeAnswer] for which event moves each, and
// [Engine.readmitResumes] for where the engine passes it on.
const (
	// waitOwnership — the seat's lease is not fresh, or the seat is still
	// being established. Signalled when the seat starts admitting turns:
	// the moment its acquisition is established, which is how an answer
	// inherited by the seat's own preparation resumes at once rather than
	// a heartbeat (15 s at the default TTL) later, and the renew that
	// re-proves a lease after a store blip. A lease merely stale from a
	// late renew has no such edge, so the refusal also names one heartbeat
	// on the clock.
	waitOwnership sandbox.Condition = "ownership"

	// waitPause — a person paused the seat, or this node has not read the
	// pauses yet. Moved by the pause watch: a resume, or its first complete
	// answer.
	waitPause sandbox.Condition = "pause"

	// waitHold: whatever runs the company holds it. Moved by the watch that
	// sees the hold lifted (companyhold.go).
	waitHold sandbox.Condition = "hold"

	// waitTurnEngine — the company configures no model. Moved by the apply
	// that brings one.
	waitTurnEngine sandbox.Condition = "turn_engine"

	// waitPosture — this node's config posture refuses new work. Moved by
	// the reconcile loop's tick that finds it admitting again.
	waitPosture sandbox.Condition = "posture"

	// waitBudget — one of the seat's capped token windows is refusing.
	// Lifted on the clock when the window turns over, which the refusal
	// names, or at once by an apply that changes the ceilings.
	waitBudget sandbox.Condition = "budget"

	// waitSeatTurns: the seat runs as many turns on this node as its cap, or
	// one of the answer's conversation ([node.ErrSeatFull],
	// [node.ErrConversationBusy]). Signalled the moment one of them is
	// released ([node.Config.SeatTurnEnded]), so the answer is resumed as the
	// seat's next turn, ahead of its mail, which its owed hold keeps waiting.
	waitSeatTurns sandbox.Condition = "seat_turns"

	// waitProvider: every model of the seat's chain is at a usage limit it
	// already reported, or this node holds the seat parked on one. Signalled
	// by every release of a provider park and by every published company,
	// and otherwise lifted on the clock when the first is tried again, which
	// the refusal names (see providerpark.go).
	waitProvider sandbox.Condition = "provider"
)

// A draining node's refusal is [sandbox.Draining], which the sandbox package
// names because it decides whether a refusal leaves an acknowledgement owed:
// nothing in the engine undoes a drain ([Engine.Drain] latches), so the wait
// ends when the drain hands the seat back, which lets go of the answer for the
// seat's next holder to resume ([sandbox.Coordinator.ReleaseSeat]), or when
// the node stops.

// turnGate is the gate the coordinator resumes through: [Engine.admitResume],
// wrapped by [Options.resumeGate] where a case in this package set one.
func (e *Engine) turnGate() sandbox.TurnGate {
	if e.resumeGate != nil {
		return e.resumeGate(e.admitResume)
	}
	return e.admitResume
}

// admitResume is the coordinator's [sandbox.TurnGate]: the node's own
// admission ([node.Node.AdmitTurn]), with its refusal named as what an
// answer's retry waits on, and then the seat's conditions the route's turn
// would only fail on ([Engine.seatCannotRun]), an answer's own among them
// ([Engine.mayResumeAnswer]).
//
// The condition is what the control topic hands a refused completion back by
// ([controlOutcome]). AN ENGINE WITH NO NODE ADMITS UNDER THE CALLER'S CONTEXT
// (only a hand-built one lacks it). The node is asked HERE, not where the gate
// is built ([Engine.turnGate]): boot builds the coordinator before assigning
// the node, so choosing then would leave every node ungated.
func (e *Engine) admitResume(ctx context.Context, handle, conversation string, route sandbox.ResumeRoute) (context.Context, func(), error) {
	admitted, release, err := e.admitHolding(ctx, handle, conversation, route, nil)
	if err != nil || route != sandbox.ResumeAnswer || e.node == nil {
		return admitted, release, err
	}
	// AN ANSWER'S CONDITIONS AGAIN, now that it has its turn: a retry asked them
	// before it waited for one of the node's, which has no bound, and a pause that
	// landed meanwhile holds back what has not started. A meet's start asks its own
	// there ([Engine.runMeetStart]).
	if refusal, refused := e.mayResumeAnswer(admitted, handle); refused {
		release()
		return nil, nil, &sandbox.TurnRefused{Refusal: refusal}
	}
	return admitted, release, nil
}

// admitHolding is [Engine.admitResume] for a turn that comes holding what letGo gives
// back before it waits for one of the node's turns ([node.Node.AdmitTurnHolding]).
func (e *Engine) admitHolding(ctx context.Context, handle, conversation string, route sandbox.ResumeRoute,
	letGo func()) (context.Context, func(), error) {

	if e.node == nil {
		return ctx, func() {}, nil
	}
	ctx, release, err := e.node.AdmitTurnHolding(ctx, handle, conversation, letGo)
	switch {
	case err == nil:
		if refusal, refused := e.seatCannotRun(ctx, handle, route); refused {
			release()
			return nil, nil, &sandbox.TurnRefused{Refusal: refusal}
		}
		return ctx, release, nil
	case errors.Is(err, node.ErrDraining):
		return nil, nil, &sandbox.TurnRefused{Cause: err, Refusal: sandbox.Refusal{
			Condition: sandbox.Draining, Reason: err.Error()}}
	case errors.Is(err, node.ErrSeatFull), errors.Is(err, node.ErrConversationBusy):
		return nil, nil, &sandbox.TurnRefused{Cause: err, Refusal: sandbox.Refusal{
			Condition: waitSeatTurns, Reason: err.Error()}}
	case errors.Is(err, node.ErrSeatNotOwned):
		// THE SAME WAIT [Engine.mayResumeAnswer] names for a seat it
		// does not find owned, for the same edges.
		return nil, nil, &sandbox.TurnRefused{Cause: err, Refusal: sandbox.Refusal{
			Condition: waitOwnership, Reason: err.Error(),
			Until: e.nextRenew()}}
	default:
		return nil, nil, err
	}
}

// seatRunCap is how many of handle's runs hold its seat at once, and how many
// of its turns a node admits ([node.Config.SeatTurns], [sandbox.CoordinatorOptions.SeatCap]):
// the seat's sandbox.max_concurrent_runs in the current epoch, the default for
// a seat the epoch does not resolve (ADR-0169), and math.MaxInt, which no seat
// reaches, for one that no number limits.
func (e *Engine) seatRunCap(handle string) int {
	var box *org.RoleSandbox
	if role := e.seatRole(handle); role != nil {
		box = role.Sandbox
	}
	runs, limited := box.ConcurrentRuns()
	if !limited {
		return math.MaxInt
	}
	return runs
}

// besideFloor is what handle's other runs holding its seat are counted to
// spend before their collections charge it ([launchFloor.beside]): the static
// floor for each run held besides turn's own, which a relaunch of it already
// holds. The static floor, because a running run's spend so far is nowhere
// until its collection, and its first request is at least that.
func (e *Engine) besideFloor(c *Company, handle, turn string) int {
	rt := e.sandbox.Load()
	if rt == nil {
		return 0
	}
	return rt.coordinator.HeldBeside(handle, turn) * staticFloor(c).static
}

// seatCannotRun reports whether the turn route resumes on handle's seat would
// only fail on a condition that ends at an instant, and what it waits on: the
// budget, a park for its models' limit ([Engine.providerParkRefusal]), or a
// limit every model of its first call reported ([Engine.providerRefusing]).
//
// BY ROUTE: a COMPLETION is asked no budget and no limit, its tokens being
// spent: it is collected first, then held on its row ([Engine.heldByBudget]) or
// on this node ([Engine.collectedRefusal]); refused before the claim, its spend
// landed in the next window. An ANSWER'S first call is the relaunch
// ([Engine.budgetHold], [executorRunners]). THE PARK AND THE FAILURE PAUSE
// ([Engine.failurePauseRefusal]) REFUSE A COMPLETION BEFORE THE CLAIM, its result
// kept meanwhile ([sandbox.WaiterOptions.Keep]); it is acknowledged ([controlOutcome]).
func (e *Engine) seatCannotRun(ctx context.Context, handle string, route sandbox.ResumeRoute) (sandbox.Refusal, bool) {
	// A COMPLETION ON A SEAT A PERSON STOPPED is refused nothing here: the
	// turn it re-enters is closed as stopped at its first round by the seat's
	// fence, before any model call or launch, so neither the budget nor a
	// limit can refuse it, and held back for either it kept the work a person
	// asked to stop open until the condition cleared
	// ([sandbox.Coordinator.StopSeat] ends the wait it was held in).
	if route == sandbox.ResumeCompletion && e.seatStopping(handle) {
		return sandbox.Refusal{}, false
	}
	c := e.Company()
	// A COMPLETION ON A SEAT THE ENGINE PAUSED FOR A FAILURE THAT WILL
	// REPEAT waits for the pause to lift: see [Engine.failurePauseRefusal].
	// An answer's gate refuses it on any pause ([Engine.admitResume]).
	if route == sandbox.ResumeCompletion {
		if refusal, held := e.failurePauseRefusal(handle); held {
			return refusal, true
		}
	}
	if route == sandbox.ResumeAnswer {
		// THE STATIC FLOOR: the gate is asked before the claim and names no
		// run, so it cannot know the brief the answer's relaunch is handed,
		// nor the session it continues. A relaunch whose own floor is above
		// it is refused at its launch and held on its window there
		// ([Engine.heldByBudget]), so the answer waits either way rather than
		// circling. And one held below it ([launchFloor.held]), at the room
		// its segment's own spend leaves, goes out in the windows the gate
		// reads only where each had that room and that spend left when the
		// gate asked: the ceiling of the window leaving the least room, which
		// config holds at or above the static floor. So in those windows the
		// gate holds back no answer its relaunch could go out on.
		if refusal, held := e.budgetHold(ctx, c, handle, nil); held {
			return refusal, true
		}
	}
	if refusal, parked := e.providerParkRefusal(handle); parked {
		return refusal, true
	}
	if route == sandbox.ResumeAnswer {
		if refusal, _, limited := e.providerRefusing(ctx, c, handle, route); limited {
			return refusal, true
		}
	}
	return sandbox.Refusal{}, false
}

// seatStopping reports whether a person's pause asks handle's seat to stop
// its running work ([Engine.stopFor]): what the seat's fence closes a turn
// on at its next round.
func (e *Engine) seatStopping(handle string) bool {
	return e.seatStop(handle) != nil
}

// seatStop is the stop a person's pause asks of handle's seat, as the seat's
// fence closes a turn on it ([Engine.stopFor]), nil where none does: a seat
// the running company does not name has no pause this node keeps either.
func (e *Engine) seatStop(handle string) error {
	if seat, err := e.seatID(handle); err == nil {
		return e.stopFor(seat, handle)
	}
	return nil
}

// resumeFailure is how a resumed segment that broke goes on, decided once by
// [Engine.judgeResumeFailure] before the segment's completion is published:
// that record says whether the turn ended, and a segment that is handed back,
// held or refused to wait did not end it. The zero value is a segment handed
// back for another attempt, or refused on a wait.
type resumeFailure struct {
	// stop is a person's stop that settles the segment as stopped, and
	// stopWhy the reason its settle names.
	stop    error
	stopWhy string
	// held is the seat's budget holding the segment until its window turns
	// over: a wait, which the same turn resumes from.
	held *sandbox.HeldError
	// abandon is why the turn is abandoned ([turn.Abandon]), empty for none.
	abandon string
	// runEnded is a run whose ending is decided or whose record is gone.
	runEnded bool
}

// endsTurn reports whether the segment ends its turn: settled as stopped or
// abandoned. A held segment, and one reverted for another attempt or a wait,
// is resumed again under the same turn id.
func (f resumeFailure) endsTurn() bool {
	return f.stop != nil || f.abandon != "" || f.runEnded
}

// judgeResumeFailure decides how a resumed segment that failed with err goes
// on ([resumeFailure]), in the order [Engine.resumeTurn] acts on it.
func (e *Engine) judgeResumeFailure(ctx context.Context, company *Company, in resumeInput,
	res turn.Result, err error,
) resumeFailure {
	handle := in.Turn.Handle()
	// A PERSON STOPPED THE RESUMED TURN: its seat was paused with a stop
	// after the run's completion was claimed, or while its collected job
	// waited on this resume, held or retried, both of which a stop leaves to
	// this turn (the run's own stop ends only a job still out:
	// [sandbox.Stoppable]), and the turn ended at its first round, its
	// charge above the job's only one. It is settled rather than reverted,
	// for the reason the dispatcher spends a stopped trigger: a revert brings
	// the completion straight back, and the resume would be stopped again on
	// every delivery until the broker dead-lettered it. The run's box is
	// reclaimed with it; stopping the turn is what was asked.
	if turn.Stopped(err) {
		return resumeFailure{stop: err, stopWhy: "a person stopped the resumed turn"}
	}
	// AND A WAIT THE SEGMENT MET WHILE A PERSON'S STOP LANDED is decided by
	// the stop: the seat was paused with a stop while one of the segment's
	// calls was out, and that call came back refused for a limit its models
	// report or the seat's budget. The turn's fence would have closed it as
	// stopped at its next round, and there is none: reverted on the wait, the
	// job was held on its node or its row until the limit's instant or the
	// window's turn, up to the hour an entry is benched for, the seat parked
	// and probed meanwhile, while the stop stood unanswered, since a stop
	// leaves a claimed run to its turn. Settled here as stopped instead, as
	// the fence settles it, and nothing is parked.
	if stop := e.seatStop(handle); stop != nil && e.resumeWaits(ctx, company, handle, err) {
		return resumeFailure{stop: stop, stopWhy: fmt.Sprintf("a person stopped the seat while "+
			"its resumed turn met a wait: %v", err)}
	}
	// A BUDGET THAT REFUSES THE SEGMENT HOLDS IT, before anything decides it is
	// lost: the relaunch or a call of its own was refused because the seat's
	// window is full or too short for a launch. A window turns over, so this is
	// a wait, not a failure: an ordinary retry re-collected the job and re-ran
	// its review into the same refusal. Held, the job waits collected in its
	// paused box until the window turns over or a revision raises the ceiling
	// ([sandbox.ErrResumeHeld]); an answer's resume is reverted and waits
	// uncharged on the same refusal ([Engine.seatCannotRun]). AHEAD OF THE
	// ABANDON, so a segment that wrote in its own attempt waits too rather than
	// lose the run's work; calls made before the segment are no such write
	// ([turn.Work.Inherited]).
	if held := e.heldByBudget(ctx, company, handle, err); held != nil {
		return resumeFailure{held: held}
	}
	// A RESUMED TURN QUALIFIES FOR THE ABANDON BY WHAT ITS OWN ATTEMPT DID,
	// as any turn does: what its run did over the bridge before this segment
	// collected it is an earlier attempt's ([turn.Work.Inherited]), and a
	// retry collects the same run rather than make any of it again. It
	// qualifies too when it panicked, and when it was refused for a reason
	// every retry would meet again ([turn.ErrPermanent]: its round lost with
	// its host past its limit): a refusal only a resume meets, so it reaches
	// [turn.Abandon] through this call alone.
	if reason, abandon := turn.Abandon(res, err); abandon {
		return resumeFailure{abandon: reason}
	}
	// A RETRY NEEDS THE RUN'S RECORD AS THE CLAIM LEFT IT. A relaunch that
	// failed before its job was opened on the record (no box, no memory) left
	// it so, and is reverted below; one that failed after (its log not opened,
	// its harness not started) abandoned the run under it
	// ([sandbox.Coordinator.Launch]): its ending is decided, and its record
	// waits for the resume's frame to say how the turn ended before it goes
	// ([sandbox.Coordinator.OweEnd]). Reverted, the claim
	// would find nothing to hand back, the completion nothing to claim again,
	// and the turn would end in silence, its colleague unanswered and its end
	// nowhere. So a segment that broke on a run whose ending is decided, or
	// whose record is gone, ends the turn, as one abandoned, and settles
	// rather than reverts.
	if e.runEnded(ctx, in.Run.TurnID) {
		return resumeFailure{runEnded: true}
	}
	return resumeFailure{}
}

// resumeWaits reports whether err, a resumed segment's failure, is a WAIT
// rather than a failure: a budget that holds it ([Engine.heldByBudget]) or a
// limit every model of its chain reported ([Engine.resumeRefusal]) — what a resume is
// reverted to wait on, and what a person's stop decides instead.
func (e *Engine) resumeWaits(ctx context.Context, company *Company, handle string, err error) bool {
	if _, refused := e.resumeRefusal(err); refused {
		return true
	}
	return e.heldByBudget(ctx, company, handle, err) != nil
}

// resumeRefusal is what a reverted resume's failure waits on, if it is the
// provider half of [Engine.seatCannotRun]'s conditions met mid-turn: a chain
// every member of which refused for a limit — the reviewer's, or the executor
// members a relaunch picks from, every one sitting out ([llmchain.Pick]) — until
// the first is tried again.
//
// NOT THE BUDGET HALF. A segment the seat's budget refused is held before the
// resume is judged at all ([Engine.heldByBudget], ahead of [turn.Abandon]): on
// a full window, and on one too short for the launch every relaunch makes, and
// whether or not the segment had acted. A spent window reaching this far is
// one that has turned over since, which an ordinary retry now runs.
func (e *Engine) resumeRefusal(err error) (sandbox.Refusal, bool) {
	if limit, limited := llmchain.Limited(err); limited {
		return sandbox.Refusal{Condition: waitProvider, Reason: limitReason(limit.Keys, limit.RetryAt),
			Until: e.atReceipt(limit.RetryAt)}, true
	}
	return sandbox.Refusal{}, false
}

// mayResumeAnswer is the coordinator's [sandbox.Admission]: whether a seat may
// run a RETRIED resume of a recorded answer now, and if not, what that waits on.
//
// THE SCREENING'S OWN CONDITIONS, as a delivery reads them: a retry runs outside
// any delivery and must not start a turn on a seat whose lease is stale, that a
// person paused, that has no model, or whose node refuses new work. Budget and
// model limit are the turn gate's ([Engine.seatCannotRun]); the seat's cap is
// the coordinator's count ([sandbox.SeatFull], [sandbox.ConversationBusy]).
//
// EACH REFUSAL NAMES WHAT IT WAITS ON, so the retry waits for that rather than
// polling ([sandbox.Coordinator.Readmit]). Ownership is an event
// (node.Config.SeatAdmitted) with one heartbeat behind it for a late renew.
func (e *Engine) mayResumeAnswer(_ context.Context, handle string) (sandbox.Refusal, bool) {
	c := e.conditionsFor(nil)(handle)
	switch {
	case !c.Owned:
		return sandbox.Refusal{Condition: waitOwnership, Reason: "seat is not owned here",
			Until: e.nextRenew()}, true
	case c.PauseUnknown:
		return sandbox.Refusal{Condition: waitPause,
			Reason: "this node has not yet read whether the seat is paused"}, true
	case c.Paused:
		return sandbox.Refusal{Condition: waitPause, Reason: "a person paused this seat"}, true
	case c.Held:
		hold, _ := e.companyHeld()
		reason := "the company is on hold"
		if hold != nil {
			reason = holdReason(hold)
		}
		return sandbox.Refusal{Condition: waitHold, Reason: reason}, true
	case !c.TurnEngineReady:
		return sandbox.Refusal{Condition: waitTurnEngine, Reason: "no turn engine"}, true
	case !c.AdmitsTriggers:
		return sandbox.Refusal{Condition: waitPosture, Reason: "config posture refuses new work"}, true
	}
	return sandbox.Refusal{}, false
}

// nextRenew is one heartbeat from now on the fleet's time, held to
// fleettime.WindowClockErr: when a resume refused on a seat not owned here is
// asked again, a late renew having had its chance.
func (e *Engine) nextRenew() fleettime.Deadline {
	return e.FleetTime().WithinAtMost(fleettime.WindowClockErr).DeadlineIn(e.node.Host().HeartbeatInterval())
}

// readmitResumes passes on that a condition a resume may be waiting on can have
// cleared, for the named seats or every seat: the coordinator re-checks at once
// the attempts waiting on exactly that, an owed answer's retry and a completion
// the node's admission refused, and lifts a collected run's resume held on it
// ([sandbox.PendingRun.HeldFor]); see [sandbox.Coordinator.Readmit]. It is THE
// hook for whatever ends a condition a refusal names: call it with that
// condition and the seat, and a refused completion resumes now rather than at
// the waiter's next announcement of it. Nothing to do on a node with no
// sandbox runtime, which owes no answer, kept no completion and holds no
// resume.
func (e *Engine) readmitResumes(cond sandbox.Condition, handles ...string) {
	if rt := e.sandbox.Load(); rt != nil {
		rt.coordinator.Readmit(cond, handles...)
	}
}

// AnswerSeal is the seal this node's coordinator records a person's answer to a
// parked run under, over the fleet keyring ([sandbox.CoordinatorOptions.Answers]):
// for the surfaces that name who gave a run's recorded answer, which only the
// seal says ([sandbox.OpenedAnswerer]). Nil on an engine assembled without one.
func (e *Engine) AnswerSeal() *sandbox.AnswerSeal { return e.answers }

// sandboxAccountant charges collected runs, or nil where nothing counts them.
func (e *Engine) sandboxAccountant() sandbox.Accountant {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	return sandboxAccountant{
		budgets: e.backends.Fleet,
		basis: func(agentID string) budgetBasis {
			c := e.Company()
			if c == nil || c.Org == nil {
				// No epoch yet: nothing is capped, and the run is still
				// counted, on UTC — the clock a company that names none
				// has.
				return basisOf(c, nil)
			}
			id, err := uuid.Parse(agentID)
			if err != nil {
				return basisOf(c, nil)
			}
			return basisOf(c, c.Org.AgentSeatByID(id))
		},
		// THE ENGINE'S BUDGET CLOCK, the one its gate charges a round on,
		// so a collected run is counted in the window a seat's next round is.
		clock: e.budgetClock,
	}
}

// waiterDutyName is the fleet singleton this node's waiter claims each pass:
// the launch-node watch, the one judge of which launch nodes left the fleet
// for good ([sandbox.DutyFunc]).
const waiterDutyName = "launch-node-watch"

// waiterDuty is the claim of the launch-node watch for this node's waiter.
//
// Nil where there is no coordination backend, which only an engine that a case
// builds lacks: its runs are all its own, and no node can leave its fleet.
//
// An interval whose duty no backend will grant is refused HERE, at start,
// rather than on every pass, where a refused claim would leave no node judging
// gone launch nodes, with one warning per pass as the only sign. [New] asks the
// same question before anything is open, because the start can be an apply's
// (see [checkSandboxPollInterval]).
func (e *Engine) waiterDuty(interval time.Duration) (schedule.DutyFunc, error) {
	if err := checkSandboxPollInterval(interval); err != nil {
		return nil, err
	}
	if e.backends == nil || e.backends.Coord == nil {
		return nil, nil
	}
	// The TTL expression is spelled as the duty-TTL guard test expects it;
	// see TestEveryDutyTTLFitsTheDutyCeiling.
	return e.workerDuty(waiterDutyName, waiterDutyTTL(interval)), nil
}

// checkSandboxPollInterval refuses a poll interval whose launch-node watch no
// backend will grant.
//
// ASKED AT BOOT whether or not this node runs a sandbox yet, as well as where
// the poll starts: a node that boots with none starts its poll at whichever
// apply brings the first, and refused THERE the interval would leave a runtime
// published with no poll — every run launched on it never collected — on a
// revision that was itself fine. A refused TTL would cost only the verdicts on
// gone launch nodes, since the node's own polls never depend on the claim, but
// an Option is the operator's, so it is refused where the operator is still
// looking.
func checkSandboxPollInterval(interval time.Duration) error {
	if err := coord.CheckLeaseTTL(coord.WorkerResource(waiterDutyName), waiterDutyTTL(interval)); err != nil {
		return fmt.Errorf("engine: a sandbox poll interval of %v needs a %v launch-node watch; "+
			"lower Options.SandboxPollInterval: %w", interval, waiterDutyTTL(interval), err)
	}
	return nil
}

// dutyTTLTicks is how many poll intervals the launch-node watch survives
// without a re-claim, and dutyTTLFloor the shortest it may ever be.
//
// Three intervals is the same "do not flap on a blip" rule the scheduler duty
// and the seat heartbeat follow: the holder re-claims every tick, so this
// rides out two consecutive slow or failed claims without the duty moving. The
// invariant is the RATIO, not any duration — a duty that cannot outlive three
// of its own ticks moves on ordinary jitter, and one that outlives many is
// time the fleet has no judge of gone launch nodes after a holder dies.
//
// The floor is for the other end: this code is driven at a sub-second cadence
// in tests, and three of those is a lease that lapses inside its own claim.
const (
	dutyTTLTicks = 3
	dutyTTLFloor = 30 * time.Second
)

// waiterDutyTTL is how long the launch-node watch survives without a re-claim.
//
// DERIVED FROM THE INTERVAL IT GUARDS, and from nothing else. It used to be
// `3 * sandbox.DefaultPollInterval`, a compile-time constant that ignored the
// configured interval entirely, and then it was capped at the seat lease TTL,
// because duties shared the seat lease bucket and the KV refused a lease
// longer than that bucket's age. The cap was wrong in its own right: a poll
// interval longer than the seat lease TTL got a duty that lapsed between two
// of its own ticks, so the watch moved to whichever peer ticked first on
// every tick. Duties now have a bucket of their own whose ceiling is
// [coord.MaxDutyTTL], so the ratio holds for every interval that ceiling
// admits, and [Engine.waiterDuty] refuses the ones it does not.
func waiterDutyTTL(interval time.Duration) time.Duration {
	if interval <= 0 {
		interval = sandbox.DefaultPollInterval
	}
	return max(dutyTTLTicks*interval, dutyTTLFloor)
}

// prepareSeat is the node's SeatReady hook: recover this seat's in-flight runs
// and start listening for their completions, BEFORE its mailbox opens. inbox is
// the attachment of the mailbox the node is about to make, which every hold of
// it is taken for until the seat's release (seatinbox.go).
func (e *Engine) prepareSeat(ctx context.Context, seat placement.Seat, epoch int64, owner string,
	inbox queue.Attachment) error {
	handle := seat.Handle
	// THE ATTACHMENT FIRST, before any step below can hold the seat's inbox,
	// and with it a person's pause hold where the seat is paused, taken
	// before the node attaches the inbox (seatpause.go).
	if err := e.acquireInbox(ctx, seat.ID, inbox); err != nil {
		return err
	}
	// THE SEAT'S OWN TOOLS FIRST, because OnAcquire's whole contract is
	// that everything the first turn needs is ready before the mailbox
	// opens. A seat that started consuming before its per-role children
	// were up would run its first turn with a surface missing exactly the
	// tools it acts through.
	// startSeatServers files the registry alongside the bridge, so the two
	// cannot disagree about which children this seat has — and returns only
	// once an apply that landed while they were starting has been folded in.
	e.startSeatServers(ctx, handle)

	if rt := e.sandbox.Load(); rt != nil {
		if err := e.prepareSeatSandbox(ctx, rt, seat, epoch, owner); err != nil {
			return err
		}
	}
	// THE SEAT IS LIVE HERE, which is the fact the live projection has
	// always had a branch for and nothing ever published: an
	// `agent_spawned` is what clears a stale `terminated`, `offline` or
	// `afk` from a seat that has moved to this node, so without it a seat
	// whose last owner went away renders as broken until it happens to do
	// some work.
	//
	// FOR EVERY SEAT, not only a sandbox node's: this sat behind the
	// sandbox step's early return, so on the ordinary node — one whose
	// company configures no providers.sandbox — no seat was ever announced
	// and every one of them stayed on whatever its last owner left behind.
	e.publishSeatLifecycle(ctx, handle, types.AgentSpawned{SeatEpoch: epoch})
	return nil
}

// prepareSeatSandbox is the seat's half of the code-work machinery: its control
// topic attached, then its detached runs recovered, BEFORE anything can
// deliver to it. Exactly once per holding, whichever path reaches it first —
// the seat's own acquisition, or the apply that brought the runtime up while
// the seat was already held; the caller holds the seat's lock either way.
//
// THE CONTROL TOPIC IS NAMED BY THE SEAT'S ID, the agent id derived from its
// handle (ADR-0013), as its inbox is.
func (e *Engine) prepareSeatSandbox(ctx context.Context, rt *sandboxRuntime,
	seat placement.Seat, epoch int64, owner string) error {

	handle := seat.Handle
	if e.sandboxSeatAttached(handle) {
		return nil
	}
	control, group := topics.AgentControl(seat.ID), topics.AgentControlGroup(seat.ID)
	if control == "" {
		return nil
	}
	// The subscription is attached BEFORE the recovery reads the seat's
	// runs, so the pass hears a completion published while it works: it serves
	// a run's box its calls again, and must not leave one open whose job is
	// over (internal/sandbox's recoverygate.go). And INSIDE the recovery's
	// gate, which the pass closes before it attaches: a delivery from here is
	// refused its claim, and handed back, until the pass is done, so none is
	// claimed and resumed while the pass reads the runs, which on a seat
	// already held (an apply bringing the runtime up) this node's admission
	// alone did not keep from happening.
	handler := queue.Handler(func(ctx context.Context, ev *events.Event) queue.Result {
		// A MEET'S START rides the control topic too, never held, and is the
		// engine's to take: it starts a turn (meetstart.go).
		if start, ok := events.DataAs[*types.MeetStart](ev); ok && start != nil {
			return e.takeMeetStart(ctx, rt, handle, ev, *start)
		}
		return controlOutcome(ctx, rt.coordinator.OnEvent(ctx, ev))
	})
	if e.controlHandler != nil {
		handler = e.controlHandler(handler)
	}
	attach := func(ctx context.Context) error {
		// BEFORE THE TOPIC ATTACHES, the starts its last holder claimed and
		// never ran are declined, so one still on its way starts nothing
		// (meetstart.go).
		e.sweepLostMeetStarts(ctx, handle, epoch)
		if err := e.backends.Queue.Subscribe(ctx, control, group, handler); err != nil {
			return fmt.Errorf("attaching the sandbox control topic: %w", err)
		}
		// ATTACHED FROM HERE, whatever recovery says: a release has to
		// detach what this call attached, and a refused seat is released.
		e.markSandboxSeat(handle, true)
		return nil
	}
	if err := rt.coordinator.RecoverSeat(ctx, handle, owner, epoch, e.inboxOf(seat.ID), attach); err != nil {
		return err
	}
	// A SEAT TAKEN WHILE A PERSON'S STOP IS ON IT ends the runs its last
	// holder left running, before its mailbox opens: the stop was the
	// seat's, not that holder's, and a run recovered here would otherwise
	// go on to its end — the one thing the person asked not to happen. Its
	// recovery opened no session for them ([Engine.reopenAgentRun]), so its
	// box has had none of the seat's tools back in between.
	if p, paused, _ := e.pauseOf(seat.ID); paused {
		e.stopSeatRuns(ctx, seat.ID, p)
	}
	// EVERY RUNNING JOB'S SESSION IS OPEN AGAIN HERE NOW ([Engine.reopenAgentRun]),
	// so the bridge may say a job it holds no session for is over — and not
	// before, or a box calling in the moment between the seat's lease and
	// its recovery would be told its live run had ended. A run the stop
	// above ended, or could not end yet, is one of those: over, as far as
	// the seat's tools are concerned.
	e.bridge.SeatReady(seat.ID)
	return nil
}

// controlOutcome is what a seat's control-topic delivery leaves with the broker,
// given what the coordinator made of it under ctx, the delivery's context.
//
// A refusal is handed back by the condition it names ([sandbox.TurnRefused]),
// never by its error: one that clears by waiting is ACKED, the coordinator
// keeping the completion and the waiter announcing the run again; a draining
// node and a seat let go of DEFER. A refusal marked [sandbox.ErrUnannounced]
// is NAKED, never acked. Nil (a run settled elsewhere, a renewal) is ACKED.
// Everything else NAKs, as the node's ([queue.NakNode]) wherever [nodesFailure]
// or a routing failure says it is not the message's. The package doc's
// sections from "A refused completion is handed back by the condition it
// names" to "Everything else on the control topic NAKs" hold the why.
func controlOutcome(ctx context.Context, err error) queue.Result {
	if err == nil {
		return queue.Ack()
	}
	var refused *sandbox.TurnRefused
	waits := errors.As(err, &refused) && refused.Condition != ""
	switch {
	case waits && refused.Condition == sandbox.Draining:
		return queue.Defer(queue.DeferDraining, err.Error())
	case waits && refused.Condition == sandbox.SeatLost:
		return queue.Defer(queue.DeferSeatMoved, err.Error())
	case waits && !storeUnheard(err):
		return queue.Ack()
	case nodesFailure(ctx, err), errors.Is(err, sandbox.ErrResumeElsewhere),
		errors.Is(err, sandbox.ErrSeatNotHeld), errors.Is(err, sandbox.ErrSeatRecovering),
		errors.Is(err, sandbox.ErrRunBetweenJobs):
		return queue.NakNode(err)
	}
	return queue.Nak(err)
}

// sandboxSeatAttached reports whether this node attached the seat's sandbox
// control topic, and markSandboxSeat records that it did or no longer does.
func (e *Engine) sandboxSeatAttached(handle string) bool {
	e.sandboxSeatsMu.Lock()
	defer e.sandboxSeatsMu.Unlock()
	return e.sandboxSeats[handle]
}

func (e *Engine) markSandboxSeat(handle string, attached bool) {
	e.sandboxSeatsMu.Lock()
	defer e.sandboxSeatsMu.Unlock()
	if attached {
		e.sandboxSeats[handle] = true
		return
	}
	delete(e.sandboxSeats, handle)
}

// prepareHeldSeats gives every seat this node already holds the code-work half
// of its preparation, when the runtime comes up after they were taken.
//
// A SEAT TAKEN BEFORE THE RUNTIME EXISTED attached no control topic and
// recovered no run: its completions would go to a topic nothing here consumes
// and a run a peer left would be polled by nobody.
//
// UNDER EACH SEAT'S OWN LOCK ([seat.Host.WithHeldSeat]), so a seat claimed or
// handed on mid-walk is prepared exactly once or not at all. A SEAT THAT CANNOT
// BE PREPARED IS HANDED BACK voluntarily ([seat.ReasonUnprepared]), so its next
// acquisition runs the whole preparation again.
func (e *Engine) prepareHeldSeats(ctx context.Context, rt *sandboxRuntime) {
	host := e.node.Host()
	// THE SEATS THEMSELVES, as the host recorded them at the claim: the
	// control topic is named by the seat's id, which the handle alone does
	// not carry.
	for _, held := range host.HeldSeats() {
		handle := held.Handle
		_, err := host.WithHeldSeat(handle, func(lease coord.Lease) error {
			return e.prepareSeatSandbox(ctx, rt, held, lease.Epoch, lease.Owner)
		})
		if err == nil {
			continue
		}
		log.ErrorContext(ctx, "sandbox_seat_unprepared", "seat", handle, "error", err,
			"detail", "the seat is handed back so its next acquisition prepares it "+
				"for code work whole")
		host.Release(ctx, handle, seatpkg.ReasonUnprepared)
	}
}

// publishSeatLifecycle announces a seat arriving on or leaving this node.
//
// LIVE-ONLY, and deliberately: placement moves seats on every rebalance, so a
// durable row per claim would fill the audit log with scheduling, not company,
// facts; hence neither type is in [events.Category]'s map.
//
// THE SEAT'S AGENT ID under `agent_id`, as every other seat-level event carries
// it and the projection keys a seat by it (ADR-0013): a handle there would put a
// seat's arrival and its first turn under two identities. Neither a handle nor
// a name can stand in for the id (a name is prose two seats may share); both
// ride along for a reader.
func (e *Engine) publishSeatLifecycle(ctx context.Context, handle string,
	payload events.Payload) {

	if e.backends == nil || e.backends.Queue == nil {
		return
	}
	role := e.seatRole(handle)
	agentID := e.seatAgentID(role)
	if role == nil || agentID == "" {
		// A HANDLE THIS EPOCH NO LONGER HAS, which is the ordinary way a
		// seat is released: the revision that removed it is already
		// current. There is no seat to key the row on, and inventing an
		// identity from the handle would make a second row for the same
		// seat.
		return
	}
	var ev *events.Event
	switch p := payload.(type) {
	case types.AgentSpawned:
		p.Agent, p.AgentHandle, p.RoleName = agentID, role.Handle(), role.Name
		ev = events.New(p, tracing.TraceOf(ctx))
	case types.AgentTerminated:
		p.Agent, p.AgentHandle, p.RoleName = agentID, role.Handle(), role.Name
		ev = events.New(p, tracing.TraceOf(ctx))
	default:
		return
	}
	ev.Source = role.Name
	// ON A BOUND OF ITS OWN ([lifecycleContext]), never a step of a stop's
	// allowance when a drain released the seat: a live screen ages a seat out
	// whether or not this lands, and the allowance is the time the seat's
	// LEASE needs to be given back.
	publishCtx, cancel := lifecycleContext(ctx)
	defer cancel()
	if err := e.backends.Queue.Publish(publishCtx, topics.Event(ev.Type), ev); err != nil {
		log.WarnContext(ctx, "seat_lifecycle_not_published", "type", ev.Type,
			"seat", handle, "error", err.Error(),
			"detail", "the live seat state keeps whatever this seat last showed")
	}
}

// releaseSeat is the node's SeatDone hook.
//
// The control subscription is DETACHED, never deleted: a completion published
// while the seat is between owners must be held for its successor, and the box
// it refers to is still real.
func (e *Engine) releaseSeat(ctx context.Context, seat placement.Seat) {
	handle := seat.Handle
	// THE INBOX'S ATTACHMENT, which the node's detach has ended: a hold asked
	// from here names none, and the queue refuses it (seatinbox.go).
	e.detachInbox(seat.ID)
	// FIRST, while the queue is reachable and before the teardown: a seat gone
	// with no event stays "working" on every dashboard.
	//
	// BESIDE THE TEARDOWN rather than ahead of it: a stream that will not
	// acknowledge holds the event for [lifecyclePublishBudget], which the
	// teardown has no reason to wait out. JOINED BEFORE THIS RETURNS, which is
	// before the lease is given back, so a peer taking over announces
	// `agent_spawned` after this node's `agent_terminated`, never before, and
	// the live projection keyed on the role never shows a running seat terminated.
	var terminated sync.WaitGroup
	defer terminated.Wait()
	terminated.Go(func() {
		e.publishSeatLifecycle(ctx, handle,
			types.AgentTerminated{Reason: "the seat was released by this node"})
	})
	// The seat's children die with its lease. The credentials in one ARE
	// that seat's identity, so a child left running would let this node go
	// on acting as a seat a peer has taken over — and the surface goes
	// with them, so nothing here can serve a turn through a dead client.
	// stopSeatServers drops the registry with the bridge, in one step.
	e.stopSeatServers(ctx, handle)
	// The seat's parks die with it too: a budget park's alarm and a
	// provider park's probe would only fire into a seat a peer now serves.
	// The detach that released the inbox dropped their holds and ended the
	// attachment each was taken for, so a park a turn asks for after it is
	// refused and records nothing, and this drops only the records
	// ([seatParks.forget]).
	e.forgetBudgetPark(seat.ID)
	e.forgetProviderPark(ctx, seat.ID)
	// AND THE RECORDS OF ITS PAUSE HOLDS, a person's and the no-model one,
	// for the same reason: the detach dropped the holds, and a record left
	// names the attachment that ended, which a later lift lifts nothing on
	// and reports lifted.
	e.forgetPauseHold(seat.ID)
	e.forgetModelHold(seat.ID)
	e.forgetCompanyHold(seat.ID)
	// AND WHAT IT READ OF THE SEAT'S HELD CONVERSATIONS: the next holder reads its own.
	e.conversations.forget(seat.ID)
	// AND THE TOOL SESSIONS OF ITS EXECUTOR RUNS, which the seat's next
	// holder serves from now on: left open here they would pin the seat's
	// surface in a process that no longer speaks for it, and every box
	// would go on talking to it — see [mcpbridge.Bridge.ReleaseSeat]. It
	// waits for no call still running on them, which is answered that it is
	// still running and runs on here, so the seat's lease is given back
	// without waiting out a call.
	e.bridge.ReleaseSeat(seat.ID)
	// AND ITS RUNS' CONNECTIONS NOT YET ON THEIR ROWS, before the lease goes:
	// the next holder collects them ([connectMarks.release]).
	e.connectMarks.release(ctx, handle, log)

	// AND THE SEAT'S WORKING INDICATORS: on a chat surface a left state is a
	// live re-assertion. A turn suspended into a detached executor leaves its
	// indicator up and resumes on whichever node holds the seat, so a node that
	// handed the seat on would keep saying "is thinking…" until the process died.
	// The clear goes out even on a cancelled drain, and a dead chat instance
	// costs seconds, not a client timeout per seat: the driver detaches and
	// bounds each request itself ([notify.StatusDriver.ClearFor]).
	e.Status().ClearFor(ctx, handle)
	e.waitsTold.forgetSeat(handle)
	e.intakes.forgetSeat(handle)
	e.carriedMail.forgetSeat(handle)

	rt := e.sandbox.Load()
	if rt == nil {
		return
	}
	// THE PARKS THE STORE HAS NOT TAKEN, once more while the lease is still this
	// node's, as one step of a stop where this is one ([seatpkg.StopStep]).
	last, done := seatpkg.StopStep(context.WithoutCancel(ctx))
	rt.coordinator.LastParks(last, handle)
	done()
	rt.coordinator.ReleaseSeat(handle)
	if e.dispatch != nil {
		e.dispatch.settled.forgetSeat(handle)
	}
	// ONLY WHAT THIS NODE ATTACHED: a seat taken before the runtime came up,
	// and handed on before its preparation reached it, has no consumer here
	// to detach.
	if !e.sandboxSeatAttached(handle) {
		return
	}
	// FORGOTTEN WHETHER OR NOT THE DETACH LANDS. A re-acquisition that
	// found the mark would skip its own attach, and if the detach did in
	// fact take the consumer down the seat would collect no completion at
	// all; attaching again beside one that survived is a second competing
	// consumer over the same coordinator, which settles each delivery once.
	e.markSandboxSeat(handle, false)
	control, group := topics.AgentControl(seat.ID), topics.AgentControlGroup(seat.ID)
	if control == "" {
		return
	}
	if _, err := e.backends.Queue.Detach(ctx, control, group); err != nil {
		log.WarnContext(ctx, "sandbox_control_detach_failed", "seat", handle, "error", err)
	}
}

// SeatHeldBySandbox reports whether detached executors hold every slot of a
// seat's cap, so it starts no new turn until one settles.
//
// Exported for the operator surfaces and for a test: the inbox screening reads
// it internally through the dispatcher's conditions, but "is this seat busy on
// code work" is also a question a dashboard asks, and answering it from a
// second place would eventually answer it differently.
//
// It is NOT "does this seat have a run waiting for an answer" — a parked run
// frees its seat by design. See [sandbox.Coordinator.SeatRuns].
func (e *Engine) SeatHeldBySandbox(handle string) bool {
	held, _ := e.sandboxSeatRuns(handle)
	return held
}

// executorRun is what one coding box is handed to reach a model beside its
// environment ([executorEnv]): the model and the credential files the backend
// seeds.
//
// THREE things reach the box, differently on purpose: the MODEL, as the entry's
// runs on this host name it; the ENTRY'S ENVIRONMENT (its env and sign-in),
// beneath the seat's; and the credential FILES, as a host-path map the backend
// seeds and writes back, since a login's refresh token rotates in the box and
// the engine host's copy must follow it.
type executorRun struct {
	model string
	// effort is the entry's reasoning effort, passed beside the model.
	effort string
	// webDenied is the entry's `web_tools: denied`, which its executor honours
	// as its runs on the engine host do ([sandbox.RunRequest.WebDenied]).
	webDenied bool
	// workflows is the entry's `workflows` ([sandbox.RunRequest.Workflows]).
	workflows bool
	// autoMode is whether the entry has auto mode on ([sandbox.RunRequest.AutoMode]).
	autoMode bool

	// logins is, by its path under the box's home, each login file the box is
	// seeded with: its engine-host source and the rule it is seeded and written
	// back by, kept together so neither is ever handed without the other
	// ([executorRun.files], [executorRun.fileRules]).
	logins map[string]boxLogin

	// loginPaths is, by every path the harness keeps a login at in a box, the rule
	// of the file there ([sandbox.Spec.LoginPaths]), whether or not the entry has one.
	loginPaths map[string]harnessprofile.FileRule

	// addressFiles is the harness's own ([sandbox.Spec.AddressFiles]).
	addressFiles []harnessprofile.AddressRule

	// naming is the harness's own ([sandbox.Spec.Naming]).
	naming harnessprofile.ProviderNaming
}

// newExecutorRun is the [executorRun] of a box run on agent, the executor-chain
// member the launch picked ([agentLauncher.member]): what the entry alone
// decides, which no wait of the launch changes.
//
// THE PICKED MEMBER, never a second resolution of the chain: the runner IS
// that member's harness, so a launch that fell back past the head gets the
// fallback's model, env and login.
func newExecutorRun(agent *harness.Provider) executorRun {
	// THE MODEL IS HANDED IN THE HARNESS'S OWN GRAMMAR (OpenCode's
	// `<provider>/<model>`, Claude Code's alias), as every other phase's run on
	// the entry gets it. No provider of the engine's declaring: a declared one
	// would shadow the vendor or base URL the entry's own calls reach.
	profile := agent.Profile()
	run := executorRun{
		model:     agent.ModelArgument(),
		effort:    agent.Effort(),
		webDenied: profile.EffectiveWebTools() == harnessprofile.WebToolsDenied,
		workflows: agent.Workflows(),
		autoMode:  agent.AutoMode(),
	}
	run.addressFiles = profile.AddressRules()
	run.naming = profile.Naming()
	run.loginPaths = map[string]harnessprofile.FileRule{}
	for _, rel := range profile.CredentialPaths {
		run.loginPaths[rel] = profile.FileRule(path.Base(rel))
	}
	if profile.CredentialStore != nil {
		run.loginPaths[executor.CredentialDocument] = profile.FileRule(harnessprofile.CredentialStoreDocument)
	}
	rules := agent.SandboxCredentialRules()
	for rel, source := range agent.SandboxCredentials() {
		run.addLogin(rel, source, rules[rel])
	}
	// A LOGIN THE HARNESS KEEPS IN ITS OWN DATABASE travels as the document its
	// export printed, mapped where the runner imports it from — the runner's
	// path, not the profile's, because the runner is what reads it
	// ([executor.Paths.CredentialDocument]).
	if doc := agent.SandboxCredentialDocument(); doc != "" {
		run.addLogin(executor.CredentialDocument, doc, agent.SandboxCredentialDocumentRule())
	}
	return run
}

// executorEnv is the environment of a box run on one entry, over the seat's.
type executorEnv struct {
	env map[string]string

	// homePaths is the integrations' variables that name the box's home, each
	// cut where it stands, which the launch joins onto the box's own beneath
	// env ([sandbox.Given.HomePaths]). Never a sign-in.
	homePaths map[string][]string

	// withheld is the seat's integration credentials kept out of env because
	// the harness signs in by their names, which the launch says.
	withheld []string

	// signIn is the agent's own part of how the run signs in.
	signIn agentSignIn

	// entryVars is the names of env the entry brings ([sandbox.Given.EntryVars]).
	entryVars []string
}

// newExecutorEnv is the [executorEnv] of a box run on agent over seat, the
// environment the seat's config assembled ([Engine.runEnvironment]), with the
// integrations' box settings beneath everything and their credentials over it.
func newExecutorEnv(agent *harness.Provider, seat runEnv) executorEnv {
	// THE SEAT'S OWN VENDOR CREDENTIALS IN ITS BOX ARE A TOOL'S, NEVER A
	// SIGN-IN ([config.Company.SeatCredentialVariables]): they win a name over the
	// entry's but never decide its env or sign-in names, since a tool token
	// named like a sign-in would strip the entry's ([entryEnv]).
	own := maps.Clone(seat.env)
	for _, name := range seat.tools {
		delete(own, name)
	}
	signIn := agentSignInOf(agent, own, seat.absent)
	entry := entryEnv(signIn)
	ours := maps.Clone(seat.env)
	for _, name := range signIn.withheld {
		delete(ours, name)
	}
	// THE INTEGRATIONS' BOX DEFAULTS LOWEST OF ALL, beneath the entry's env
	// too, and out of every sign-in judgment: a cloud CLI's region or token
	// file must never override, strip or stand in for the harness's sign-in.
	// AND THE SEAT'S OWN INTEGRATION CREDENTIALS OVER EVERYTHING, out of the
	// sign-in too, and withheld under a name the harness signs in by, where
	// the agent's tool token would become its model's credential.
	credentials := integrationsOwn(agent, seat.credentials)
	out := executorEnv{
		env:       underlay(underlay(ours, entry), integrationsOwn(agent, seat.defaults)),
		homePaths: integrationsOwn(agent, seat.homePaths),
		signIn:    signIn,
	}
	maps.Copy(out.env, credentials)
	for _, name := range seat.homeCredentials {
		if _, kept := out.homePaths[name]; kept {
			delete(out.env, name) // which would be laid over it
		} else {
			out.withheld = append(out.withheld, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(entry)) {
		_, agents := seat.env[name]
		if _, tools := credentials[name]; !agents && !tools {
			out.entryVars = append(out.entryVars, name)
		}
	}
	// AND, IN A RUN THE ENTRY SIGNS IN, its cloud's own address over what the agent
	// sets for its tools ([harnessprofile.RegionalService]).
	if signIn.entrys {
		maps.Copy(out.env, signIn.uses.Regional())
	}
	for _, name := range slices.Sorted(maps.Keys(seat.credentials)) {
		if _, kept := credentials[name]; !kept {
			out.withheld = append(out.withheld, name)
		}
	}
	return out
}

// boxLogin is one login file of an [executorRun]: its engine-host source and
// its rule.
type boxLogin struct {
	source string
	rule   harnessprofile.FileRule
}

// addLogin hands the run's box the login file at rel under its home, read
// from source and seeded and written back by rule.
func (r *executorRun) addLogin(rel, source string, rule harnessprofile.FileRule) {
	if r.logins == nil {
		r.logins = map[string]boxLogin{}
	}
	r.logins[rel] = boxLogin{source: source, rule: rule}
}

// files is each login file's engine-host source, by its path under the box's
// home ([sandbox.Spec.CredentialFiles]); nil for none.
func (r executorRun) files() map[string]string {
	if len(r.logins) == 0 {
		return nil
	}
	out := make(map[string]string, len(r.logins))
	for rel, login := range r.logins {
		out[rel] = login.source
	}
	return out
}

// fileRules is each login file's rule, by the same path
// ([sandbox.Spec.CredentialRules]); nil for none.
func (r executorRun) fileRules() map[string]harnessprofile.FileRule {
	if len(r.logins) == 0 {
		return nil
	}
	out := make(map[string]harnessprofile.FileRule, len(r.logins))
	for rel, login := range r.logins {
		out[rel] = login.rule
	}
	return out
}

// integrationsOwn is what of vars, variables an integration puts in a box, the
// box is handed: every one but a name agent's harness signs in by, since a
// cloud toggle or a token under it would switch or replace the sign-in.
func integrationsOwn[V any](agent *harness.Provider, vars map[string]V) map[string]V {
	out := make(map[string]V, len(vars))
	for name, value := range vars {
		if !slices.Contains(agent.CredentialEnvNames(), name) {
			out[name] = value
		}
	}
	return out
}

// launchSecrets is every value a launch's run environment hands its box out of
// a credential position, for the scrub of its session
// ([sandbox.Given.Secrets]): what its references resolved to, the seat's (runEnv's
// secrets, with the setup files that are one reference whole) and the entry's
// ([harness.Provider.EnvReferences]), and the value of every variable of env, the
// box's, that carries a credential ([harnessprofile.CarriesCredential]) or that
// signs the entry's harness in, written or referenced alike.
//
// BY WHERE IT CAME FROM AND WHAT IT IS NAMED, never the whole environment: the
// seat's handle and email, a base URL, a protocol's name are no secrets, and
// scrubbed by value each was lost from every kept transcript that named it.
func launchSecrets(agent *harness.Provider, run runEnv, env map[string]string) []string {
	secrets := slices.Concat(run.secrets, agent.EnvReferences(env))
	profile := agent.Profile()
	for _, key := range slices.Sorted(maps.Keys(env)) {
		if signInName(&profile, key) || harnessprofile.CarriesCredential(env, key) {
			secrets = append(secrets, env[key])
			secrets = append(secrets, harnessprofile.GitValueSecrets(env, key)...)
		}
	}
	return secrets
}

// referencedValues is what every reference in value resolved to under env —
// what the operator kept out of the document, a credential position whatever
// the variable is named — each non-empty value once.
func referencedValues(env *config.Resolver, value string) []string {
	var out []string
	for _, name := range envref.Names(value) {
		if v := env.Lookup(name); strings.TrimSpace(v) != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// entryEnv is what an entry contributes to a run's environment, beneath what
// the seat brought: its env and sign-in ([harness.Provider.SandboxEnv]),
// UNDERLAID BY NAME so what the seat names in role.sandbox.env or a step wins.
//
// LESS THE SIGN-IN THE SEAT DECLARES ITS OWN IN PLACE OF, whether or not that one
// resolved ([agentSignIn.replaces]): the company's key is never sent where the
// agent's own was to go. The rest of the entry's env (base URL, region, proxy)
// stays beneath: it says where requests go, not whom as.
func entryEnv(signIn agentSignIn) map[string]string {
	env := signIn.entry.SandboxEnv()
	maps.DeleteFunc(env, func(name, _ string) bool { return signIn.replaces(name) })
	return env
}

// signInName reports whether name is part of a sign-in of profile's harness,
// which a seat signing it in itself replaces ([agentSignIn.replaces]): a name it
// signs in by ([harnessprofile.Profile.IsSignIn]), its cloud switches and headers
// among them, and any credential-named variable
// ([harnessprofile.IsCredentialName]), such as a cloud sign-in's own key, which
// with the entry's switch gone no request of the run reads, and which would sit
// in a box whose agent runs with every permission as a company credential the
// seat's run never uses.
func signInName(profile *harnessprofile.Profile, name string) bool {
	return profile.IsSignIn(name) || harnessprofile.IsCredentialName(name)
}

// underlay adds defaults to env WITHOUT overwriting what is already there.
//
// The direction is the decision: an operator who named a variable in
// role.sandbox.env meant that value, and the engine silently replacing it
// with a resolved subscription token would override a deliberate choice —
// including the deliberate choice to point one seat's executor at a
// different account.
func underlay(env, defaults map[string]string) map[string]string {
	if env == nil {
		env = map[string]string{}
	}
	for name, value := range defaults {
		if _, declared := env[name]; !declared {
			env[name] = value
		}
	}
	return env
}

// sessionRefused decides whether a collected run is carried on because the
// session it CONTINUED was refused before the model did any work: its provider
// refused the request it made (sandbox.RunEnding.Refused), its harness refused
// to resume it (sandbox.RunEnding.ResumeRefused), no run could
// start in it (sandbox.RunEnding.Unstarted), or it no longer fits its model's
// context (sandbox.RunEnding.ContextExhausted). The collection retired it or set
// it aside, so the round is relaunched once in a session of its own.
//
// ALL OF IT MUST HOLD: a completion; a refused ending; and a job not itself
// such a relaunch, whatever refused it (once per round). A provider's refusal
// also needs a session its box said it continued (one it started leaves a
// fresh one nothing to drop; [refusedSaid]); the others' collection judged it.
func sessionRefused(ctx context.Context, in resumeInput) *runner.Refused {
	run := in.Run
	if in.Asked != nil || in.Lost != nil || run.Launch.FollowUp == sandbox.FollowUpSessionRefused {
		return nil
	}
	refused := &runner.Refused{BoxKept: run.SandboxID != ""}
	switch {
	case in.Ended.Refused && run.Launch.SessionStart == sandbox.SessionStartContinued:
		refused.Cause, refused.Said = executorkeep.LossRequestRefused, refusedMessage(in.Ended)
	case in.Ended.ResumeRefused:
		refused.Cause = executorkeep.LossResumeRefused
	case in.Ended.Unstarted && len(in.Bridged.Calls) == 0:
		// A ROUND THAT ACTED is not carried on for this, or it acts twice.
		refused.Cause = executorkeep.LossResumeUnstarted
	case in.Ended.ContextExhausted && len(in.Bridged.Calls) == 0 && !in.Ended.Wrote &&
		in.SpendGap != types.SpendUnknown:
		// ONLY WHERE THE RUN IS KNOWN TO HAVE DONE NOTHING: one that worked and
		// then filled its context is collected, its work the round's, and so is
		// one whose spend nobody read, whose zero says nothing.
		refused.Cause = executorkeep.LossContextExhausted
	default:
		return nil
	}
	log.InfoContext(ctx, "run_relaunched_fresh_session", "turn_id", run.TurnID, "seat", run.AgentHandle,
		"provider_key", run.Launch.ProviderKey, "launch_id", run.LaunchID, "session", run.SessionRan(),
		"cause", string(refused.Cause), "detail", "the session the run continued was refused ("+
			refused.Cause.Words()+"); the round is carried on once in a fresh one")
	return refused
}

// refusedSaid is the provider's message where the collected run ended refused
// and its round is NOT carried on ([sessionRefused]): what ends the turn.
func refusedSaid(in resumeInput) string {
	if in.Asked != nil || in.Lost != nil || !in.Ended.Refused || in.Refused != nil {
		return ""
	}
	return refusedMessage(in.Ended)
}

// refusedMessage is what the provider said of a refused request, as a
// diagnostic holds it ([events.Diagnostic]): the run's error, else its text,
// else that it said nothing.
func refusedMessage(ended sandbox.RunEnding) string {
	said := strings.TrimSpace(ended.Error)
	if said == "" {
		said = strings.TrimSpace(ended.Text)
	}
	if said == "" {
		return "the provider gave no message"
	}
	return events.Diagnostic(said)
}

// endingKnown is [sandbox.CoordinatorOptions.EndingKnown]: whether the entry the
// run launched on classifies how it ended (a limit, a refused sign-in), so its
// session is not what it failed on.
func (e *Engine) endingKnown(_ context.Context, run sandbox.PendingRun, ended sandbox.RunEnding) bool {
	c := e.Company()
	if c == nil || c.Models == nil {
		return false
	}
	provider, ok := c.Models.Provider(run.Launch.ProviderKey)
	if !ok {
		return false
	}
	agent, isHarness := provider.(*harness.Provider)
	if !isHarness {
		return false
	}
	_, classified := agent.EndedKind(harness.RunEnd{Error: ended.Error, Failed: !ended.Success,
		Event: ended.Event, Limits: ended.Limits, NoLimit: ended.NoLimitExit, At: ended.At})
	return classified
}

// signInReplaced decides whether a collected run is carried on because a
// credential was replaced while it ran (M8 of the Models design), answering the
// carried round or nil.
//
// A running job keeps its launch credential; if the vendor revoked it the job
// ends refused while the entry already signs in anew. Every LAUNCH reads the
// current entry, so the round is relaunched once, continuing its session.
// ALL OF IT MUST HOLD: a completion; a job not itself such a relaunch (once per
// round, so a failing credential fails the turn); a sign-in recorded at launch;
// an auth-failure ending; and a sign-in that now differs.
func (e *Engine) signInReplaced(ctx context.Context, c *Company, in resumeInput) *runner.Rotated {
	run := in.Run
	if in.Asked != nil || in.Lost != nil || run.Launch.FollowUp == sandbox.FollowUpSignInReplaced ||
		run.Launch.SignInID == "" || run.Launch.SignInID == sandbox.NoSignIn || c == nil || c.Models == nil {
		return nil
	}
	provider, ok := c.Models.Provider(run.Launch.ProviderKey)
	if !ok {
		return nil
	}
	agent, isHarness := provider.(*harness.Provider)
	if !isHarness {
		return nil
	}
	kind, classified := agent.EndedKind(harness.RunEnd{Error: in.Ended.Error,
		Failed: !in.Ended.Success, Event: in.Ended.Event, At: in.Ended.At})
	if !classified || kind != llm.KindAuth {
		return nil
	}
	current := agent.SignInID()
	if current == "" || string(current) == run.Launch.SignInID {
		return nil
	}
	log.InfoContext(ctx, "run_relaunched_signed_in", "turn_id", run.TurnID, "seat", run.AgentHandle,
		"provider_key", run.Launch.ProviderKey, "launch_id", run.LaunchID,
		"detail", "the run was refused on a sign-in that was replaced while it ran; its round "+
			"is carried on once, in its box, on the entry's new sign-in")
	// THE SESSION THE JOB'S BOX RAN, never the one its launch chose: a box
	// that could not take that one up ran one of its own, and the round is
	// carried on in that — and in none in its box where the box's word never
	// reached the job's record ([sandbox.PendingRun.SessionRan]).
	return &runner.Rotated{SessionID: run.SessionRan(), BoxKept: run.SandboxID != ""}
}
