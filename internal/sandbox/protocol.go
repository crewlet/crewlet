package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/words"
)

// log is the package's own component, bound for the backend-NEUTRAL runtime:
// the coordinator, the waiter, the manager, launch, setup, mcprender and otel.
//
// The backend binds its own (localLog) so a line names the box it came from.
// A file added here logs as plain "sandbox" unless it is backend-specific,
// which is the safe default: an over-general component is findable, a wrong
// one is not.
var log = logging.Get("sandbox")

// DefaultHome is where a box that says nothing else keeps its artefacts.
//
// Every run artefact (result, done marker, ask signal, findings) lives under
// <home>/.crewlet. Home is per SANDBOX, not global: many local boxes share one
// filesystem, and a shared home would have every run reading its neighbour's
// done marker.
//
// This is [hostbox.ContainerHome], declared beside [hostbox.InHome], which
// judges a container box's paths against it: a container box mounts its own
// box directory there, so a setup step, an image and the docs name one stable
// home whichever box it is.
const DefaultHome = hostbox.ContainerHome

// ExecResult is one shell command's outcome inside a box.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// Limits are the caps handed to a harness.
//
// Zero means UNSET for each field: the runner uses the agent's own default.
// There is no run deadline; a job runs as long as it needs, tracked to
// completion rather than timed.
//
// MaxTurns comes from the resolved [Spec] (providers.sandbox.default_max_turns
// overlaid with role.sandbox.max_turns), zero (uncapped) unless set: with no
// clock it is the one bound on a job's rounds, the operator's to choose.
//
// NO DOLLAR CAP: the fleet's token meter already post-charges a run against
// the seat's budget, and a second cap would be two disagreeing ceilings.
type Limits struct {
	MaxTurns int
}

// Handing is told of a box's login, its values and why one could not be read, before it
// goes into the box or out of it: see [Spec.Handing].
type Handing func(ctx context.Context, values []string, unread error) error

// Spec is what it takes to mint and drive one box.
//
// AN EXTERNAL HOST'S REPOSITORY IS NOT HERE. Which repository on GitHub or
// GitLab to work in is task context the executor puts in the brief; the
// harness clones it with the token the config injects. A Gitlet repository is
// here ([Spec.Repos]), because naming one is a GRANT: the run row carries it
// and the box's credential is judged by it, which a brief cannot be.
//
// There are NO CPU, MEMORY OR DISK FIELDS: a box is sized by
// providers.sandbox.local.run_args, configured once on the BACKEND.
type Spec struct {
	// Placement is WHICH configured backend runs this box. Resolved from
	// the run_in of the providers.llm entry the launch picked, over
	// providers.sandbox.default_run_in, and carried here rather than chosen
	// by the caller so the launch, the pending row and the reconnect all
	// name the same cell.
	Placement Placement

	// Harness names the runner: "claude-code", "codex", "opencode".
	Harness string

	// TurnID is the turn whose run the box is made for. A box records it in
	// its own directory, which is how its host's waiter tells a box no run
	// names any more from one a run is using, and reclaims it ([HostBox]).
	// Set by [Coordinator.Launch], never by a caller.
	TurnID string

	// Seat is the agent id of the seat whose run the box is made for, which a
	// kubernetes box is sized by (ADR-0194); empty for a check. Set by
	// [Coordinator.Launch], never by a caller.
	Seat string

	// Conversation is the conversation whose turn the box serves, "" for
	// none: a kubernetes cell keeping homes claims one only for a box whose
	// next turn may continue in it ([KubeHomes]). Set by [Coordinator.Launch],
	// never by a caller.
	Conversation string

	// SeatEpoch is the epoch of the lease the launch runs under, 0 for none: a
	// kept home several nodes reach goes to the newest lease's launch of its
	// turn ([KubeBoxes.ownClaim]). Set by [Coordinator.Launch], never by a
	// caller.
	SeatEpoch int64

	// Check is the check attempt a box with no harness is made for, as its
	// caller spells it (internal/gitlet/checkrun): recorded in the box's own
	// directory as TurnID is, so the node's check runner tells a box whose
	// attempt is over from one an attempt runs in, and reclaims it
	// ([CheckBox]). Required by [Manager.AcquireBox]; never beside TurnID.
	Check string

	// PauseTTLSec bounds a PAUSED box: how long it is held paused before
	// the reaper reclaims it. 0 means never pause — always re-seed from the
	// pushed branch instead.
	PauseTTLSec float64

	// MaxTurns caps the agentic rounds a launch may take. 0 is
	// uncapped, and is the default.
	//
	// Resolved here rather than passed alongside, because it is settled the
	// same way PauseTTLSec is — a provider default with a per-seat override —
	// and a second resolution path for the same shape of knob is how the two
	// come to disagree. [Launch] turns it into the runner's [Limits].
	MaxTurns int

	// Env is the run environment: the LLM entry's env and sign-in, the
	// generic agent identity (CREWLET_AGENT_*), the setup steps' env, and
	// role.sandbox.env — which is where an operator DECLARES an external
	// token. The engine never names a tool-specific variable itself, but for
	// Gitlet, whose access it gives every launch on a
	// node that serves it ([BoxGit], ADR-0093) — and that through the
	// launch's own environment, never this field. A launch hands the box a
	// COPY with what it minted for the job added ([LaunchRequest.RunEnv]):
	// what the box is made with and every setup step runs with, the run's
	// telemetry added at the job's start.
	Env map[string]string

	// CredentialFiles is a subscription-harness login: a path relative to the
	// box home mapped to an absolute path on the ENGINE HOST.
	//
	// The local backend seeds the files in and writes one its run refreshed
	// back — only over the very login it was seeded from, so an idle box or a
	// stale refresh never reverts a newer one.
	CredentialFiles map[string]string

	// CredentialRules is, by a path of CredentialFiles, the rule a local box
	// seeds that file and writes it back by (harnessprofile.FileRule): a mixed
	// file's login fields alone, the fields a refresh rewrites alone, and only a
	// copy of the seeded login's account. A file with none is seeded whole and
	// never written back.
	CredentialRules map[string]harnessprofile.FileRule

	// LoginPaths is, by every path under a box's home where Harness keeps a login,
	// whether or not the launch hands it one, the rule of the file there: what a
	// launch that continues in a box looks at ([Coordinator.settleLogin]).
	LoginPaths map[string]harnessprofile.FileRule

	// AddressFiles is each file of Harness's own settings under a box's home that may
	// name a sign-in's address ([Coordinator.settleAddresses]), looked at in order.
	AddressFiles []harnessprofile.AddressRule

	// Naming is how a launch names Harness's provider where nobody does
	// ([fitEnvironment]).
	Naming harnessprofile.ProviderNaming

	// Secrets is every value the launch hands the box from a credential
	// position ([HandedSecrets.Values]). A container box's home cache
	// ([Local.CreateProvisioned]) caches no step that writes one into a file,
	// and keeps no home holding one. Set by [Coordinator.Launch], never by a
	// caller, and never written into a box.
	Secrets []string

	// Issued is the names of Env whose value holds a credential issued for a while
	// ([Given.Issued]), which the box itself is made without ([Spec.boxEnv]). Env
	// holds them all the same: what judges a kept or cached home reads it whole. Set
	// by [Coordinator.Launch], never by a caller.
	Issued []string

	// Renewing answers the box's whole setup and the environment its commands run
	// with, read anew once the box runs ([Given.Renew]); on an error none of the
	// setup may run. Set by [Coordinator.Launch]; nil runs what the box was made with.
	Renewing func(ctx context.Context) ([]SetupStep, map[string]string, error)

	// Handed answers Secrets as they are now, what Renewing and Handing added among
	// them. Set by [Coordinator.Launch]; nil is Secrets.
	Handed func() []string

	// Handing is told every value of a login about to be written into the box, off the
	// very read it is written from, before the box or its records name it, and of one
	// about to be taken out; unread is why one of those could not be read, which leaves
	// what the box was handed unknown. On an error the box is left as it is. Set by [Coordinator.Launch] ([launchHanded]); nil for a box no
	// launch makes.
	Handing Handing

	// gitHosts are what the git of the box's setup steps and of its job signs in to
	// ([Given.GitHosts]), joined onto the box's home once it is known. Set by
	// [Coordinator.Launch].
	gitHosts gitHosts

	// Repos are the repositories on Gitlet this run is
	// given, each resolved at launch ([RunRepo]), at most [MaxRunRepos]. Empty
	// for a run that clones nothing from Gitlet — a repository on
	// another host is still named in the brief and reached with the
	// credentials the seat's configuration declares. [Coordinator.Launch]
	// writes them on the run's row ([PendingRun.Repos]), which is what the
	// box's credential is judged against for as long as the job runs.
	Repos []RunRepo
}

// MaxRunRepos is the most repositories one executor is given: each costs a
// clone before the harness starts.
//
// The clones run one after another, each to its own budget
// ([DefaultSetupTimeout]): eight are up to eighty minutes, past the orphan
// reaper's cutoff ([DefaultHostGrace]), so the launch keeps the box's stamp
// touched ([keepProvisioning]). Never at once: an index-pack keeps an entry per
// commit and tree (1.37 million per gigabyte of history, internal/gitlet/host's
// BenchmarkBoxClone), too much memory for a box sized for one harness.
//
// Never past gitlet.MaxRunRepos, the most a read of a run's pushes names; held
// by internal/engine's TestARunGivenItsMostRepositoriesHasItsPushesReadWhole.
const MaxRunRepos = 8

// MaxConePaths is the most directories one repository's cone names
// ([RunRepo.Paths]). A cone is a few top-level directories of a monorepo:
// sixty-four is past any build's declared reach, and it is one of the two
// figures that bound what grants add to a run's row (see [MaxConePathBytes]).
const MaxConePaths = 64

// MaxConePathBytes is the longest directory a cone names: 255 bytes, the bound
// a ref has (gitref.MaxRefNameBytes) and a single file name has on every
// filesystem git runs on (NAME_MAX); real cones come nowhere near it. It bounds
// what grants add to a run's row, which every node's completion poll reads
// whole: about 128 KiB at most.
const MaxConePathBytes = 255

// RepoAccess is what a run may do with a repository it was given. A named
// string with Valid, so a newer build's value off the row is a value rather
// than a panic.
type RepoAccess string

const (
	// RepoRead is fetch and clone.
	RepoRead RepoAccess = "read"
	// RepoWrite is those and push — whatever the seat's own grant allows,
	// which every push is decided against again.
	RepoWrite RepoAccess = "write"
)

// RepoAccesses is every [RepoAccess] this build knows.
func RepoAccesses() []RepoAccess { return []RepoAccess{RepoRead, RepoWrite} }

// Valid reports whether a is one of [RepoAccesses].
func (a RepoAccess) Valid() bool { return slices.Contains(RepoAccesses(), a) }

// RunRepo is one repository a box is given, RESOLVED WHEN THE BOX IS: the
// repository's id beside the name it had then, so a rename meanwhile cannot
// move the grant; the commit the box starts from; the branch an executor
// works on; and the cone it checks out.
//
// The json tags are a WIRE FORMAT: an executor's row carries these
// ([PendingRun.Repos]), and a node of another build reads them. A check's
// repository rides no row: its box is made, run and closed by one node.
type RunRepo struct {
	// Repo is the repository's name at launch: the directory the box is
	// given it in, and the name its URL carries.
	Repo string `json:"repo"`
	// RepoID is the repository's id, canonical: what the grant names.
	RepoID string `json:"repo_id"`
	// Base is the whole id of the commit the box starts from: an
	// executor's base, "" for an empty repository, or the one commit a check
	// measures.
	Base string `json:"base"`
	// Branch is the branch an executor works on, its ref
	// refs/heads/<branch>; "" for a check, which works on no branch.
	Branch string `json:"branch"`
	// Access is what the box may do with the repository: a check's box
	// reads it.
	Access RepoAccess `json:"access"`
	// Paths are the directories checked out (a sparse cone), at most
	// [MaxConePaths]; empty is the whole tree.
	Paths []string `json:"paths,omitempty"`
	// Change is the change an executor works on — the live change whose
	// source is Branch, which it starts from the head of — and nil for a run
	// on no change (runchange.go). An executor's alone.
	Change *RunChange `json:"change,omitempty"`
	// Open is the change an executor asked to open from Branch once it
	// finishes — at its collection, once a launch ([OpenChange]) — and nil
	// for none. An executor's alone, and only one given the repository to
	// write: a run that may push nothing delivers nothing to open one from.
	Open *OpenChange `json:"open_change,omitempty"`
}

