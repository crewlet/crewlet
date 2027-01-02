# The developer's entry point to the gates CI runs.
#
# Every target below runs the SAME command .github/workflows/ci.yml runs, with
# the same flags, so `make check` before a push fails wherever CI would fail
# and passes only where CI would pass. A convenience target that quietly drops
# `-race`, or runs the store suite on one driver, is worse than no target at
# all: it reports a pass CI will not honour, and the divergence is invisible
# until the pull request goes red.
#
# For the TEST jobs that is now true by construction rather than by care:
# every shard of ci.yml's `test (race)` and `end-to-end gates` runs `make test`
# or `make test-solo` with TEST_SHARD, TEST_WEIGHTS and TEST_TIMINGS set
# (below), so there is one command and no copy to keep in step. Every other job
# still inlines its own, and NOTHING asserts those agree --
# internal/version/makefile_test.go used to and was dropped -- so for the rest,
# change a target and its ci.yml step in the same commit, and read both.
#
# The second thing this file is for is the parts that need something the
# machine may not have. The dashboard is a React + TypeScript application built
# by Vite, so its suites and its build need node AND npm, and so does the suite,
# which installs a box's Playwright tree with npm; the targets that need them
# FAIL saying what to install, which is the same posture CI takes
# (CONTRIBUTING.md, "A skip is not a pass"). Every queue backend certifies
# itself with no external service: the JetStream suite starts an embedded
# broker per test. The suite's git is the same posture's: every target that
# runs the suite runs the git the engine image builds, which `make git` builds
# once a machine, and a machine without a C compiler or libcurl's headers is
# told so by name rather than handed its own git (`##@ The pinned gits`). So
# are its Chromiums: every target that runs the whole suite names the two
# Chrome for Testing builds scripts/chromium-pin.env pins, which `make
# chromium` fetches once a machine, and a machine without curl, unzip or a
# SHA-256 tool is told so by name rather than handed its own Chrome (`##@ The
# pinned Chromiums`). So is its floor Node: every target that runs the whole
# suite names the build of the oldest Node the box helper supports, with the
# npm it bundles, which scripts/node-pin.env pins and `make node` fetches once
# a machine, and a machine without curl, xz or a SHA-256 tool is told so by
# name (`##@ The floor Node`). So is its Playwright tree: every target that
# runs the whole suite names the tree internal/browser/boxhelper/tree locks,
# which `make playwright-tree` installs with npm once per lock, and a machine
# without node, an npm of boxhelper's MinNPMMajor or newer, or a SHA-256 tool
# is told so by name (`##@ The locked Playwright tree`).
#
# THE BUILT DASHBOARD IS NOT COMMITTED: every pull request that touched it
# rewrote it, and conflicted with every other. The targets that make an engine
# or run the suite build it when dashboard/ changed (`UI_BUILT`), and `make
# dashboard` does it by hand. `build` does not need it: `go build ./...` works
# with no node on the machine, and an engine built without the dashboard serves
# a page saying so. A release's tag names a commit that carries the build
# (RELEASING.md), so `go install …@latest` serves it.
#
# What is deliberately NOT here: running a company. `crewlet run`,
# `crewlet validate` and `crewlet config import` act on an operator's YAML in
# an operator's working directory (docs/getting-started/quickstart.md), not on
# this checkout, so a target for them would have to invent paths that are not
# ours to choose. This file builds, tests and lints the repository; the
# engine's own CLI is the interface to the engine.

# The module pins its own toolchain in go.mod. `auto` fetches it rather than
# failing on a version mismatch. In CI nothing needs fetching: setup-go
# installs go.mod's own toolchain and exports GOTOOLCHAIN=local, which this
# `?=` leaves as it is.
export GOTOOLCHAIN ?= auto

# No recipe here reads CDPATH, and every `cd` in one is relative to this tree:
# `cd $(UI)` is `cd dashboard`, and scripts/git.sh, run as `scripts/git.sh`,
# finds its own directory with `cd scripts`. A CDPATH a developer exported is
# searched before the current directory: measured, an entry holding a
# dashboard/ of its own took `cd dashboard` there, so `npm ci` and the build
# would have run in that other tree. Unexported, it reaches no recipe; each
# script that cds also drops it itself, for the runs by hand.
unexport CDPATH

GO ?= go

# Exported so the partition command and internal/solo's roster guard discover
# packages with the SAME toolchain this file runs the tests with. Both shell
# out to `go list`, and a hardcoded `go` there would resolve through PATH —
# a different toolchain than `make GO=/path/to/go` selected, or none at all.
export CREWLET_GO = $(GO)

# gofmt is the one that ships WITH the toolchain go.mod pins, never whichever
# gofmt is first on PATH. `GOTOOLCHAIN=auto` fetches go.mod's Go for `go`
# itself and leaves PATH's gofmt alone, and gofmt's output moves between
# releases: a host whose PATH still held an older Go reformatted three test
# files into a layout the pinned gofmt — the one ci.yml's setup-go puts on
# PATH — then refused. Asking the toolchain for its GOROOT is what makes `make
# fmt` and `make fmt-check` agree with CI on any host.
GOFMT = $(shell $(GO) env GOROOT)/bin/gofmt

# ./crewlet is where `go build ./cmd/crewlet` drops the binary; dist/ is
# goreleaser's, and build/ holds what its before hooks generate. Those three
# are the build output .gitignore knows about and `make clean` removes; nothing
# here writes anywhere else, so `make clean` has nothing to guess at.
BIN := crewlet

# -count=1 bypasses the test cache: a cached PASS recorded before the change
# you are about to push is exactly the answer a pre-push gate must not give.
# -race is not optional either — the engine's concurrency model is real
# parallelism and CI runs the WHOLE suite under the detector, so a `make test`
# without it would pass where CI fails. `make test-norace` is the escape
# hatch, and says what it costs.
#
# -timeout IS NOT A BUDGET, it is a HANG DETECTOR, and it has to be stated
# because go's own default is 10 minutes PER PACKAGE and internal/e2e does not
# fit in it: that package starts a real engine, a real broker and the real API
# per test, and has measured 776s under -race. Left at the default the gate
# does not merely flap — it cannot pass on a machine that speed, and the
# failure reads as a hung test rather than as a budget nobody set.
#
# Forty-five minutes is a hang detector sized against the worst LEGITIMATE
# run, not against the worst run ever seen: internal/sandbox/executor, whose
# scrub-bound check reads live bytes under a stop-the-world GC at every 1% of
# growth, measured 1,918 s under -race on a two-core slot (1,164 s on CI's
# four-vCPU runners). 45 minutes is 1.4 times that. internal/e2e completed
# green in 426.6s on main and 561.9s on a pull request (both 2026-10-07); its
# pathological 1684.497s lost nine cluster-start attempts to unanswered broker
# metadata requests, a defect that has been fixed rather than a duration to
# budget for (see internal/jsprovision's Ask).
#
# It applies to every package because the flag is per test BINARY: a unit
# package that hangs dies in forty-five minutes rather than go's default ten,
# which is the cost of having a gate that can pass at all.
#
# AND IT IS THE DEADLINE THAT FIRES USEFULLY: `go test` hitting its own
# deadline prints a full goroutine dump naming what is stuck, where a job
# killed by the runner prints nothing at all. So each ci.yml job that runs the
# tests sits ABOVE it, at this plus the job's slowest green run (ci.yml's THE
# TIMEOUTS).
#
# TEST_TIMEOUT is defined BEFORE GOTEST, and that is load-bearing rather than
# tidy: `:=` expands immediately, so with the assignment below the reference
# the flag was handed an EMPTY value and `go test` parsed the package list as
# its argument — `invalid value "./..." for flag -timeout`. `make test` and
# therefore `make check` could not run at all.
TEST_TIMEOUT := 45m

# -vet=off, because the vet `go test` runs by default is a DUPLICATE here and
# not a gate of its own. It is twelve analyzers (cmd/go's defaultVetFlags), and
# `go vet ./...` runs all twelve and more over the same packages and the same
# _test.go files. -race swaps in the tree's one race-tagged file
# (internal/sandbox/executor's storerebuildrace.go for its !race twin), a
# single constant no analyzer reads, so it does not change what is analysed
# in any way vet could report. That full vet is `check`'s `vet` prerequisite
# and a step of ci.yml's `build + vet` job, and it is what certifies vet now:
# drop either and the copy that used to mask the loss is gone too. What the
# duplicate cost was a cold vet pass per test package in every test job — run
# SERIALLY in `test-solo`, whose -p 1 serialises vet with everything else.
#
# GOTESTBUILD is every flag that changes what is COMPILED, held apart so
# each half's prebuild (below) compiles exactly what its run then finds in the
# build cache: a flag in one and not the other is a different action ID, and
# the prebuild would compile a tree nothing reads.
GOTESTBUILD := -race
GOTESTRUN   := -vet=off -count=1 -timeout $(TEST_TIMEOUT)
GOTEST      := $(GO) test $(GOTESTBUILD) $(GOTESTRUN)

# THE SKIP GATE, on the end of both test pipelines.
#
# `go test -json` is what makes a skipped SUBTEST visible at all — plain output
# says nothing about one without -v, and the suite job has never passed it, so
# every skip this repository has ever taken was absent from every CI log. The
# gate renders the stream back to ordinary output as it reads, so a log looks
# unchanged, and then fails on a skip nothing declared. `go doc ./internal/skipgate`
# has the two defects that were found by measuring rather than by reading.
#
# IT RUNS `go test` RATHER THAN CONSUMING A PIPE. As a pipeline the gate was
# the last command, so make saw only ITS status and `go test`'s was lost — and
# a producer killed mid-run emits a truncated stream with no failure record in
# it, which every check in the gate would read as a clean pass. There is no
# PIPESTATUS in make's default /bin/sh to recover it, and switching this file
# to bash for one recipe is a wider change than the bug deserves. Running the
# command removes the question. -v is dropped because -json carries every line.
SKIPGATE = $(GO) run ./internal/skipgate

# The two halves of the suite, COMPUTED rather than listed. (The gates over the
# source tree are its third part, in neither half: `test-gates`, below.)
#
# NOT A COVERAGE CUT — `check` depends on both, and ci.yml runs both. It is a
# CONTENTION cut: a solo package stands up N engines, each embedding its own
# NATS server, in ONE process, and a replicated create that has to reach a
# quorum of members starved of CPU goes unanswered rather than slow.
# `go doc ./internal/solo` is the whole story — the measurements, which of
# them are of today's budgets and which are not, and what every obvious
# alternative (a build tag, -short, a flag, -skip, a nested module) cost when
# it was tried.
#
# This was a hand-written `go list ./... | grep -v '/internal/e2e…'` in two
# files and a third, already divergent, copy in CONTRIBUTING.md. It named ONE
# package. Three others stand up multi-member clusters — internal/node and
# internal/statelog at THREE members each, plus the harness's own suite — and
# all three ran in the contended half, surviving on the harness's four-attempt
# port-race retry. A filter that names packages cannot say which packages it
# should have named; a marker plus internal/solo's roster guard can, and does.
#
# LAZY, BUT COMPUTED ONCE. Both forms of the obvious assignment are wrong here
# and in opposite directions: `:=` runs the partition while make is still
# PARSING, so `make help`, `make build` and `make fmt` each pay ~0.6s for two
# `go list` walks they never look at; plain `=` costs nothing until referenced
# but then re-runs per reference, and each of these is referenced more than
# once below (a guard, then the recipe).
#
# So each expands once and redefines itself as a simple variable — `$(eval)`
# expands to nothing, and what is left is the value it just assigned. Every
# later reference is a plain lookup.
#
# TEST_WEIGHTS, TEST_TIMINGS AND TEST_SHARD are how ci.yml runs each half on
# several runners, longest first. Left unset, a local run is the whole half,
# every package whole, in go list's order:
#
#   TEST_WEIGHTS=FILE the measured weight per package and top-level test (a
#                     skipgate -timings file: its CPU for this half, its wall
#                     time for the solo half) the partition deals and orders
#                     by. It must exist; empty, or unset, deals by package
#                     count in go list's order.
#   TEST_TIMINGS=FILE write how long each package that passed took, the CPU it
#                     used, each of its top-level tests' share of that time,
#                     and the run's own wall and CPU; ci.yml carries main's
#                     measurement forward with its shards' files.
#   TEST_SHARD=I/N    run the I-th of N shards of the half, dealt by weight,
#                     a package heavier than a shard dealt by test.
#
# Membership of a half never depends on any of them: `go doc
# ./internal/solo/partition` says why a weight can move a package or a test to
# another shard or later in one, and never drop or double one.
#
# EACH HALF RUNS AS UNITS, one `go test` per package or piece of one: the
# partition prints the shard's units and skipgate runs them, as many at once as
# the half's -p, each started in order (`go doc ./internal/skipgate`). The
# package list, PARALLEL_PKGS and SOLO_PKGS, is the prebuild's.
#
# The TEST_ prefix is the family the other test knobs already share
# (TEST_TIMEOUT), and it is also what keeps a variable this file takes from the
# ENVIRONMENT — which is what `?=` does — from answering to a name as generic
# as WEIGHTS, which another tool may well export.
TEST_WEIGHTS ?=
TEST_TIMINGS ?=
TEST_SHARD   ?=

