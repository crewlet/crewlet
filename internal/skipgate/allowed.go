package main

import "strings"

// Skip is one test that reported itself skipped.
type Skip struct {
	// Package is the import path with the module prefix removed, so an
	// entry below reads as the directory a reader would go to.
	Package string
	Test    string
}

// When says whether a skip is expected on every run or only on some machines.
//
// The distinction is what stops this table being either useless or wrong. A
// STRUCTURAL skip — a backend that cannot do the thing, a driver capability
// that has not landed — fires on every run by construction, so one that stops
// firing means the world changed and the entry is stale. An ENVIRONMENT skip
// fires only where a tool, daemon or binary is missing, so whether it fires is
// a fact about the machine and demanding it would fail the build on the
// machine that has more, not less.
type When string

const (
	// Always: this skip is expected on EVERY run, and an entry that does not
	// fire where the run judges its test is reported as stale: its test
	// reported a result that was not a skip, or, on a passing run of every
	// test of its package, never ran at all (the package doc's "Stale means
	// its test reported").
	Always When = "always"

	// Environment: this skip fires only where the machine lacks something,
	// and is checked in the unlisted direction only.
	Environment When = "environment"
)

// Allowance is one declared skip, with why.
type Allowance struct {
	Package string
	Test    string
	When    When
	// Why is for the person reading a CI log, and it has a job: it must say
	// what is NOT being checked, and where that coverage lives instead if it
	// lives anywhere. "It skips because the backend cannot" is not a reason;
	// "the memory twin certifies the same case" is.
	Why string
}