// ValidateFor holds a RunRepo to the grammar of the box it is given to for
// purpose: a repository name (gitref.ValidRepoName), a canonical id, a base
// that is "" or a whole commit id, a valid access, and at most [MaxConePaths]
// clean cone paths ([ConePathProblem]).
//
//   - [CloneCoding]: a branch name git and Gitlet both take
//     (gitref.ValidBranch); a change it works on, by id and number; a change
//     it asks to open needs write, never beside one it works on
//     ([OpenChange.problem]);
//   - [CloneSingleSHA], a CHECK's: a base, no branch or change, read access.
//
// A value a purpose does not read is REFUSED: the caller meant another one.
func (r RunRepo) ValidateFor(purpose ClonePurpose) error {
	switch {
	case !purpose.Valid():
		return fmt.Errorf("sandbox: repository %s: %q is not a clone purpose (one of %s)", r.Repo, purpose,
			words.Or(ClonePurposes()))
	case !gitref.ValidRepoName(r.Repo):
		return fmt.Errorf("sandbox: %q is not a repository name", r.Repo)
	case !canonicalID(r.RepoID):
		return fmt.Errorf("sandbox: repository %s: its id %q is not a UUID in canonical form", r.Repo, r.RepoID)
	case r.Base != "" && (!gitref.ValidOID(r.Base) || r.Base == gitref.ZeroOID):
		return fmt.Errorf("sandbox: repository %s: its base %q is not a whole commit id", r.Repo, r.Base)
	case !r.Access.Valid():
		return fmt.Errorf("sandbox: repository %s: access %q is neither %q nor %q", r.Repo, r.Access,
			RepoRead, RepoWrite)
	case len(r.Paths) > MaxConePaths:
		return fmt.Errorf("sandbox: repository %s: a cone names at most %d directories, not %d", r.Repo,
			MaxConePaths, len(r.Paths))
	}
	for i, p := range r.Paths {
		if why := ConePathProblem(p); why != "" {
			return fmt.Errorf("sandbox: repository %s: paths[%d] %q %s", r.Repo, i, p, why)
		}
	}
	if purpose == CloneCoding {
		switch {
		case !gitref.ValidBranch(r.Branch):
			return fmt.Errorf("sandbox: repository %s: %q is not a branch name git accepts", r.Repo, r.Branch)
		case r.Change != nil && r.Change.problem() != "":
			return fmt.Errorf("sandbox: repository %s: the change it works on %s", r.Repo, r.Change.problem())
		case r.Open != nil && r.Change != nil:
			return fmt.Errorf("sandbox: repository %s: a run on change !%d asks to open another, and its branch "+
				"%s heads that one already", r.Repo, r.Change.Number, r.Branch)
		case r.Open != nil && r.Access != RepoWrite:
			return fmt.Errorf("sandbox: repository %s: a run given it to %s asks to open a change, and delivers "+
				"nothing to open one from", r.Repo, r.Access)
		case r.Open != nil && r.Open.problem(r.Branch) != "":
			return fmt.Errorf("sandbox: repository %s: the change it asks to open %s", r.Repo,
				r.Open.problem(r.Branch))
		}
		return nil
	}
	switch {
	case r.Change != nil || r.Open != nil:
		return fmt.Errorf("sandbox: repository %s: a check is given one commit and works on no change", r.Repo)
	case r.Base == "":
		return fmt.Errorf("sandbox: repository %s: a check is given one commit, and names none", r.Repo)
	case r.Branch != "":
		return fmt.Errorf("sandbox: repository %s: a check is given one commit and works on no branch, "+
			"and names %q", r.Repo, r.Branch)
	case r.Access != RepoRead:
		return fmt.Errorf("sandbox: repository %s: a check's box reads its repository, its credential "+
			"fetching and never pushing, and is given %q", r.Repo, r.Access)
	}
	return nil
}

// ConePathProblem is why p cannot be a directory of a repository's cone — ""
// when it can be one. A cone path is relative to the repository's root and
// already clean: no leading or trailing slash and no empty, "." or ".."
// component, so one directory has one spelling and none escapes the
// repository; valid UTF-8 (JSON on the run's row replaces an invalid byte); no
// control character (they break git's line-based cone file); no space at
// either end, which git trims; and at most [MaxConePathBytes].
//
// EXPORTED because .crewlet/checks.yaml names a check's cone too
// (internal/gitlet's ParseChecks): the file is held to this rule, not a second
// reading the box would refuse at setup, after the check had taken its box.
func ConePathProblem(p string) string {
	switch {
	case p == "":
		return "is empty"
	case len(p) > MaxConePathBytes:
		return fmt.Sprintf("is %d bytes, past the %d a cone's directory may have", len(p), MaxConePathBytes)
	case !utf8.ValidString(p):
		return "is not valid UTF-8"
	case strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return "holds a control character"
	case strings.HasPrefix(p, " ") || strings.HasSuffix(p, " "):
		return "begins or ends with a space, which git trims from a cone's directory, so it would check out " +
			"another one"
	case path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../"):
		return "is not a clean path inside the repository: no leading or trailing slash, and no empty, " +
			"\".\" or \"..\" component"
	}
	return ""
}

// canonicalID reports whether s is a UUID other than the nil one, spelled as
// uuid.UUID.String spells it — the one spelling a row compares byte for byte.
func canonicalID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

// RunHandle points at a detached job.
//
// PERSISTED, which is the whole point: the command id and pid go into the
// pending-run row so a later turn — or a fresh engine after a restart — can
// reconnect to a job that is still running and collect its result.
type RunHandle struct {
	CommandID string
	PID       int

	// SessionID is the harness session the job was started in, named by the
	// runner BEFORE the harness starts — the one the job continues
	// ([RunRequest.Resume]), or the id it minted for a new one — so a job
	// killed before it reported anything still names its session. The job
	// itself says which it ran ([Result.SessionID], [Result.Continued]): one
	// asked to continue a session its box neither held nor could restore
	// starts a new one instead.
	SessionID string

	// FreshSessionID is that new one: the session of its own a job asked to
	// continue SessionID starts in its place, named by the runner before the
	// harness starts as SessionID is; empty for a job that continues none.
	// With which of the two its box said it started ([LaunchRecord.SessionStart]),
	// what names the session the job ran ([PendingRun.SessionRan]).
	FreshSessionID string

	// MemoryLaunch is the digest of the box's record of what the job's launch
	// restored of its harness's memory, or of what its box's setup left there alone
	// where the seat's memory could not be read ([LaunchRecord.MemoryLaunch]); empty
	// where it recorded neither.
	MemoryLaunch string

	// TurnCap is the round cap the job's launch handed its harness
	// ([LaunchRecord.TurnCap]), 0 for none: what its collection holds the
	// requests its stream shows to ([Result.TurnCapExceeded]).
	TurnCap int

	// Straggling is how far past TurnCap the job's requests may go, its own agent
	// asking nothing more ([RunHold.Straggling]). Zero on a handle a runner's Start answers.
	Straggling int

	// BridgeUnconnected says the job's record holds no word that its harness
	// connected its bridge ([LaunchRecord.BridgeConnected]), as [PendingRun.Handle]
	// reads it for a collection: a run its harness ended without it is no
	// success, whatever it said. The zero value, a handle a runner's Start
	// answers, says nothing either way.
	BridgeUnconnected bool

	// SearchedNotWritten is each of [RunRequest.Searched] the runner could not
	// write into the box, and why, which its run does not search.
	SearchedNotWritten []executorkeep.SearchedLeftOut

	// HomeLeft is what the clear before the job's launch could not take out of
	// its harness's home, a killed run's record of it lost, which the job's
	// transcript says ([LaunchRecord.HomeLeft]); a later read takes it from
	// the record, each valid pair once.
	HomeLeft []HomeLeft

	// BridgeHolderChanged says the job is collected for another node than the
	// one that launched it: its seat moved since the launch, so a connection
	// the node serving its bridge saw may have been lost with that node before
	// it was recorded, and an unconnected run's failure says so rather than
	// that its harness never connected. False on a handle a runner's Start
	// answers.
	BridgeHolderChanged bool

	// FailureReadBy is when the collection ends its read of the run's error
	// stream for the reads after it to keep their whole budgets, on the clock
	// of the node reading the box: set from the deadline that read runs under,
	// for a read for another node the wait it carried ([failureReadBy]); zero
	// where nothing bounds it but [FailureReadWait].
	FailureReadBy time.Time

	// Reading is this node's live reading of the job ([LiveFeeds.Take]),
	// MOVED into its collection, which goes on from the event stream it
	// decoded rather than from the stream's first byte where the box still
	// holds the file it read ([Runner.Collect]); nil reads from the first
	// byte. Never persisted, and never read again once handed over.
	Reading LiveReading

	// InPasses says the job entered its harness's passes after its turn
	// ([PendingRun.JobPasses]), so its answer was whole before them: the run is
	// judged as it stood then, by the exit status its marker states and the
	// requests its stream shows, and nothing the passes met since (an end asked
	// of them, their own requests) fails it.
	InPasses bool

	// Finishing says the job is still FINISHING ([JobFinishing]) and this read
	// collects its answer alone: its harness runs on, and its script is yet to
	// pack the session. Set beside InPasses, never persisted.
	Finishing bool
}

// Review is what a harness's own review made of its run's steps ([Result.Review]).
type Review struct {
	// Refused names the steps it refused, and Unjudged those refused because it gave
	// no verdict on them, none in a run that went on unreviewed: it may have taken them
	// since. Each by its command or its tool, bounded as [Result.Scheduled].
	Refused      []string
	RefusedMore  int
	Unjudged     []string
	UnjudgedMore int
	// Unreviewed is why the run took steps without it, in words a sentence goes on
	// with, "" where each had it.
	Unreviewed string
}

