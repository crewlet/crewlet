package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/validate/content"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/words"
)

// Placement is WHERE an executor run happens: one cell of the
// providers.sandbox catalogue.
//
// # Two cells, named by the entry that launches
//
// `local:` serves both cells, and they are different security decisions about
// one runtime's work: `direct` hands the harness the engine user's reach (the
// operator's own subscription login among it), `container` none of the host's
// files. A company has one `providers.sandbox`, so a company-wide choice could
// not say both; the choice sits on the providers.llm entry the executor
// launches on (`run_in`, else `default_run_in`), a property of that RUNTIME.
type Placement string

const (
	// PlacementDirect runs a process tree on the ENGINE HOST in a per-box
	// directory, with HOME and the XDG variables pointed at it and an
	// allowlisted environment. That isolates STATE — no box sees another's
	// checkout, memory or credentials — but NOT THE HOST: the harness
	// runs as the engine user, so it reads what that user reads and
	// reaches what its credentials reach. Right for a workstation or a
	// dedicated VM; wrong for a shared host.
	PlacementDirect Placement = "direct"

	// PlacementContainer runs each box in its own container on the engine
	// host, with the box directory bind-mounted at [hostbox.ContainerHome] —
	// real host isolation, and a home path a setup step and an image can name.
	PlacementContainer Placement = "container"

	// PlacementKubernetes runs each box as a pod the engine itself starts, in
	// a namespace of the cluster it runs in that it is given
	// ([KubernetesSandbox], ADR-0192), and drives through the API server's
	// pods/exec: off the engine host, reaching the engine only at the fleet's
	// published addresses.
	PlacementKubernetes Placement = "kubernetes"
)

// Placements is the closed set — every value a `run_in` may take, each of
// which needs a backend.
//
// Walked against the switch that builds them by a test: a value the list
// names and the switch does not build validates cleanly, reports a configured
// sandbox on the dashboard, and fails at its first run.
var Placements = []Placement{PlacementDirect, PlacementContainer, PlacementKubernetes}

// BrowserCells are the cells a seat's browser may run in (ADR-0181,
// ADR-0196): named, so that a cell added later has none until a decision
// admits it. internal/sandbox names the same cells for the launch.
var BrowserCells = []Placement{PlacementContainer, PlacementKubernetes}

// OffHost reports whether a box in this cell runs away from the engine host,
// so it takes no login file the host keeps and reaches the engine only at the
// fleet's published addresses.
func (p Placement) OffHost() bool { return p == PlacementKubernetes }

// SandboxProvider is the engine-wide CATALOGUE of cells every agent seat's
// executor runs in.
//
// Every agent seat's executor is its harness's own run, in a box: this block
// says HOW BOXES ARE MADE, the providers.llm entry picks the cell (`run_in`,
// else `default_run_in`), and a seat's role.sandbox adds what its box reads
// beyond the engine-wide settings. So a company with an agent seat and a
// model needs this block ([Company.validateSandboxPlacement]); one with
// neither does not. `local:` serves both cells at once; `fake: true` stands
// in for it.
type SandboxProvider struct {
	// Local configures the engine host's boxes, in both cells, so a run can
	// use the subscription harness login `crewlet llm login` already
	// established. Required unless Fake is set.
	//
	// It carries no containment of its own: `run_in` IS the containment, per
	// entry, and a block-wide one could only say the same thing for every run.
	Local *LocalSandbox `yaml:"local,omitempty" json:"local,omitempty" desc:"The engine host's boxes, for run_in direct and container."`

	// Kubernetes is the namespace and pod shape that serve the `kubernetes`
	// cell. Required where a run is placed there, and refused where none is.
	Kubernetes *KubernetesSandbox `yaml:"kubernetes,omitempty" json:"kubernetes,omitempty" desc:"The namespace and pod shape of the boxes for run_in kubernetes, which the engine starts as pods in the cluster it runs in."`

	// Fake wires the in-process double: no real box and no real harness,
	// every run completed by the double's own runner. For a
	// deployment demonstrating the flow, and named in config rather than
	// inferred so nobody runs one by accident.
	//
	// It answers EVERY placement, because it is not a placement — it is
	// the absence of one, and a double that answered only `direct` would
	// make a demo config differ from a real one in a second place.
	Fake bool `yaml:"fake,omitempty" json:"fake,omitempty" desc:"Use the in-process double for every placement. Demonstrations only."`

	// DefaultRunIn is where a run launched on a providers.llm entry that names
	// no `run_in` happens.
	//
	// THERE IS NO IMPLICIT DEFAULT FOR `local:`: `direct` hands the harness
	// the engine user's reach, and `container` needs an image nobody named, so
	// neither may be chosen for an operator who did not say. Only the double
	// resolves alone.
	//
	// REQUIRED ONLY WHERE SOMETHING WOULD READ IT. A catalogue whose every
	// launchable entry names its cell has nothing to default, so the refusal is
	// written at the entry that named none. See [Company.validateSandboxPlacement].
	DefaultRunIn Placement `yaml:"default_run_in,omitempty" json:"default_run_in,omitempty" js:"enum=direct|container|kubernetes" desc:"Where a run launched on a providers.llm entry with no run_in happens. Required unless fake is true, or every entry a seat's executor can launch on names its own."`

	// HostGraceSeconds is how long the node that launched a run's box may be
	// absent from the fleet, or its store silent, before the run is recorded
	// lost or its parked box released, once another node holds its agent's
	// seat; how long a conversation waits for its box on a node that went
	// silent; and the stamp cutoff of the orphan reaper on a node's box root.
	// NOT a run limit: an executor is never stopped on a timer. The
	// manager's, whichever cell a box is in.
	//
	// 900s by default: a restart or rolling deploy of a node comes back well
	// inside it and keeps its runs, and it is the longest a seat's round waits
	// on a node that left for good.
	HostGraceSeconds float64 `yaml:"host_grace_seconds,omitempty" json:"host_grace_seconds,omitempty" js:"min=0" desc:"How long a node that launched boxes may be absent or silent before its runs, once another node holds their agents, are recorded lost or released, and how long a conversation waits for its box on a silent one, or a finished run for its box on one that is starting again, whose uncommitted work is lost past it; also the orphan reaper's cutoff on its box root. Not a run cap. Unset = 900s."`

	// DefaultPauseTTLSeconds is how long a sandbox blocked on a human's answer
	// stays paused before it is reaped and the work re-seeds from the pushed
	// branch. A paused box holds its directory on the launching node's box
	// root and the memory of what its setup left running, and nothing else
	// reclaims it while the run waits, so expiring it is the engine's job. 0
	// means never pause: the box is torn down as soon as it blocks and
	// re-seeds. A negative value is refused, never "no expiry"; a seat wanting
	// the default omits role.sandbox.pause_ttl_seconds.
	//
	// A POINTER, because 0 is a valid SETTING, not an absent field: unset takes
	// the 1800s default, and a plain float64 cannot tell them apart.
	DefaultPauseTTLSeconds *float64 `yaml:"default_pause_ttl_seconds,omitempty" json:"default_pause_ttl_seconds,omitempty" js:"min=0" desc:"Paused-box TTL before reap and re-seed. Unset = 1800s; 0 = never pause."`

	// DefaultMaxTurns caps how many agentic rounds one executor run may take,
	// for seats that name none (role.sandbox.max_turns). Read it through
	// [SandboxProvider.MaxTurns].
	//
	// UNCAPPED UNLESS SET. How many rounds a task takes is the harness's own
	// loop to judge, as when a person runs it. A positive value becomes the
	// harness's turn cap (Claude Code's --max-turns, OpenCode's agent steps, a
	// Codex run's helper's count). Without one a run ends when it finishes, at a
	// scheduled turn's timeout_seconds, or when a person stops it, never on a
	// clock of its box's or part-way through a budget.
	//
	// A PLAIN INT: 0 is uncapped, any other value the cap, with no ceiling.
	DefaultMaxTurns int `yaml:"default_max_turns,omitempty" json:"default_max_turns,omitempty" js:"min=0" desc:"Agentic-round cap for one executor run on seats that name none. Unset or 0 = uncapped."`

	// DefaultHoldCheckSeconds is how often a run held open by what its agent
	// left running is checked, for seats that name none
	// (role.sandbox.hold_check_seconds): the agent is asked again whether to
	// keep waiting, and the run ends where it does not answer that it should.
	// Read it through [SandboxProvider.HoldCheck], which fills in
	// [DefaultHoldCheck].
	//
	// A POINTER, because 0 is refused, not a setting: a hold nobody checks is
	// one a hung command keeps open for good.
	DefaultHoldCheckSeconds *int `yaml:"default_hold_check_seconds,omitempty" json:"default_hold_check_seconds,omitempty" js:"min=60;max=86400" desc:"How often an agent whose finished turn left work running is asked again whether to keep its run open, on seats that name none; no answer ends the run. Unset = 7200."`

	// CommitAttribution says whether every commit an executor authors as itself
	// credits Crewlet: `Co-authored-by: Crewlet <noreply@crewlet.com>`,
	// `Crewlet-Seat:` the seat, `Crewlet-Run:` the run's turn and
	// `Crewlet-Work-Item:` the item it is charged to. Git adds it
	// through a hook the run's box is given (internal/sandbox/executor), so it
	// holds whatever the model remembers, and only on the run's own commits: a
	// person's commit the run amends or rebases keeps no credit.
	// Read it through [SandboxProvider.AttributesCommits].
	//
	// ON UNLESS TURNED OFF: a history reader needs where a commit came from, and
	// the credit changes nothing a commit does. A POINTER, because unset is
	// "on": a plain bool's zero would turn it off.
	CommitAttribution *bool `yaml:"commit_attribution,omitempty" json:"commit_attribution,omitempty" desc:"Credit Crewlet on every commit an executor authors as itself: Co-authored-by: Crewlet <noreply@crewlet.com>, Crewlet-Seat naming the seat, Crewlet-Run naming the run, and Crewlet-Work-Item naming the item its turn is charged to. Unset = true; false = credit nothing."`

	// Setup is the engine-wide provisioning applied to every box before
	// each seat's own extras. The engine ships NO steps of its own — git
	// auth included: the documented recipe is config, so an operator can
	// see and change every command that touches their box.
	Setup []SandboxSetupStep `yaml:"setup,omitempty" json:"setup,omitempty" desc:"Provisioning steps applied to every box before per-seat extras."`
}