PARTITION       = $(GO) run ./internal/solo/partition$(if $(TEST_WEIGHTS), -weights $(TEST_WEIGHTS))$(if $(TEST_SHARD), -shard $(TEST_SHARD))
PARALLEL_DEAL   = $(PARTITION) -p $(PARALLEL_HALF_PACKAGES)
SOLO_DEAL       = $(PARTITION) -p 1
PARALLEL_PKGS   = $(eval PARALLEL_PKGS := $(shell $(PARALLEL_DEAL) parallel))$(PARALLEL_PKGS)
SOLO_PKGS       = $(eval SOLO_PKGS := $(shell $(SOLO_DEAL) solo))$(SOLO_PKGS)
GATES_PKGS      = $(eval GATES_PKGS := $(shell $(GO) run ./internal/solo/partition gates))$(GATES_PKGS)
TIMED_SKIPGATE  = $(SKIPGATE)$(if $(TEST_TIMINGS), -timings $(TEST_TIMINGS))

# The release targets, cross-compiled. Nothing else builds for anything but
# the machine you are on, so a build tag or a platform-gated file that only
# breaks darwin reaches the tag — and a broken tag is a release to re-cut.
# ci.yml's cross matrix is this list (`make cross-targets`). .goreleaser.yaml
# writes the same pairs twice, as its builds and its notices hook's -targets,
# and internal/storegate's TestTheReleaseMatrixIsTheDriversMatrix holds all three
# to the platforms the store builds for (ADR-0007).
CROSS_TARGETS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

# The Go files gofmt is handed: this tree's, by internal/sourcetree's rule,
# and never `.` — gofmt enters every directory under the one it is given, so
# with an agent's worktree under .claude/worktrees/ `fmt-check` reported that
# checkout's half-edited files as this tree's and `fmt` REWROTE them. Each
# recipe captures the list before using it and stops if listing failed,
# because gofmt handed no paths formats its standard input and passes. See
# `go doc ./internal/sourcetree/gofiles`; ci.yml's gofmt step is the same.
GOFILES = $(GO) run ./internal/sourcetree/gofiles

COMPOSE ?= docker compose

.DEFAULT_GOAL := help

.PHONY: help build crewlet install fmt tidy image schema derived gate-answer ssh-held-words objects-answer broker-answer assistant-fixtures retention-alarms browser-stream browser-holds \
        dashboard dashboard-check dashboard-dev dashboard-test dashboard-lint notehelper \
        check fmt-check tidy-check signoff-check signoff-test adr-number-check adr-number-test release-commit-test git-test chromium-test node-test playwright-tree-test listed-modules vet lint test test-norace test-cross cross-targets test-solo test-gates test-plan test-prebuild \
        require-npm bench git test-gitproc test-capture test-speech speech-pin-test docs-changed-test keep-issue-test chromium node playwright-tree \
        snapshot clean require-node

help: ## list every target
	@awk 'BEGIN { FS = ":.*## " } \
	     /^##@/ { printf "\n%s\n", substr($$0, 5); next } \
	     /^[a-z][a-z0-9-]*:.*## / { printf "  %-16s %s\n", $$1, $$2 }' \
	     $(MAKEFILE_LIST)
	@echo

# UI_BUILT stands for the dashboard's whole build (one `npm run build` writes
# all three trees): what an engine that serves the dashboard, and a suite that
# reads it, depends on. Defined here, above the first rule naming it, since make
# expands a rule's prerequisites as it reads the line.
UI_BUILT := static/dashboard/index.html

##@ Build

build: ## compile every package (ci: build + vet)
	$(GO) build ./...

crewlet: notehelper $(UI_BUILT) ## build the engine binary into ./crewlet, the note helper beside it
	$(GO) build $(NOTEHELPER_STAMP) -o $(BIN) ./cmd/crewlet

# The note helper beside the installed binary too, where the engine looks.
install: $(UI_BUILT) ## go install the engine onto your PATH, the note helper beside it
	@bin="$$($(GO) env GOBIN)"; [ -n "$$bin" ] || bin="$$($(GO) env GOPATH)/bin"; \
	$(GO) run ./scripts/notehelper -out "$$bin" -digest-file $(NOTEHELPER_DIGEST)
	$(GO) install $(NOTEHELPER_STAMP) ./cmd/crewlet

# -s, AND THAT IS NOT THE SAME FLAG `fmt-check` OMITS.
#
# This repository gates formatting TWICE, at two different standards, and only
# one of them is `gofmt -l` over $(GOFILES): ci.yml's build+vet job runs that,
# which `fmt-check` mirrors exactly and must keep mirroring, while the
# golangci-lint job enables the `gofmt` FORMATTER, whose `simplify` setting is
# on by default. So a redundant composite-literal type passes `gofmt -l`,
# passes `make fmt-check`, and fails the lint job.
#
# A FIXER IS NOT A GATE, which is what makes this safe: nothing in ci.yml runs
# `make fmt`, so reaching FURTHER than the check it is paired with creates no
# divergence — it only closes the hole where the documented remedy could not
# repair what a gate reported. `make fmt && make check` failing on formatting
# is the one outcome a contributor cannot act on.
#
# It still does not reach everything the lint job's formatters do: `goimports`
# is enabled there too, with `local-prefixes`, and no gofmt flag groups
# imports. `golangci-lint fmt` applies both — named here rather than run here,
# because `fmt` is the target you reach for when the linter is the thing you
# have not installed. Hand it the same captured list: on its own it skips a
# dot-directory by NAME, so it steps over `.claude/worktrees/` but walks into a
# nested checkout anywhere else.
fmt: ## rewrite everything gofmt -s would change (see `golangci-lint fmt` for imports)
	@files="$$($(GOFILES))" || exit 1; \
	$(GOFMT) -s -w $$files

tidy: ## tidy go.mod / go.sum
	$(GO) mod tidy

# Build output only. The store file, its -wal/-shm siblings and the *-data/
# directories beside them are a checkout's own company state, not something
# this file produced, so removing them is the developer's call and not a
# side effect of cleaning a build.
#
# The dashboard's build goes with the list of what it was built from, in
# build/. `git clean` leaves what git tracks: both trees' .gitignore, and a
# release tag's own build. Of static/artifacts/runtime, only the contract this
# source builds: an older one not yet committed is nothing a build remakes.
clean: ## remove the build output (./crewlet, the note helper beside it, the dashboard's build, dist/ and build/)
	rm -f $(BIN) $(NOTEHELPER_FILES)
	rm -rf dist build
	runtime="$$(scripts/page-runtime.sh)" && git clean -fdxq -- $(UI_LOCAL) "$$runtime"
	rm -rf $(UI)/node_modules

##@ Dashboard

# The dashboard's source lives here, and one build of it writes three trees:
# static/dashboard and static/artifacts (the page runtime and the artifact
# kit), which package static embeds, and static/protocol (the wire protocol
# alone, which internal/e2e replays frames through), which no binary carries.
UI := dashboard

# The two trees no commit on main carries: each holds only the .gitignore its
# build writes (dashboard/ignored.ts).
UI_LOCAL := static/dashboard static/protocol

# The tree the drift gate judges. Its kits and older page runtimes are
# committed, since a published page keeps the ones it was made with and a build
# writes only the newest (dashboard/vite.runtime.config.ts). The runtime this
# source builds is not, and scripts/page-runtime.sh names its directory: asked
# in a recipe, never set here, because the build writes what it reads.
UI_OUT := static/artifacts

# UI_BUILT's rule: rebuilt only when a source under dashboard/ is newer, a new
# one git does not track yet included, so npm is needed only after a change
# there; CI's legs download the build their run made, which is newer than the
# checkout. `wildcard` drops a file git still lists and the tree no longer has,
# which make would otherwise have no rule to make.
#
# UI_LIST catches a DELETED source, which leaves no newer file: the dashboard
# globs its widgets, so losing one changes the build. It is the list of
# sources, rewritten only when the list changes. Not the directories' own
# times, which npm and an editor's swap file move and which miss dashboard/.
UI_LIST := build/dashboard.sources
UI_SOURCES := $(wildcard $(shell git ls-files --cached --others --exclude-standard -- $(UI) 2>/dev/null))
$(UI_BUILT): $(UI_SOURCES) $(UI_LIST)
	$(MAKE) dashboard
	@touch $@

# With no build there yet, the rule above is certain to run, so npm's install is
# this make's own: under -j the sub-make's would run beside another target's, two
# `npm ci` in one directory. A build that is there names no prerequisite, since
# a current one needs no npm.
ifeq ($(wildcard $(UI_BUILT)),)
$(UI_BUILT): | $(UI)/node_modules
endif

# A MISSING list starts as git's index, dated long ago, and is then compared
# like any other: a source deleted before the first make still rebuilds, and a
# CI leg, whose tree is the index, keeps the build it downloaded. It misses a
# deletion already in the index while an older build is there: build/ removed by
# hand, or a release tag's checkout. `+` runs this under `make -n` too, which
# would otherwise always report a rebuild. git writes the list, not
# $(UI_SOURCES): as one shell argument it nears Linux's 128 KiB limit.
.PHONY: FORCE
FORCE:
$(UI_LIST): FORCE
	+@mkdir -p $(@D); export LC_ALL=C; \
	if [ ! -e $@ ]; then \
	  git ls-files --cached -- $(UI) 2>/dev/null | sort -u > $@; touch -t 200001010000 $@; fi; \
	{ git ls-files --cached --others --exclude-standard -- $(UI) | sort -u; \
	  git ls-files --deleted -- $(UI) | sort -u; } 2>/dev/null | sort | uniq -u > $@.new; \
	if cmp -s $@.new $@; then rm $@.new; else mv $@.new $@; fi

# npm ci rather than npm install: the lockfile is the pin, and `install` is
# allowed to move it. A build whose dependency versions drift is a build whose
# committed output cannot be reproduced, which is the whole thing
# dashboard-check depends on.
$(UI)/node_modules: $(UI)/package-lock.json | require-npm
	cd $(UI) && npm ci
	@touch $(UI)/node_modules

# The build is three, and the FIRST writes UI_BUILT: one that fails later would
# leave it newer than every source, and the next make would keep a stale
# static/protocol. So a failure removes it. Here rather than in UI_BUILT's
# rule, whose $(MAKE) line runs under `make -n`, and for dashboard-check too.
UI_BUILD = (cd $(UI) && npm run build) || { rm -f $(UI_BUILT); exit 1; }

dashboard: $(UI)/node_modules $(UI_LIST) ## build the dashboard into static/dashboard, static/artifacts and static/protocol (commit a new kit in static/artifacts)
	$(UI_BUILD)

dashboard-dev: $(UI)/node_modules ## run the dashboard dev server against a local engine on :8000
	cd $(UI) && npm run dev

# UI_BUILT, since one suite runs the page runtime the build wrote.
dashboard-test: $(UI)/node_modules $(UI_BUILT) ## the dashboard's own suites, its layout suites in a headless browser included (ci: dashboard)
	cd $(UI) && npm run typecheck && npm test && npm run test:layout

# A GATE, NOT A CONVENIENCE, which is why `check` depends on it. It was a
# target nothing ran: ci.yml's dashboard job runs `npm run format:check`
# before anything else and fails the build on it, and a local `make check`
# that skipped it reported a pass CI would not give. Five files reached a
# pull request that way, in a red job whose first line was the formatter.
dashboard-lint: $(UI)/node_modules ## check the dashboard's formatting (ci: dashboard)
	cd $(UI) && npm run format:check

