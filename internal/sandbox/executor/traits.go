package executor

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// What the layers above ask a harness instead of its name: each an optional
// capability of the harness, read through the runner (the sandbox layer's,
// [Runner.ThreadTraits]) or looked up by the harness's name (the engine's,
// [SessionTraits]), so a harness that states none reads as zero.

// threadHarness is a [mainThreadHarness] stating what its read settles: Reads
// for the seven that count a thread, never for one that reads its summary
// alone, which a collection would otherwise ask a count it never answers.
type threadHarness interface {
	threadTraits() sandbox.ThreadTraits
}

// ThreadTraits is what the runner's harness's main-thread read settles
// ([sandbox.ThreadTraits]): zero for a harness that reads no thread, but
// Receipts for one that confirms off its session record ([recordConfirmer])
// and Memory for one whose memory is carried ([memoryOf]).
func (r *Runner) ThreadTraits() sandbox.ThreadTraits {
	traits := sandbox.ThreadTraits{}
	if h, ok := r.harness.(threadHarness); ok {
		traits = h.threadTraits()
	}
	if _, records := r.harness.(recordConfirmer); records {
		traits.Receipts = true
	}
	_, traits.Memory = memoryOf(r.harness.Name())
	return traits
}

// notesOffExplainer is a [noteReader] saying what in a box can switch its
// reading of notes off.
type notesOffExplainer interface{ notesOffWhy() string }

// NotesOffWhy is what can switch the runner's harness's reading of notes off,
// "" for a harness that says nothing ([sandbox] warns with it).
func (r *Runner) NotesOffWhy() string {
	if h, ok := r.harness.(notesOffExplainer); ok {
		return h.notesOffWhy()
	}
	return ""
}

// telemetryHarness is a harness that exports its run's OTLP to the engine's
// receiver by the environment the run is started with: Copilot's and
// OpenCode's. No other exports by what a run hands it: Claude Code only under
// CLAUDE_CODE_ENABLE_TELEMETRY, Codex only under its configuration's `otel`,
// Qwen Code and Muse Code only with their telemetry setting on, which a run
// never turns on, Kimi Code and pi read no OTEL_ variable, and the engine
// reads no span of Grok Build's or Hermes Agent's.
type telemetryHarness interface{ exportsTelemetry() bool }

// ExportsTelemetry reports whether the runner's harness exports its run's
// OTLP by the environment it is started with, which only such a runner is
// handed Crewlet's telemetry in ([sandbox] withTelemetry).
func (r *Runner) ExportsTelemetry() bool {
	h, ok := r.harness.(telemetryHarness)
	return ok && h.exportsTelemetry()
}

// sessionJudge is a harness whose continued sessions a relaunch judges.
type sessionJudge interface {
	sessionTraits() sandbox.SessionTraits
}

// SessionTraits is what a relaunch reads of the harness named harness
// ([sandbox.SessionTraits]); zero for one that states none or this build does
// not drive.
func SessionTraits(harness string) sandbox.SessionTraits {
	h, ok := harnessNamed(harness).(sessionJudge)
	if !ok {
		return sandbox.SessionTraits{}
	}
	return h.sessionTraits()
}

// launchRouted is a harness measured, on its newest release, to send a resumed
// session's calls on the route its launch hands it: a session created against
// one stub endpoint, resumed with the route moved to a second, and the resumed
// call, carrying the session's history, seen at the second (each declaration
// gives the release and numbers). Unmeasured, a harness is none, and a carried
// session continues only under the entry it ran under
// ([sandbox.EntryContinues]).
type launchRouted interface{ resumesOnLaunchRoute() bool }

// ResumesOnLaunchRoute reports whether the harness named harness is
// [launchRouted]; false for one this build does not drive.
func ResumesOnLaunchRoute(harness string) bool {
	h, ok := harnessNamed(harness).(launchRouted)
	return ok && h.resumesOnLaunchRoute()
}

// router is every runner, declaring the variables that move, sign or shape
// its requests (`copilot help environment`, a bundle read, a measurement),
// each with its [routeRole]: every one a pin fills from the entry's env
// ([Harness.Pins]) among them, and an empty list only beside the measurement
// that found none. An endpoint it declares is part of an entry's route
// (TestEveryEndpointARunnerDeclaresIsItsEntrysRoute).
type router interface{ routing() []routeVar }

// routeRole is what a variable a [router] declares does to the run's requests,
// declared beside the variable, so an endpoint is known by its declaration
// rather than its name.
type routeRole string