// HostGrace is [SandboxProvider.HostGraceSeconds] as a duration, zero when
// unset: the sandbox manager applies the default ([sandbox.DefaultHostGrace]),
// so it lives in one place, as [SandboxProvider.PauseTTL]'s does.
func (s *SandboxProvider) HostGrace() time.Duration {
	if s.HostGraceSeconds <= 0 {
		return 0
	}
	return time.Duration(s.HostGraceSeconds * float64(time.Second))
}

// MaxTurns is the agentic-round cap one executor run takes when its seat
// names none, zero for uncapped ([SandboxProvider.DefaultMaxTurns]).
// Nil-safe, so a company with no catalogue reads uncapped rather than
// panicking: such a company runs no box at all.
func (s *SandboxProvider) MaxTurns() int {
	if s == nil {
		return 0
	}
	return s.DefaultMaxTurns
}

// RoundCap is the agentic-round cap r's executor runs take: its own
// sandbox.max_turns where written (0 opting out of a company-wide cap), else
// [SandboxProvider.MaxTurns]; zero for uncapped.
func (c *Company) RoundCap(r *Role) int {
	if r.Sandbox != nil && r.Sandbox.MaxTurns != nil {
		return *r.Sandbox.MaxTurns
	}
	return c.Providers.Sandbox.MaxTurns()
}

// DefaultHoldCheck is how often a held run's agent is asked again where nobody
// set it: TWO HOURS, chosen by the product's owner in place of a limit on the
// hold. Long enough that a build or a test suite is seldom asked about, and a
// re-ask is cheap (a tool call and the end of a turn); short enough that a run
// held by a hung command or a dead harness is caught the same working day.
const DefaultHoldCheck = 2 * time.Hour

// MinHoldCheckSeconds is the shortest check: under a minute the asking costs
// more requests than the wait it watches.
const MinHoldCheckSeconds = 60

// MaxHoldCheckSeconds is the longest check, a day: the check is all that ends a
// run held by a hung command, and one that stands longer keeps its seat busy
// past the working day somebody would have noticed it in.
const MaxHoldCheckSeconds = 24 * 60 * 60

// holdCheckInRange reports whether n can be a check interval.
func holdCheckInRange(n int) bool { return n >= MinHoldCheckSeconds && n <= MaxHoldCheckSeconds }

// HoldCheck is how often a held run is checked where its seat names no
// interval ([SandboxProvider.DefaultHoldCheckSeconds]). Nil-safe, as
// [SandboxProvider.MaxTurns] is.
func (s *SandboxProvider) HoldCheck() time.Duration {
	if s == nil || s.DefaultHoldCheckSeconds == nil {
		return DefaultHoldCheck
	}
	return time.Duration(*s.DefaultHoldCheckSeconds) * time.Second
}

// AttributesCommits reports whether an executor's own commits credit Crewlet
// ([SandboxProvider.CommitAttribution]): unless the company set false.
// Nil-safe, as [SandboxProvider.MaxTurns] is: a company with no catalogue
// runs no box, so nothing reads the answer.
func (s *SandboxProvider) AttributesCommits() bool {
	return s == nil || s.CommitAttribution == nil || *s.CommitAttribution
}

// ChromiumSandbox is Chromium's own sandbox in a browser seat's box in cell:
// waived only where that cell's block sets chromium_sandbox exactly waived
// (local's for container, kubernetes' for kubernetes), and required, the
// stricter, for an unset value, one this build does not know and any other
// cell. Nil-safe, as [SandboxProvider.MaxTurns] is.
func (s *SandboxProvider) ChromiumSandbox(cell Placement) browser.ChromiumSandbox {
	if s.chromiumSandboxIn(cell) != browser.SandboxWaived {
		return browser.SandboxRequired
	}
	return browser.SandboxWaived
}

// chromiumSandboxIn is chromium_sandbox as cell's block writes it, "" where
// the block or the field is absent.
func (s *SandboxProvider) chromiumSandboxIn(cell Placement) browser.ChromiumSandbox {
	switch {
	case s == nil:
	case cell == PlacementContainer && s.Local != nil:
		return s.Local.ChromiumSandbox
	case cell == PlacementKubernetes && s.Kubernetes != nil:
		return s.Kubernetes.ChromiumSandbox
	}
	return ""
}