# THE DRIFT GATE. The committed kit has to be the one this source pins, and
# nothing else can tell you when it is not: a stale one compiles, embeds, serves
# and passes every Go test — it just runs code nobody wrote.
#
# WHAT NO COMMIT CARRIES is held to that first: the dashboard's emitted names
# are content-hashed, so a branch that committed its build merges into main
# without a conflict, and main would carry chunks nothing loads; and a committed
# page runtime conflicts with every bump of Vite. The TREE is judged, not
# each commit, so a release's pull request passes: its commit B adds the build
# and R restores main's tree (scripts/release-commit.sh). Their .gitignore is
# diffed with the rest, since the build writes it.
#
# Rebuild, then judge. It prints the drift and fails; it does not repair it,
# for the same reason `go mod tidy -diff` does not: a gate that rewrites the
# tree it is judging cannot be trusted about what was committed.
#
# TWO QUESTIONS, because `git diff --exit-code` alone answers only the first.
# It compares the working tree with the index over the paths the index
# already HAS, so a file the rebuild wrote that no commit carries is invisible
# to it — and that is the file a commit most often leaves out: a new contract or
# kit version is a NEW directory, and `git commit -a` stages modified and deleted
# files but never a new one. The second question is `git ls-files --others`: is
# there anything on disk under static/artifacts, but for the page runtime this
# source builds, the index does not hold at all. When the contract moves, that
# is the directory of the old one, which has to be committed.
#
# `--others` WITHOUT `--exclude-standard`, so an ignored file fails too. The
# embed is `all:artifacts`, which ships every file on disk whatever
# .gitignore says. A file .gitignore hides is
# one `git add -A` will not stage and a clean checkout never has; it prints as
# `!!` below, and the fix is the rule `git check-ignore -v` names.
#
# AGAINST THE INDEX, not HEAD, which is why the verdict is not an empty
# `git status --porcelain`: that also reports what is STAGED, so the repair
# printed below — which stages the rebuild — would leave the gate red until
# the commit was made, and `make check` could never pass before committing a
# dashboard change. What a commit will carry is the index; on ci.yml's fresh
# checkout the index IS HEAD, so the two readings agree there. The listing
# drops the staged-only lines (`grep -v '^. '`, an unchanged second column)
# for the same reason: what it prints is the drift and nothing else.
#
# AN UNTRACKED OLDER CONTRACT IS NAMED APART from drift to add: no build writes
# it any more, so it may hold what this branch changed before it moved the
# contract. ci.yml's fresh checkout has none. A committed one is
# scripts/check-kept-runtime.sh's: held to main's build where main lacks it, the
# only case it builds for, and to main's bytes where main has it. ADR_BASE is the
# main a pull request targets.
dashboard-check: $(UI)/node_modules $(UI_LIST) ## fail if static/artifacts is not what dashboard/ builds, or the dashboard's build is committed (ci: dashboard)
	@runtime="$$(scripts/page-runtime.sh)" || exit 1; \
	committed="$$(git ls-files -- $(UI_LOCAL) "$$runtime" ':(exclude)*/.gitignore')" || exit 1; \
	if [ -n "$$committed" ]; then \
	  { echo "the dashboard's build is committed, and no commit on main carries it:"; \
	    echo "$$committed" | head -5; \
	    echo "run: git rm -rq --cached --ignore-unmatch -- $(UI_LOCAL) $$runtime && git add -- $(UI_LOCAL:=/.gitignore)"; } >&2; \
	  exit 1; \
	fi
	$(UI_BUILD)
	@runtime="$$(scripts/page-runtime.sh)" || exit 1; \
	older="$$(git ls-files --others -- $(UI_OUT)/runtime ":(exclude)$$runtime")" || exit 1; \
	if [ -n "$$older" ]; then \
	  { echo "an untracked page runtime contract, which this source does not build:"; \
	    echo "$$older" | head -5; \
	    echo "Delete it, unless this branch moves RUNTIME_CONTRACT and it is main's build of the contract"; \
	    echo "the branch leaves: then git add it. A build of this branch may already hold the new"; \
	    echo "behaviour under the old name (static/runtime_test.go says how to build main's)."; } >&2; \
	  exit 1; \
	fi; \
	untracked="$$(git ls-files --others -- $(UI_OUT) ":(exclude)$$runtime")" || exit 1; \
	if ! git diff --exit-code -- $(UI_OUT) $(UI_LOCAL) || [ -n "$$untracked" ]; then \
	  { echo; \
	    echo "$(UI_OUT) or a build tree's .gitignore is not what dashboard/ builds."; \
	    echo "What a rebuild changed or wrote that the index does not carry:"; \
	    git status --porcelain --untracked-files=all --ignored=matching \
	      -- $(UI_OUT) ":(exclude)$$runtime" $(UI_LOCAL:=/.gitignore) | grep -v '^. '; \
	    echo "run: make dashboard && git add -A -- $(UI_OUT) $(UI_LOCAL)"; } >&2; \
	  exit 1; \
	fi
	@scripts/check-kept-runtime.sh "$(ADR_BASE)" sh -c 'cd $(UI) && npm ci && npm run build'

##@ The note helper

# internal/notehelper runs IN a box, so it is built per box platform beside the
# engine, never committed: the release archives carry the builds beside the
# binary, the image under /usr/local/share/crewlet, and a checkout beside
# ./crewlet, where the engine looks, so a make-built engine always has the
# helper built from its own source. One recipe for all of them
# (`go doc ./internal/notehelper/helperbuild`).
NOTEHELPER_FILES := notehelper-linux-amd64 notehelper-linux-arm64 notehelper-darwin-amd64 notehelper-darwin-arm64
# The source digest the helpers were last built from, which the engine built
# beside them is stamped with: an engine refuses a helper of other source, and
# one stamped with nothing launches no executor
# (`go doc ./internal/notehelper/helpersource`).
NOTEHELPER_DIGEST := build/notehelper.digest
NOTEHELPER_STAMP = -ldflags "-X github.com/crewlet/crewlet/internal/notehelper/helpersource.digest=$$(cat $(NOTEHELPER_DIGEST))"

notehelper: ## build the note helper for every box platform beside ./crewlet
	$(GO) run ./scripts/notehelper -out $(dir $(BIN)) -digest-file $(NOTEHELPER_DIGEST)

##@ The pinned gits

# THE GITS THE SUITE RUNS, built from the release tarballs scripts/git-pin.env
# pins by scripts/git.sh — the recipe the engine image builds its own git with —
# once a machine, into a per-user cache (CREWLET_GIT_CACHE, by default
# ~/.cache/crewlet/git; a pin bump or a change to the recipe is a new build
# beside the old). Gitlet runs real git, and what a case asserts about it
# is the git's behaviour as much as the engine's, so the suite runs the git a
# Gitlet node runs rather than whichever one the machine has: every target that
# runs the suite — `test`, `test-solo`, `test-norace`, `test-gitproc` and
# `bench` — depends on `git` and runs under GIT_ENV, and so do CI's two test
# jobs and its `macOS` job, which call those targets.
#
# EVERY PIN IS BUILT, the floors' as well as the node's, so a pin whose version
# or digest is wrong fails here — at the download its SHA-256 refuses — rather
# than in whichever later run first needs it. About four minutes for the three
# on four vCPUs, once; after that git.sh finds each build and answers at once.
GIT_PINS := node node-floor client-floor

git: ## build the pinned gits the suite and the image run (scripts/git-pin.env; needs a C compiler and libcurl's headers)
	@for pin in $(GIT_PINS); do scripts/git.sh $$pin >/dev/null || exit 1; done

# GIT_ENV puts the node pin first on PATH, so every pool and every client a case
# starts runs it, and names the two floors' builds where the floors' arm finds
# them (gittest.NodeFloor and gittest.ClientFloor read CREWLET_TEST_GIT_NODE_FLOOR
# and CREWLET_TEST_GIT_CLIENT_FLOOR: every pool of host's
# TestTheGitFloorsPassTheSuite on the node floor, gitproc.NodeMinVersion, and
# every person's git on the client floor, gitproc.ClientMinVersion). Every
# target that runs it also runs REQUIRED (below, beside the test targets), so a
# run whose floors are missing fails naming them rather than skipping the arm,
# which only a bare `go test` outside make does. STATEMENTS rather than a
# prefix of assignments: a prefix `PATH="$(scripts/git.sh node):$PATH" go test
# …` whose command failed runs the suite on the machine's own git with nothing
# said, which is the one outcome this group exists to rule out. A recipe line
# starts with it, and what follows it runs with the pin on PATH and the floors
# named.
GIT_ENV = node_git="$$(scripts/git.sh node)" || exit 1; \
	node_floor="$$(scripts/git.sh node-floor)" || exit 1; \
	client_floor="$$(scripts/git.sh client-floor)" || exit 1; \
	export PATH="$$node_git:$$PATH" CREWLET_TEST_GIT_NODE_FLOOR="$$node_floor/git" \
	  CREWLET_TEST_GIT_CLIENT_FLOOR="$$client_floor/git";

# gitproc's own suite on the pinned gits, alone: what ci.yml's `git recipe
# (macOS)` job runs, so the recipe's macOS branch (shasum, sysctl's core count,
# the SDK's libcurl) is built on every pull request and the gits it builds run
# gitproc's floor judgement, a real pool and the floors' own gits. On Linux
# `make test` runs these packages with the rest, so `check` does not depend on
# it.
test-gitproc: git ## build the pinned gits and run gitproc's own suite on them (ci: macOS)
	$(REQUIRED) $(GIT_ENV) $(SKIPGATE) -- $(GOTEST) -json ./internal/gitlet/gitproc/...

# THE HARNESS'S OUTPUT CAPTURE ON THE PLATFORM NO OTHER JOB RUNS: what ci.yml's
# `macOS` job runs. Every child the engine host starts for a
# harness writes into files of its own (internal/providers/llm/harness/childrun),
# and on darwin those rest on calls no Linux job makes: flock's
# per-description pin, F_PREALLOCATE for the room, F_PUNCHHOLE (a call
# its capture_darwin.go makes itself), a reopen by path whose identity is compared,
# ftruncate through the engine's description, and sysctl's read of a process
# group. CAPTURE_CASES are internal/flock's pin cases, the capture's unit cases
# (one of which punches what was read past the bound and reserves the room
# ahead through those very calls), one run whose record passes the bound and is
# given back as it is read, and one call through a harness whose group outlives
# it, all under -race. Beside them it runs internal/sockcount's whole suite:
# what a socket's kernel has done with its bytes, which darwin answers from
# SO_NWRITE and the bytes written where Linux reads its own count, and which
# the S3 backend's stall watch and a node's data-link meter both read;
# internal/machine's, whose figures of a Mac (its CPU time, memory, interfaces
# and volumes) come from sysctls and a statfs of its own;
# REBUILD_CASES, a session store's rebuild held to its limits, and END_CASES, a
# run's end as its harness starts (both below); and
# internal/module/host's, whose worker runs a module's program there with neither
# of its Linux walls, compiled for a Mac's processor, and says that they are
# missing, with internal/walled's, which starts no process there that cannot do
# without them, and internal/email/mailserver's, which opens no email there. On
# Linux `make test` runs them with the rest, so `check` does not depend on it.
CAPTURE_CASES := ^(TestAPinIsHeldWhileAChildHoldsItsDescription|TestAProbeLeavesNoLockBehind|TestAPinRefusedByAnotherDescriptionIsAnError|TestNothingWrittenAfterTheEndIsRead|TestAPinLastsWhileAnyHolderHoldsTheDescription|TestAFileThatShrankUnderTheReaderIsRefused|TestACaptureOnAFilesystemWithoutPerDescriptionLocksIsRefused|TestAHeldCaptureIsEmptiedAtTheEnd|TestAnEscapedWriterCannotGrowItsCaptureAfterTheEnd|TestACapturePathReplacedBeforeItsReopenIsNamedAsSuch|TestACredentialCaptureIsInMemory|TestWhatWasReadPastTheBoundIsGivenBackAndRoomKeptAhead|TestARecordPastTheBoundIsReadWholeAndGivenBack|TestTheEndWaitsForTheHarnesssGroup)$$