const (
	// roleEndpoint says where requests go: an address or host, the provider or
	// wire API that picks one, or the file that names the providers.
	roleEndpoint routeRole = "endpoint"
	// roleSigns signs them: a key, a token, a command printing one, or
	// headers, which may carry one.
	roleSigns routeRole = "signs"
	// roleShapes shapes them on the same endpoint: a model, its limits and
	// settings, the transport.
	roleShapes routeRole = "shapes"
	// roleService points one of the harness's tools at a service of its own,
	// never its model's calls.
	roleService routeRole = "service"
)

// Valid reports whether r is one of the roles above.
func (r routeRole) Valid() bool {
	switch r {
	case roleEndpoint, roleSigns, roleShapes, roleService:
		return true
	}
	return false
}

// routeVar is one variable a [router] declares, and its role: by name, or, as
// a profile's identity_env writes one, by how a harness's variable per model
// begins and a "*".
type routeVar struct {
	Name string
	Role routeRole
}

// routes is names, each declared role.
func routes(role routeRole, names ...string) []routeVar {
	vars := make([]routeVar, len(names))
	for i, name := range names {
		vars[i] = routeVar{Name: name, Role: role}
	}
	return vars
}

// routeNames is the names vars declare, in order.
func routeNames(vars []routeVar) []string {
	names := make([]string, len(vars))
	for i, v := range vars {
		names[i] = v.Name
	}
	return names
}

// mcpDeferrer is a harness that hides every MCP server's tools behind a
// search of its own once a run's servers list some number of them in all.
type mcpDeferrer interface{ defersMCPAt() int }

var _ sandbox.MCPDeferrer = (*Runner)(nil)

// DefersMCPAt is how many tools, across a run's MCP servers, make the
// runner's harness hide every one of them ([sandbox.MCPDeferrer]), 0 for a
// harness that hides none by their count.
func (r *Runner) DefersMCPAt() int {
	if h, ok := r.harness.(mcpDeferrer); ok {
		return h.defersMCPAt()
	}
	return 0
}

// runnerFloor is the one release the runner of the harness named name drives,
// its built-in profile's executor floor (harnessprofile.Executor.Floor), which
// the doctor reads too: every behaviour of the runner, and its declared peak
// ([Harness.ResidentPeak]), was measured on it. "" for Claude Code, whose
// runner drives a series (harnessprofile.Executor.Series).
func runnerFloor(name string) string {
	runner, _ := harnessprofile.ExecutorOf(name)
	return runner.Floor
}

// harnessNamed is the harness named name, nil for one this build does not
// drive.
func harnessNamed(name string) Harness {
	for _, h := range Registered() {
		if h.Name() == name {
			return h
		}
	}
	return nil
}

// artifactHolder is a harness whose runs leave files of their own in a box
// ([Runner.ClearArtifacts]), removed one by one.
type artifactHolder interface {
	artifactFiles(p Paths) []string
}

// homeKeeper is a harness whose run's script puts the run's settings into a
// file of the home's own and puts the home's back as it ends. A run killed
// first cannot, so the clear before every run, whichever harness it runs, puts
// it back ([Runner.ClearArtifacts]): homeRestore is that shell command, which
// does nothing where nothing is held.
type homeKeeper interface {
	homeRestore(p Paths) string
}

// homeMender is a harness whose run lays its entries into a file of the home's
// own and puts the home's back as it ends, and whose entries a run killed first
// leaves are taken out by name, every other entry kept, an edit made since
// included: Go, not a shell command, so it is no [homeKeeper]. The clear before
// every run, whichever harness it runs, calls it ([Runner.ClearArtifacts]); it
// does nothing where nothing is held. A record of the run's a run left lost
// ([shapeLost]) never fails it: what it then cannot take out stays, and it
// answers what, for the launch's transcript ([sandbox.HomeLeft]).
type homeMender interface {
	mendHome(ctx context.Context, box sandbox.Sandbox, p Paths) ([]sandbox.HomeLeft, error)
}

// artifactDirHolder is a harness whose runs leave directories of their own in
// a box ([Runner.ClearArtifacts]), removed whole: apart from [artifactHolder],
// since a harness may leave directories alone (Pi).
type artifactDirHolder interface {
	artifactDirs(p Paths) []string
}

// homeStager is a harness whose run writes a file of its own in the harness's
// directory in the home, which other boxes may share, under a name it draws and
// first records in the work directory: stagedGone is the shell removing the one
// that record names, run by the clear before the record goes
// ([Runner.ClearArtifacts]), a run killed outright having left both.
type homeStager interface {
	stagedGone(p Paths) string
}