// PauseTTL is the paused-box TTL as configured, or nil when the field is
// absent and the default applies, resolved by the caller so it lives in ONE
// place ([sandbox.DefaultPauseTTL]). A POINTER OUT as well as in: 0 is "never
// pause", absent is "take the 1800s default", and collapsing the two holds
// every paused box for a company that asked never to pause.
//
// The TTL trades the disk and memory a paused box holds against an answer
// finding the run's working tree as it left it. The run's harness session is
// continued from the turn's kept capture whether or not the box is still
// there; where the turn kept none, the paused box is the session's one copy,
// and an answer after the pause ends carries the run on in a session of its own.
func (s *SandboxProvider) PauseTTL() *float64 {
	return s.DefaultPauseTTLSeconds
}

// Enabled reports whether the catalogue configures any box at all: `local:`
// serves direct and container, `kubernetes:` the kubernetes cell, and the
// double answers every placement.
//
// A catalogue with nothing in it is not enabled: the block was written and
// configures no box, so no executor run has anywhere to happen.
func (s *SandboxProvider) Enabled() bool {
	return s != nil && (s.Fake || s.Local != nil || s.Kubernetes != nil)
}

// Cells are the cells the catalogue's blocks serve, in the closed set's
// order: `local:` serves direct and container, `kubernetes:` the kubernetes
// cell, and the double every cell.
func (s *SandboxProvider) Cells() []Placement {
	var out []Placement
	for _, cell := range Placements {
		if s != nil && (s.Fake || s.serves(cell)) {
			out = append(out, cell)
		}
	}
	return out
}

// serves reports whether one of the catalogue's real blocks serves cell.
func (s *SandboxProvider) serves(cell Placement) bool {
	if cell == PlacementKubernetes {
		return s.Kubernetes != nil
	}
	return s.Local != nil
}

// servingBlock is the path of the block that serves cell.
func servingBlock(cell Placement) string {
	if cell == PlacementKubernetes {
		return "providers.sandbox.kubernetes"
	}
	return "providers.sandbox.local"
}

// RunIn is where a run launched on an entry that names no placement
// happens, or empty when the catalogue cannot answer that on its own.
//
// EMPTY IS A REAL ANSWER, not a failure to compute one: `direct` runs the
// harness as the engine user with the engine's own filesystem access, and
// `container` needs an image holding the harness. Guessing either for an
// operator who wrote neither is the kind of default that is discovered
// afterwards. Validation turns the empty answer into a message naming both
// fields that would fix it.
func (s *SandboxProvider) RunIn() Placement {
	switch {
	case s == nil:
		return ""
	case s.DefaultRunIn != "":
		return s.DefaultRunIn
	case s.Fake:
		// The double runs nowhere, so nothing is being chosen on the
		// operator's behalf and the cell only names itself in events.
		return PlacementDirect
	}
	// `local:` is two answers — direct and container are different security
	// decisions about the same host — so it does not resolve.
	return ""
}

// runInAt is the path of what names [SandboxProvider.RunIn]: its
// default_run_in where it is written, else the block itself — resolved from
// the catalogue's own shape rather than written, so a message points at the
// block, not at a field the operator will not find.
func (s *SandboxProvider) runInAt() string {
	if s != nil && s.DefaultRunIn != "" {
		return "providers.sandbox.default_run_in"
	}
	return "providers.sandbox"
}

func (s *SandboxProvider) validate(path Path) error {
	var p problems
	switch {
	case !s.Enabled():
		// A block that names no backend is an unfinished edit: every agent
		// seat's executor runs in one of its cells, and this one has none
		// to run in.
		p.add(path, ErrMissing,
			"a sandbox block configures nothing: give it `local:`, `kubernetes:` or "+
				"`fake: true`. Every agent seat's executor runs in one of its "+
				"cells; only a company with no agent seat or no providers.llm entry "+
				"yet may leave the block out")
		return p.err()
	case s.Fake && (s.Local != nil || s.Kubernetes != nil):
		// The double is not a backend beside the real one — it replaces
		// it, so a real block underneath it reads as configuration and
		// configures nothing.
		p.add(at(path, "fake"), ErrConflict,
			"the in-process double answers every placement, so a `local:` or "+
				"`kubernetes:` block beside it is never read. Remove one of them")
		return p.err()
	}

	if s.Local != nil {
		p.wrap(s.Local.validate(at(path, "local")))
	}
	if s.Kubernetes != nil {
		p.wrap(s.Kubernetes.validate(at(path, "kubernetes")))
	}

	switch {
	case s.DefaultRunIn == "":
		// NOT REFUSED HERE, even when the catalogue is ambiguous: whether
		// a default is NEEDED is a question about the entries the seats'
		// executors launch on, and this block cannot see them. An entry
		// that names no cell against an ambiguous catalogue is refused
		// where it is written, with a message offering this field as the
		// other remedy — see [Company.validateSandboxPlacement]. Refused
		// here unconditionally, the remedy that message offered ("give
		// every entry its own run_in") could never pass.
	case !slices.Contains(Placements, s.DefaultRunIn):
		p.add(at(path, "default_run_in"), ErrUnknownValue, "%q (want %s)",
			s.DefaultRunIn, words.Or(Placements))
	}

	if s.HostGraceSeconds < 0 {
		p.add(at(path, "host_grace_seconds"), ErrOutOfRange,
			"must be positive, or 0 for the default, got %v", s.HostGraceSeconds)
	}
	if s.DefaultMaxTurns < 0 {
		p.add(at(path, "default_max_turns"), ErrOutOfRange,
			"%d (a round cap cannot be negative; omit the field, or set 0, to "+
				"leave executor runs uncapped)", s.DefaultMaxTurns)
	}
	if n := s.DefaultHoldCheckSeconds; n != nil && !holdCheckInRange(*n) {
		p.add(at(path, "default_hold_check_seconds"), ErrOutOfRange,
			"%d (a held run is checked at most once a minute and at least once a "+
				"day; omit the field for the default of %d, or set it from %d to %d)",
			*n, int(DefaultHoldCheck/time.Second), MinHoldCheckSeconds, MaxHoldCheckSeconds)
	}
	// A NEGATIVE value is refused: an unbounded pause is the leak this knob
	// exists to prevent.
	if s.DefaultPauseTTLSeconds != nil && *s.DefaultPauseTTLSeconds < 0 {
		p.add(at(path, "default_pause_ttl_seconds"), ErrOutOfRange,
			"must not be negative: an unbounded pause holds the box's disk and "+
				"memory on its node for good. Use 0 to never pause, or omit "+
				"the field for the 1800s default")
	}
	for i := range s.Setup {
		p.wrap(s.Setup[i].validate(idx(at(path, "setup"), i)))
	}
	return p.err()
}

// localBlock is the configured local backend, nil-safe on the catalogue so a
// company with no providers.sandbox at all reads as "no block" rather than
// panicking inside a cross-field rule that has to run either way.
func (s *SandboxProvider) localBlock() *LocalSandbox {
	if s == nil {
		return nil
	}
	return s.Local
}