# WHAT A DIRECT JOB DETACHED, on macOS, where it rests on a call Apple does not
# document (internal/procgroup's tree_darwin.go): these are what says a later
# macOS still answers it. And what a command left holding its output, which its
# timeout and its box's count do not wait for. And a login's file in another
# spelling, which only a file system that ignores case takes for the same.
SUPERVISOR_CASES := ^(TestAJobsOwnTeardownRunsToItsEnd|TestWhatAJobDetached.*|TestWhatASetupStepLeftEndsWithItsBox|TestPauseStopsWhatAJobDetached|TestAKillDoesNotRestOnTheSupervisorItAsked|TestARunCannotNameAnotherBoxsMark|TestADirectCellThat.*|TestAStartFromABinaryThatDispatchesNoSupervisorFails|TestADirectBoxKillsEveryProcessOfItsJobAndKeepsTheBox|TestADirectBoxEndsOnlyAProcessOfItsJob|TestACommandEndsAtItsTimeoutWhoeverHoldsItsOutput|TestAHeldOutputBlindsNoReading|TestALoginByAnotherNameIsNoCopyOfItself)$$

# A SESSION STORE'S REBUILD ON MACOS (internal/sandbox/executor's
# storerebuildlimit_darwin.go), which holds no process to a data limit and
# kills none at its CPU limit: a rebuild past the data a Linux rebuild is held
# to is kept, and the rest of its bombs refused; one past its CPU time dies by
# SIGKILL, killing itself on the SIGXCPU XNU sends, and is refused for its CPU
# time as on Linux; the handler that kills it does so on the signal; and a
# write past its file-size limit leaves its file at the limit, XNU clipping it
# as Linux does, which a rebuild past its room is told by.
REBUILD_CASES := ^(TestABombInAStoresSchemaEndsTheChildNotTheEngine|TestARebuildPastItsCPUTimeDiesByKillAndIsRefusedForIt|TestARebuildKillsItselfOnItsCPULimitsSignal|TestAWritePastTheFileSizeLimitLeavesItsFileAtTheLimit)$$

# A RUN'S END AS ITS HARNESS STARTS, under macOS's own sh, where no /proc says when a
# child has become the harness (internal/sandbox/executor's end.go).
END_CASES := ^(TestAChildThatLostTheSignalStartsNothing|TestAHarnessIsEndedOnceWhereverInItsLaunch|TestAnEndsWaitIsWithinItsGrace|TestAnEarlierJobsEndStopsNoRun)$$

# THE NOTE HELPER'S RENAMES ON MACOS (internal/notehelper's rename_darwin.go): the move
# that replaces nothing, by which a checkout's skills land, and the exchange of two
# files, by which Copilot's trusted folders are set. Each is a call of darwin's own.
RENAME_CASES := ^(TestAMoveThatReplacesNothing|TestTwoNamesChangePlaces|TestACopyNeverReplacesWhatCameToItsPlace)$$

test-capture: ## run the cases that are macOS's own: flock's pins, the harness capture, socket counts, a node's machine, a direct job's supervisor, a store's rebuild, a run's end as its harness starts, the note helper's renames, a module's program in its worker, the walls that are Linux's alone (ci: macOS)
	$(REQUIRED) $(SKIPGATE) -- $(GOTEST) -json -run '$(CAPTURE_CASES)' ./internal/flock/ ./internal/providers/llm/harness/ ./internal/providers/llm/harness/childrun/
	$(REQUIRED) $(SKIPGATE) -- $(GOTEST) -json ./internal/sockcount/ ./internal/machine/ ./internal/procgroup/ ./internal/jobsupervisor/
	$(REQUIRED) $(SKIPGATE) -- $(GOTEST) -json -run '$(SUPERVISOR_CASES)' ./internal/sandbox/
	$(REQUIRED) $(SKIPGATE) -- $(GOTEST) -json -run '$(REBUILD_CASES)|$(END_CASES)' ./internal/sandbox/executor/
	$(REQUIRED) $(SKIPGATE) -- $(GOTEST) -json -run '$(RENAME_CASES)' ./internal/notehelper/
	$(REQUIRED) $(SKIPGATE) -- $(GOTEST) -json ./internal/module/host/ ./internal/walled/ ./internal/email/mailserver/

# THE REAL DICTATION RECOGNIZER on a fixture WAV: the pinned library and model
# (internal/speech's known-answer test, build tag speechmodel), fetched into
# CREWLET_SPEECH_CACHE, about 230 MB on a cold cache, so `make test` leaves it
# to the speech workflow.
test-speech: ## run the real recognizer on its fixture (ci: speech)
	CGO_ENABLED=0 $(GO) test -count=1 -tags speechmodel -run '^TestTheRealRecognizerTranscribesTheFixture$$' -v ./internal/speech/

##@ The pinned Chromiums

# THE CHROMIUMS THE SUITE DRIVES, fetched from the Chrome for Testing builds
# scripts/chromium-pin.env pins by version and per-platform SHA-256, by
# scripts/chromium.sh, once a machine, into a per-user cache
# (CREWLET_CHROMIUM_CACHE, by default ~/.cache/crewlet/chromium; a pin bump,
# or a change to how the recipe lays a build out, is a new build beside the
# old). Two of them: the newest, Chrome for Testing's Stable, and the floor,
# the newest patch of internal/browser.MinChromiumMajor's major, so what a case
# that drives Chromium asserts is held at both ends of what the engine accepts,
# never on whichever Chrome the machine has.
#
# BOTH ARE FETCHED, so a pin whose version or digest is wrong fails here — at
# the download its SHA-256 refuses — rather than in whichever later run first
# needs it. About 200 MB a zip and 430 MB unpacked each, once; after that
# chromium.sh finds each build and answers at once.
CHROMIUM_PINS := newest floor

chromium: ## fetch the pinned Chromiums the suite drives (scripts/chromium-pin.env; needs curl and unzip)
	@for pin in $(CHROMIUM_PINS); do scripts/chromium.sh $$pin >/dev/null || exit 1; done

# THE CHROMIUMS EVERY TARGET THAT RUNS THE WHOLE SUITE NAMES, and test-gates
# with them: the newest and the floor's builds, in CREWLET_TEST_CHROMIUM and
# CREWLET_TEST_CHROMIUM_FLOOR, which internal/browser/chromiumtest reads — a
# case that drives Chromium drives both, but for one whose doc says why the
# floor adds nothing to its claim, and a build that is not named fails the case
# under REQUIRED (below). Each from scripts/chromium.sh, which a target's
# `chromium` prerequisite has already fetched, so here it only prints the path.
# STATEMENTS, as GIT_ENV's are and for its reason: a prefix whose command
# failed would name an empty path, and the cases would report it as unset
# rather than say the recipe failed. A recipe line starts with it, and what
# follows it runs with both named.
CHROMIUM_ENV = chromium_newest="$$(scripts/chromium.sh newest)" || exit 1; \
	chromium_floor="$$(scripts/chromium.sh floor)" || exit 1; \
	export CREWLET_TEST_CHROMIUM="$$chromium_newest" CREWLET_TEST_CHROMIUM_FLOOR="$$chromium_floor";

##@ The floor Node

# THE OLDEST NODE THE BOX HELPER SUPPORTS, with the npm it bundles: the newest
# release of Node internal/browser/boxhelper.MinNodeMajor, fetched from the
# official tarball scripts/node-pin.env pins by version and per-platform
# SHA-256, by scripts/node.sh, once a machine, into a per-user cache
# (CREWLET_NODE_CACHE, by default ~/.cache/crewlet/node; a pin bump, or a
# change to how the recipe lays a build out, is a new build beside the old).
# boxhelpertest hands it, node and npm, to a case of the helper beside the
# machine's own, so what the case asserts holds on the oldest Node and npm a
# box may carry (CONTRIBUTING.md, "The floor Node"). About 31 MB of download
# and 136 MB kept, once; after that node.sh finds the build and answers at
# once. Named for what it fetches, as `git` and `chromium` are, never
# `node-floor`, which names git's floor for a Gitlet node (GIT_PINS).
node: ## fetch the pinned floor Node with its npm, the oldest the box helper supports (scripts/node-pin.env; needs curl and xz)
	@scripts/node.sh floor >/dev/null

# THE FLOOR NODE EVERY TARGET THAT RUNS THE WHOLE SUITE NAMES, in
# CREWLET_TEST_NODE_FLOOR, which internal/browser/boxhelper/boxhelpertest
# reads, from scripts/node.sh, which a target's `node` prerequisite has
# already fetched. A STATEMENT, as CHROMIUM_ENV's are and for its reason, held
# in floor_node, since GIT_ENV's node_floor, earlier on the same recipe line,
# is git's. Not NODE_ENV, the name the Node ecosystem reads: make exports a
# variable that came from the environment to every recipe, so a developer's
# exported NODE_ENV would reach npm and Vite holding this recipe text.
NODE_FLOOR_ENV = floor_node="$$(scripts/node.sh floor)" || exit 1; \
	export CREWLET_TEST_NODE_FLOOR="$$floor_node";

##@ The locked Playwright tree

# THE PLAYWRIGHT TREE A SEAT'S BOX INSTALLS, as the suite installs it: `npm
# ci` of internal/browser/boxhelper/tree's package.json and package-lock.json,
# by scripts/playwright-tree.sh, once per lock, into a per-user cache
# (CREWLET_PLAYWRIGHT_TREE_CACHE, by default ~/.cache/crewlet/playwright-tree; a
# bump of the lock, or a change to how the recipe lays a tree out, is a new
# tree beside the old). boxhelper's cases read the Chromium build it expects
# from it, and install it again from its npm cache with each Node's own npm,
# offline (CONTRIBUTING.md, "The Playwright tree"). About 4 MB of download and
# 23 MB kept, once; after that playwright-tree.sh finds the tree and answers at
# once.
playwright-tree: require-npm ## install the Playwright tree internal/browser/boxhelper/tree locks, for the suite (needs npm)
	@scripts/playwright-tree.sh >/dev/null

# THE PLAYWRIGHT TREE EVERY TARGET THAT RUNS THE WHOLE SUITE NAMES, in
# CREWLET_TEST_PLAYWRIGHT_TREE, which internal/browser/boxhelper/boxhelpertest
# reads, from scripts/playwright-tree.sh, which a target's `playwright-tree`
# prerequisite has already installed. A STATEMENT, as CHROMIUM_ENV's are and
# for its reason.
PLAYWRIGHT_TREE_ENV = playwright_tree="$$(scripts/playwright-tree.sh)" || exit 1; \
	export CREWLET_TEST_PLAYWRIGHT_TREE="$$playwright_tree";

##@ Gates — `make check` is all of them

# REQUIRED makes every prerequisite of the suite a requirement: a case whose
# program or tree is missing FAILS rather than skips (internal/prereqtest, the
# one rule, and the only reader of CREWLET_REQUIRE_PREREQUISITES). Every target
# that runs the suite starts its recipe with it (the five the next paragraph
# names), so a gate never passes having skipped what a machine lacked, and only
# a bare `go test` outside make skips such a case, which is the loop and not a
# gate. A statement, as GIT_ENV's are, so what follows it on the recipe line
# runs with it exported.
#
# SUITE_ENV is what the whole suite runs under: the requirement, the pinned
# gits, the pinned Chromiums, the floor Node and the Playwright tree. `test`,
# `test-solo` and `test-norace` start with it, and depend on `git`, `chromium`,
# `node` and `playwright-tree` to have built, fetched and installed what it
# names; `test-gitproc` and `bench`, which run gitproc's own suite and the
# benchmarks, start with REQUIRED and GIT_ENV.
REQUIRED = export CREWLET_REQUIRE_PREREQUISITES=1;
SUITE_ENV = $(REQUIRED) $(GIT_ENV) $(CHROMIUM_ENV) $(NODE_FLOOR_ENV) $(PLAYWRIGHT_TREE_ENV)