// Result is one launch's outcome.
type Result struct {
	Text    string
	Success bool

	// InputTokens is the run's WHOLE prompt count, its cached share
	// included, and CacheReadTokens / CacheWriteTokens are the share of it
	// the provider's prompt cache served and stored — the same convention
	// every engine provider reports on its completion, so a launch's
	// tokens fold into the spend rollup beside the phases the engine ran
	// itself. A breakdown, never an addition: the total is input + output.
	InputTokens      int
	OutputTokens     int
	CacheReadTokens  int
	CacheWriteTokens int
	CostUSD          float64

	// OutputBeside is how much of OutputTokens was written beside the run, in a
	// session that is none of its own (a plugin's of its harness's, or the
	// harness's own work): charged with it, and no sign that its model answered it
	// ([Result.wrote]).
	OutputBeside int

	// SpendGap is how the spend above falls short of what the run spent, where
	// its runner could not read it whole: unknown (no figure, the counts zero)
	// or cut (a lower bound). Zero where it read it whole, and on a result from
	// an older build, which marks none. SpendGapWhy is which read fell short,
	// one of Crewlet's own phrases ([types.SpendGapWhy]).
	SpendGap    types.SpendGap
	SpendGapWhy types.SpendGapWhy

	// SpendGapExpected says the gap is what the run's own stop or a message to it
	// makes, which asks nothing of anybody ([Result.gapJudged]). Set by the read of
	// the box, never by a runner, and carried to the node that collects.
	SpendGapExpected bool

	// SubagentGap says the run ended without a sub-agent's answer reaching its
	// main agent (cut), or that its records could not say (unknown):
	// the run's answer is then not the whole of its work, whatever it says
	// ([types.SubagentGap]). Set by a runner's collection off its harness's own
	// records, and unknown by the coordinator for a box nobody read; zero on a
	// result from an older build, which marks none.
	SubagentGap types.SubagentGap

	// ShellsStopped names the shells the run's harness left running in the
	// background, which ended with the run before they finished, as its records
	// name them (the command where they hold one, else the task's id), bounded
	// by [BoundShells], ShellsStoppedMore counting the rest. Set by a runner's
	// collection, and only for a run that ended on its own ([withoutShells]):
	// one the engine ended says it was cut short. No mark: the answer is the
	// main agent's whole, the shells' results only absent from it.
	ShellsStopped     []string
	ShellsStoppedMore int

	// Scheduled names the jobs the run scheduled in its harness's own
	// scheduler that were still pending as it ended, by schedule and prompt,
	// which a later run may fire where its harness keeps them; TimedOut names the work its
	// harness's own time limit stopped before it finished. Each bounded as
	// [BoundShells] bounds a shell's name, its More counting the rest, and set
	// by a runner's collection off its harness's records; the run's report
	// says both ([harnessLeftText]). No mark: neither is missing from the
	// answer unsaid, its agent was told of a stop, and a job is the run's own.
	Scheduled     []string
	ScheduledMore int
	TimedOut      []string
	TimedOutMore  int

	// Folded names the jobs of its harness's own scheduler whose fire its
	// harness folded into the turn of a note the engine gave the run, by
	// schedule and prompt: the agent read the prompt there, and no turn of the
	// job's own ran. Dropped names the other jobs due then whose fires the
	// harness may have dropped as it did so, and DroppedUnnamed says it may have
	// dropped others the runner could not name. Bounded and set as [Scheduled];
	// the run's report says them ([harnessLeftText]). No mark: the agent was
	// not asked to act on them, and a job is the run's own.
	Folded         []string
	FoldedMore     int
	Dropped        []string
	DroppedMore    int
	DroppedUnnamed bool

	// Review is what its harness's own review made of the run's steps
	// ([RunRequest.AutoMode]), set by a runner's collection off its harness's
	// records; the run's report says it ([harnessLeftText]). No mark: the agent was
	// told of a refusal, and may have been let take the step since.
	Review Review

	// NotesKept names, by the hook and what it said, each person's note its
	// harness's own hook kept from the agent: the note was not delivered, and
	// the run went on, as the hook is the person's own. Bounded and set as
	// [Scheduled]; the run's report says them ([harnessLeftText]). No mark: a
	// block that cut the agent's work short says so in its entry, and fails
	// the run where no later turn carried that work on (Qwen Code's drained
	// note and Codex's, internal/sandbox/executor's qwenEvents and codexEvents).
	NotesKept     []string
	NotesKeptMore int

	// SessionID is the harness session the run worked in, as its harness reported it
	// or, where it reported nothing — or nothing shaped as a harness's session
	// id — as the run's script recorded it before the harness started.
	SessionID string

	// Continued says the run continued the session it was asked to
	// ([RunRequest.Resume]): its box held that session, or restored it from
	// the archive carried into it ([RunRequest.Carried]), and the harness took it
	// up. False for a run that started a session of its own — one asked to,
	// and one whose script found the session neither in its box nor
	// restorable, which starts a new one under another id and says why
	// ([Result.FellBack]) rather than let its harness create an empty session
	// under the old id and answer the brief as if it remembered.
	Continued bool

	// FellBack says why a run asked to continue a session started a new one
	// in its place, in the words its script said it in on its error stream —
	// the session was not in its box and none was carried in, the box's harness
	// is older than the release that continues a carried one, the archive
	// carried in could not be restored — so whoever reads what the run did
	// learns why it began again rather than finding a new session id alone.
	// "" for a run that continued its session, and for one asked to start
	// one. ONE SENTENCE, redacted and cut to [MaxFellBackBytes] where the
	// runner reads it and again as the launch's record is published
	// ([BoundFellBack]): the line it is read from is a file in the box.
	FellBack string

	// FellBackRefusal is the loss under which the run's script refused the
	// session before its harness started, where it fell back for that
	// ([Result.FellBack], [ResumeRefuser]): its verdict's loss in place of
	// [executorkeep.LossRestoreFailed] ([finalNotContinued]). "" where the
	// script refused none. The box's word, as its runner's own loss.
	FellBackRefusal executorkeep.Loss

	// SearchSkipped is each of [RunRequest.Searched] the run's script did not
	// take into its harness's store, by session id, and why: the box's word,
	// read off its record, each id one a harness mints and each why one this
	// build names, at most [executorkeep.SearchedMaxSessions].
	SearchSkipped []executorkeep.SearchedLeftOut

	// SearchUnremoved is why the run's script could not delete from its
	// harness's store the sessions an earlier run in the box took in that this
	// run was not handed, or holds changed, so it built the store again from
	// the run's own session: the box's word, unbounded here and held to its
	// bound where the record is published. "" where it deleted them, or none.
	SearchUnremoved string

	// HarnessVersion is the release of the harness that ran, as its `--version` gave
	// it ("2.1.310"), read by the run's script in the box; "" where it
	// recorded none this build can read, one longer than the executor log
	// records a release at included.
	HarnessVersion string

	// Captured is the run's session as its box packed it when the harness
	// exited, to be carried into another box ([SessionArchive]); nil where
	// the box holds none — a run killed before its harness exited, a harness that
	// wrote no session, a box without the tools to pack one, which the run's
	// error stream says.
	Captured *SessionArchive

	// HarnessCutOff says the run's harness did not exit cleanly: its exit
	// status was other than 0 — a signal's, its memory limit's, a crash's —
	// or its box recorded none. The run's script packs the session after the
	// harness exits whatever its status (Captured), so a session it packed
	// after a harness that was killed may end mid-record, its last call with
	// no result, as one the engine packs of a job still working does
	// ([SessionCapture.Interrupted]). Of a job asked to end its harness's passes
	// ([RunHandle.InPasses]) it is judged on the status its turn ended with.
	HarnessCutOff bool

	// ScriptFinished says the job's wrapper recorded its exit status, which it
	// does once its script is over: a job killed with its wrapper, or gone with
	// its host, leaves none. Set by the runner.
	ScriptFinished bool

	// MemoryKills is how many processes the kernel killed for memory in the
	// job's memory domain while its harness ran, and MemoryBytes the domain's
	// ceiling, both 0 where it killed none or kept no count. OutOfMemory is a
	// run whose harness was one of them: it ended at its box's memory
	// ceiling (types.ExecutorErrorOutOfMemory). Read off the box, so a run
	// that forges it costs only its own conversation, which a person releases.
	MemoryKills int64
	MemoryBytes int64
	OutOfMemory bool

	// JobEnd is how the job was ended on request, as its script recorded it
	// ([JobEnder], internal/sandbox/executor's Paths.JobEnded): a harness told
	// to stop, one killed past its grace, or a request that came before the
	// harness started; "" for a job nobody asked to end, and for a word this
	// build does not know. A run ended so did not finish, whatever it wrote:
	// it never reads as a success, and its failure says first that it was
	// ended.
	JobEnd JobEnd

	// AskedPastHarness says the request JobEnd records was the launching node's
	// poll's, its script past its bound after a harness of its had finished
	// (closing.go). Set by the read of the box, never by a runner, and carried
	// to the node that collects, which could not tell it from a cap's.
	AskedPastHarness bool

	// EndedAtDeadline says the read judged the job it ended ended at its turn's
	// deadline: recorded so, or past it on the fleet's clock as the read began.
	// Set by the read of the box, never by a runner, and carried to the node
	// that collects: ONE JUDGMENT of the end ([engineEndOf]), never made again at
	// a later clock reading, where a deadline passing mid-collection would turn
	// an end the read kept a question for into one that withdraws it.
	EndedAtDeadline bool

	// Withdrawn is the question a collection withdrew ([RunHold.Withdrawn]) from
	// a run read at no engine's end, a job that finished by itself: said in the
	// run's report ([runReport]), as an ending's note says it at every other end
	// ([cutShort]), so the seat is told whatever the person was. Set by the
	// collection, never by a runner.
	Withdrawn string `json:"withdrawn,omitempty"`

	// Passes is how the job's passes after its turn ended, as its box recorded
	// them ([PassReport]), read by the collection at OVER; nil for a job that
	// ran none or left none. Set by the runner.
	Passes *PassReport `json:"passes,omitempty"`

	// Kept is what the read that collected this result kept of the job's
	// session ([Coordinator.takeCapture]), made on the node whose host the
	// box is on and carried back with the result to whichever node collects,
	// for the launch's own record; nil where nothing was taken. Set by the
	// coordinator, never by a runner.
	Kept *SessionKept

	// HarnessEnd is how the job's harness ended, as the read that collected
	// this result found it ([LaunchRecord.HarnessEnd]): recorded on the job's
	// record by that read, on the node whose host the box is on, and carried
	// back with the result for the claim it collects for, which was read
	// before the record was written ([Coordinator.collectClaimed]). Set by the
	// coordinator, never by a runner; empty from a host of an older build,
	// which is never read as an own run.
	HarnessEnd HarnessEnd

	// HoldSaid is the newest note of the hold its agent was given, by its number:
	// the run's own stream where its harness says it there, and its record of
	// tries ([HoldTries.Given]), read only for a run whose answer was said while
	// it was held and not yet reported taken: what tells an answer the agent had
	// from one it never saw, so a run is never both told and resumed with it
	// (ADR-0213). Zero, from a host of an older build too, is no note given.
	HoldSaid int `json:"hold_said,omitempty"`

	// LastRequest is what the newest request of the session the job's box ran
	// carried, as the run's own account measured it once the job was over
	// (internal/sandbox/executor: Claude Code's event stream, OpenCode's
	// session message list asked as the job ends): recorded on the job's record
	// with HarnessEnd, in that read's one write ([LaunchRecord.Context]), for a
	// relaunch that continues the copy the box holds, whose floor is that
	// context with its brief. Set by a runner's collection, beside its result;
	// zero where it measured none, and from a host of an older build, whose
	// collection reads none, which leaves the record the measure carried along
	// the copy's lineage.
	LastRequest RequestMeasure

	// FirstRequest is what the run's own first request carried, off the same
	// account: what the session a continued run was handed came to, its message
	// with it ([PendingRun.shortResume]). Zero where it was not measured, for
	// every harness but Claude Code, and from a host of an older build.
	FirstRequest int64 `json:"first_request,omitempty"`

	// ShortResume is how many tokens fewer than the session had last carried that
	// first request held, zero where it held as many or nothing says
	// ([PendingRun.shortResume]). Set by the read of the job's box, never by a
	// runner, and handed to the node that collects the run, which may be another.
	ShortResume int64 `json:"short_resume,omitempty"`

	// ReportedWindow is the context window the run's harness reported holding
	// its model to: Claude Code's main thread's model's, any other's least. 0
	// where it reported none: a run that printed no result, a release that
	// writes no per-run figures, a harness that states none. The collected
	// record states it (types.ExecutorCollected's ContextWindowTokens), and
	// nothing decides by it. Set by a runner's collection, beside its result.
	ReportedWindow int64

	// ResumedCount is what its harness counts the copy of the session the
	// job's box holds at before its next request, as the read that collected
	// this result found it in one read of the job's main thread
	// ([Coordinator.readMainThread]): recorded on the job's record with
	// HarnessEnd, in that read's one write ([LaunchRecord.ResumedCount]), and
	// carried back for the claim it collects for. Set by the coordinator, never by a runner; nil where the
	// read asked no count (a stop's, a loss's, a job whose runner reads no
	// thread, [asksMainThread]), and from a host of an older build, which
	// reads as a copy that may compact.
	ResumedCount *ResumedCount

	// CountAnchor is what the reply ResumedCount rests on was made under, off
	// the same read: recorded beside the count on the job's record
	// ([LaunchRecord.CountAnchor]) and carried back with it. "" where it needs
	// none or none was read, and from a host of an older build.
	CountAnchor string

	// NextRequest is the harness's own estimate of the next request of the
	// copy the job's box holds, as the read that collected this result found
	// it in the same read of the job's main thread as ResumedCount: recorded
	// on the job's record with HarnessEnd, in that read's one write
	// ([LaunchRecord.NextRequestTokens]), and carried back for the claim it
	// collects for. Set by the coordinator, never by a runner; zero where the
	// read made none, and from a host of an older build, which leaves the
	// record what it held.
	NextRequest NextRequest

	// Turns is how many provider calls the run's harness says it made — each
	// one a call the engine neither made nor saw — and zero where it reported
	// none: the launch's own record counts them as its calls
	// (tokens.LaunchCalls), and a run whose harness said nothing as one.
	//
	// AS REPORTED, never estimated: where the harness states each request
	// (Copilot CLI, Muse Code, Grok Build), every one, a subagent's included,
	// as its spend is; where it states one count, that count (Claude Code's
	// `num_turns`). OpenCode's stream carries no count a reader can trust —
	// 2.0 prints `step_start` for some steps and not others — so it reports
	// none.
	Turns int

	// DeliveredRefs are the branches and pull or merge requests the run
	// reported delivering, in its report's order: the `Delivered:` lines it
	// wrote, or the pull-request URLs its prose holds where it named none.
	// They are DISPLAY and a reminder — the launch's own record and the run's
	// report its reviewer reads carry them — and nothing judges a turn on
	// them: whether a turn reached anybody is the engine's own record of the
	// calls it made ([github.com/crewlet/crewlet/internal/agent/turn]).
	//
	// A runner hands them on AS THE ACCOUNT WROTE THEM, byte for byte: the
	// coordinator holds them to what the record can carry, for every runner
	// alike — redacted, deduplicated, valid UTF-8 and within
	// [MaxDeliveredRefBytes] — and it can only judge the bytes it is given.
	DeliveredRefs []string

	// DeliveredRefsElided is how many more refs the run reported than its
	// record lists: the refs past [MaxDeliveredRefBytes], and any that is not
	// valid UTF-8, which the record's JSON would turn into another ref. Set
	// by the coordinator.
	DeliveredRefsElided int

	// Pushed are the refs the run moved on Gitlet, read from the push rows
	// Gitlet wrote under its launch ([RunPushes]): per repository, in the
	// order first pushed, held with the run's own refs to
	// [MaxDeliveredRefBytes] ([boundPushed]). PushedElided is how many more
	// the record names. PushedUnread is why the record could not be read: set,
	// the pushes are UNKNOWN, and an empty Pushed never means "none".
	//
	// The ENGINE'S account of delivery, unlike the run's own `Delivered:`
	// lines, which a box writes as it likes. Set by the coordinator, never a
	// runner: whatever a runner put here is replaced at the collection.
	Pushed       []PushedRef
	PushedElided int
	PushedUnread string

	// Opened is what became of each change the run asked to open
	// ([RunRepo.Open]), in the order it was given its repositories: opened
	// at this collection, one its branch already headed, or why none was
	// ([OpenedChange]). Set by the coordinator from the engine's account
	// ([RunPushes.Changes]), as Pushed is, and never by a runner.
	Opened []OpenedChange

	Error string

	// ContextExhausted says the run ended because its conversation no longer
	// fits the model's context, as its harness named the cause: Claude Code's
	// terminal reason `prompt_too_long`, OpenCode's ContextOverflowError,
	// Codex's `context_window_exceeded`. It is what tells such a run from every other failed one on its record
	// (types.ExecutorErrorContextExhausted), and no later launch continues the
	// session it ran ([ranOutOfContext]). Read only on a run that did not
	// succeed. The box's word: a run that forges it costs only its own
	// conversation's session, whose transcript it could spoil anyway.
	ContextExhausted bool

	// RequestRefused says the run ended because its provider refused the
	// request the harness made as it was built (an invalid tool definition, a
	// message the session carries that the provider no longer takes): what the
	// same session sends again on every launch. It names such a run on its
	// record (types.ExecutorErrorRequestRefused), and no later launch continues
	// the session it ran ([requestRefused]). Read only on a run that did not
	// succeed, and the box's word, as ContextExhausted is.
	RequestRefused bool

	// ResumeRefused says the harness refused to resume the session the run
	// continued, before it made a model request: what every later launch of
	// that session meets again, so none continues it ([resumeRefused]) and its
	// record says so (types.ExecutorErrorResumeRefused). Set only by a runner
	// that reads the refusal as its releases were measured to say it: every one
	// whose harness refuses rather than start an empty session
	// (internal/sandbox/executor's resumeRefuser). Read only on a run that did
	// not succeed, and the box's word, as ContextExhausted is.
	ResumeRefused bool

	// ResumeWithheld says the harness refused to resume the session for what a
	// person can undo, a key put back say: a run that is NotStarted, and never with
	// ResumeRefused. It alone sets the session aside, as the second in a row that
	// did not start does (unstarted.go), and a session set aside is still there for
	// the launch that can go on in it.
	ResumeWithheld bool

	// NotStarted says the run's harness exited on a failure of its own and is
	// KNOWN to have ended before its turn began: its stream shows nothing past
	// what comes before one, and its count, read whole, no request, or its script
	// ended before it asked its harness for anything (SessionUnasked). NEVER JUDGED
	// BY THE REQUESTS ALONE, which most harnesses show only once answered, so an
	// outage would read as a run that did not start. False where any of it is not
	// known. What counts against the session it was to run in (unstarted.go).
	NotStarted bool

	// SessionUnasked says a run that is NotStarted ended in its own script, or is
	// not known to have got past it, before its harness was asked for the session:
	// a home that could not be prepared, a file that could not be written. It says
	// nothing of the session, so it does not count against it (unstarted.go).
	SessionUnasked bool

	// ModelUnreached says a run that is NotStarted ended because nothing answered at
	// its model's address, in its harness's measured words
	// (internal/sandbox/executor's modelUnreacher): no fault of its session.
	ModelUnreached bool

	// RoundCapped says the run ended on the round cap its launch handed it
	// before it finished, within it (types.ExecutorErrorMaxTurns): the
	// collection's verdict on a run StoppedAtCap whose count is not past the
	// cap. Read only on a run that did not succeed.
	RoundCapped bool

	// StoppedAtCap says the run's own enforcer of that cap, its harness's or
	// its runner's, stopped it there: Claude Code's `error_max_turns`, Kimi's
	// driver's cancel. Set by a decoder alone and kept whatever the count says,
	// so a gap the stop made reads as expected ([Result.gapJudged]) on a run
	// past its cap too.
	StoppedAtCap bool

	// TurnCapExceeded says the engine's count of the run, off its stream or
	// the record that replaces it, shows more agent steps than the round
	// cap its launch handed it ([RunHandle.TurnCap],
	// types.ExecutorErrorTurnCapExceeded): whatever held the cap in its box
	// did not, so the run fails whatever it reported. Set by the runner's
	// collection, never a decoder, from the engine's own cap; and by the
	// collection of a run its turn cap's watch ended ([endedAtTurnCap]).
	TurnCapExceeded bool

	// Unbridged says the run's guard stopped it because another MCP server
	// served, or would have served, a call under a name of Crewlet's own
	// server's: a failure no report the run left (its findings file) turns
	// into a success, since what it did ran without its seat's tools. Set by
	// a runner's decoder from its guard's own line, never from the model's.
	Unbridged bool

	// Event is how the harness said its run ended IN FIELDS, beside the words of
	// Text and Error: its own terminal event, verbatim — Claude Code's
	// result line, whose `api_error_status` names a spent plan however the
	// sentence beside it is worded. It is what an executor's ending is
	// classified by first, as a call's is (harness.Provider.RunEnded), and
	// nothing else reads it. Set on a run that did not succeed, by a harness that
	// prints such an event; empty otherwise, and wherever the line is past
	// [MaxRunEventBytes] ([boundBox]).
	Event string

	// Limits is the run's last limit report line, verbatim, read by
	// harness.Provider.RunEnded; empty past [MaxRunEventBytes] ([boundBox]).
	Limits string

	// NoLimitExit says the run did not end on its vendor's limit, so its ending
	// reads as none whatever its words say: a box file the model can write could
	// spell one, and so could the brief a hook refused. Set by a runner that
	// knows the exit status its harness ends a run with on one (Qwen Code's 173),
	// or reads that the run asked its model nothing (Claude Code's `num_turns` 0)
	// or that a hook ended it (Codex's, as its note helper heard); never by one
	// that does neither, whose endings read as they always have.
	NoLimitExit bool

	// Transcript is the agent's activity log — what it said, each tool it
	// called and the first line of what it ran — rebuilt from its own
	// output, or its stderr where the harness streams nothing better. It is the
	// observability surface for an agent that emits no telemetry of its
	// own. A runner returns it redacted, whole up to the most the engine
	// reads one text whole and past it as the record keeps it; the
	// coordinator holds it to the record's bound ([fitResult])
	// and redacts it again at publish.
	Transcript string

	// TranscriptElidedLines and TranscriptElidedBytes are how much of the
	// transcript's middle the record's bound left out: whole lines, and
	// every byte not kept. Zero for a transcript kept whole. Set by a runner
	// that bounded the transcript as it read it, and added to by the
	// coordinator ([boundBox]).
	TranscriptElidedLines int
	TranscriptElidedBytes int

	// Steps is the run's steps that failed or were made over and over
	// ([runstep]), oldest first, and StepsDropped how many more it left out:
	// counted off the run's whole stream, so the transcript's bound hides none.
	// Set by a runner that reads its harness's calls, held to the list's bounds
	// again where the box is read ([boundBox]), and kept for the round's review
	// ([PendingRun.RoundSteps]).
	Steps        []runstep.Step
	StepsDropped int

	// ModelAnswered says the run's stream shows its model's own words or a tool
	// call, its harness's own tools' included: the one sign that it answered where
	// the run was killed before its harness stated its tokens, as eight of the
	// eleven do only at their end (unstarted.go). Never the harness's words for a
	// request that was refused.
	ModelAnswered bool

	// Withheld is every piece the collection refused or did not show, for
	// the node that read the box to count ([CoordinatorOptions.Collects]);
	// never sent on, so each is counted once, where it was read.
	Withheld []Withholding `json:"-"`
}