// allowed is every skip this repository declares.
//
// ADDING AN ENTRY IS THE DECISION, so it belongs in a diff somebody reviews
// rather than in a counter somebody raises. Before adding one, check that the
// case is covered somewhere — the two defects this gate was written after were
// both cases that ran NOWHERE, and each looked like an ordinary capability skip
// from inside the one run that saw it.
var allowed = []Allowance{
	// -----------------------------------------------------------------
	// Structural: the shipped JetStream backend deliberately behaves
	// otherwise, and the memory twin runs the same case. queuetest's own
	// capability flags document what each cost when the suite demanded it.
	// -----------------------------------------------------------------
	{
		Package: "internal/queue/jetstream",
		Test:    "TestConformance/EventQueue/start_stop_lifecycle",
		When:    Always,
		Why: "Open establishes the connection and the streams, so Start is a no-op and " +
			"a publish before it is not refused. The contract deliberately requires no " +
			"Start barrier. Certified on the memory twin, which declares RequiresStart.",
	},
	{
		Package: "internal/queue/jetstream",
		Test:    "TestConformance/EventQueue/stop_clears_pause",
		When:    Always,
		Why: "JetStream treats Stop as terminal — a restart needs a fresh queue — so " +
			"there is no restart for a pause to survive. Certified on the memory twin, " +
			"which declares Restartable.",
	},
	{
		Package: "internal/queue/jetstream",
		Test:    "TestConformance/Batch/zero_linger_dispatches_inline_single_event_batches",
		When:    Always,
		Why: "Pull consumers fetch on their own schedule, so batch boundaries are not " +
			"deterministic and there is no inline dispatch to observe. Certified on the " +
			"memory twin.",
	},

	// THE SAME THREE, THROUGH A LEAF. The suite runs a second time against
	// a client of a JetStream-less leaf, which is the same JetStream client
	// reaching the members' domain across one link — so each case skips
	// for the reason its member entry above gives, and the memory twin
	// certifies it once for both.
	{
		Package: "internal/queue/jetstream",
		Test:    "TestConformanceThroughALeaf/EventQueue/start_stop_lifecycle",
		When:    Always,
		Why: "The member's reason, across a leaf link: Open establishes the connection " +
			"and the streams, so there is no Start barrier. Certified on the memory twin.",
	},
	{
		Package: "internal/queue/jetstream",
		Test:    "TestConformanceThroughALeaf/EventQueue/stop_clears_pause",
		When:    Always,
		Why: "The member's reason, across a leaf link: Stop is terminal, so there is " +
			"no restart for a pause to survive. Certified on the memory twin.",
	},
	{
		Package: "internal/queue/jetstream",
		Test:    "TestConformanceThroughALeaf/Batch/zero_linger_dispatches_inline_single_event_batches",
		When:    Always,
		Why: "The member's reason, across a leaf link: pull consumers fetch on their " +
			"own schedule, so batch boundaries are not deterministic. Certified on the " +
			"memory twin.",
	},

	// -----------------------------------------------------------------
	// Structural: a driver capability that has not reached Go yet. This is
	// the tree's model skip and CLAUDE.md names it — the case turns into a
	// passing test the day the feature lands, and gate() ALSO fails when a
	// capability appears that the matrix does not record, so the measurement
	// cannot drift in either direction.
	// -----------------------------------------------------------------
	{
		Package: "internal/store",
		Test:    "TestCapabilityMatrix/VectorIndex",
		When:    Always,
		Why: "Turso has no reachable ANN vector index from Go; `USING vector`/`USING diskann` " +
			"answer `unknown module name` even behind experimental=index_method. Recall is a " +
			"scan behind the per-agent index, which internal/search is written against.",
	},
	{
		Package: "internal/store",
		Test:    "TestCapabilityMatrix/FullTextSearch",
		When:    Always,
		Why: "Turso has no fts5 and no `fts` index method, which is the whole reason " +
			"internal/textindex exists — the engine ships its own BM25 inverted list.",
	},
	{
		Package: "internal/store",
		Test:    "TestCapabilityMatrix/WithoutRowid",
		When:    Always,
		Why:     "WITHOUT ROWID is not available on this driver. No schema here depends on it.",
	},
	{
		Package: "internal/store",
		Test:    "TestCapabilityMatrix/CopyStops",
		When:    Always,
		Why: "A cancelled VACUUM INTO runs to its end on this driver, which has no " +
			"interrupt, so store.DB.Close waits for a running copy instead of cutting it.",
	},

	// -----------------------------------------------------------------
	// Re-entry guards, not gaps. Each names a test that only means anything
	// as a subprocess; its PARENT runs on every run and now requires the
	// child to have actually run, not merely to have exited 0.
	// -----------------------------------------------------------------
	{
		Package: "internal/store",
		Test:    "TestTursoLibraryPreparedByAChildProcess",
		When:    Always,
		Why: "The child half of TestConcurrentStartsDoNotCorruptTheLibraryCache, which " +
			"runs ten of these per run and fails when one does not report itself.",
	},
	{
		Package: "internal/store",
		Test:    "TestOpenWithABrokenLibraryCacheInAChildProcess",
		When:    Always,
		Why: "The child half of TestOpenReportsABrokenLibraryCacheInsteadOfPanicking, " +
			"which runs it on every run and requires its sentinel.",
	},
	{
		Package: "internal/store",
		Test:    "TestPendingWithABrokenLibraryCacheInAChildProcess",
		When:    Always,
		Why: "The child half of TestPendingReportsABrokenLibraryCacheInsteadOfPanicking, " +
			"which runs it on every run and requires its sentinel.",
	},

	// -----------------------------------------------------------------
	// Environment: a vendor binary nobody installs on a pull request.
	//
	// These are the only skips here that are a real coverage gap rather than
	// a property of the code, and they are the argument for a scheduled
	// workflow that installs the harnesses at a pin and runs them — not for
	// downloading ~450 MB of vendor binaries on every PR, past a
	// supply-chain surface no Dependabot ecosystem watches.
	// -----------------------------------------------------------------
	{
		Package: "internal/providers/llm/harness",
		Test:    "TestTheGrokProfileArgvParsesAgainstTheRealHarness",
		When:    Environment,
		Why: "Needs xAI's own `grok` on PATH. Nothing else can catch a vendor flag rename: " +
			"the fake harness accepts any argv and a unit test over the slice re-states the " +
			"profile back to itself. `crewlet llm doctor` reports the same drift to an operator.",
	},
	{
		Package: "internal/providers/llm/harness",
		Test:    "TestTheKimiProfileArgvParsesAgainstTheRealHarness",
		When:    Environment,
		Why: "Needs MoonshotAI's own `kimi` on PATH. Same reasoning as grok and muse: " +
			"only the real binary can refuse a profile's argv, and the fake accepts any.",
	},
	{
		Package: "internal/providers/llm/harness",
		Test:    "TestThePiProfileArgvParsesAgainstTheRealHarness",
		When:    Environment,
		Why: "Needs `pi` on PATH. Same reasoning as the other real-harness argv cases; the " +
			"profile's isolation flags are what it proves and the fake cannot refuse them.",
	},
	{
		Package: "internal/providers/llm/harness",
		Test:    "TestTheHermesProfileArgvParsesAgainstTheRealHarness",
		When:    Environment,
		Why:     "Needs `hermes` on PATH. Same reasoning as the other real-harness argv cases.",
	},
	{
		Package: "internal/providers/llm/harness",
		Test:    "TestTheMuseProfileArgvParsesAgainstTheRealHarness",
		When:    Environment,
		Why: "Needs `muse` on PATH. Same reasoning as the grok case, and the flags it " +
			"proves — --disable-shell and --disable-write — are absent from the vendor's " +
			"published list and were read off the binary.",
	},

	// -----------------------------------------------------------------
	// Environment: a container runtime. These do NOT skip in CI, whose
	// runners are Linux with docker — the run's own log carries zero SKIP
	// lines and `--- PASS: TestTheContainerModeRunsTheSameProtocol` — so each
	// entry covers a workstation without docker or podman, or, where its Why
	// says so, one whose containers cannot reach it at their network's gateway.
	// This gate lets an environment skip by without a word, in CI too: what
	// catches a runner without one is imagetest.Require, which every case here
	// takes its runtime from and which fails it on a GitHub runner.
	// -----------------------------------------------------------------
	{
		Package: "internal/e2e",
		Test:    "TestAContainerBoxStartsFromItsSeatsCachedHome",
		When:    Environment,
		Why: "Needs a usable docker or podman. It is the only case that builds a cached home in a real " +
			"container and reads the container's own changes; internal/sandbox/homecache covers the " +
			"cache without one.",
	},
	{
		Package: "internal/e2e",
		Test:    "TestTheContainerModeRunsTheSameProtocol",
		When:    Environment,
		Why: "Needs a usable docker or podman. It is the only place containerBox's " +
			"in-box paths are exercised against a real container; the direct mode covers " +
			"the run protocol itself.",
	},
	{
		Package: "internal/e2e",
		Test:    "TestAKeptContainerOutlivesItsEngine",
		When:    Environment,
		Why: "Needs a usable docker or podman. It is the only case that stops a kept box's container and " +
			"has a second engine start the same one; internal/sandbox proves the restart on a stand-in " +
			"runtime.",
	},
	{
		Package: "internal/e2e",
		Test:    "TestABrowserSeatsBoxRunsItsBrowserInAContainer",
		When:    Environment,
		Why: "Needs a usable docker or podman on a Linux host, whose newest Chromium pin is a build a " +
			"Linux container can run. The one case that runs a seat's browser in a real container: the " +
			"helper's own suite proves the browser on the host, and the launch's step is proven against " +
			"the sandbox's fakes.",
	},
	{
		Package: "internal/e2e",
		Test:    "TestABrowserIsWithheldWhereItsBoxReachesItsHostsLoopback",
		When:    Environment,
		Why: "Needs a usable docker or podman on a Linux host. The one case that runs the launch's network " +
			"check in real container boxes: on the bridge, on the host's network and through a relayed host " +
			"alias; hostreach's own suite proves the protocol on the host and the box's half against " +
			"fixtures.",
	},
	{
		Package: "internal/e2e",
		Test:    "TestAPersonWatchesASeatsBrowserThroughItsParkInAContainer",
		When:    Environment,
		Why: "Needs a usable docker or podman on a Linux host, the runtime's default network's gateway an " +
			"address of the host (a rootless runtime's or a virtual machine's is not), and the host's firewall " +
			"letting a container on that network connect to it (Ubuntu's ufw drops it until allowed). The one " +
			"case that runs a browser seat's job in a container box end to end; the parts are proven apart in " +
			"screen, mcpbridge, sandbox/executor and browserapi.",
	},
	{
		Package: "internal/e2e",
		Test:    "TestAPersonTakesASeatsBrowserFromItsAgentInAContainer",
		When:    Environment,
		Why: "Needs what the watch's case above needs: a usable docker or podman on a Linux host, the " +
			"runtime's default network's gateway an address of the host, and the host's firewall letting a " +
			"container on that network connect to it. The one case that takes a seat's browser from its " +
			"agent in a container box end to end; the parts are proven apart in browser/control, screen, " +
			"browserapi and the box helper's control.",
	},

	// -----------------------------------------------------------------
	// Environment: a container runtime (imagetest.Require), to build a test
	// image, pull one or run a real sshd. These cannot skip in CI: on a GitHub
	// runner Require fails the case instead. Each entry covers a workstation
	// without docker or podman. An entry names the case, never one
	// of its images: a case that runs a server per image skips before its
	// per-image subtests (sshdtest.Require, which calls imagetest's), since a
	// skip is matched to its entry by the test's exact name.
	// -----------------------------------------------------------------
	{
		Package: "internal/sandbox/executor",
		Test:    "TestARecordsDirectoryIsReadAsARealContainerHoldsIt",
		When:    Environment,
		Why: "Needs a usable docker or podman. It is the only case whose container holds other bytes than " +
			"its host at one path, so the only one that proves a script's own find follows a linked records " +
			"directory in the container; the engine's reads are proven beside it on a stand-in runtime.",
	},
	{
		Package: "internal/imagetest",
		Test:    "TestABuildThatFailsSaysWhy",
		When:    Environment,
		Why: "Needs a usable docker or podman to build an image whose step fails. Nothing else " +
			"proves a failed test-image build hands its step's own error to the test.",
	},
	{
		Package: "internal/imagetest",
		Test:    "TestABuildCopiesFromItsContextDirectory",
		When:    Environment,
		Why: "Needs a usable docker or podman to build an image from a context directory. Nothing " +
			"else proves the runtime takes the Dockerfile on stdin beside the directory: the fake " +
			"runtime's case holds only the command line it is handed.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestTheRenderedSetupPassesSshdAndIsIdempotent",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAnInventoryCertificateRunsOnlyTheCommandItNames",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAServerSetUpWithoutTheInventoryRefusesIt",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestTheSetupChangesNothingForOtherUsers",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAReadCertificateRunsAnAllowlistedCommand",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAReadCertificateCannotRunAnythingElse",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAReadCertificateGetsNoShellPtyOrForwarding",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestTheGateTakesAProgramsBareNameAfterSudoOnARealServer",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup, " +
			"which is what proves the gate and sudo admit a program's bare name and nothing else.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAHeldOperateCallApprovedOnceRunsOnce",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup, " +
			"which is what proves an approved operate call runs once on a real server.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestEveryCertificateAndCommandIsRecorded",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup, " +
			"which is what proves each certificate and command is recorded as the server answered it.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestACommandThatDidNotRunIsRecordedByWhatStoppedIt",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup, " +
			"which is what proves each certificate and command is recorded as the server answered it.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAnOperateCertificateRunsOnlyItsForcedCommand",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestACertificateForOneHostIsRefusedByAnother",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAnExpiredCertificateIsRefused",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestAnUnpinnedHostKeyIsRefusedBeforeAuthentication",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestTestConnectionReportsEachStep",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestTheGateRefusesShellCharactersAndOptionInjection",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},
	{
		Package: "internal/ssh",
		Test:    "TestTheScanReadsEachHostKey",
		When:    Environment,
		Why: "Needs a usable docker or podman to run a real sshd set up by the rendered setup. " +
			"Nothing else proves what the server enforces; the certificate and render cases beside it " +
			"check only what the engine sends.",
	},

	// -----------------------------------------------------------------
	// Environment: a Bourne shell. Listed for the same reason as the
	// container entry — it does not fire on any machine the gates run on,
	// and an entry is what makes the day it starts firing visible rather
	// than a quiet loss of the only case that proves the quoting.
	// -----------------------------------------------------------------
	{
		Package: "internal/envfile",
		Test:    "TestEveryWrittenAssignmentSurvivesARealShell",
		When:    Environment,
		Why: "Needs `sh` on PATH. It is the only case that proves FormatAssignment's " +
			"quoting against a real parser rather than against this package's own reading " +
			"of it; the table cases check the bytes written, which is what a wrong quoting " +
			"rule would agree with.",
	},

	// -----------------------------------------------------------------
	// Environment: the right to chown. Unlike the entries above, this one
	// DOES fire on the gates' runners, which run unprivileged — and the
	// coverage it skips is held on every machine by its sibling case, which
	// makes the owner differ through git's own switch rather than the
	// filesystem.
	// -----------------------------------------------------------------
	{
		Package: "internal/gitlet/gitproc/gittest",
		Test:    "TestACheckoutAnotherUserOwnsIsReadOnlyWhereTrusted/chowned_to_another_uid",
		When:    Environment,
		Why: "Needs a process that may chown (root, or CAP_CHOWN) to hand a repository to " +
			"another uid. The git_assumes_another_owner case drives the same refusal and the " +
			"same safe.directory comparison through GIT_TEST_ASSUME_DIFFERENT_OWNER on every " +
			"machine, the module's own checkout included; this one is what says that switch " +
			"stands in for a real owner.",
	},
}

// Measurement is one test whose OUTPUT reaches the log even when it PASSES.
//
// # Why this table has to exist
//
// [read] renders the stream back as plain `go test` output, which drops a
// passing test's own output; echoing everything would make a CI log tens of
// times longer and get the gate taken back out. But a handful of tests exist to
// PRINT A NUMBER somebody is meant to watch (a drain rate, a throughput). Dropped
// on a pass, it reaches a log only on the run where the test FAILED, with no
// history to compare against. An entry here declares that this test's output
// is DATA, not noise, and that somebody reads it.
type Measurement struct {
	Package string
	Test    string

	// Why says what number the test prints and who reads it — the same bar
	// [Allowance.Why] sets. "It logs some timings" is not a reason; "the
	// drain rate docs/guides/replication.md publishes a floor against" is.
	Why string
}

// measured is every test whose output survives a pass.
//
// TWO-SIDED, exactly like the Always half of [allowed]: an entry whose test
// the run judges ([coverage]) and that never reported is STALE and fails the
// build — one a passing unnarrowed run of its package never ran to a result,
// since a test that reports a result is a measurement seen. A renamed or
// deleted measurement would otherwise stop reaching the log silently, which is
// the failure this table was added to fix — so the table cannot be allowed to
// rot into describing a test that no longer exists. A run narrowed with -run
// that leaves it out, or a package that failed before reaching it or died
// under it (the -timeout panic inside it), says nothing about it.
var measured = []Measurement{
	{
		Package: "internal/store",
		Test:    "TestTheMultiRowApplyIssuesOneStatementPerChunk",
		Why: "the applier's drain rate in rows/s across the three statement " +
			"shapes, and the statement counts behind it. Every read-latency " +
			"bound in the design is derived from this number and " +
			"docs/guides/replication.md publishes a floor against it, so it " +
			"belongs in the log of the runs that PASS — the ones that " +
			"establish what normal is.",
	},
}

// measurement finds the entry covering one test, matching a parent's subtests
// too so a table-driven measurement declares itself once.
func measurement(pkg, test string) *Measurement {
	for i := range measured {
		if measured[i].Package != pkg {
			continue
		}
		if measured[i].Test == test || strings.HasPrefix(test, measured[i].Test+"/") {
			return &measured[i]
		}
	}
	return nil
}

// JudgeMeasured reports declared measurements this run judges ([coverage])
// that never reported a result — a renamed or deleted test, printing nothing,
// for ever. Judged by the test, never by its package alone: a run narrowed
// with -run that left the measurement out has not seen it stop.
func JudgeMeasured(seen map[string]bool, cov coverage) []Skip {
	var stale []Skip
	for _, m := range measured {
		if !cov.judges(m.Package, m.Test) || seen[m.Package+"\x00"+m.Test] {
			continue
		}
		stale = append(stale, Skip{Package: m.Package, Test: m.Test})
	}
	return stale
}