# THE TWO TEST HALVES RUN IN THE RECIPE, one after the other, and everything
# else stays a prerequisite — which is about correctness rather than tidiness.
# (`dashboard-test` runs there too, before them: it reads the build
# `dashboard-check` rewrites.)
# As prerequisites they were independent, so `make -j check` was free to start
# both race suites at once — putting the multi-member cluster packages back on
# the machine beside the whole parallel partition, which is exactly the
# contention the split exists to remove, on the invocation a contributor
# reaches for to go faster. CI runs the halves on separate runners and so was
# never exposed; this gives the local gate the same isolation.
#
# A bare `.NOTPARALLEL:` fixes it and costs too much: it is GLOBAL, so every
# other parallel invocation of this file loses its concurrency to settle a
# collision between two targets. Prerequisites on .NOTPARALLEL would scope it,
# but that is GNU Make 4.4 and this repository pins no version (4.3 here). A
# recipe is portable, and it says the thing plainly.
#
# AND THE STATUS ACCUMULATES, which is the half two recipe LINES could not do.
# Make stops a target at its first nonzero line, so a red parallel half meant
# `make test-solo` never ran -- internal/e2e and every cluster-forming package
# silently unexercised, while the output named one failing test and read as the
# whole story. The verdict was right (check failed either way) and the coverage
# was not, which is the worst pairing: whoever fixes the named test and pushes
# has never run the fleet. Measured: one working-indicator race in
# internal/api/stream ended a `check` with the solo partition untouched.
#
# `test-norace` said the gates could not hit this, "`check` invokes the two as
# sub-makes, each of which must succeed". That confused each must SUCCEED with
# both must RUN. They are one line now, sequenced by `;` rather than by being
# separate lines, so the isolation above is unchanged and both halves report --
# the same shape `test-cross` and `test-norace` already use, and the same thing
# ci.yml gets for free by running `test (race)` and `end-to-end gates` as
# separate jobs. A local gate that reports less than CI on a red run is the
# Makefile lying in the direction nobody notices.
#
# It also fails faster: formatting, vet, lint and the build are all ahead of
# the two test halves, which are by far the longest part of this gate, rather
# than beside them.
#
# Measured, by doing it accidentally: `make test-solo` with a `make
# test-cross` running beside it failed internal/e2e's
# TestAFleetOfThree/EveryNodeMintsIntoOneKeySpace (then a test of its own)
# with `ensure stream CREWLET_NOTIFICATIONS: context deadline exceeded`, and
# passed alone.
#
# EACH HALF WHOLE, stated rather than defaulted: TEST_SHARD's `?=` reads the
# environment and a sub-make inherits the parent's command line, so a value
# exported in the shell or given to `make check` would run one shard of each
# half and print that every gate passed.
check: fmt-check tidy-check signoff-check signoff-test adr-number-test release-commit-test git-test chromium-test node-test speech-pin-test docs-changed-test keep-issue-test playwright-tree-test vet lint build listed-modules test-cross dashboard-lint dashboard-check ## every gate CI runs on a PR
	@status=0; \
	$(MAKE) test-gates GATES_RACE= || status=1; \
	$(MAKE) dashboard-test || status=1; \
	$(MAKE) test TEST_SHARD= || status=1; \
	$(MAKE) test-solo TEST_SHARD= || status=1; \
	[ $$status -eq 0 ] || exit $$status; \
	echo; \
	echo "All local gates passed. One thing this did NOT cover, because it"; \
	echo "needs a service CI starts for itself:"; \
	echo "  - the release pipeline  ->  make snapshot"

fmt-check: ## fail if anything needs gofmt (ci: build + vet)
	@files="$$($(GOFILES))" || exit 1; \
	unformatted="$$($(GOFMT) -l $$files)" || exit 1; \
	if [ -n "$$unformatted" ]; then \
	  { echo "gofmt needed:"; \
	    echo "$$unformatted"; \
	    echo "run: make fmt"; } >&2; \
	  exit 1; \
	fi

# `go mod tidy` has to be a no-op before a push, and only half of that is
# covered elsewhere. An UNDER-tidy module is caught for free by anything that
# compiles: a missing requirement or go.sum entry stops `go build ./...`. The
# opposite direction is caught by nothing -- a `require` left behind when its
# last import was deleted, a stale go.sum line or a wrong `// indirect` marker
# build green, test green and cross-compile green, then land as unrelated
# churn in whichever pull request next runs `make tidy`.
#
# -diff rather than `tidy` followed by `git diff`: it prints the patch and
# exits non-zero WITHOUT writing the files, so a gate never rewrites the tree
# it is judging -- and `make check` stays safe to run on a dirty checkout.
# `make tidy` is what applies what this prints.
tidy-check: ## fail if go.mod / go.sum are not tidy (ci: build + vet)
	@$(GO) mod tidy -diff || { \
	  { echo "go.mod / go.sum are not tidy: the diff above is what"; \
	    echo "'go mod tidy' would write."; \
	    echo "run: make tidy"; } >&2; \
	  exit 1; \
	}

# The DCO gate: every commit carries a Signed-off-by trailer (CONTRIBUTING.md,
# "Sign your work"). This is the only gate here whose subject is git history
# rather than the working tree, and that is why it runs locally at all rather
# than only in CI: a missing trailer is not repaired by editing a file, it is
# repaired by REWRITING the commits (`git rebase --signoff`), which costs
# nothing before a push and forces a force-push once a review has started.
#
# The range is origin/main..HEAD here; ci.yml passes the two sides of the merge
# commit its run checks out instead, because a fork's origin is the fork.
signoff-check: ## fail if a commit on this branch is not signed off (ci: sign-off)
	@scripts/check-signoff.sh

# The sign-off gate's OWN suite. It is bash reading git history, so no Go test
# reaches it, and it regresses silently in both directions -- a gate that stops
# failing reports a DCO certification nobody made, and one that starts failing
# wedges every pull request. Both happened while it was being written, which is
# why the suite exists and why it mutation-tests its own assertions.
signoff-test: ## run the sign-off gate's own suite (ci: sign-off)
	@scripts/check-signoff_test.sh

# The ADR number gate: a record a pull request adds under adr/ takes that pull
# request's number (adr/README.md). It needs the number, which a checkout does
# not know, so `make check` runs only its suite; ci.yml passes it, with the two
# sides of the merge commit its run checks out.
# ADR_BASE is the main the pull request targets; a fork's clone sets
# ADR_BASE=upstream/main, since its origin's main may lag and judge others'
# records. Prefixed, since `?=` takes an exported variable of the same name.
ADR_BASE ?= origin/main
adr-number-check: ## fail if a record this branch adds is not numbered by its pull request (ADR_PR=<n>; a fork: ADR_BASE=upstream/main) (ci: sign-off)
	@git fetch -q "$(firstword $(subst /, ,$(ADR_BASE)))" "$(patsubst $(firstword $(subst /, ,$(ADR_BASE)))/%,%,$(ADR_BASE))"
	@scripts/check-adr-numbers.sh "$(ADR_BASE)" HEAD "$(ADR_PR)"

adr-number-test: ## run the ADR number gate's own suite (ci: sign-off)
	@scripts/check-adr-numbers_test.sh

# The OWN SUITE of a release's commit: scripts/release-commit.sh, which makes
# it, and scripts/check-release-tag.sh and check-release-build.sh, which
# release.yml holds a tag to; and of scripts/check-kept-runtime.sh, which
# dashboard-check runs. All read git history no Go test reaches, and each
# fails silently: a maker whose second commit misses part of the build leaves it
# on main, and a check that stops failing publishes a tag whose `go install`
# embeds no dashboard.
release-commit-test: ## run the release commit's own suite (ci: sign-off)
	@scripts/release-commit_test.sh

# The OWN SUITE of the git recipe (scripts/git.sh) and of the weekly pin check
# (scripts/git-pin-check.sh, which .github/workflows/pins.yml runs). Both are
# shell no Go test reaches, and each fails silently in the direction that
# matters: a recipe that installs over a git another checkout's suite is
# running, a check that calls every pin current because it read nothing, or
# that verifies a signature without asking whose it is. The suite runs the real
# scripts against local stand-ins — a source tarball, a release listing,
# signing keys of its own — so it builds no git and reads no network, and runs
# itself once more, by a relative path, under a developer's most hostile
# environment (the scripts' knobs, a GnuPG home, a curl configuration, a
# CDPATH naming another scripts/) to hold that it reads none of it:
# about twelve seconds, half of them that second run. It needs make, tar, xz,
# curl, sha256sum (or shasum) and GnuPG.
git-test: ## run the git recipe's and the pin check's own suite (ci: build + vet)
	@scripts/git-pin_test.sh

# The OWN SUITE of the Chromium recipe (scripts/chromium.sh) and of the weekly
# pin check (scripts/chromium-pin-check.sh), for git-test's reasons: shell no
# Go test reaches, each failing silently where it matters — a recipe that
# unpacks over a Chromium another checkout's suite is running, or prints
# something above the path a make target exports as the suite's browser; a
# check that calls every pin current because it read nothing, or carries a
# listing's words into the issue it reports to. It runs the real scripts
# against a stand-in Chrome for Testing tree and release listing under
# file://, each zip holding a stand-in `chrome`, so it fetches no Chromium and
# reads no network, then runs itself once more, by a relative path, under a
# developer's most hostile environment: about ten seconds, half of them that
# second run. It needs curl, zip, unzip and sha256sum (or shasum).
chromium-test: ## run the Chromium recipe's and the pin check's own suite (ci: build + vet)
	@scripts/chromium-pin_test.sh

# The OWN SUITE of the weekly sherpa-onnx pin check (scripts/sherpa-pin-check.sh),
# against stand-in release listings under file://: no network, under a second.
speech-pin-test: ## run the sherpa-onnx pin check's own suite (ci: build + vet)
	@scripts/sherpa-pin_test.sh

# The OWN SUITE of scripts/docs-changed.sh, which docs-publish.yml asks whether
# the docs site would change: shell no Go test reaches, whose wrong "no" leaves
# the site behind with nothing red. It runs the real script in a throwaway
# repository with a stand-in docker, so it reads no network and runs no container,
# in a few seconds. It needs git, curl, python3 and sha256sum (or shasum).
docs-changed-test: ## run the docs site comparison's own suite (ci: build + vet)
	@scripts/docs-changed_test.sh

# The OWN SUITE of scripts/keep-issue.cjs, which keeps each scheduled check's
# one issue (pins.yml, harnesses.yml): script no Go test reaches, whose wrong
# answer opens another issue every run, or closes one that still holds. It runs
# the real script against a stand-in for GitHub: no network, under a second.
keep-issue-test: require-node ## run the scheduled checks' issue script's own suite (ci: build + vet)
	@node --test scripts/keep-issue_test.mjs

# The OWN SUITE of the floor Node's recipe (scripts/node.sh) and of its weekly
# pin check (scripts/node-pin-check.sh), for git-test's reasons: shell no Go
# test reaches, each failing silently where it matters — a recipe that unpacks
# over a Node another checkout's suite is running, hands back a build without
# its npm, or prints something above the path a make target exports as the
# suite's floor; a check that calls the pin current because it read nothing,
# proposes a release no releaser signed, raises the floor to a major Node does
# not support for long, or carries an index's words into the issue it reports
# to. It runs the real scripts against a stand-in nodejs.org tree, release
# schedule and releasers' keys of its own, so it fetches no Node and reads no
# network, then runs itself once more, by a relative path, under a developer's
# most hostile environment: about fifty seconds, half of them that second run.
# It needs curl, xz, tar, GnuPG and sha256sum (or shasum).
node-test: ## run the floor Node's recipe's and the pin check's own suite (ci: build + vet)
	@scripts/node-pin_test.sh

# The OWN SUITE of the Playwright tree's recipe (scripts/playwright-tree.sh),
# for git-test's reasons: shell no Go test reaches, failing silently where it
# matters — a recipe that installs over a tree another checkout's suite is
# reading, hands back a tree npm installed nothing into or left short, lets a
# developer's npm setting change what is installed, waits on an npm that never
# ends, leaves one running once interrupted, or prints something above the path
# a make target exports as the suite's tree. It runs the real recipe against a
# stand-in registry on 127.0.0.1, every other address sent to a refused proxy,
# so it reads no network, then runs itself once more, by a relative path, under
# a developer's most hostile environment: about a minute, half of it that second
# run. It needs node, an npm of boxhelper's MinNPMMajor or newer, tar and
# sha256sum (or shasum).
playwright-tree-test: ## run the Playwright tree's recipe's own suite (ci: build + vet)
	@scripts/playwright-tree_test.sh