// usageFloored is r with every count of what the run spent made non-negative,
// and whether any had to be.
//
// A RUN REPORTS ITS OWN USAGE, parsed out of the harness's last line of
// output — and that line is printed inside a box the run's own agent can run
// any command in. A negative count there is a REFUND: the charge would
// subtract it from the seat's budget counter, and the launch's record from
// every rollup that sums it, so a run could buy itself headroom by printing a
// number. Nothing a run spends is negative, so a negative count is read as
// nothing spent, and the caller says so. Floored where every collected result
// enters the coordinator, so every backend's parser is covered by one rule.
func (r Result) usageFloored() (Result, bool) {
	floored := false
	floor := func(n *int) {
		if *n < 0 {
			*n, floored = 0, true
		}
	}
	floor(&r.InputTokens)
	floor(&r.OutputTokens)
	floor(&r.OutputBeside)
	floor(&r.CacheReadTokens)
	floor(&r.CacheWriteTokens)
	floor(&r.Turns)
	if r.CostUSD < 0 {
		r.CostUSD, floored = 0, true
	}
	return r, floored
}

// Sandbox is one live, isolated execution environment.
type Sandbox interface {
	// ID is the provider's handle for this box, and what a reconnect needs.
	ID() string

	// Home is the absolute path this run's artefacts live under. A property
	// rather than a constant — see [DefaultHome].
	Home() string

	// Exec runs cmd to its end in a shell of the box's, WHATEVER ITS LENGTH: a
	// command names the home's paths as often as it has to, and a home may be long.
	Exec(ctx context.Context, cmd string, opts ExecOptions) (ExecResult, error)

	// StartBackground launches a detached process and returns its handle
	// immediately. The job keeps running after the caller's turn ends and
	// writes its result to a file a later collect reads. Its cmd is one
	// argument, which Linux takes under 128 KiB of: a longer one goes by a file.
	StartBackground(ctx context.Context, cmd string, opts ExecOptions) (string, error)

	// Job reports what is known of the background job whose handle
	// StartBackground returned: still running, ended, or lost with the
	// engine process that last saw it running ([JobState]).
	//
	// ASKED OF THE BOX, because only the backend knows what its handle
	// names. In a container it is a pid in the box's own namespace, which
	// nothing but the box's work can hold. On the engine host it is a host
	// pid the kernel hands to any process once the job is gone, so a probe
	// taking it on trust would read a stranger as the job and hold a dead run
	// open. An error means the box could not be asked, which proves no
	// answer.
	Job(ctx context.Context, commandID string) (JobState, error)

	// EndJob asks the job commandID names to END: SIGUSR1 to script, ONE
	// process of it, the pid the run's script recorded (executor's
	// Paths.JobScript), which ends its harness and packs its session as its
	// own exit does ([JobEnder]); not SIGTERM, which a teardown sends every
	// process, and an end needs them alive to pack through. An empty
	// commandID is the box's last job, for a start that failed once its job
	// began. [ErrNotJobProcess] where script is no living process of the job:
	// on the engine host, no member of the group recorded now, checked
	// engine-side ([procgroup.Leader.SignalMember]) since the pid is the job's
	// word and it runs as the engine's user; in a box, no such pid in its
	// namespace. A pid below 2 is refused unsent (1 is init). Other errors:
	// box not askable.
	EndJob(ctx context.Context, commandID string, script int) error

	// KillJob ends every process of the job commandID names and KEEPS the box
	// and its files for the read that follows: SIGTERM (and SIGCONT),
	// [JobStopGrace], SIGKILL, [JobStopGrace] for the kernel ([JobKillWait]).
	// On the engine host through the job's supervisor; in a container or a pod
	// by the sweep (sweep.go), which spares the box's main process, every exec
	// of the engine's and what a setup command left.
	// NEVER A PART OF THE JOB FOR THE WHOLE: a box that cannot tell the job's
	// processes signals nothing and answers [ErrJobUnidentified]. Killing the
	// first process alone leaves its children (script, harness) running, yet it
	// is what [Sandbox.Job] answers by, so a working job would read as ended. A
	// job already over still has what it left ended; other errors: box not
	// askable, or processes the kernel did not take.
	KillJob(ctx context.Context, commandID string) error

	// WriteFile puts content at path whole, by REPLACING the file: staged under
	// a fresh name beside the path and renamed over it, so a process reading
	// meanwhile (a git credential helper reading the token file the completion
	// poll keeps current) finds the old file or the new one, never a
	// part-written one. A failed write removes what it staged, or says it could
	// not. The new file has the mode the backend gives every file.
	//
	// The local backend replaces only a regular file, or puts one where
	// nothing is, and refuses anything else with [ErrNotRegularFile], leaving
	// it as the box made it: the rename writes through no link, and a named
	// pipe is never opened to be waited on.
	WriteFile(ctx context.Context, path string, content []byte) error

	// WriteStream puts what content yields at path whole, exactly as
	// [Sandbox.WriteFile] puts a byte slice there (staged and renamed, with the
	// same refusals), for content the engine must not hold in memory: a
	// harness's session archive from the object store, which grows with it.
	//
	// READ ONCE, A PIECE AT A TIME, and only while ctx lasts. A source that
	// fails part way fails the write and leaves the file as it was, so an
	// archive cut short is never read as whole. The write never closes
	// content, and no Read starts after it returns, but one in flight then
	// (an exec copying it: a kubernetes box's, or a container box's script
	// beyond its home) may finish later, its bytes dropped: the caller must
	// not reuse or change content's source until that Read ends.
	WriteStream(ctx context.Context, path string, content io.Reader) error

	// ReadFile reads a file the engine means to read WHOLE (a report, question,
	// marker, result line) and REFUSES one past [MaxFileBytes]
	// ([ErrFileTooLarge], a [*FileTooLargeError] naming the cap) rather than
	// return a first part, because a clipped report reads as a finished one.
	// Empty on missing: polling for an unwritten marker is not an error.
	//
	// NEVER FOR A MACHINE STREAM: a harness's event log and stderr grow with
	// the run, so they use [Sandbox.OpenFile], [Sandbox.ReadTail],
	// [Sandbox.OpenTail] or [Sandbox.OpenRange]. A non-regular file is refused
	// with [ErrNotRegularFile] by the local backend, for every read: opening
	// one could block.
	ReadFile(ctx context.Context, path string) ([]byte, error)

	// OpenWhole opens a file [Sandbox.ReadFile] would read whole, for a
	// reader that weighs it before reading (a collection holding the node's
	// answer budget): at most the bytes it held when opened, with that size,
	// read from the one open, so a file renamed over it after cannot swap in.
	// Past the whole-read cap it is refused as ReadFile refuses it, its
	// [*FileTooLargeError] naming the size, and nothing stays open; missing is
	// nothing and 0. Its body tells what became of the file since the open
	// ([ChangeOf]). The caller closes it.
	OpenWhole(ctx context.Context, path string) (io.ReadCloser, int64, error)

	// OpenFile streams a file front to back, for a MACHINE STREAM decoded
	// once in bounded memory: a harness's event log, read at
	// collection a line at a time. Nothing is refused for its size, since
	// the reader holds one piece at a time and decides itself what to keep.
	// A missing file is a reader that yields nothing, as ReadFile's empty
	// answer is; its body tells what became of the file since the open
	// ([ChangeOf]). The caller closes it.
	OpenFile(ctx context.Context, path string) (io.ReadCloser, error)

	// ReadTail reads at most n bytes from the END of a file, with the
	// file's whole size — for a question about a stream's end: what is the
	// job doing now, how far has its stream grown, what did it say last
	// before it failed. A whole read answers each of those at the cost of
	// the whole stream, every poll, for as long as the run lasts. Empty on
	// missing, as the others are.
	ReadTail(ctx context.Context, path string, n int) (FileTail, error)

	// OpenTail streams at most the last n bytes of a file — from where its
	// end less n stood when it was opened — with the file's whole size then,
	// for a stream's END kept whole rather than held: a failed check's log,
	// the output's last bytes put into the object store as they arrive. Its
	// cost is the n bytes, never the file before them: the box seeks.
	// OpenFile, reading and dropping the earlier bytes, would cost a check
	// that wrote gigabytes every one of them to keep its last tens of MiB. A
	// missing file is a reader that yields nothing and a size of 0, as the
	// others answer; its body tells what became of the file since the open
	// ([ChangeOf]). The caller closes it.
	OpenTail(ctx context.Context, path string, n int64) (io.ReadCloser, int64, error)

	// OpenRange streams at most n bytes of a file from byte off, as the file stood
	// when it was opened, with the file's whole size then: a MACHINE STREAM read on
	// from where an earlier read of it stopped (a run's event stream, followed live
	// from its start). Its cost is the bytes read, never the file before off:
	// the box seeks. An offset at or past the end streams nothing and answers
	// the size, so a file that shrank says so; a missing file is nothing and a
	// size of 0, as the others answer. It may stream fewer than n bytes; the
	// caller reads on from where it ended. A negative off or n is refused
	// ([ErrRangeNegative]). Its body tells what became of the file since the
	// open ([ChangeOf]) and reads its range again ([ReadAgain]). The caller
	// closes it.
	OpenRange(ctx context.Context, path string, off, n int64) (io.ReadCloser, int64, error)

	// Touch moves the box's last-seen stamp to now.
	//
	// THE KEEPALIVE. The orphan reaper takes a box that records neither a run
	// nor a check, whose job is gone and whose stamp is older than its cutoff
	// ([LocalOptions.HostGrace]); the waiter touches a running box every poll
	// tick, and the launch touches one it provisions, which has no job yet, on
	// another goroutine than the one running the box's setup steps, so a
	// backend answers it beside a command in flight. No box has a timer: a job
	// is never ended by a clock.
	Touch(ctx context.Context) error

	// Pause freezes the box for a later resume, holding a run blocked on
	// a clarification with its working tree as it left it, uncommitted work
	// included, and its harness's own copy of the conversation. Where the
	// turn kept the asking job's session (session.go), the relaunch continues
	// that in this box or any other (restore.go), so the pause holds only
	// the working tree; where it kept none — keeping switched off, the
	// capture refused — the paused box is the one copy of the conversation,
	// and a relaunch after it is reclaimed starts a session of its own, its
	// working tree re-seeded from the pushed branch.
	Pause(ctx context.Context) error

	// Close ends the box for good, a login its run refreshed written back. An
	// error is a box still there, left whole for its reclaimer to try again, or
	// one that ended with files left ([ErrBoxFilesLeft]).
	Close(ctx context.Context) error
}