// KubernetesSandbox is the `kubernetes:` block: the namespace the engine
// starts its boxes in, as pods of the cluster it runs in, and the shape of
// every box pod (ADR-0192). The engine's pod reaches the API server with the
// token its kubelet projects; whoever runs the engine grants that token pods,
// their exec and Secrets in Namespace alone, and bounds the namespace with a
// quota and a limit range the engine cannot change.
type KubernetesSandbox struct {
	// Namespace is where every box pod and its per-run Secret is made.
	Namespace string `yaml:"namespace" json:"namespace" desc:"The namespace the engine makes its box pods in."`

	// Image is every box pod's image, pinned by digest: it holds a POSIX sh
	// with the tools the engine drives a box with (docs/concepts/code-sandbox.md)
	// and the harnesses the seats run, and where the company's checks run in
	// this cell ([Company.ChecksCell]) git and what they build with.
	Image string `yaml:"image" json:"image" desc:"Every box pod's image, pinned by digest (name@sha256:...). It holds a POSIX sh and the harnesses, and where the company's code checks run in this cell, git 2.40 or newer and what they build with."`

	// RuntimeClass is the RuntimeClass every box runs under: a sandboxed
	// runtime, since a box runs code the company's people and agents supply.
	RuntimeClass string `yaml:"runtime_class" json:"runtime_class" desc:"The RuntimeClass every box pod runs under, such as gvisor."`

	// NodeSelector and Tolerations place every box on the nodes meant for
	// boxes.
	NodeSelector map[string]string      `yaml:"node_selector,omitempty" json:"node_selector,omitempty" desc:"Node labels every box pod is placed by."`
	Tolerations  []KubernetesToleration `yaml:"tolerations,omitempty" json:"tolerations,omitempty" desc:"The taints of the box nodes every box pod tolerates."`

	// DefaultSize is the least a box requests, more where its seat's last
	// boxes used more (ADR-0194); Ceiling is what every box is limited to.
	DefaultSize BoxSize `yaml:"default_size" json:"default_size" desc:"The least a box pod requests: a seat's first box asks for this, a later one what the seat's last boxes used, up to the ceiling."`
	Ceiling     BoxSize `yaml:"ceiling" json:"ceiling" desc:"What every box pod is limited to, at least its default size."`

	// MaxRunSeconds is every box pod's hard time limit (its
	// activeDeadlineSeconds), paused or not: the cell's own bound on what one
	// box can use, not a run limit of the engine's, which the box's end
	// carries on from like any box that is gone.
	MaxRunSeconds int `yaml:"max_run_seconds" json:"max_run_seconds" js:"min=600" desc:"Every box pod's hard time limit, in seconds, paused or not. At least 600."`

	// ChromiumSandbox is Chromium's own sandbox in a browser seat's kubernetes
	// box, held as [LocalSandbox.ChromiumSandbox] is for a container box: an
	// admission rule ([Company.validateBrowserSeats]), read through
	// [SandboxProvider.ChromiumSandbox].
	ChromiumSandbox browser.ChromiumSandbox `yaml:"chromium_sandbox,omitempty" json:"chromium_sandbox,omitempty" js:"enum=required|waived" desc:"Chromium's own sandbox in a browser seat's kubernetes box: required (default) or waived, which runs Chromium with --no-sandbox."`

	// StorageClass, where set, keeps a conversation's box home on a
	// PersistentVolumeClaim of this class, so its next turn continues in it on
	// any node (ADR-0204); unset, every home is the pod's own and goes with
	// it. The class binds at its claim's first pod (WaitForFirstConsumer) and
	// reclaims by Delete, which the engine checks before it keeps a box.
	StorageClass string `yaml:"storage_class,omitempty" json:"storage_class,omitempty" desc:"The StorageClass a conversation's box home is kept on, as a PersistentVolumeClaim its next turn continues in on any node: one whose volumes are encrypted at rest, since a kept home is plaintext on its volume (the EBS CSI driver's class needs encrypted: \"true\" and kmsKeyId; it defaults to plaintext). It binds at its claim's first pod (volumeBindingMode WaitForFirstConsumer) and deletes its volumes (reclaimPolicy Delete). Unset, no box is kept: every home goes with its pod."`

	// HomeBytes is the size of each kept home's claim, read through
	// [KubernetesSandbox.HomeSize]: unset is [DefaultKubeHomeBytes].
	HomeBytes *int64 `yaml:"home_bytes,omitempty" json:"home_bytes,omitempty" js:"min=1073741824;max=1099511627776" desc:"The size of each kept home's claim, in bytes, with storage_class. Unset = 10 GiB, over twice the largest turn-end home measured (4.08 GB, a cold Go build); 1 GiB to 1 TiB."`
}

// DefaultKubeHomeBytes is a kept home's claim size where home_bytes is unset:
// over twice the largest turn-end home measured (4.08 GB, a cold Go build on a
// 2-core build VM), so one such build and its next turn's fit.
const DefaultKubeHomeBytes int64 = 10 << 30

// MinKubeHomeBytes is the least home_bytes takes: below a checkout and a
// harness's own files (0.83 GB measured with Claude Code), a home fills at its
// first turn.
const MinKubeHomeBytes int64 = 1 << 30

// maxKubeHomeBytes is the most home_bytes takes, 1 TiB, a hundred times the
// default: a larger value is a unit mistake (a size in KiB written as bytes'
// worth), not a home.
const maxKubeHomeBytes int64 = 1 << 40

// HomeSize is a kept home's claim size ([KubernetesSandbox.HomeBytes]): unset
// is the default.
func (k *KubernetesSandbox) HomeSize() int64 {
	if k == nil || k.HomeBytes == nil {
		return DefaultKubeHomeBytes
	}
	return *k.HomeBytes
}

// MinBoxRunSeconds is the shortest hard time limit a box may have: a box
// starts, clones and provisions within minutes, and a limit below ten would
// end most boxes before their harness began.
const MinBoxRunSeconds = 600

// BoxSize is a box pod's CPU and memory.
type BoxSize struct {
	CPUMillicores int `yaml:"cpu_millicores" json:"cpu_millicores" js:"min=1" desc:"CPU, in thousandths of a core."`
	MemoryMiB     int `yaml:"memory_mib" json:"memory_mib" js:"min=1" desc:"Memory, in MiB."`
}

// MinBoxMemoryMiB is the least memory a box may have: a harness's runtime and
// a git checkout do not fit in less.
const MinBoxMemoryMiB = 512

// kubeName is why s cannot be what as the API server judges it (check, one
// of apimachinery's validators, so the block is held to the rules the API
// server applies to what it creates), or nil.
func kubeName(what string, check func(string) []string, s string) error {
	if why := check(s); len(why) > 0 {
		return fmt.Errorf("%q is not %s: %s", s, what, strings.Join(why, "; "))
	}
	return nil
}

// digestPinning is an image reference's sha256 digest, at its end.
var digestPinning = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)

// imageByDigest is why image is not an image reference pinned by its sha256
// digest, or nil. A tag can be moved to other bytes after the document is
// applied; a digest names exactly the image that was reviewed.
func imageByDigest(image string) error {
	switch {
	case strings.TrimSpace(image) != image || image == "" || strings.ContainsAny(image, " \t\n"):
		return fmt.Errorf("%q is not an image reference", image)
	case !digestPinning.MatchString(image):
		return fmt.Errorf("%q is not pinned by digest: write it as name@sha256:<64 hex digits>, "+
			"so every box runs exactly the image that was reviewed", image)
	}
	return nil
}

// KubernetesToleration is one taint a box pod tolerates, as Kubernetes spells
// it.
type KubernetesToleration struct {
	Key      string `yaml:"key,omitempty" json:"key,omitempty" desc:"The taint's key; empty with operator Exists tolerates every taint."`
	Operator string `yaml:"operator,omitempty" json:"operator,omitempty" js:"enum=Equal|Exists" desc:"Equal (the default) or Exists."`
	Value    string `yaml:"value,omitempty" json:"value,omitempty" desc:"The taint's value, for operator Equal."`
	Effect   string `yaml:"effect,omitempty" json:"effect,omitempty" js:"enum=NoSchedule|PreferNoSchedule|NoExecute" desc:"The taint's effect; empty tolerates every effect."`
}