# THE MODULES COMPANIES RUN. An engine that refuses a version Crewlet's store
# lists stops it for every company that has it, and the store's own check would
# say so only after the merge, from main's image. So this has the engine built
# from this tree fetch, read and compile every listed version, as a node does.
# It needs the network. The list is Crewlet Hub's: its checkout is kept in build/
# and brought to its main each time, and its own script, which needs node and one
# npm package its lock pins, writes the folder the engine reads and fails where
# nothing is listed. A version whose author deleted its package is passed over, as the
# Hub's own list passes over it, and one of Crewlet's that is missing fails. STORE names
# a folder to check instead, such as one that lists a module of yours.
HUB_REPO ?= https://github.com/crewlet/hublet
STORE    ?=
listed-modules: $(if $(STORE),,require-npm) ## fail if this engine refuses a module version Crewlet's store lists (ci: listed modules)
	@set -e; store="$(STORE)"; \
	if [ -n "$$store" ]; then \
	  $(GO) run ./cmd/crewlet module store "$$store"; \
	else \
	  export GIT_TERMINAL_PROMPT=0; tries=1; \
	  until { [ -d build/hub/.git ] || git clone -q --depth 1 --sparse "$(HUB_REPO)" build/hub; } && \
	    git -C build/hub fetch -q --depth 1 "$(HUB_REPO)" main && \
	    git -C build/hub sparse-checkout set integrations scripts && \
	    git -C build/hub checkout -q --detach FETCH_HEAD; do \
	    [ "$$tries" -lt 4 ] || { echo "NOT CHECKED: no module version was held to this engine, because the store's list could not be fetched from $(HUB_REPO). Run it again with a network." >&2; exit 1; }; \
	    sleep $$((tries * 5)); tries=$$((tries + 1)); \
	  done; \
	  echo "the store's list at $$(git -C build/hub rev-parse HEAD)"; \
	  (cd build/hub && npm ci --ignore-scripts --no-audit --no-fund --loglevel=error >/dev/null) || { echo "NOT CHECKED: no module version was held to this engine, because npm could not install what the Hub's script needs. Its own error is above." >&2; exit 1; }; \
	  store=build/listed; rm -rf "$$store"; \
	  node build/hub/scripts/store.mjs "$$store"; \
	  $(GO) run ./cmd/crewlet module store "$$store" -unsigned -all-of Crewlet >/dev/null; \
	fi

# Two packages at a time, as ci.yml's step says why.
vet: ## run go vet (ci: build + vet)
	$(GO) vet -p 2 ./...

# No version is pinned here on purpose. ci.yml runs golangci-lint-action at
# `latest`, so pinning one in this file would be a second answer to "which
# linter does this repository use" — and a tool version in a Makefile is a
# dependency surface Dependabot does not watch (.github/dependabot.yml).
#
# What IS checked is that the linter can run at all. golangci-lint refuses a
# module whose Go LANGUAGE version — the `go` line's major.minor — is newer
# than the language of the Go it was itself built with, and says so as a
# config-load error that names neither the fix nor the cause. The language and
# not the patch, because that is golangci-lint's own rule (CheckGoVersion in
# its pkg/goutil, which trims both sides to major.minor), and comparing patches
# here refused the very linter CI runs: the prebuilt releases trail Go's patch
# releases (v2.14.0, the newest when go.mod moved to 1.27.2, is built with
# go1.27.0 and lints this module), so `make check` could pass nowhere. The
# trap is that the obvious way to get "the latest" — `go install ...@latest` —
# builds it with the LINTER MODULE's own minimum Go, which is behind ours, so
# it produces a binary that lints nothing. Only the prebuilt releases are built
# with a current Go. Checked here rather than left to that error message,
# because the whole point of this target is to be the gate CI runs: one that
# cannot run is worse than one that fails, since a contributor who reads
# "can't load config" concludes the config is broken.
lint: ## run golangci-lint (ci: golangci-lint)
	@command -v golangci-lint >/dev/null 2>&1 || { \
	  echo "golangci-lint is not on PATH."; \
	  echo "  Install a PREBUILT RELEASE from"; \
	  echo "  https://golangci-lint.run/welcome/install/ — ci.yml runs whatever"; \
	  echo "  the latest release is, so no version is pinned here."; \
	  echo "  NOT 'go install ...@latest' — see below."; \
	  exit 1; \
	} >&2
	@built=$$(golangci-lint version 2>/dev/null | sed -n 's/.*built with go\([0-9][0-9.]*\).*/\1/p'); \
	need=$$(sed -n 's/^go \([0-9][0-9.]*\)$$/\1/p' go.mod); \
	built_lang=$$(printf '%s' "$$built" | cut -d. -f1,2); \
	need_lang=$$(printf '%s' "$$need" | cut -d. -f1,2); \
	if [ -n "$$built" ] && [ -n "$$need" ] && \
	   [ "$$(printf '%s\n%s\n' "$$need_lang" "$$built_lang" | sort -V | head -1)" != "$$need_lang" ]; then \
	  { echo "golangci-lint is built with go$$built, but go.mod targets $$need:"; \
	    echo "  language $$need_lang is newer than the linter's $$built_lang."; \
	    echo "  It will refuse this module rather than lint it, so this gate"; \
	    echo "  would report nothing at all."; \
	    echo "  Install a PREBUILT RELEASE from"; \
	    echo "  https://golangci-lint.run/welcome/install/ — those are built with"; \
	    echo "  a current Go. 'go install ...@latest' is NOT enough: it builds"; \
	    echo "  the linter with the linter module's own minimum Go, which is"; \
	    echo "  older than $$need_lang."; \
	    exit 1; \
	  } >&2; \
	fi
	golangci-lint run

# require-node, because this half runs packages that drive `node`:
# internal/sandbox/executor's probes of the OpenCode plugins the engine
# embeds — notes (opencode_steer_test.go), run under node against a stand-in of
# the bridge's notes route and a real bridge's, skill-load
# (opencode_skills_test.go), against a stand-in of its skill route, tool
# environment (toolenv_test.go), checkouts (opencode_checkout_test.go), against
# a stand-in of OpenCode, and count (opencodecountplugin_test.go), against a
# stand-in of the server's events — and of its Kimi Code driver
# (kimi_driver_internal_test.go), against a stand-in of Kimi Code's server —
# and of Pi's extension (pi_extension_internal_test.go), against a stand-in of
# pi's extension API — and of Grok Build's helper (grok_internal_test.go,
# grok_trim_internal_test.go), on session stores of the release — and
# the box helper's relay (relay_test.go), which a run's script starts against
# a stand-in bridge; internal/browser/boxhelper, its live view and a person's
# control beside it, which run the box helper under this node and the floor's,
# each box installing the Playwright tree with that Node's own npm, offline;
# and internal/browser/screen, which carries a real box's screen across the
# real bridge. Without node those cases fail under REQUIRED
# (internal/prereqtest's one rule), once the whole half has run; the
# prerequisite says it before anything runs. ci.yml's `test (race)` installs
# node for the same reason. (internal/e2e's dashboard replay is node's other
# consumer, in the solo half below.)
#
# FOUR UNITS AT A TIME, whatever the machine: four test binaries, as `go test
# -p 4` held, a unit being one package or one piece of one. `go test pkgA pkgB
# …` runs package binaries at -p=GOMAXPROCS, and each binary runs its parallel
# tests at -parallel=GOMAXPROCS as well, so left at the defaults the half's
# concurrency grows with the SQUARE of the cores. CI's four-vCPU runners hold four binaries
# of up to four tests each, four per core, and the suite's timing bounds are
# measured there. An eight-core host held eight binaries of up to eight, eight
# per core, beside eight race detectors' memory, and failed them: on 8 cores
# and 15 GB, `make test` failed six packages on deadlines, its git pushes and
# broker starts running past their bounds. internal/gitlet/mirror took 436s
# there, where alone it passes in 33s, and every one of the six passed run
# alone. At four, -parallel still follows the cores, so every machine runs at
# CI's four per core and holds at most CI's four race binaries, and CI's own
# legs run exactly as they did. The compile is not held to it: the half is
# prebuilt at the default -p first, as the solo half is (PREBUILD, below).
PARALLEL_HALF_PACKAGES := 4

test: require-node git chromium node playwright-tree $(UI_BUILT) ## the suite, minus the packages that run alone (ci: test (race))
	@test -n "$(PARALLEL_PKGS)" || { echo "the parallel partition printed no packages; internal/solo/partition said why above (a TEST_WEIGHTS file it refused, a TEST_SHARD it could not deal, or go list failing)" >&2; exit 1; }
	$(call PREBUILD,$(GOTESTBUILD),$(PARALLEL_PKGS))
	$(SUITE_ENV) $(PARALLEL_DEAL) -units parallel | $(TIMED_SKIPGATE) -p $(PARALLEL_HALF_PACKAGES) -units - -- $(GOTEST) -json

# The solo half: every package that needs the runner to itself.
#
# -p 1 is not decoration: one unit at a time. `go test pkgA pkgB …` runs
# package BINARIES at -p=GOMAXPROCS, so running these packages, or pieces of
# them, side by side recreates precisely the contention this partition exists
# to remove.
#
# BUT -p 1 IS FOR THE RUNS, and the compile it serialised with them was a side
# effect: cmd/go runs compile, link and test actions on ONE pool of -p workers,
# so every package in the half's dependency tree compiled one at a time before
# the first test started. On CI that was 266s of a 992s step running no test
# at all. So the half is compiled FIRST at the default -p by PREBUILD, which
# starts no test binary and so forms no cluster, and the -p 1 run finds every
# compile in the build cache. Every other run held below the default -p is
# prebuilt the same way: `bench` at -p 1, and the parallel half at its four
# packages (above). Measured from a cold cache (4 vCPUs, the machine shared): 423s
# serial, against 144s for the prebuild plus 19s for a -p 1 run left with
# seven links and the seven generated test mains, which is all it compiles.
#
# `go list -export` rather than `go test -c -o /dev/null`, which leaves the run
# exactly the same work but LINKS every binary in the prebuild too — and its
# links are not even reusable, since -c keeps debug information the run's do
# not. GOTESTBUILD is shared with the run so the two compile the same action
# IDs; a flag in one and not the other would prebuild a tree nothing reads.
#
# -e, BECAUSE THE PREBUILD IS A CACHE FILL AND NEVER A GATE. Without it one
# package whose tests do not compile fails the whole prebuild, and the recipe
# stops there: no package of the half runs, and skipgate names nothing, so the
# one broken package hides the result of every other. With it the broken
# package is recorded and left, everything else is compiled, and the run below
# reports `FAIL pkg [build failed]` for that one package and runs the rest, as
# it did before the prebuild existed. Measured on a probe with a type error in
# one of two test packages: without -e the prebuild exited 1 and make stopped
# before any test ran; with it the prebuild exited 0, and the run compiled only
# the probe package (and failed it), plus the other's test main and link. The
# flag changes how a load error is REPORTED and nothing about what is
# compiled, so the action IDs are the run's either way.
#
# $(1) is the flags that change what is compiled — the run's own, so the two
# share action IDs — and $(2) the packages.
PREBUILD = $(GO) list -e -export -test -deps $(1) -f '{{.ImportPath}}' $(2) > /dev/null

test-solo: require-node git chromium node playwright-tree $(UI_BUILT) ## the packages that need a runner to themselves (ci: end-to-end gates)
	@test -n "$(SOLO_PKGS)" || { echo "the solo partition printed no packages; internal/solo/partition said why above (a TEST_WEIGHTS file it refused, a TEST_SHARD it could not deal, go list failing, or no package importing internal/solo)" >&2; exit 1; }
	$(call PREBUILD,$(GOTESTBUILD),$(SOLO_PKGS))
	$(SUITE_ENV) $(SOLO_DEAL) -units solo | $(TIMED_SKIPGATE) -p 1 -units - -- $(GOTEST) -json

# THE GATES OVER THE SOURCE TREE, the suite's third part: the packages whose
# tests judge what this repository's files say (`go doc
# ./internal/solo/treegate` says why apart, and internal/solo's roster test
# finds each). The one command to run before a push.
#
# WITHOUT THE RACE DETECTOR, which makes them five to ten times slower and says
# nothing about text. `GATES_RACE=-race` runs them under it, as main does, for
# the goroutines a gate reads files with: one at a time, since under it the
# largest holds 6 GB and three are near that.
#
# The module is compiled first, by one command: each gate that types it asks for
# every package's export data, and started together on a cold cache each would
# compile them all. -every-package, so a gate that ran no test is red.
#
# The pinned Chromiums for one gate, internal/devtoolsgate, which reads each
# pin's own protocol for the names it refuses.
GATES_RACE    ?=
GATES_AT_ONCE  = $(if $(GATES_RACE),1,$(PARALLEL_HALF_PACKAGES))
test-gates: chromium ## the gates over the source tree, without -race (ci: build + vet)
	@test -n "$(GATES_PKGS)" || { echo "the gates' partition printed no packages; internal/solo/partition said why above" >&2; exit 1; }
	$(GO) list -e -export -deps $(GATES_RACE) -f '{{.ImportPath}}' ./... > /dev/null
	$(call PREBUILD,$(GATES_RACE),$(GATES_PKGS))
	$(CHROMIUM_ENV) $(REQUIRED) $(GO) run ./internal/solo/partition -p $(GATES_AT_ONCE) -units gates | $(SKIPGATE) -p $(GATES_AT_ONCE) -every-package -units - -- $(GO) test $(GATES_RACE) $(GOTESTRUN) -json