// FileTail is the end of a file, read by [Sandbox.ReadTail].
type FileTail struct {
	// Data is the file's last bytes — all of it when the file is no longer
	// than what was asked for. It begins wherever the byte count put it, so
	// a reader of lines drops a partial first one ([FileTail.Lines]).
	Data []byte

	// Size is the whole file's size as the read found it, so a caller can
	// say how much came before Data rather than present the end as the
	// whole.
	Size int64
}

// Whole reports whether Data is the entire file.
func (t FileTail) Whole() bool { return int64(len(t.Data)) >= t.Size }

// Before is how many bytes of the file came before Data and were not read.
func (t FileTail) Before() int64 { return max(t.Size-int64(len(t.Data)), 0) }

// Lines is Data without a first line the window began inside, and how many
// bytes that partial line held. A tail that is the whole file begins at a
// line, so nothing is dropped from it; one that began mid-file begins
// wherever the byte count landed, and the bytes before its first line break
// are the end of a line nobody can read whole from here.
func (t FileTail) Lines() ([]byte, int) {
	if t.Whole() {
		return t.Data, 0
	}
	i := bytes.IndexByte(t.Data, '\n')
	if i < 0 {
		return nil, len(t.Data)
	}
	return t.Data[i+1:], i + 1
}

// tailOf is the end of a file held in memory, in the shape every backend's
// [Sandbox.ReadTail] answers.
func tailOf(content []byte, n int) FileTail {
	n = max(n, 0)
	if len(content) <= n {
		return FileTail{Data: content, Size: int64(len(content))}
	}
	return FileTail{Data: content[len(content)-n:], Size: int64(len(content))}
}

// ErrRangeNegative is [Sandbox.OpenRange]'s refusal of a negative offset or
// length, which names no bytes of any file.
var ErrRangeNegative = errors.New("sandbox: a range's offset and length are never negative")

// rangeRefused is [ErrRangeNegative] for a range of path that names no bytes,
// and nil for one every backend reads.
func rangeRefused(path string, off, n int64) error {
	if off < 0 || n < 0 {
		return fmt.Errorf("%w: %s from byte %d for %d bytes", ErrRangeNegative, path, off, n)
	}
	return nil
}

// ExecOptions are the per-command knobs both exec shapes take.
type ExecOptions struct {
	Env        map[string]string
	Cwd        string
	TimeoutSec float64
	// Stdin is what a foreground command reads on its standard input; nil is
	// an input already at its end. No Read starts after Exec returns, but one
	// in flight then may finish later, its bytes dropped: the caller must not
	// reuse or change the reader's source until that Read returns. A detached
	// job is handed none: it outlives the caller's reader, so StartBackground
	// refuses one ([errBackgroundStdin]).
	Stdin io.Reader
}

// errBackgroundStdin is a detached job handed a standard input.
var errBackgroundStdin = errors.New("sandbox: a background job reads no standard input, since it outlives " +
	"the reader its caller holds: hand the job its input as a file in the box")

// backgroundStdin refuses opts for a detached job where it carries a Stdin.
func backgroundStdin(opts ExecOptions) error {
	if opts.Stdin != nil {
		return errBackgroundStdin
	}
	return nil
}

// JobState is what is known of a detached job ([Sandbox.Job], [Runner.Poll]).
//
// FOUR ANSWERS. A job still working is RUNNING, or CLOSING once its harness is
// over and only its script's way out is left, which the engine times
// (closing.go). "Not running" is two facts a run is carried forward from
// differently. A job that ENDED finished, or died while an engine that
// had seen it running was there to see it go: what it left is the round's
// result, a crash included, and it is collected. A job that was LOST went with
// the engine process that last saw it running: a `direct` box's process tree
// is the engine host's, so a restart of the engine (container, systemd unit,
// host) kills the job mid-step with nothing written. What it left is not a
// result, and its round is carried on, not collected ([PendingRun.Lost]).
type JobState string

const (
	// JobRunning is a job still working — or hung, which nothing tells apart
	// from working without a clock the engine deliberately does not impose.
	JobRunning JobState = "running"
	// JobClosing is a job whose harness is over and whose script is not: it
	// still reads what the run spent and packs its session, work with a bound
	// where the harness's has none ([JobEndWait]).
	JobClosing JobState = "closing"
	// JobFinishing is a job whose agent is done and whose harness runs only its
	// own passes after the turn ([PassRunner], passes.go): its answer is
	// collected now, and the job runs on to its passes' bound.
	JobFinishing JobState = "finishing"
	// JobEnded is a job that is over and was seen to end: it wrote its done
	// marker, or its process went while an engine that had watched it run was
	// still there.
	JobEnded JobState = "ended"
	// JobLost is a job that is over and that nothing alive saw end: it went
	// with the engine process that last saw it running, or after it, before
	// the engine that replaced it could look.
	JobLost JobState = "lost"
)

// JobStates are the five.
var JobStates = []JobState{JobRunning, JobFinishing, JobClosing, JobEnded, JobLost}

// Valid reports whether this build knows s.
func (s JobState) Valid() bool { return slices.Contains(JobStates, s) }

// Over reports whether the job is no longer running, whichever way it went.
func (s JobState) Over() bool { return s == JobEnded || s == JobLost }

// ErrBoxGone is a [Provider.Connect] that found the box DEFINITIVELY not
// there — reaped, killed, its directory removed — as against one that merely
// could not be reached. The difference decides whether asking again can help:
// a collection that cannot reach a box is retried, and one whose box is gone
// is settled at once.
var ErrBoxGone = errors.New("sandbox: the box is gone")

// boxGone is a backend's own sentence saying a box no longer exists, which is
// also [ErrBoxGone] — the sentence is what a person reads, the sentinel what
// a caller acts on.
type boxGone struct{ err error }

func (g boxGone) Error() string   { return g.err.Error() }
func (g boxGone) Unwrap() []error { return []error{g.err, ErrBoxGone} }

// ErrBoxOutOfMemory is a box gone ([ErrBoxGone]) because the kernel ended it
// for holding all the memory it is limited to: its job's loss says so
// ([LossBoxOutOfMemory]).
var ErrBoxOutOfMemory = errors.New("sandbox: the box reached its memory limit")

// outOfMemory is a box its backend saw ended for its memory, in the backend's
// words.
type outOfMemory struct{ err error }

func (e outOfMemory) Error() string   { return e.err.Error() }
func (e outOfMemory) Unwrap() []error { return []error{e.err, ErrBoxGone, ErrBoxOutOfMemory} }