func (k *KubernetesSandbox) validate(path Path) error {
	var p problems
	if err := kubeName("a namespace (a DNS label)", content.IsDNS1123Label, k.Namespace); err != nil {
		p.add(at(path, "namespace"), ErrShape, "%v", err)
	}
	if err := imageByDigest(k.Image); err != nil {
		p.add(at(path, "image"), ErrShape, "%v", err)
	}
	if err := kubeName("a RuntimeClass", content.IsDNS1123Subdomain, k.RuntimeClass); err != nil {
		p.add(at(path, "runtime_class"), ErrShape,
			"%v. Every box runs code the company's people and agents supply, so it names a sandboxed runtime", err)
	}
	for _, key := range slices.Sorted(maps.Keys(k.NodeSelector)) {
		if err := kubeName("a label key", content.IsLabelKey, key); err != nil {
			p.add(entry(at(path, "node_selector"), key), ErrShape, "%v", err)
		} else if err := kubeName("a label value", content.IsLabelValue, k.NodeSelector[key]); err != nil {
			p.add(entry(at(path, "node_selector"), key), ErrShape, "%v", err)
		}
	}
	for i, t := range k.Tolerations {
		p.wrap(t.validate(idx(at(path, "tolerations"), i)))
	}
	p.wrap(k.DefaultSize.validate(at(path, "default_size")))
	p.wrap(k.Ceiling.validate(at(path, "ceiling")))
	if k.DefaultSize.CPUMillicores > k.Ceiling.CPUMillicores || k.DefaultSize.MemoryMiB > k.Ceiling.MemoryMiB {
		p.add(at(path, "default_size"), ErrConflict,
			"a box's default size is above its ceiling, which every box is limited to: lower it to the ceiling or below")
	}
	if k.MaxRunSeconds < MinBoxRunSeconds {
		p.add(at(path, "max_run_seconds"), ErrOutOfRange,
			"%d (every box pod needs a hard time limit of at least %d seconds: a box starts and provisions "+
				"within minutes)", k.MaxRunSeconds, MinBoxRunSeconds)
	}
	if k.StorageClass != "" {
		if err := kubeName("a StorageClass", content.IsDNS1123Subdomain, k.StorageClass); err != nil {
			p.add(at(path, "storage_class"), ErrShape, "%v", err)
		}
	}
	switch v := k.HomeBytes; {
	case v != nil && k.StorageClass == "":
		p.add(at(path, "home_bytes"), ErrConflict,
			"a kept home's size takes storage_class, the class its claim is made in: set it, or remove home_bytes")
	case v != nil && (*v < MinKubeHomeBytes || *v > maxKubeHomeBytes):
		p.add(at(path, "home_bytes"), ErrOutOfRange, "%d is outside %d..%d bytes", *v, MinKubeHomeBytes,
			maxKubeHomeBytes)
	}
	return p.err()
}

func (b BoxSize) validate(path Path) error {
	var p problems
	if b.CPUMillicores < 1 {
		p.add(at(path, "cpu_millicores"), ErrOutOfRange, "%d (a box needs some CPU: at least 1)", b.CPUMillicores)
	}
	if b.MemoryMiB < MinBoxMemoryMiB {
		p.add(at(path, "memory_mib"), ErrOutOfRange,
			"%d (a box needs at least %d MiB: a harness's runtime and a git checkout do not fit in less)",
			b.MemoryMiB, MinBoxMemoryMiB)
	}
	return p.err()
}

func (t KubernetesToleration) validate(path Path) error {
	var p problems
	switch t.Operator {
	case "", "Equal":
		if t.Key == "" {
			p.add(at(path, "key"), ErrMissing, "operator Equal tolerates one taint, named by its key")
		}
	case "Exists":
		if t.Value != "" {
			p.add(at(path, "value"), ErrConflict, "operator Exists tolerates any value, so it takes none")
		}
	default:
		p.add(at(path, "operator"), ErrUnknownValue, "%q (want Equal or Exists)", t.Operator)
	}
	if t.Key != "" {
		if err := kubeName("a label key", content.IsLabelKey, t.Key); err != nil {
			p.add(at(path, "key"), ErrShape, "%v", err)
		}
	}
	if err := kubeName("a label value", content.IsLabelValue, t.Value); err != nil {
		p.add(at(path, "value"), ErrShape, "%v", err)
	}
	switch t.Effect {
	case "", "NoSchedule", "PreferNoSchedule", "NoExecute":
	default:
		p.add(at(path, "effect"), ErrUnknownValue, "%q (want NoSchedule, PreferNoSchedule or NoExecute)", t.Effect)
	}
	return p.err()
}

// ContainerRuntime is which container CLI to drive.
type ContainerRuntime string

// The container runtimes. `auto` prefers docker and falls back to podman,
// which is the rootless default on Fedora/RHEL and takes the same
// subcommands.
const (
	RuntimeAuto   ContainerRuntime = "auto"
	RuntimeDocker ContainerRuntime = "docker"
	RuntimePodman ContainerRuntime = "podman"
)

// ContainerRuntimes is the closed set.
var ContainerRuntimes = []ContainerRuntime{RuntimeAuto, RuntimeDocker, RuntimePodman}