// homeArtifactDirHolder is a harness whose directory in the home holds
// directories a run may have filled and no record tells from a person's: the
// clear removes each only where the one it stands in is known to lie in the
// box's home ([clearHomeDirs]).
type homeArtifactDirHolder interface {
	homeArtifactDirs(p Paths) []string
}

// homeRefuser is a harness that does not run over every home: refuseHome is why
// not over this box's, nil where it does, and writes nothing there. Asked before
// anything of the harness's runs or writes in the home ([Runner.refuseHome]).
type homeRefuser interface {
	refuseHome(ctx context.Context, box sandbox.Sandbox, paths Paths) error
}

// refuseHome is why the runner's harness does not run over box's home, nil where
// it does ([homeRefuser]).
func (r *Runner) refuseHome(ctx context.Context, box sandbox.Sandbox) error {
	if h, ok := r.harness.(homeRefuser); ok {
		return h.refuseHome(ctx, box, PathsFor(box))
	}
	return nil
}

// boxPointHarness is a harness whose box says where it compacts, which only the
// box can: its model's window and what a person set are the harness's to know.
type boxPointHarness interface {
	readBoxPoint(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk) (sandbox.BoxPoint, error)
}

var _ sandbox.PointReader = (*Runner)(nil)

// ReadBoxPoint reads, in box, where the runner's harness compacts a continued
// session's first request ([sandbox.PointReader]), charged at the harness's own
// rate ([sandbox.SessionTraits.Charge]); a mark for a harness that reads none.
func (r *Runner) ReadBoxPoint(ctx context.Context, box sandbox.Sandbox,
	ask sandbox.PointAsk) (sandbox.BoxPoint, error) {

	h, ok := r.harness.(boxPointHarness)
	if !ok {
		return sandbox.BoxPoint{Mark: sandbox.PointUnread,
			Why: r.harness.Name() + " compacts at no point its box says"}, nil
	}
	// The question starts the harness, and a launch may ask it before [Runner.Start].
	if err := r.refuseHome(ctx, box); err != nil {
		return sandbox.BoxPoint{}, err
	}
	point, err := h.readBoxPoint(ctx, box, ask)
	point.Charge = SessionTraits(r.harness.Name()).Charge
	return point, err
}

// sessionSearcher is a harness that searches the sessions its own store holds
// beside the one it runs in, which its script takes [sandbox.RunRequest.Searched]
// into: which of them a run searches, and whether it reads one a release writer
// wrote. Optional: a harness that is none is handed none.
type sessionSearcher interface {
	carrier
	sessionSearch(memory *sandbox.HarnessMemory, env map[string]string, continuing string, now time.Time) sandbox.SessionSearch
	searchesWriter(writer string) bool
}

// SessionSearch is which sessions the runner's harness searches in a run
// launched now ([sandbox.SessionSearcher]).
func (r *Runner) SessionSearch(memory *sandbox.HarnessMemory, env map[string]string, continuing string,
	now time.Time) (sandbox.SessionSearch, bool) {
	s, ok := r.harness.(sessionSearcher)
	if !ok {
		return sandbox.SessionSearch{}, false
	}
	return s.sessionSearch(memory, env, continuing, now), true
}

// TakesSearched reports whether the runner's harness searches archive
// ([sandbox.SessionSearcher]): its own, in the format it packs, of a writer it
// reads.
func (r *Runner) TakesSearched(archive sandbox.SessionArchive) bool {
	s, ok := r.harness.(sessionSearcher)
	return ok && archive.Harness == r.harness.Name() && archive.Format == s.ArchiveFormat() &&
		s.searchesWriter(archive.Version)
}

// sessionLearner is a [sessionSearcher] with a use for each session once, which
// its own memory records. Optional: any other is handed each at every launch.
type sessionLearner interface {
	learnedSessions(ctx context.Context, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom,
		since time.Time) (map[string]time.Time, error)
}

// LearnedSessions implements [sandbox.SessionSearcher].
func (r *Runner) LearnedSessions(ctx context.Context, mem *sandbox.HarnessMemory, room sandbox.MemoryRoom,
	since time.Time) (map[string]time.Time, error) {
	if s, ok := r.harness.(sessionLearner); ok {
		return s.learnedSessions(ctx, mem, room, since)
	}
	return nil, nil
}

var _ sandbox.SessionSearcher = (*Runner)(nil)

// StartsFresh reports whether the runner's harness continues no earlier
// session ([resumer]), so every launch on it starts one of its own.
func (r *Runner) StartsFresh() bool {
	c, ok := r.harness.(resumer)
	return !ok || !c.Resumes()
}