// ErrBoxPaused is a [Provider.Attach] that found the box PAUSED where its
// backend cannot read a paused box without waking it: a paused container,
// which takes no exec. The box is there; reading it would mean resuming it,
// which is the one thing the caller asked not to do.
var ErrBoxPaused = errors.New("sandbox: the box is paused")

// boxPaused is a backend's own sentence saying a box is paused, which is also
// [ErrBoxPaused].
type boxPaused struct{ err error }

func (p boxPaused) Error() string   { return p.err.Error() }
func (p boxPaused) Unwrap() []error { return []error{p.err, ErrBoxPaused} }

// ErrNoRoom is a cell with no room for another box now: the node's machine, for a
// turn that asks before it starts ([Coordinator.ClaimRoom]), or the kubernetes cell's
// namespace quota, full or closed at a reached ceiling, for a [Provider.Create] it
// refused ([WhyProviderUnavailable]). It waits for a box to end, so a caller that can
// hold its work while it waits, as a check runner does, holds it rather than failing it.
var ErrNoRoom = errors.New("sandbox: the cell has no room for another box now")

// noRoom is a backend's own sentence saying its cell is full, which is also
// [ErrNoRoom].
type noRoom struct{ err error }

func (n noRoom) Error() string   { return n.err.Error() }
func (n noRoom) Unwrap() []error { return []error{n.err, ErrNoRoom} }

// Provider mints sandboxes. Configured under providers.sandbox and swapped
// wholesale on an apply, mirroring the LLM providers beside it.
type Provider interface {
	Create(ctx context.Context, spec Spec) (Sandbox, error)

	// Connect reattaches to an existing box by id, live or paused.
	//
	// The detached lifecycle rests on this: the completion turn — possibly
	// in a fresh engine after a restart — reattaches to the box that ran the
	// job, collects its result and tears it down. A PAUSED box auto-resumes
	// on connect, which is why the reaper must not use it, and why neither
	// may a reader ([Provider.Attach]).
	Connect(ctx context.Context, sandboxID string) (Sandbox, error)

	// Attach reattaches to an existing box by id WITHOUT RESUMING IT, for a
	// caller that only reads: a peek at a running job's output, and the
	// completion poll.
	//
	// THE READ MUST CHANGE NOTHING, and through Connect it could not: a
	// reader reaching a box the collection had just paused would wake it, and
	// the parked run's job would go on with nothing watching it, since the
	// keepalive and the poll skip a row that is not running. A box this
	// backend cannot read while paused is refused with [ErrBoxPaused]; one
	// whose files the engine host reads directly is handed back as it is. A
	// box that is gone is [ErrBoxGone], as for Connect. Neither the box's
	// stamp nor its state moves.
	Attach(ctx context.Context, sandboxID string) (Sandbox, error)

	// Kill terminates a box by id WITHOUT resuming it.
	//
	// The primitive the pause reaper and the host's sweep need. Connect
	// auto-resumes, so reclaiming a paused box through it would let its frozen
	// processes run, and write, before the teardown reached them. A box
	// already gone is not an error; one the backend could not reclaim (a
	// container its runtime kept) is, left whole, so the caller's next
	// reclaim finds it and tries again. So is one that ended with files left
	// ([ErrBoxFilesLeft]), which a caller that settles a record of the box
	// tells apart by killing it through [EndBox].
	Kill(ctx context.Context, sandboxID string) error
}

// Runner runs one harness inside a box against a brief.
//
// TWO SHAPES, ONE RUNNER: the inline Run (start, block, result — for tests and
// short jobs) and the detached Start/Poll/Collect triple the engine drives
// across turns. Run is Start followed by Collect on the same handle.
type Runner interface {
	Name() string

	// Install puts the agent in the box. Separate from Create because a
	// reused box already has it, and re-installing on every turn is the
	// slowest thing in a coding turn's critical path.
	Install(ctx context.Context, box Sandbox) error

	Start(ctx context.Context, box Sandbox, req RunRequest) (RunHandle, error)

	// Poll reports what is known of the background job: running, closing (its
	// harness over, its script not), ended — finished, or seen to die — or
	// lost with the engine that last saw it running ([JobState]).
	Poll(ctx context.Context, box Sandbox, handle RunHandle) (JobState, error)

	// Collect reads the finished job's result out of the box, holding its
	// weight of answers, the node's answer budget, while it reads (in a
	// peer's box read, until the reply is written: [queue.Replying]); from
	// the handle's reading where it holds one ([RunHandle.Reading]).
	Collect(ctx context.Context, box Sandbox, handle RunHandle, answers *queue.AnswerBudget) (Result, error)

	// Follow begins a LIVE READING of what a job says about itself, for a
	// person watching the run and for its collection to go on from
	// ([LiveReading]): advanced a read at a time, each read adding what the
	// job has written since, settled and redacted, without ending, pausing
	// or otherwise touching the job. Safe on a job in any state: one that
	// has finished says so, and one that has said nothing yet reads as
	// nothing rather than as an error. Each read redacts through one of
	// sets, the node's stage buffers for its live readings, waiting while
	// none is free ([LiveFeedsOptions.Sets]).
	Follow(handle RunHandle, sets *redact.StageBuffers) LiveReading

	// Count begins a LIVE COUNT of the model requests a running job shows
	// ([Counter]), for the watch that ends a run past its turn cap
	// ([Waiter.Watch]): its collection's count, read as the job writes it, its
	// event stream's off the node's reading of the run ([LiveFeeds.Count]). Nil
	// for a runner with no live count, which its collection alone counts.
	// Required, so no runner is left out of the watch unsaid.
	Count(handle RunHandle) Counter
}

// CallIdentifier is a [Runner] whose harness hands each tool call it makes over
// the bridge an id of its own, in the request's `_meta`: CallIDMeta is the key
// it sends the id under, the one the bridge reads ([BridgeCall.CallID],
// [OpenedJob.CallIDMeta]) — `claudecode/toolUseId` for Claude Code — and ""
// for a harness that sends none.
//
// OPTIONAL, as [SessionTaker] is: a runner declaring no key (OpenCode's, a
// test's) has every call recorded with none, read by its place. EXPORTED so a
// runner asserts it implements it, as internal/sandbox/executor's does: a
// renamed method would read as a harness declaring nothing, and every id would
// be dropped without a word.
type CallIdentifier interface{ CallIDMeta() string }

// HoldTries is how a box's reports have gone, each as how long ago on the box's own
// MONOTONIC clock: a report the engine turned away is no silence of the box's, nor
// its agent's (heldsilent.go). Nil is never.
type HoldTries struct {
	// Last is the last try, whatever it was answered.
	Last *time.Duration
	// TurnedAway is the last try the engine answered it could not take: a 502 or a
	// 503 with its own header (httpjson.EngineHeader), which a proxy's has not.
	TurnedAway *time.Duration
	// Answered is the HTTP status the last try was answered, zero where it got no
	// answer: what a run ended for it says.
	Answered int
	// Rested is the last try made with the main agent at rest, a turn's beat
	// never: what says a run that asked a person may end ([HeldAsked]).
	Rested *time.Duration
	// Given is the number of the newest note the box's agent was given, written
	// as its harness puts the note in the session, before the agent acts on
	// it; zero for none.
	Given int
}

// ErrUnheard is a question NOTHING IN THE BOX HEARD: it could not be put, or its shell never
// began it. It is no word of the harness's, so nothing is decided by it.
var ErrUnheard = errors.New("nothing in the box heard the question")

// ProviderNamer is the optional word of a runner whose harness can be asked whose the
// names in its settings are, before a job starts. A question nothing heard is [ErrUnheard],
// told from one the harness could not answer.
type ProviderNamer interface {
	// ProviderIDs is the provider's id, in small letters, for each of names that the
	// harness in box knows, an alias's too; a name it does not know is not in it.
	ProviderIDs(ctx context.Context, box Sandbox, names []string) (map[string]string, error)

	// HarnessRelease is the release of the harness in box, as [ValidRelease] holds one.
	HarnessRelease(ctx context.Context, box Sandbox) (string, error)

	// ProviderHomes is where the harness itself calls each provider of ids, by its id,
	// AS NOTHING OF THE BOX'S SAYS IT: no setting, variable or plugin of a person's has
	// a word in the answer.
	ProviderHomes(ctx context.Context, box Sandbox, ids []string) (map[string]string, error)
}

// HoldAsker is the optional word of a runner whose box asks the engine what to
// do once its main agent rests with work of its own still running ([RunHold]):
// its run is offered the tool that chooses. A runner without it ends its run by
// the default policy itself, so the choice would change nothing.
type HoldAsker interface {
	AsksHold() bool
	// HoldTries is how the reports of run's script in box have gone.
	HoldTries(ctx context.Context, box Sandbox, run RunHandle) (HoldTries, error)
}

// ShellLimiter is the optional word of a runner whose harness ends a background
// shell on a bound of its own, whoever waits for it: what the run's agent is told
// of it, where it chooses what becomes of its work ([workLeftRunning]) and where
// it is asked about a shell; empty for one that ends none.
type ShellLimiter interface{ ShellLimit() string }

// CallCeilinged is a [Runner] that states how long its harness waits for one
// call over the bridge whatever its box's settings say: MCPCallCeiling is that
// wait, which the bridge answers a call still running before
// ([OpenedJob.CallCeiling]), and zero where nothing cuts a call short of the
// wait the settings carry ([MCPServer.CallTimeout]). OPTIONAL, as
// [CallIdentifier] is: a runner stating none (a test's) has no call answered
// early. EXPORTED so a runner asserts it implements it.
type CallCeilinged interface{ MCPCallCeiling() time.Duration }

// ToolNamer is the optional word of a runner whose harness shows its model an MCP
// server's tool under a name of its own making: NamesTool reports whether name is the
// one it shows tool under, as server lists it, which the bridge reads a tool the run
// names in a call by ([OpenedJob.NamesTool]). A runner without it has only the names
// the bridge lists read. EXPORTED so a runner asserts it implements it.
type ToolNamer interface {
	NamesTool(name, server, tool string) bool
}

// MemorySetup says where a job's listing of what its box's setup left in the
// harness's shared memory, and its note of the links the setup left at a memory
// directory of any kind, come from. Taken in the box after its last setup
// step and before anything of the seat's runs, it is never taken over a home
// a job wrote in: a kept or sealed box is brought back to its last setup
// first ([SetupReverter]), and a box the turn continues in carries the
// listing of the job it was made for, by that job's record. The zero value is
// neither, a listing unknown ([executorkeep.LeftSetupUnknown]).
type MemorySetup struct {
	// Made is a box whose setup steps just ran, made for this job or kept or
	// restored and reverted: the runner lists it before its clear.
	Made bool
	// Reverted is what the taken box's revert answered.
	Reverted SetupReverted
	// From is the digest of the record ([RunHandle.MemoryLaunch]) of the job
	// the box was made for, or that carried its listing on; empty where that
	// job recorded none.
	From string
}

// SetupReverted is each shared scope, stored, a revert ([SetupReverter]) could
// not bring back to the box's last setup: named, neither restored nor taken.
type SetupReverted struct {
	// Lost is each with a file of the setup's that changed and had no copy to
	// put back: it is gone, and the launch lists the scope afresh.
	Lost []string
	// Unseen is each that lay outside the box's home or was hidden, at the revert
	// or as its setup was listed: nothing tells the setup's files, the seat's and
	// a person's apart in it, so no launch lists or empties it while the box is
	// kept.
	Unseen []string
}