// LocalSandbox is the local backend's block: the engine host as a code
// runtime, so a run can use the subscription login already established.
//
// IT CARRIES NO CONTAINMENT OF ITS OWN. `run_in: direct` and `run_in:
// container` are both served by this one block, per entry, because they are a
// choice about ONE RUNTIME'S WORK rather than about the host: the run that
// needs the operator's own login and the run whose generated code must not see
// the engine's filesystem are different runs on the same machine. A
// block-level mode could only ever answer for both.
type LocalSandbox struct {
	// Image is the container image, required wherever an executor run is
	// placed in a container, with deliberately no default: a box whose image
	// lacks the harness fails only once an agent tries to use it. On a company
	// hosting code it is also what runs checks, unless they run in the
	// kubernetes cell ([Company.ChecksCell]): each check is a container made
	// from it on a Gitlet node, so it holds git and whatever the checks build
	// with.
	Image string `yaml:"image,omitempty" json:"image,omitempty" desc:"Container image: with the harness installed for an executor run's box, and git 2.40 or newer and what its checks build with for a check's. Required where an executor run is placed in a container; on a company hosting code (code.backend: gitlet), setting it runs the repositories' checks in containers made from it, unless default_run_in is kubernetes and the kubernetes block runs them as pods."`

	Runtime ContainerRuntime `yaml:"runtime,omitempty" json:"runtime,omitempty" js:"enum=auto|docker|podman" desc:"Container CLI to drive."`

	// StateDir is the parent directory for box directories: the company's
	// BOX ROOT. Boxes are removed at teardown, and one a crashed engine left
	// is reclaimed by its node. It applies to both placements (a direct box is
	// a directory under it too), so every box the engine makes on its host
	// lands on the one volume sized for boxes.
	StateDir string `yaml:"state_dir,omitempty" json:"state_dir,omitempty" desc:"Parent directory for box directories; used by both placements."`

	// Network is the container network. Empty uses the runtime's default.
	// Setting `none` cuts the box off entirely — which also cuts off the
	// harness's LLM, so only do it for purely local work.
	Network string `yaml:"network,omitempty" json:"network,omitempty" desc:"Container network; setting it to none also cuts off the harness's LLM."`

	// RunArgs are spliced into the container run command (--cpus,
	// --memory, extra mounts, --user). This is where a container box is
	// SIZED.
	RunArgs []string `yaml:"run_args,omitempty" json:"run_args,omitempty" desc:"Extra container run arguments. This is where a container box is sized."`

	// RuntimeEnv is the environment DECLARED for the container runtime's own CLI
	// (every `docker`/`podman` call the backend makes), over the fixed rule it
	// always gets (hostbox.ContainerRuntime: the host allowlist, the engine
	// user's locations and the runtime's own DOCKER_/CONTAINER_/CONTAINERS_/
	// PODMAN_ settings).
	//
	// The channel the fixed rule cannot be: what a runtime's HELPERS read is
	// open-ended (the cloud role, profile or key file a registry credential
	// helper pulls a private image with). It is the MCP server's `env:` for the
	// runtime, resolved the same way at the edge, and never reaches a box: that
	// is `role.sandbox.env`. A credential field, for the reason an MCP server's
	// `env:` is one.
	RuntimeEnv map[string]string `secret:"true" yaml:"runtime_env,omitempty" json:"runtime_env,omitempty" desc:"Environment for the container runtime's own CLI (not the box); ${VAR} supported."`

	// ChromiumSandbox is Chromium's own sandbox in a browser seat's container
	// box: required, the default, or waived, which runs Chromium with
	// --no-sandbox. Read through [SandboxProvider.ChromiumSandbox]; the
	// kubernetes block holds its own ([KubernetesSandbox.ChromiumSandbox]).
	//
	// HELD BY NO RUNNABLE RULE: a later build may add a value, and this build
	// runs such a revision on the stricter reading. Off its list, or set where
	// no browser seat's box is a container, it is refused as an admission rule
	// ([Company.validateBrowserSeats]), not among containerOnly's fields: a
	// container box with no browser does not read it either.
	ChromiumSandbox browser.ChromiumSandbox `yaml:"chromium_sandbox,omitempty" json:"chromium_sandbox,omitempty" js:"enum=required|waived" desc:"Chromium's own sandbox in a browser seat's container box: required (default) or waived, which runs Chromium with --no-sandbox."`

	// KeptBoxesMaxBytes is the most the boxes a node keeps after their turn
	// for their conversation's next turn may hold on state_dir's disk, together
	// with the boxes of its runs parked on a question (ADR-0204), read through
	// [LocalSandbox.KeptBoxesBudget]: unset is [DefaultKeptBoxesMaxBytes], 0 a
	// budget no box fits, so the node keeps none. The node evicts the longest
	// idle kept box past it, never a parked one.
	KeptBoxesMaxBytes *int64 `yaml:"kept_boxes_max_bytes,omitempty" json:"kept_boxes_max_bytes,omitempty" js:"min=0;max=17592186044416" desc:"Most bytes the boxes each node keeps after their turn, for their conversation's next turn, may hold on state_dir's disk together with the boxes of its runs parked on a question. Unset = 32 GiB, about eight boxes of a cold Go build (4.08 GB) or 38 of a checkout and Claude Code (0.83 GB); 0 keeps no box; otherwise 5 GiB (one Go box) to 16 TiB. The node evicts the longest idle kept box past it, or while the disk has under 5 GiB free; a parked box is never evicted. Where sealing an evicted box meets an outage (the coordination store, the executor log or the object store does not answer), a value set here is still never passed: the longest idle box is tried again for two minutes after its seal first fails, or for one upload of six minutes, then deleted with its uncommitted work. Unset, boxes are kept past 32 GiB instead, until the disk has under 5 GiB free; so writing the default down is not the same as leaving it unset."`
}

// DefaultKeptBoxesMaxBytes is a node's kept-box budget where
// kept_boxes_max_bytes is unset: 32 GiB holds about eight boxes of a cold Go
// build (4.08 GB measured at turn end on a 2-core build VM) or about 38 of a
// checkout and Claude Code (0.83 GB), on a state_dir disk the docs size at
// 64 GiB or more.
const DefaultKeptBoxesMaxBytes int64 = 32 << 30

// MinKeptBoxesMaxBytes is the least budget kept_boxes_max_bytes takes but 0:
// one box of the largest turn-end size measured (4.08 GB) fits under it, so a
// smaller budget would keep none of those.
const MinKeptBoxesMaxBytes int64 = 5 << 30

// maxKeptBoxesMaxBytes is the most kept_boxes_max_bytes takes, 16 TiB: past
// any disk a node's boxes share, so a larger value is a typo.
const maxKeptBoxesMaxBytes int64 = 16 << 40

// KeptBoxesBudget is the node's kept-box budget ([LocalSandbox.KeptBoxesMaxBytes]):
// unset, or a nil block, is the default.
func (l *LocalSandbox) KeptBoxesBudget() int64 {
	if l == nil || l.KeptBoxesMaxBytes == nil {
		return DefaultKeptBoxesMaxBytes
	}
	return *l.KeptBoxesMaxBytes
}

// KeptBoxesOutageBudget is what the kept boxes may hold while their seals meet an outage:
// the budget somebody set, a promise an outage does not break, since what set it (another
// tenant of the disk, a volume's own size limit) is nothing the engine sees; nil where none
// is set, for no bound but the disk's.
func (l *LocalSandbox) KeptBoxesOutageBudget() *int64 {
	if l == nil {
		return nil
	}
	return l.KeptBoxesMaxBytes
}

// containerOnly are the fields no direct box reads, named as an operator
// wrote them. A value that means nothing where it is written is the silence
// this package spends most of its rules on, and the check that reports it
// needs the SEATS' executor chains — see (*Company).validateSandboxPlacement.
func (l *LocalSandbox) containerOnly() []struct{ field, value string } {
	set := func(n int) string {
		if n > 0 {
			return "set"
		}
		return ""
	}
	return []struct{ field, value string }{
		{"image", l.Image},
		{"runtime", string(l.Runtime)},
		{"network", l.Network},
		{"run_args", set(len(l.RunArgs))},
		{"runtime_env", set(len(l.RuntimeEnv))},
	}
}

// unsuppliedEnvArgs is every bare `-e NAME` in run_args — the index it was
// written at and the name — that the runtime's CLI has nothing for.
//
// A bare `-e NAME` (`--env NAME`, `--env=NAME`, `-eNAME`) COPIES NAME FROM
// THE RUNTIME CLI'S OWN ENVIRONMENT, and that environment is the fixed rule
// plus runtime_env — never the engine's. So a name neither carries arrives in
// the box as nothing at all, silently: the container starts, and whatever
// read the variable finds it unset. `-e NAME=value` names its own value and
// is not this question.
func (l *LocalSandbox) unsuppliedEnvArgs() []struct {
	at   int
	name string
} {
	var out []struct {
		at   int
		name string
	}
	for i := 0; i < len(l.RunArgs); i++ {
		arg, at := l.RunArgs[i], i
		var value string
		switch {
		case arg == "-e" || arg == "--env":
			if i+1 >= len(l.RunArgs) {
				continue
			}
			i++
			value, at = l.RunArgs[i], i
		case strings.HasPrefix(arg, "--env="):
			value = strings.TrimPrefix(arg, "--env=")
		case strings.HasPrefix(arg, "-e") && !strings.HasPrefix(arg, "--"):
			value = strings.TrimPrefix(strings.TrimPrefix(arg, "-e"), "=")
		default:
			continue
		}
		if value == "" || strings.Contains(value, "=") {
			continue
		}
		if _, declared := l.RuntimeEnv[value]; declared || hostbox.ContainerRuntimeCarries(value) {
			continue
		}
		out = append(out, struct {
			at   int
			name string
		}{at, value})
	}
	return out
}