# What `make test` and `make test-solo` run for each TEST_SHARD of TEST_WEIGHTS,
# all shards at once: how many each suite gets, and their units in the directory
# TEST_PLAN (`go doc ./internal/solo/partition`, Plan). ci.yml's plan hands the
# directory on, and holds what each shard ran against it.
TEST_PLAN ?=
test-plan: ## deal the suite into CI's shards, each one's units into TEST_PLAN (ci: test plan)
	@test -n "$(TEST_PLAN)" || { echo "make test-plan: set TEST_PLAN to the directory it writes" >&2; exit 1; }
	@$(PARALLEL_DEAL) plan $(TEST_PLAN)

# Every test package of both halves compiled as `test` and `test-solo` compile
# them, and nothing run: the one build cache ci.yml's shards all restore.
test-prebuild: override TEST_SHARD =
test-prebuild: ## compile every test package of both halves, running nothing (ci: suite build cache)
	@test -n "$(PARALLEL_PKGS)" && test -n "$(SOLO_PKGS)" || { echo "a partition printed no packages; internal/solo/partition said why above" >&2; exit 1; }
	$(call PREBUILD,$(GOTESTBUILD),$(PARALLEL_PKGS) $(SOLO_PKGS))

# The suite without the detector. It is roughly twice as fast and it is NOT
# what CI runs: a data race it cannot see is a data race that lands.
#
# It ran `./...` — the whole tree, solo packages included, in one contended
# run. The documented "faster loop" was the exact arrangement the partition
# exists to avoid, so it flaked for the reason the split was measured on and
# looked like an unstable suite rather than a mis-stated target.
#
# ALL THREE PARTS RUN, and the status accumulates, for the reason test-cross states
# below: as two separate recipe lines make stops at the first nonzero one, so a
# failure in the parallel partition meant the solo partition — internal/e2e and
# every cluster-forming package — was never run at all by a target documented
# as the full suite. The gate HAD IT TOO, and the parenthetical that used to
# stand here -- that `check` invokes the two as sub-makes, each of which must
# succeed -- is why nobody looked: it confused each must SUCCEED with both must
# RUN. Make stops a target at its first nonzero recipe line, so a red parallel
# half ended `check` with the solo partition never run, under a verdict that
# was correct and an output that named one test. Both accumulate now; see the
# comment on `check`.
#
# The same flags as the gates bar -race (GOTESTRUN), and the same width and
# prebuild for each half, compiled without it. Each half whole, as `check`
# runs them: `override` beats a TEST_SHARD from the command line or the
# environment.
test-norace: override TEST_SHARD =
test-norace: require-node git chromium node playwright-tree $(UI_BUILT) ## the full suite without -race (faster; not a gate)
	@$(SUITE_ENV) status=0; \
	echo "==> parallel partition"; \
	{ $(call PREBUILD,,$(PARALLEL_PKGS)) && $(GO) test $(GOTESTRUN) -p $(PARALLEL_HALF_PACKAGES) $(PARALLEL_PKGS); } || status=1; \
	echo "==> solo partition"; \
	{ $(call PREBUILD,,$(SOLO_PKGS)) && $(GO) test $(GOTESTRUN) -p 1 $(SOLO_PKGS); } || status=1; \
	echo "==> gates over the source tree"; \
	$(GO) test $(GOTESTRUN) -p $(PARALLEL_HALF_PACKAGES) $(GATES_PKGS) || status=1; \
	exit $$status

# Every target reports in one run rather than stopping at the first failure —
# ci.yml sets `fail-fast: false` on this matrix for the same reason: when a
# build constraint breaks one platform you want to see which, not the first.
#
# Compiling is the whole test. A darwin binary cannot be run here, and what
# breaks a cross-target is almost always a build tag rather than behaviour —
# internal/store/platform.go, for one, is a compile error by construction.
test-cross: ## cross-compile every release target (ci: cross-compile the release targets)
	@status=0; \
	for target in $(CROSS_TARGETS); do \
	  echo "==> build $$target"; \
	  CGO_ENABLED=0 GOOS=$${target%/*} GOARCH=$${target#*/} \
	    $(GO) build ./... || status=1; \
	done; \
	exit $$status

cross-targets: ## print CROSS_TARGETS as ci.yml's cross matrix, a JSON list of {goos, goarch}
	@sep=; printf '['; \
	for target in $(CROSS_TARGETS); do \
	  printf '%s{"goos":"%s","goarch":"%s"}' "$$sep" "$${target%/*}" "$${target#*/}"; sep=,; \
	done; \
	printf ']\n'

# Every dashboard target builds or tests the dashboard with npm, and the
# targets that run the whole suite install the box helper's Playwright tree
# with it (`playwright-tree`), so each fails here, naming what to install,
# rather than part way through. node alone is require-node's, below:
# internal/e2e's client replay and the OpenCode plugin probes run under plain
# `node` and need no npm.
require-npm: ## fail unless npm is on PATH (every dashboard target, the suite's Playwright tree and the store's list need it)
	@command -v npm >/dev/null 2>&1 || { \
	  echo "npm is not on PATH, and the dashboard is built with it and the"; \
	  echo "  suite's Playwright tree and the script that writes the store's"; \
	  echo "  list are installed with it. Install a current"; \
	  echo "  node (npm ships with it) and re-run. An engine without its"; \
	  echo "  dashboard needs neither: go build ./cmd/crewlet"; \
	  exit 1; \
	} >&2

require-node: ## fail unless node is on PATH (the e2e client replay, the OpenCode plugin and Kimi Code driver probes, and the box helper's and the browser screen's cases need it)
	@command -v node >/dev/null 2>&1 || { \
	  echo "node is not on PATH, and scripts/keep-issue.cjs's suite and four of"; \
	  echo "  the test suite's gates need it."; \
	  echo "  internal/e2e's client replay runs the dashboard's own protocol"; \
	  echo "  module over the frames a real engine produced,"; \
	  echo "  internal/sandbox/executor runs the OpenCode plugins and"; \
	  echo "  the Kimi Code driver, Pi extension and Grok Build helper the"; \
	  echo "  engine embeds, and the box helper's relay,"; \
	  echo "  internal/browser/boxhelper runs the box"; \
	  echo "  helper's modules under node, each box installing its Playwright"; \
	  echo "  tree with that node's npm, and internal/browser/screen carries a"; \
	  echo "  box's screen across the bridge. Each FAILS without node"; \
	  echo "  under the targets that run the suite"; \
	  echo "  (CREWLET_REQUIRE_PREREQUISITES=1), but only after the whole"; \
	  echo "  suite has run, so this says so first."; \
	  echo "  Install any current node, as ci.yml does, and re-run."; \
	  exit 1; \
	} >&2

##@ Benchmarks — measurements, never a gate

# THE BENCHMARKS THE DESIGN'S CAPACITY FIGURES COME FROM, so each figure is
# measured rather than derived: the object store on every backend
# (objstoretest.Bench, the broker's bucket at three replicas among them, the
# SHA-256 floor under every verified byte, and what one throttle costs a burst
# of requests to an S3 bucket), an arbitrated write end to end
# and the applier's drain (internal/statelog), the store's own drain
# (internal/store), what a stream's leader takes to list the subjects it
# holds, a page at a time (internal/jsapi), the company's token counter
# charged by many nodes at once, each a leaf of its own, a gated lease claim
# and what a coding box's request costs its run's record on three members
# (internal/coord/kv), a git process through the pool end to end,
# receive-pack's index-pack at one thread, and a person's clone on a transfer
# lane one CI token has filled, with the fair share and without it, and beside
# coding boxes with their cap and without it, and one
# grant of a lane ten thousand waiters deep (internal/gitlet/gitproc), the git
# cache's cold and delta syncs and a bundle's own file work, its index
# maintenance and what a request pays across many packs, a node's boot of its
# cache and what a directory sync costs a file (internal/gitlet/cache), the code
# domain's applier, decide, reconcile and snapshot reads and what a push's
# history costs every data node's disk (internal/gitlet), Gitlet's
# commit chain on one and three members and an engine write's route between
# them (internal/gitlet/gitletcluster), a push, a warm fetch, cold and warm
# clones, a blobless clone's lazy blame, and a seat's engine write from its
# tool's call to its pack adopted and its build alone, end to end, and a
# coding box's two clone recipes, its own git in a wide work tree and a copy
# borrowed from the node (internal/gitlet/host), a seat's reads of a
# repository by object id on a Gitlet node, warm and cold (internal/gitlet/query), the
# pace a client's connection is held to, on a real connection
# (internal/api/paced), and what every push pays to start its proc-receive
# hook (cmd/crewlet). Each package's doc records what it measured, and on what
# machine.
#
# NOT A GATE, AND NO CI JOB RUNS IT: a benchmark on a shared runner measures
# the runner's neighbours, and a gate on figures that noisy is one somebody
# turns off. Compare two trees on one idle machine instead — BENCH_COUNT=6 on
# each, then benchstat (golang.org/x/perf/cmd/benchstat).
#
# -p 1: one package's binary at a time. Two measuring at once measure each
# other, and internal/statelog, internal/objstore/natsobj/replicated and
# internal/gitlet/gitletcluster stand up three-member clusters, which is what
# internal/solo exists to keep alone.
# Compiled first at full -p by PREBUILD, for test-solo's reason.
# -run '^$': -bench alone runs every test as well.
# No -race: the detector multiplies costs unevenly, so a figure taken under it
# describes the detector.
# -v: a SKIPPED benchmark prints nothing without it. The real-bucket arms skip
# unless CREWLET_BENCH_S3_BUCKET names a bucket (internal/objstore/s3obj's
# package doc), and the arms whose fixture takes minutes and gigabytes —
# internal/gitlet/cache's cold syncs of 2 048 and of 10 000 pushes, its
# 10 000-pack repositories, its 5 GB index and its published layers, its
# gigabyte split into hundreds of packs, its installer catching up 10 000
# repositories and BenchmarkBigNode's 5 GB monorepo,
# internal/gitlet/host's gigabyte history, hundred thousand refs,
# 100 000-file tree and a box's million-file one, internal/gitlet/query's
# gigabyte history under a 100 000-file tree read by object id and its
# gigabyte history blamed and logged by path, and internal/jsapi's streams of a
# million and of three million subjects (about five minutes a count on four
# cores) — unless CREWLET_BENCH_LARGE=1; an arm that silently did not run
# reads as one that measured nothing worth showing. BenchmarkBigNode's 12 GB
# monorepo also needs CREWLET_BENCH_BIGNODE=1 and a machine of at least 64 GB:
# its fixture builds for hours, so it runs alone, under the day's timeout
# CREWLET_BENCH_LARGE=1 gives a run (BENCH_TIMEOUT below). Not through
# skipgate, for the same reason: an allowance there would make that skip
# silent again. Gitlet's pools and every client run the node pin, which
# GIT_ENV puts first on PATH as it does for every test target, so a figure is
# of the git the engine image builds and never of whichever one the machine
# had: a package doc quoting it names that version.
# BENCH_TIME 3s: the 128 MiB cases take most of a second an operation, so at
# go's default of one second they are one or two operations whose first-touch
# page faults are the figure; at three they are several.
# BENCH_TIMEOUT is a hang detector, as TEST_TIMEOUT is. The longest package
# is internal/gitlet/cache, whose fixtures are real git: at BENCH_COUNT=6 on
# four vCPUs its arms took an hour and three quarters, half an hour of it
# BenchmarkBoot's thousand repositories, and BenchmarkMidx's memory arms add
# about five minutes a count (the gigabyte's clone walking its history a
# minute and a half of it); with CREWLET_BENCH_LARGE=1 about six and a half
# hours, two of them the gigabyte split into packs, whose clones with no index
# take minutes each, and an hour BenchmarkColdSync's cold syncs of the pack
# bound's 2 048 pushes and of an uncompacted 10 000, from memory and from the
# S3 fake at 30, 100 and 200 ms (seven and a half minutes of syncs a count,
# and a quarter of an hour of fixtures once). The next is
# internal/gitlet/host: fifty minutes at six counts, and with
# CREWLET_BENCH_LARGE=1 about two and a half hours — half an hour of it
# BenchmarkPushSmall's gigabyte history and an hour BenchmarkCloneCold's
# 2 000-push tree; its coding boxes' (BenchmarkBoxClone, BenchmarkBoxWorktree,
# BenchmarkBoxDissociate) took twelve minutes more at one count of ten
# operations on two E-cores, BenchmarkBoxWorktree's eleven sessions of an
# agent's commands about twelve more at one, and their gigabyte arms twenty at one, the
# million-file tree's unmeasured (BENCH_TIME=10x, or 1x, each figure says
# which); its engine writes' BenchmarkEngineWrite took nine and a half
# minutes at BENCH_TIME=10x on two cores once it compacted its repositories
# between rounds (one run of each store), and BenchmarkEngineCommit, the
# 100 000-file tree and directory included, adds its own; at the default
# three seconds both take several rounds an arm more. A fixture is built once a
# run whatever BENCH_COUNT says,
# since go test repeats only a leaf benchmark a count: the gigabyte's is ten
# minutes and its arms four a count, the tree's eleven and its clones eight.
# internal/gitlet/cache's published layers' arms came after those runs, and add
# — an ESTIMATE from each arm's one bounded count on two cores, never a run of
# six — about an hour and a half at six counts (12 minutes a count, a quarter
# of an hour of fixtures once), and with CREWLET_BENCH_LARGE=1 about five and
# a half more: their 5 GB arms (some 25 minutes a count, a whole-history walk
# growing sevenfold from a gigabyte to 5 GB as git 2.43's did),
# BenchmarkBigNode's 5 GB monorepo and the installer's 10 000-repository
# catch-up (a quarter of an hour a count, most of it the 20 000 syncs that
# set each count up) — about thirteen hours for the package at six counts.
# The timeout is each package's, as -p 1 runs them in turn. Eight hours holds
# six counts of everything a default run measures with room for a slower
# machine, and a day six counts of the large arms too; a real bucket's arm is
# bounded by its link.
BENCH_PKGS    ?= ./internal/objstore ./internal/objstore/memobj \
                 ./internal/objstore/natsobj ./internal/objstore/natsobj/replicated \
                 ./internal/objstore/s3obj ./internal/statelog ./internal/store \
                 ./internal/jsapi ./internal/coord/kv ./internal/gitlet/gitproc \
                 ./internal/gitlet/cache ./internal/gitlet/compact ./internal/gitlet \
                 ./internal/gitlet/gitletcluster ./internal/gitlet/host ./internal/gitlet/query \
                 ./internal/usage ./internal/api/paced ./cmd/crewlet