// RunRequest is one launch's inputs.
//
// NEVER PERSISTED: a run is started once, by the node that launched it, and
// everything a later collection or resume needs is on the run's row and in the
// box. So a field added here changes no record a peer of another build reads.
type RunRequest struct {
	// System is the run's standing instructions, which the runner hands its
	// harness on the channel that ADDS to the harness's own system prompt rather than
	// replacing it: the vendor's prompt is what teaches the harness this run
	// exists to use. A runner adds its own standing instruction to it — the
	// report the run writes before it stops, at the box's path for it.
	System string

	// Brief is the task: the prompt the harness runs, and nothing standing.
	Brief string

	// Resume is the harness's own session the run CONTINUES, as an earlier run in
	// the same box reported it ([Result.SessionID]): its conversation, tool
	// results and files are where that run left them, and Brief is its next
	// message (Claude Code's `--resume <id>`, OpenCode's `--session <id>`).
	// A seat's job sets it on every relaunch continuing the turn's session
	// ([LaunchRequest.Session], [LaunchRequest.Continue]); empty starts anew.
	// THE HARNESS'S SESSION, NOT A SUMMARY OF IT: the run that asked knew what
	// it had read, tried and decided, and a conversation told only the
	// question and answer redoes that work. A runner whose harness cannot
	// continue a session refuses the run rather than start a conversation its
	// caller believes is the old one; a box holding no session starts a new one
	// and says so ([Result.Continued]).
	Resume string

	// Carried is the session Resume names, packed in another box
	// ([SessionArchive]), for this run's box to restore before its harness takes
	// it up: written into the box as the run starts, after the previous run's
	// artefacts are cleared, and restored by the run's own script, except in a
	// box whose copy already holds this archive, which is never written over
	// (that copy is the archive's or newer) unless the archive is one its
	// harness was cut off in ([CarriedSession.Replace]). A copy not holding the
	// archive is replaced by it. Nil for a run continuing a session its box
	// already holds, or none. Its session must be Resume's, and its harness and
	// format the runner's, or the run is refused.
	Carried *CarriedSession

	// Searched is the seat's other sessions ([Coordinator.searchedSessions]),
	// for a runner whose harness searches the sessions of its own store
	// ([SessionSearcher]): each opened as it is written into the box, one
	// that cannot be dropped and named ([RunHandle.SearchedNotWritten]), and
	// taken into the store by the run's script beside the session it runs in,
	// a run starting one of its own included. At most
	// [executorkeep.SearchedMaxSessions], each of the runner's harness and
	// format; any for another runner, or past those, refuses the run
	// (internal/sandbox/executor's Runner.refuseSearched).
	Searched []SearchedSession

	// PlansReset says a person reset the plans of the session Resume names
	// since its turn read the conversation ([executorkeep.TurnRow.PlansReset]):
	// a runner keeping them apart from the transcript removes the session's
	// plan files, carried or its box's own, before its harness starts. False
	// for a run continuing none.
	PlansReset bool

	// FreshBrief is the brief a run asked to continue a session is started
	// with INSTEAD of Brief where its script finds the session neither held
	// by its box nor restorable from Carried — an archive that does not
	// unpack, an import its harness refused, a release that cannot continue
	// it — and starts a new session in its place ([Result.Continued]): Brief
	// is then a continuation written for a model that remembers, which a new
	// session would answer as if it did. So the run carries both, and its
	// script hands its harness the one its restore's outcome chose. Empty
	// where Resume is: a run that starts a session is handed Brief.
	FreshBrief string

	// RefusedBrief is FreshBrief told under the loss a runner's script refuses
	// to resume a session under ([ResumeRefuser]): the script hands it in
	// FreshBrief's place on that verdict alone, so the model reads the loss
	// the record says ([Result.FellBackRefusal]). Empty for every other
	// runner, and where FreshBrief is.
	RefusedBrief string

	Env map[string]string

	// Held is each variable that the run's wrapper sets to this value once the box's login
	// shell has read its profile, unset where that is "" ([fitEnvironment]).
	Held map[string]string

	// Stated is each provider the run's own settings state, its key and its address in one
	// entry, for a runner whose harness has such an entry.
	Stated []harnessprofile.StatedSignIn

	// SeededLogin is a run whose launch put its entry's login into the box's
	// home ([Spec.CredentialFiles]), false where nobody is signed in to it: a
	// sign-in Env does not show, which a runner holds to its entry's address as it
	// does one Env carries.
	SeededLogin bool

	// GitOwn is the variables that give the run's git its access to Gitlet
	// ([BoxGit.Env]) and to GitHosts, as they are over no operator's
	// configuration. A runner whose harness keeps variables from its model's
	// commands hands them these, never Env's, which hold the operator's own entries
	// too, one of which may be a credential. Nil for a run with neither.
	GitOwn map[string]string

	// GitHosts is every host but Gitlet that the run's git signs in to, as a person
	// reads one ([GitHost.Said]).
	GitHosts []string

	Limits Limits

	// Model is the model the run works under, written in the grammar of the
	// harness the runner drives: the seat's providers.llm entry's model exactly
	// as its runs on the engine host hand it to that same harness, which is the
	// only harness the engine lets reach this runner. Empty leaves the agent's
	// own choice.
	//
	// NO ENDPOINT AND NO KEY: an entry talks to its harness's own vendor, and its
	// sign-in rides the run env, so nothing secret is written into a file
	// inside the box.
	Model string

	// Effort is the entry's reasoning effort, in its harness's own levels, which
	// the runner passes its harness its own way. Empty: the harness's default.
	Effort string

	// Logins is the files of the company's login this run's box is meant to hold
	// ([Spec.CredentialFiles]), by their paths under its home, sorted: those the
	// shared login holds as the run starts, whether or not the box took them. A
	// runner whose harness signs in with another login all the same says so.
	Logins []string

	// LoginFiles is every file that login's seed writes, named as Logins are and
	// those among them: a file of settings alone too, since a box takes all of a
	// login's files or none, so one it refuses costs the run the login.
	LoginFiles []string

	// Memory is the seat's own memory for the run's harness, restored into
	// the box before the harness starts (harnessmemory.go), nil where the
	// launch carries none: the runner then neither restores nor takes it.
	Memory *HarnessMemory

	// MemoryRoom is where the runner reads a store of Memory on this node, for
	// a harness that must be told what it holds as its run starts; it is given
	// back once the run has started. Nil is a launch with no room for it.
	MemoryRoom MemoryRoom

	// MemorySetup is where the runner's listing of what the box's setup left
	// in the harness's shared memory comes from (harnesscarry.go).
	MemorySetup MemorySetup

	// WebDenied is the entry's `web_tools: denied`: the runner hands its
	// harness none of the harness's own web tools, as the entry's runs on the
	// engine host have none. The run's shell, and any code it runs, still
	// reach whatever the box's network does: the engine sets no egress
	// rule of its own (docs/concepts/code-sandbox.md). Muse Code's profile has
	// no measured web denial, so config refuses the setting on a `muse-code`
	// entry and it never reaches Muse Code's runner.
	WebDenied bool

	// Workflows is the entry's `workflows`: the run may start its harness's own
	// multi-agent workflows where [RunRequest.WorkflowsOn] says. Only a harness
	// whose workflows this build holds to the run's charge and cap is handed
	// it; config refuses it on any other (docs/concepts/llm-backends.md,
	// "Workflows").
	Workflows bool

	// AutoMode is set where the entry has auto mode on, with what the harness's own
	// review of each step is told of the run; nil runs every step unasked. Only a harness
	// whose review this build drives is handed it (docs/concepts/llm-backends.md, "Auto
	// mode").
	AutoMode *AutoMode

	// StepsAllowed says a person let the run take a step its harness asked about
	// ([PendingRun.AllowedSteps]), so a review of its own is not to refuse it.
	StepsAllowed bool

	// MCPServers are the MCP servers the engine hands the run, keyed by
	// server name: its tool bridge, and the seat's servers that run in its
	// box. SERVER-LEVEL ONLY — there is no per-tool allowlist, because the
	// agent inside the box negotiates its own tool list with the server and
	// an allowlist the engine could not enforce would be a claim rather than
	// a control.
	MCPServers map[string]MCPServer

	// Steer is how the run's harness reaches a person's notes to its turn while
	// it works — see [SteerWiring]. The zero value takes no note inside the
	// run: its notes wait for whatever reads the turn next, which is what a
	// run with no tool bridge has. NEVER PERSISTED: it names the job's own
	// endpoint, and a resumed turn's next launch is handed its own.
	Steer SteerWiring

	// Begin opens the job on its run's row, and refuses it where it cannot. A
	// runner calls it ONCE, with everything the job needs in the box, RIGHT BEFORE
	// it starts the job's process, and starts none where it fails: until it is
	// called the run is still what it was, and from then on the job may have run.
	// The launch refuses a job whose runner started it without ([Coordinator.Launch]).
	// Nil for a run no row records.
	Begin func(ctx context.Context) error

	// MemoryNext is told the digest of the record of the launch's memory restore
	// ([RunHandle.MemoryLaunch]) BEFORE that record replaces the last launch's in the box,
	// and refuses the write where it cannot keep it: a box whose launch then fails is
	// brought back by whichever of the two it holds. Nil keeps none.
	MemoryNext func(ctx context.Context, digest string) error

	// Hold is where the run's box asks what to do once its main agent rests
	// with work of its own still running ([HoldAsker]): the URL of the job's
	// hold route, which holds the run's token, so a runner writes it to a file
	// and never to a command line. Empty for a runner that asks nothing. NEVER
	// PERSISTED, for the reason Steer is not.
	Hold string

	// MemorySaves is where the run's box sends the notes its harness writes while it
	// works ([MemorySaver]): the URL of the job's memory route, kept as Hold is. Empty
	// for a runner whose memory is taken at the end alone.
	MemorySaves string

	// ReportedRepos are the repositories on Gitlet this
	// run may push to ([Pushable]), by the names it was given them under.
	// What it pushes there the engine reads from the push record and reports
	// for it ([Result.Pushed]), so a runner tells its agent to write a
	// `Delivered:` line only for what it delivered somewhere else: a line
	// for a push the record already names is the same delivery said twice.
	ReportedRepos []string

	// RepoConfig is the seat's trust in repositories' own config for the
	// run's harness, with the key of each Gitlet repository the run is
	// granted ([RepoConfigLaunch]). Nil where the harness loads no
	// repository's config at a trusted digest, or the launch carries none: a
	// runner whose harness does then loads no checkout's config.
	RepoConfig *RepoConfigLaunch

	// GitHubMirrors is the github.com repository each Gitlet repository the
	// run is granted is push mirrored to, `https://github.com/<owner>/<name>.git`
	// by the directory the box is given it in ([RunRepo.Repo]): only those
	// with one the seat may read, for a harness whose memory GitHub keeps by
	// repository. Nil for every other run.
	GitHubMirrors map[string]string

	// Placement is the cell the run's box is in ([BoxSpec.Placement]). In a
	// [Direct] one the person's own answers in their harness are honoured,
	// where elsewhere the same file can only hold a run's.
	Placement Placement

	// Skills are skills the run's harness is handed as its OWN — see [Skill]:
	// written where the harness reads skills of its own, listed to its model
	// beside the ones the box and the checkout hold, and loaded with the
	// harness's own skill tool. Nil hands none. A runner refuses a run handed
	// skills that its harness cannot take, or with nowhere to report a load
	// ([RunRequest.SkillLoads]).
	Skills []Skill

	// SkillLoads is where the run's harness reports loading one of Skills —
	// see [SkillWiring]. NEVER PERSISTED, for the reason Steer is not: it
	// names the job's own endpoint.
	SkillLoads SkillWiring

	// Prompts is where the run's harness hands the prompts it would put to the person
	// at its terminal — see [PromptWiring]. The zero value hands none, and the harness
	// is then told that nobody is there to ask. It names a tool of MCPServers and no
	// address, so it is one under either of the job's tokens (FreshWiring).
	Prompts PromptWiring

	// Browser is where the run's browser relay posts its screen — see
	// [BrowserWiring]. Set only for a browser ready at or above the floor;
	// the zero value starts no relay. NEVER PERSISTED, for the reason Steer
	// is not.
	Browser BrowserWiring

	// FreshWiring is how the run's harness reaches the seat's tools where its
	// script starts a session of its own in place of the one Resume names:
	// MCPServers, Steer, Hold, SkillLoads and Browser as they are but under the job's
	// OTHER bridge token, which the bridge reads as the box having started a
	// session of its own (internal/api/mcpbridge). The run's script installs
	// exactly one of the two once its restore settles and removes the other
	// before its harness starts, so the token the harness dials IS the box's
	// word on which session it started, one the run's model can neither forge
	// nor take back. Nil where Resume is empty (a runner refuses a run that
	// sets it) and where the run has no bridge to tell. NEVER PERSISTED.
	FreshWiring *Wiring

	// Attribution is the credit every commit the run authors as itself
	// carries — see [CommitAttribution]. Nil credits nothing: the run's git
	// is left exactly as the box and the repository configure it.
	Attribution *CommitAttribution
}

// WorkflowsOn reports whether the run is offered its harness's own workflows:
// its entry turns them on ([RunRequest.Workflows]) and it has a turn cap. The
// cap is the only bound on any harness's workflow agents, which its own turn
// limit does not stop and whose spend is charged only once the run ends.
// Config refuses an uncapped seat on such an entry; a revision applied past
// that rule (a newer peer's) still runs none uncapped. The one rule every
// runner reads.
func (r RunRequest) WorkflowsOn() bool { return r.Workflows && r.Limits.MaxTurns > 0 }