func (l *LocalSandbox) validate(path Path) error {
	var p problems
	if v := l.KeptBoxesMaxBytes; v != nil && *v != 0 && (*v < MinKeptBoxesMaxBytes || *v > maxKeptBoxesMaxBytes) {
		p.add(at(path, "kept_boxes_max_bytes"), ErrOutOfRange,
			"%d is outside %d..%d bytes, and 0 keeps no box", *v, MinKeptBoxesMaxBytes, maxKeptBoxesMaxBytes)
	}
	if l.Runtime != "" && !slices.Contains(ContainerRuntimes, l.Runtime) {
		p.add(at(path, "runtime"), ErrUnknownValue, "%q (want %s)", l.Runtime, words.Or(ContainerRuntimes))
	}
	// A MEMORY SIZE THE RUNTIME WOULD REFUSE fails every box at its create;
	// refused here, at the argument, it is said before any seat runs.
	if i, value := memoryArg(l.RunArgs); i >= 0 {
		if _, ok := ramInBytes(value); !ok {
			p.add(idx(at(path, "run_args"), i), ErrShape, "%s", memorySizeRefused(value))
		}
	}
	// A NAME OUTSIDE THE ENVIRONMENT'S OWN GRAMMAR is refused rather than
	// handed on: `A=B` as a key would set a variable called A to `B=…`, and
	// a name with a space in it is one no process can read back.
	for _, name := range slices.Sorted(maps.Keys(l.RuntimeEnv)) {
		if !envref.ValidName(name) {
			p.add(entry(at(path, "runtime_env"), name), ErrShape,
				"%q is not an environment variable name (letters, digits and "+
					"underscores, not starting with a digit)", name)
		}
	}
	return p.err()
}

// SandboxSetupStep is one declarative provisioning unit applied to a fresh
// box.
//
// Every provisioning concern goes through this one apply, env-merge and brief
// pipeline. Steps come only from providers.sandbox.setup and role.sandbox.setup,
// but for git's two exceptions: an installed module may sign it in at its app's
// host, and a repository on Gitlet is a run's GRANT, which the engine clones into
// the box itself after these steps, with the run's own credential (ADR-0093) — and
// no step's env may set the variables that credential and its clones read
// ([ReservedSandboxEnv]).
type SandboxSetupStep struct {
	// Name identifies the step in logs and in setup-failure errors.
	Name string `yaml:"name" json:"name" js:"required" desc:"Short identifier used in logs and failure messages."`

	// Files are written into the box (path -> content) before Commands run.
	//
	// A CREDENTIAL FIELD, because provisioning is what these files are for: a
	// registry's auth file, a git credential store, a cloud CLI's config. A
	// file's content is shown on a config read only when it is exactly one
	// ${VAR} reference, and masked otherwise.
	//
	// CONTENT RATHER THAN A SETTING (`secret:"content"`, see internal/secrets): a
	// body that is exactly one ${VAR} is read at launch as the value that
	// variable holds, byte for byte; any other body is written as it is, so a
	// `${HOME}` in a script or `${NPM_TOKEN}` in an .npmrc is the box's own
	// syntax, expanded there from the run environment, never the engine host's.
	Files map[string]string `secret:"content" yaml:"files,omitempty" json:"files,omitempty" desc:"Files written into the box before commands run; a body that is exactly one ${VAR} is that variable's value."`

	// Commands run in order after the files land. A non-zero exit fails
	// the whole acquisition — the harness's brief promises this
	// environment, so a partially provisioned box must never reach a run.
	Commands []string `yaml:"commands,omitempty" json:"commands,omitempty" desc:"Shell commands run in order; a non-zero exit fails the box."`

	// Env is merged into the harness's run environment.
	//
	// It stays VERBATIM here and is resolved exactly once, with the rest
	// of the sandbox env at launch. Resolving it at load as well would
	// double-resolve and silently mangle any secret whose real value
	// contains a literal ${...}.
	//
	// Tagged as a credential like its sibling role.sandbox.env: both are
	// merged into the same run environment, which is where an external
	// service token is declared.
	Env map[string]string `secret:"true" yaml:"env,omitempty" json:"env,omitempty" desc:"Env merged into the run; resolved once at launch, not at load."`

	// OptionalKeys names the keys of Env, and the paths of Files, whose value
	// may resolve to nothing: such a variable is left out of the run and
	// such a file is not written, quietly. Any other reference that resolves
	// to nothing is left out too, and the run's start is logged naming it
	// (sandbox_env_unresolved) — see [RoleSandbox.OptionalKeys], the seat's
	// own block's half, for why an executor run starts either way.
	OptionalKeys []string `yaml:"optional_keys,omitempty" json:"optional_keys,omitempty" desc:"Keys of env, or paths of files, whose value may resolve to nothing; left out quietly rather than logged as a gap in the run's environment."`

	// Brief is the paragraph handed to the harness: what this step
	// made TRUE about its box. Never resolved — it is agent-facing text,
	// and substituting engine-host environment into it would be surprising
	// at best.
	Brief string `yaml:"brief,omitempty" json:"brief,omitempty" desc:"What this step made true about the box, told to the harness."`

	// TimeoutSeconds is how long each of this step's commands may run.
	//
	// Provisioning is not a control-plane call. Without its own budget
	// these commands inherited the backend's control timeout — sized for a
	// mkdir, not for work — so any real step (a dependency install, a cold
	// image pull, a large clone) was killed and failed the acquisition.
	TimeoutSeconds float64 `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty" js:"min=0" desc:"Per-command wall-clock cap for this step."`

	// EveryBox runs the step in every box. Unset, a step a container box's
	// home is cached with runs once per node, in a build handed no
	// credential (docs/concepts/code-sandbox.md, "A container box's home,
	// cached"); this is for a step that needs one the engine cannot see it
	// read, such as a tool that takes a token from the environment.
	EveryBox bool `yaml:"every_box,omitempty" json:"every_box,omitempty" desc:"Run this step in every box rather than once per node into a container box's cached home: for a step that needs a credential the engine cannot see it read."`
}

// IdentityKey is the step's name: the handle a failure message and a log line
// already use for it, and now what its masked credentials are restored by.
//
// A step's env and files are credentials, so a list of steps is a collection
// whose masks must follow the member rather than the slot. Reordering two
// provisioning steps must never hand one step's registry token to the other.
//
// A VALUE receiver, because the redaction walker holds the prior document by
// value and cannot take an address inside it.
func (s SandboxSetupStep) IdentityKey() string { return s.Name }

// Timeout is the per-command cap, applying the default.
func (s *SandboxSetupStep) Timeout() float64 { return org.SetupTimeout(s.TimeoutSeconds) }