BENCH_PATTERN ?= .
BENCH_TIME    ?= 3s
BENCH_COUNT   ?= 1
BENCH_TIMEOUT ?= $(if $(filter 1,$(CREWLET_BENCH_LARGE)),24h,8h)

bench: git ## measure the object store, the state log's write path, a stream leader's subject listing, the fleet's token counter, git, its cache, a home's compaction of a repository's packs, Gitlet's pushes, clones and engine writes, a coding box's git and its run's record, a seat's reads by object id, a node's day of usage and who read a repository, a client's pace and the push hook's start (not a gate)
	$(call PREBUILD,,$(BENCH_PKGS))
	$(REQUIRED) $(GIT_ENV) $(GO) test -run '^$$' -bench '$(BENCH_PATTERN)' -benchmem \
	  -benchtime $(BENCH_TIME) -count $(BENCH_COUNT) -timeout $(BENCH_TIMEOUT) \
	  -p 1 -v $(BENCH_PKGS)

##@ Generated files and the release rehearsal

# schema/*.schema.json are generated and never hand-edited —
# cmd/crewlet/schema_test.go regenerates them and compares, so a config field
# added without running this is a failing test rather than a stale file.
schema: ## regenerate schema/ from the config models and the issue report and insights catalogues
	$(GO) run ./cmd/crewlet schema bootstrap -o schema/bootstrap.schema.json
	$(GO) run ./cmd/crewlet schema company -o schema/company.schema.json
	$(GO) run ./cmd/crewlet schema issue-report-catalogue -o schema/issue-report-catalogue.json
	$(GO) run ./cmd/crewlet schema insights-catalogue -o schema/insights-catalogue.json

# internal/config/testdata/derived/*.derived.json are generated and never
# hand-edited, and they are the only place several org-model conclusions are
# pinned at all — a seat's derived handle, its primary manager, a unit's
# effective lead. internal/config regenerates them and compares, so a change
# in internal/org that moves a manager is a failing test rather than a chart
# that quietly redraws.
#
# A TARGET rather than the bare environment variable, because the variable is
# how the goldens get rewritten and there was nothing to discover it from: the
# name appeared once in the tree, in the test that reads it. `-count=1`
# because a cached PASS never runs the body, so without it a regeneration can
# report success and write nothing.
#
# Read the diff before committing it. Accepting one blind is the whole failure
# mode of a golden, and this target makes the rewrite one word long.
derived: ## regenerate internal/config/testdata/derived/*.derived.json from the config models
	CREWLET_REGENERATE_DERIVED=1 $(GO) test ./internal/config -count=1 \
	  -run TestTheDerivedHierarchyMatchesItsGoldenFiles

# internal/api/testdata/gate_answer.json is the eviction and readmission
# routes' answer — every 200 shape and every refusal — rendered by the route's
# own renderer and never hand-edited. internal/api regenerates it and compares,
# and the dashboard's gate dialog suite loads the SAME file as its fixture, so a
# change to the rendering is a failing Go test until this runs and a failing
# Vitest suite until the dialog follows it. The dialog once read a top-level
# outcome for as long as the route had stopped writing one, on fixtures it had
# typed itself. Read the diff before committing it, as with `derived`.
gate-answer: ## regenerate internal/api/testdata/gate_answer.json from the gate routes' renderer
	CREWLET_REGENERATE_GATE_ANSWER=1 $(GO) test ./internal/api -count=1 \
	  -run TestTheGateAnswerMatchesItsGoldenFile

# Rewrites internal/agent/builtin/testdata/ssh_operate_held.json, the words an
# ssh_operate call puts to a person, from the tool itself; the dashboard's Inbox
# suites render the same file. Read the diff before committing it.
ssh-held-words: ## regenerate internal/agent/builtin/testdata/ssh_operate_held.json from ssh_operate's words
	CREWLET_REGENERATE_SSH_HELD_WORDS=1 $(GO) test ./internal/agent/builtin -count=1 \
	  -run TestTheHeldOperateWordsMatchTheirGoldenFile

# The Dashboard Assistant's golden streams and answers (every testdata file
# under internal/assistant and internal/api/assistantapi) are written by the
# engine's own encoder through internal/assistant/assistanttest.Golden and
# never hand-edited; the dashboard's suites replay the SAME files through
# their own decoder, so a change on either side fails until the other follows
# it. Every test that compares one has "Fixture" in its name, which is what
# this target runs. The one file written the other way, page actions'
# arguments as the dashboard's builders declare them
# (internal/assistant/wire/testdata/action_args.json), is written by the
# dashboard's own suite and read by the engine's decoder. Read the diff before
# committing it.
assistant-fixtures: require-node ## regenerate the Dashboard Assistant's golden streams and page action arguments
	CREWLET_REGENERATE_ASSISTANT_FIXTURES=1 $(GO) test ./internal/assistant/... \
	  ./internal/api/assistantapi/... -count=1 -run Fixture
	cd dashboard && CREWLET_REGENERATE_ASSISTANT_FIXTURES=1 npx vitest run \
	  src/app/assistant/actionArgs.test.ts

# internal/api/testdata/objects_answer.json is the object store's rendering —
# the `objects` block GET /fleet answers (the collector's last collection and
# audit) in each of its states — written by the renderer /fleet answers
# through, for `gate-answer`'s reason: the file-storage card's suite on the
# dashboard's Settings › Nodes screen loads the SAME file as its fixture, and
# docs/reference/api-endpoints.md's GET /fleet example is held to it, so a
# change to the rendering fails on every side until each follows it. Read the
# diff before committing it.
objects-answer: ## regenerate internal/api/testdata/objects_answer.json from the object store's renderers
	CREWLET_REGENERATE_OBJECTS_ANSWER=1 $(GO) test ./internal/api -count=1 \
	  -run TestTheObjectsAnswerMatchesItsGoldenFile

broker-answer: ## regenerate internal/api/testdata/fleet_broker_answer.json from the engine's broker view
	CREWLET_REGENERATE_BROKER_ANSWER=1 $(GO) test ./internal/api -count=1 \
	  -run TestTheBrokerAnswerFixtureIsTheEnginesOwn

# internal/api/testdata/retention_alarms.json is the retention report's alarms
# in each state the backup alarm takes — no backup on a young fleet, none on a
# fleet whose trims it holds, one beside a trim another term holds, one log's
# copy gone stale — evaluated by the report /query/retention answers with, over
# every log this build registers. The retention, backups and engine-panel
# suites load the SAME file, for `gate-answer`'s reason: the backup alarm went
# per log while those suites went on drawing the node-wide one they had typed.
# Read the diff before committing it.
retention-alarms: ## regenerate internal/api/testdata/retention_alarms.json from the retention report
	CREWLET_REGENERATE_RETENTION_ALARMS=1 $(GO) test ./internal/api -count=1 \
	  -run TestTheRetentionAlarmsMatchTheirGoldenFile

# internal/api/browserapi/testdata/stream.json is a seat's browser's frames
# stream, one record of each kind and each end that carries a refusal, written
# by the stream's own record writer and never hand-edited. The dashboard's
# stream reader suite reads the SAME file and writes it back with its own
# encoder, so a head the codec changes is a failing Go test until this runs
# and a failing Vitest suite until the reader follows it. Read the diff before
# committing it, as with `derived`.
browser-stream: ## regenerate internal/api/browserapi/testdata/stream.json from the frames stream's record writer
	CREWLET_REGENERATE_BROWSER_STREAM=1 $(GO) test ./internal/api/browserapi -count=1 \
	  -run TestTheStreamFixtureIsTheCodecsOwn

# internal/events/types/testdata/browser_holds.json is a person's holds of a
# seat's browser as agent_turn_browser_held records them, one of each way a
# hold ends, written from the event's own type and never hand-edited. The
# turn trace's suites draw the SAME records, so a field the type changes is a
# failing Go test until this runs and a failing Vitest suite until the trace
# follows it. Read the diff before committing it, as with `derived`.
browser-holds: ## regenerate internal/events/types/testdata/browser_holds.json from the hold record's own type
	CREWLET_REGENERATE_BROWSER_HOLDS=1 $(GO) test ./internal/events/types -count=1 \
	  -run TestTheBrowserHoldsFixtureIsTheRecordsOwnJSON

# THE ENGINE IMAGE, built as CI builds every one: goreleaser builds the
# binaries into dist/ (.goreleaser.yaml, stamped `main-` and the commit), and
# docker builds the Dockerfile with the repository as its context. Both need
# goreleaser and docker on PATH (https://goreleaser.com/install/).
#
# `snapshot` rehearses a release: every target's archives and checksums, then
# one image per platform into the local Docker, as release-check.yml does but
# its scan. `--skip=sign` because signing is NOT part of the publish phase
# `--snapshot` skips: without it a workstation is asked to mint a real Sigstore
# certificate over a throwaway build. The linux/arm64 image on an amd64 host
# needs binfmt registered (RELEASING.md).
#
# `image` builds this machine's architecture alone, as crewlet:dev, labelled
# with its commit as CI labels every image: the image crewlet-operator's
# suites run as CREWLET_IMG, and read the commit from.
IMAGE_PLATFORMS := linux/amd64 linux/arm64

snapshot: $(UI_BUILT) ## rehearse a release locally: archives and both images (needs goreleaser, docker)
	goreleaser check
	goreleaser release --snapshot --clean --skip=sign
	@for platform in $(IMAGE_PLATFORMS); do \
	  echo "==> image $$platform: crewlet:snapshot-$${platform#*/}"; \
	  docker buildx build --platform $$platform --load -t crewlet:snapshot-$${platform#*/} . || exit 1; \
	done

image: $(UI_BUILT) ## build the engine image for this machine as crewlet:dev (needs goreleaser, docker)
	GOOS=linux goreleaser build --snapshot --clean --single-target
	docker buildx build --load --label org.opencontainers.image.revision=$$(git rev-parse HEAD) -t crewlet:dev .