// AutoMode is what a run in its harness's own auto mode is started with. Such a harness
// reviews a step against what its user asked for and allowed, and a run has no user: these
// say whose words are the user's.
type AutoMode struct {
	// People are the handles of the people whose words count as the user's, the first
	// the one the work is for where a person asked for it. Nobody else's do, an agent's
	// least of all. Empty where the company has nobody who may allow a step.
	People []string

	// Job is the seat's standing work and the company's rules in their own words, on one
	// line, "" for none: said once and for all by the people who run the company. The
	// review is shown no system text ([RunRequest.System]), which holds them too.
	Job string
}

// SkillNamespace is what a run's harness lists every skill of
// [RunRequest.Skills] under: `crewlet:<name>` ([Skill.Listed]).
//
// ONE NAME ON EVERY HARNESS. Claude Code names a plugin's skill
// `<plugin>:<skill>`, and the plugin a runner hands it its skills in is named
// this; OpenCode names a skill by its directory, and a runner names each
// directory in full. So the engine can tell a run's model which skill to load
// without knowing which harness runs it, and a load the harness reports is
// read back by the name it listed. And NOT A NAME A REPOSITORY'S OR AN IMAGE'S
// OWN SKILL TAKES by accident, which, sharing one, the harness would run in
// the company's place or the company's in its.
const SkillNamespace = "crewlet"

// Skill is one skill a run's harness is handed as its own.
type Skill struct {
	// Name is the skill's own name ([ValidSkillName]), which the harness
	// lists it under in [SkillNamespace] ([Skill.Listed]).
	Name string

	// Description is what the harness lists beside the name, for its model
	// to choose by: the harness hands a model a skill's body only when the
	// model loads it.
	Description string

	// Body is the skill's text, which the harness hands its model once the
	// model loads the skill — AS THE HARNESS READS A SKILL OF ITS OWN, since
	// that is what it is: Claude Code reads a skill's file as a template, in
	// which a line's `` !`command` `` runs as the skill loads and
	// `$ARGUMENTS` is a placeholder, where OpenCode hands its model the text
	// as written.
	Body string

	// Required says the run's calls to the tools this skill covers are
	// refused until the harness reports loading it. A runner refuses a run
	// with a required skill on a harness release that cannot report a load:
	// it could never call those tools.
	Required bool
}

// Listed is the name the run's harness lists the skill under, and its model
// loads it by.
func (s Skill) Listed() string { return SkillNamespace + ":" + s.Name }

// maxSkillName is the longest [Skill.Name]: the Agent Skills specification's
// bound on a skill's name, which both harnesses read a skill's name by.
const maxSkillName = 64

// ValidSkillName reports whether name can be a [Skill.Name]: one to
// [maxSkillName] lowercase ASCII letters and digits, in runs joined by single
// hyphens — the Agent Skills specification's grammar. It is a directory's
// name in the box on either harness, and part of what the harness lists; a
// name outside it is one a harness may refuse to load, or one that names a
// path rather than a skill.
func ValidSkillName(name string) bool {
	if name == "" || len(name) > maxSkillName || name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && name[i-1] != '-':
		default:
			return false
		}
	}
	return true
}

// SkillWiring is where a run's harness reports loading one of its skills
// ([RunRequest.Skills]): one tool of the MCP server the run's tool bridge is
// ([RunRequest.MCPServers]), which a hook of the harness's calls once its skill
// tool has answered (Claude Code), and the URL of the bridge's skill route,
// which a plugin of the harness's own posts each load to (OpenCode). The
// engine fills it from the same names its bridge serves, so the box and the
// bridge cannot disagree about them (internal/api/mcpbridge).
type SkillWiring struct {
	// Server is the name the bridge is listed under in the run's MCP
	// configuration, and Tool the tool a hook calls on it — never listed,
	// so no model is offered it, and no model can unlock a skill it never
	// read.
	Server string
	Tool   string

	// URL is the job's skill route: the bridge endpoint the box already
	// dials, with the route's suffix.
	URL string
}

// Set reports whether the wiring names anything a harness could reach.
func (w SkillWiring) Set() bool { return w.Server != "" && w.Tool != "" && w.URL != "" }

// CommitAttribution asks a run's runner to credit Crewlet on every commit the
// run authors as itself: `Co-authored-by: Crewlet <noreply@crewlet.com>`; where
// Seat is set, the seat and work item charged; where Run is set, the run.
//
// GIT ADDS IT, NOT THE MODEL: a hook the runner installs in the box
// (internal/sandbox/executor's attribution.go) runs on every commit authored
// by the run's identity, never on a person's commit the run amends or rebases.
//
// A CLAIM, NEVER EVIDENCE: the box can delete the hook or write any trailer,
// so nothing in the engine reads trailers; a box push's provenance is stamped
// from the run's row at admission. Trailers carry it where the row does not
// reach: a mirror, and commits older than Gitlet's push horizon.
type CommitAttribution struct {
	// Run is what the run's commits name it by, the identifier its page is
	// addressed by: a seat's job is its turn's, so every job of one turn —
	// a relaunch included — names the one run. Empty names no run — a run
	// with no page of its own — and the commit names none. One line of
	// printable text, since it becomes a trailer's value.
	Run string

	// Seat is the handle of the seat the run is the executor of, and
	// WorkItem the item its turn is charged to (nil for none, which the
	// commit says as "none" rather than leaving out, since a rewritten
	// commit's trailer is replaced, never kept). Empty for a run that is no
	// seat's, which names neither; a WorkItem without a Seat, or one with no
	// backend, is the engine's own bug and is refused.
	Seat     string
	WorkItem *types.WorkItem
}

// Wiring is how a run's harness reaches the seat's tools and the engine's: its
// MCP servers, the tool bridge among them, where it asks for its turn's notes
// and what to do with work still running, where it reports a skill it loaded,
// and where its browser's relay posts — the parts of a run's request that name
// the job's bridge endpoint ([RunRequest.FreshWiring]).
type Wiring struct {
	MCPServers map[string]MCPServer
	Steer      SteerWiring
	Hold       string
	SkillLoads SkillWiring
	Browser    BrowserWiring

	MemorySaves string
}

// DialledFrom is w as box dials it: each address in it a loopback one's of the engine
// host by the name box reaches it by ([EngineAddress]), which is not the box's own. THE
// WHOLE OF W IS COPIED, never a field at a time: a route left out of one of a run's two
// wirings has its launch refused.
func (w Wiring) DialledFrom(box Sandbox) Wiring {
	w.MCPServers = EngineServers(box, w.MCPServers)
	for _, at := range []*string{&w.Steer.URL, &w.Hold, &w.MemorySaves, &w.SkillLoads.URL, &w.Browser.URL} {
		*at = EngineAddress(box, *at)
	}
	return w
}

// DialledFrom is r with both its wirings as box dials them ([Wiring.DialledFrom]): the
// one its session continues on, which r holds as fields of its own, and FreshWiring.
func (r RunRequest) DialledFrom(box Sandbox) RunRequest {
	own := Wiring{MCPServers: r.MCPServers, Steer: r.Steer, Hold: r.Hold, MemorySaves: r.MemorySaves,
		SkillLoads: r.SkillLoads, Browser: r.Browser}.DialledFrom(box)
	r.MCPServers, r.Steer, r.Hold, r.MemorySaves = own.MCPServers, own.Steer, own.Hold, own.MemorySaves
	r.SkillLoads, r.Browser = own.SkillLoads, own.Browser
	if r.FreshWiring != nil {
		r.FreshWiring = new(r.FreshWiring.DialledFrom(box))
	}
	return r
}

// BrowserWiring is where a run's browser relay posts its browser's screen:
// the URL of the bridge's browser routes for the job, the endpoint the box
// already dials with the routes' suffix, and the job's launch, which its
// check-ins name. The engine fills it from the names its bridge serves, so the
// box and the bridge cannot disagree about them (internal/api/mcpbridge).
type BrowserWiring struct {
	URL string
	Job string
}

// Set reports whether the wiring names a route a relay could reach.
func (w BrowserWiring) Set() bool { return w.URL != "" && w.Job != "" }

// SteerWiring is where a run's harness asks for its turn's notes: one tool of the
// MCP server the run's tool bridge is ([RunRequest.MCPServers]), which a hook
// of the harness's calls between its steps, and the URL of the bridge's notes
// route, which a harness that admits notes from a plugin of its own polls. The
// engine fills it from the same names its bridge serves, so the box and the
// bridge cannot disagree about them (internal/api/mcpbridge).
type SteerWiring struct {
	// Server is the name the bridge is listed under in the run's MCP
	// configuration, and Tool the tool a hook calls on it — never listed,
	// so no model is offered it.
	Server string
	Tool   string

	// URL is the job's notes route: the bridge endpoint the box already
	// dials, with the route's suffix.
	URL string
}

// Set reports whether the wiring names anything a harness could reach.
func (w SteerWiring) Set() bool { return w.Server != "" && w.Tool != "" && w.URL != "" }

// Run is the inline shape: start, wait, collect.
//
// A helper rather than an interface method, so a Runner implements three
// primitives instead of four and the two shapes cannot drift apart — the
// blocking one IS the detached one with a wait in the middle.
func Run(ctx context.Context, r Runner, box Sandbox, req RunRequest, wait WaitFunc,
	answers *queue.AnswerBudget) (Result, error) {
	handle, err := r.Start(ctx, box, req)
	if err != nil {
		return Result{}, err
	}
	if err := wait(ctx, func(ctx context.Context) (bool, error) {
		state, err := r.Poll(ctx, box, handle)
		return state.Over(), err
	}); err != nil {
		return Result{}, err
	}
	return r.Collect(ctx, box, handle, answers)
}

// WaitFunc blocks until a predicate holds or the context ends. Injected so the
// inline shape's polling cadence is the caller's choice — a test wants none.
type WaitFunc func(ctx context.Context, done func(context.Context) (bool, error)) error

// probeByKill answers whether a job is running for a box whose handle is a pid
// in the box's own process namespace, by running `kill -0` inside it.
//
// The handle is parsed rather than interpolated: it is read back from the run's
// record in the coordination store, and a shell command is the wrong place to
// find out it was not a number.
func probeByKill(ctx context.Context, box Sandbox, commandID string) (bool, error) {
	pid, err := strconv.Atoi(commandID)
	if err != nil || pid <= 0 {
		return false, fmt.Errorf("sandbox: job handle %q is not a process id", commandID)
	}
	res, err := box.Exec(ctx, "kill -0 "+strconv.Itoa(pid)+" 2>/dev/null", ExecOptions{})
	if err != nil {
		return false, err
	}
	return res.ExitCode == 0, nil
}

// ErrNotJobProcess is an end request ([Sandbox.EndJob]) refused unsent: the pid
// it names is no living process of the job.
var ErrNotJobProcess = errors.New("sandbox: the pid is no living process of the job")

// The words [endScript] answers in, one for each of its two outcomes, so an
// exec that never ran the script — a container runtime that is down, an exec
// cut off mid-stream — is told from a pid that is not there.
const (
	endSent = "crewlet-end-sent"
	endGone = "crewlet-end-gone"
)

// endScript is the shell line that sends pid the end request (SIGUSR1) in a box
// whose pids are its own namespace's, and says which way it went.
//
// THE `-SIG` SPELLING, `kill -USR1 <pid>`, which dash, bash and busybox ash
// all read the same way (end-job-scratch/exp-kill.sh).
func endScript(pid int) string {
	return "if kill -USR1 " + strconv.Itoa(pid) + " 2> /dev/null; then echo " + endSent +
		"; else echo " + endGone + "; fi"
}

// endByKill answers [Sandbox.EndJob] for a box whose pids are its own
// namespace's, a container: script is signalled in the box, where nothing but
// the box's own processes can hold its pid, so a pid that names nothing there
// is [ErrNotJobProcess]. A pid below 2 is refused before
// the box is asked. Run from the box's home, a directory the job cannot take
// away as it can its checkout, which an exec's working directory must exist in.
func endByKill(ctx context.Context, box Sandbox, script int) error {
	if script < 2 {
		return fmt.Errorf("%w: pid %d is no process an end request is sent to", ErrNotJobProcess, script)
	}
	res, err := box.Exec(ctx, endScript(script), ExecOptions{Cwd: box.Home()})
	if err != nil {
		return fmt.Errorf("sandbox: asking pid %d in box %s to end its job: %w", script, box.ID(), err)
	}
	switch lastLine(res.Stdout) {
	case endSent:
		return nil
	case endGone:
		return fmt.Errorf("%w: box %s has no pid %d to signal", ErrNotJobProcess, box.ID(), script)
	}
	return fmt.Errorf("sandbox: box %s did not run its end request (exit %d): %s", box.ID(),
		res.ExitCode, strings.TrimSpace(res.Stderr))
}

// lastLine is the last non-empty line of out, trimmed.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