func (s *SandboxSetupStep) validate(path Path) error {
	var p problems
	if strings.TrimSpace(s.Name) == "" {
		p.add(at(path, "name"), ErrMissing,
			"a setup step needs a name: it is what a failure message points at")
	}
	if len(s.Files) == 0 && len(s.Commands) == 0 && len(s.Env) == 0 && s.Brief == "" {
		// A step that provisions nothing and tells the agent nothing is
		// almost always an unfinished edit; it would otherwise apply
		// cleanly forever and look like it was working.
		p.add(path, ErrMissing,
			"step %q does nothing: give it files, commands, env or a brief", s.Name)
	}
	if s.TimeoutSeconds < 0 {
		p.add(at(path, "timeout_seconds"), ErrOutOfRange,
			"must be 0 (the %v s default) or positive, got %v",
			org.DefaultSetupTimeoutSeconds, s.TimeoutSeconds)
	}
	for file := range s.Files {
		if strings.TrimSpace(file) == "" {
			p.add(at(path, "files"), ErrMissing, "a file path must not be empty")
		}
	}
	return p.err()
}

// ReservedSandboxEnv is every variable the ENGINE sets in a box's environment
// itself — an executor's or a check's — and so the names no env an operator
// writes for a box may carry: the box's access to Gitlet (its git credential
// and the base its clones and pushes reach) and its workspace's path, which an
// executor's box and a check's are both given, and what a check's box is told of
// its check ([ReservedCheckEnv]). A closed list, which the validator reads here and the
// engine's tests hold to the variables each launch sets: every executor
// launch on a node serving Gitlet sets every name but the check's own,
// whatever its run checks out (internal/engine,
// TestABoxIsConfiguredByEnvironment).
func ReservedSandboxEnv() []string {
	return append([]string{"CREWLET_GIT_ACCESS_FILE", "CREWLET_GIT_URL", "CREWLET_WORKSPACE"}, ReservedCheckEnv()...)
}

// ReservedCheckEnv is every variable the engine sets in a CHECK'S box alone:
// which check it runs — the repository, the commit it measures and the base
// that commit is measured against, the check's name and its attempt — where
// its box reads that commit without a clone, and where its command writes the
// summary its result is reported with. Beside them a check's box is given
// Gitlet's credential and base, as an executor's is; every name of both is
// in [ReservedSandboxEnv].
func ReservedCheckEnv() []string {
	return []string{"CREWLET_CHECK_REPO", "CREWLET_CHECK_SHA", "CREWLET_CHECK_BASE", "CREWLET_CHECK_NAME",
		"CREWLET_CHECK_ATTEMPT", "CREWLET_CHECK_API", "CREWLET_CHECK_SUMMARY"}
}

// reservedSandboxEnvReasons is why each of [ReservedSandboxEnv] is the
// engine's, as a refusal of an operator's value for it says.
var reservedSandboxEnvReasons = map[string]string{
	"CREWLET_CHECK_REPO": "it is the repository a check's box checks out, which the engine names for the " +
		"check it runs, and a value here would tell the check's own command another",
	"CREWLET_CHECK_SHA": "it is the commit a check measures, checked out in its box, and a value here would " +
		"tell the check's own command another commit than the one it builds",
	"CREWLET_CHECK_BASE": "it is the commit a check's commit is measured against, the base its diff is read " +
		"from, and a value here would have the check compare against another",
	"CREWLET_CHECK_NAME": "it is the name of the check a box runs, and a value here would tell its command it " +
		"is another check",
	"CREWLET_CHECK_ATTEMPT": "it is the attempt of its check a box runs, and a value here would tell its " +
		"command another attempt than the one its result is recorded under",
	"CREWLET_CHECK_API": "it is where a check's box reads its commit's files and diff without a clone, with " +
		"its own credential, and a value here would send those reads, and that credential, elsewhere",
	"CREWLET_CHECK_SUMMARY": "it is the file a check's command writes its summary to, read back when the " +
		"check ends, and a value here would have the summary written where it is never read",
	"CREWLET_GIT_ACCESS_FILE": "it is the file in the box holding the run's own credential on Gitlet, " +
		"minted for each of its launches on a node that serves it, and a value here would break its clones " +
		"and pushes",
	"CREWLET_GIT_URL": "it is the base a run clones Gitlet's repositories from and " +
		"pushes them to, as the launching node knows it, and a value here would send its git elsewhere",
	"CREWLET_WORKSPACE": "it is the directory a box's repositories are checked out in, and a value here would " +
		"clone them where nothing looks for them",
}

// validateReservedSandboxEnv refuses a [ReservedSandboxEnv] name as a key of
// any env a box's environment is assembled from: a seat's `sandbox.env`, a
// seat's setup steps' `env`, `providers.sandbox.setup`'s, and
// `code.checks.env`.
//
// AN ADMISSION RULE, for [Company.validateHumanSeatCode]'s reason: running
// does not depend on it, since the engine's own value wins over every other
// source for the names it sets (sandbox.LaunchRequest.RunEnv; a check's
// own), so a stored revision carrying one runs as it did, a later build may
// relax the rule, and this build applies whatever its newer peer admitted.
// What it refuses is a setting that READS as working: the engine overwrites
// it wherever it sets the name, and elsewhere nothing of the engine's reads it.
func (c *Company) validateReservedSandboxEnv() error {
	var p problems
	check := func(path Path, env map[string]string) {
		for _, name := range ReservedSandboxEnv() {
			if _, set := env[name]; set {
				p.add(entry(path, name), ErrConflict, "%s is the engine's: %s. Remove it",
					name, reservedSandboxEnvReasons[name])
			}
		}
	}
	c.eachBoxEnv(check)
	check(field("code.checks.env"), c.Code.Checks.Env)
	return p.err()
}

// eachBoxEnv visits every env an operator writes for a seat's box alone.
func (c *Company) eachBoxEnv(visit func(path Path, env map[string]string)) {
	steps := func(path Path, list []SandboxSetupStep) {
		for i := range list {
			visit(at(idx(path, i), "env"), list[i].Env)
		}
	}
	if c.Providers.Sandbox != nil {
		steps(field("providers.sandbox.setup"), c.Providers.Sandbox.Setup)
	}
	for role, path := range c.EachRole() {
		if gate := role.Sandbox; gate != nil {
			visit(at(path, "sandbox.env"), gate.Env)
			steps(at(path, "sandbox.setup"), gate.Setup)
		}
	}
}

// validateBoxEnvNames refuses a name that not every box's shell hands on
// ([envref.Exported]) in every env a box's is assembled from, an entry's own
// (`providers.llm.<key>.env`) among them.
//
// AN ADMISSION RULE: a stored company that carries one is applied and warned
// about, and only a run that would be handed it is refused, at its launch.
func (c *Company) validateBoxEnvNames() error {
	var p problems
	check := func(path Path, env map[string]string) {
		for _, name := range slices.Sorted(maps.Keys(env)) {
			if why := envref.Exported(name); why != "" {
				p.add(entry(path, name), ErrShape, "%q %s. Rename it, or write what reads it a file "+
					"with a setup step's `files` (npm's settings go in an .npmrc)", name, why)
			}
		}
	}
	c.eachBoxEnv(check)
	// ONE MISTAKE, ONE LINE: a name of no shape at all is [CodeChecks.validate]'s.
	checks := maps.Clone(c.Code.Checks.Env)
	maps.DeleteFunc(checks, func(name, _ string) bool { return !ValidCodeCheckEnvName(name) })
	check(field("code.checks.env"), checks)
	for _, key := range sortedKeys(c.Providers.LLM) {
		check(at(entryPath(key), "env"), c.Providers.LLM[key].Env)
	}
	return p.err()
}
