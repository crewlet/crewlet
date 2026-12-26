package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// THE CHECKOUT CORE hands a run the instructions and skills of each repository
// checked out directly in its workspace, which a harness does not load as a
// session started in the checkout would. It names no
// harness: a [checkoutSpec] says what one reads from a checkout's root and
// where the run's copies go, checkout-launch runs it once before the harness
// starts, and a harness's nested adapter (codex-nested, pi-nested) runs it
// after each of the main loop's tool calls and writes what it claimed in its
// harness's shape.
// The package doc's "Checkouts in the workspace" has the contract.

// checkoutSpec is what a harness reads from a checkout's root and where a run
// puts its copies: Instructions, the slots ([instructionSlot]), every slot's
// text in order, within Limit, the harness's own bound in bytes (nil for none);
// SkillDirs, the skill directories ([skillDirSlot]), an earlier one's skill
// winning a name; Skills, the run's skills directory ("" copies none), and
// Copied, the file listing each skill copied there; Reserved, the tags no
// repository takes; ImportInstructions, each file named as an import in place of
// its text ([importedInstructions]), Limit not applying, by from and outside;
// SkillSep, what joins a copy's tag and skill ([skillName]); FiringLimit, a nested
// firing's bound in bytes on all its checkouts' instructions, nil for none
// ([fitFiring]); Gated, the harness's own answer for each checkout ([checkoutGate]).
type checkoutSpec struct {
	Instructions       []instructionSlot `json:"instructions"`
	Limit              *int              `json:"limit,omitempty"`
	FiringLimit        *int              `json:"firingLimit,omitempty"`
	SkillDirs          []skillDirSlot    `json:"skillDirs,omitempty"`
	Skills             string            `json:"skills,omitempty"`
	Copied             string            `json:"copied,omitempty"`
	Reserved           []string          `json:"reserved,omitempty"`
	ImportInstructions bool              `json:"importInstructions,omitempty"`
	// from is the directory the harness starts in, "" for the workspace, and outside
	// whether an import from outside it loads there ([outsideImports]). Neither is on the
	// wire.
	from     string
	outside  bool
	SkillSep skillSep `json:"skillSep,omitempty"`
	Gated    bool     `json:"gated,omitempty"`
	// Staging is the name of the directory beside Skills its copies are built
	// in where no rename leads there from the state ([copyStaging]), "" for none.
	Staging string `json:"staging,omitempty"`
	// Share is how the run shares Skills with other runs ([copyShare]), nil
	// where Skills is its own, its copies then listed in Copied. copies is the
	// firing's hold of it, lockWait how long it may wait for one; neither is on
	// the wire.
	Share    *copyShare `json:"share,omitempty"`
	copies   *heldCopies
	lockWait time.Duration
	// ListedAs and HomeSkills are the harness whose rule names a listed skill
	// ([listingRules]) and the home's skill directories whose names a copy may
	// not take ([homeHolds]).
	ListedAs   string         `json:"listedAs,omitempty"`
	HomeSkills []skillDirSlot `json:"homeSkills,omitempty"`
	// held is the names the home takes, read once a firing ([homeNames]);
	// gate the firing's [checkoutGate] where Gated, room what its answer has
	// left ([claimRoom]), and unnamed a copy keeping no frontmatter name
	// ([handedForm]). None is on the wire.
	held    *homeNames
	gate    *checkoutGate
	room    claimRoom
	unnamed bool
	// native is the checkout the harness starts in, "" for none, and
	// nativeSkills the skill directories of it that are copied all the same
	// ([checkoutStart.native]). Neither is on the wire.
	native       string
	nativeSkills []skillDirSlot
	nativeText   bool
}

// skillSep is what joins a copy's tag and skill: `:` (the zero value), or `-`
// for a harness whose runner names its own skills so (Qwen Code), so a home
// skill's name is compared as the harness lists it.
type skillSep string

// Valid reports whether s is a separator the helper names copies with.
func (s skillSep) Valid() bool { return s == "" || s == ":" || s == "-" }

// String is s as it joins a name.
func (s skillSep) String() string {
	if s == "" {
		return ":"
	}
	return string(s)
}

// launchConfig is what -config names for checkout-launch: the run's checkout
// state directory (the checkouts handed, the lock), the instruction file it
// replaces with the launch's sections, the checkouts handed first, in order
// (the repositories the run pushes to), the spec, NestedSkillsOnly for a
// nested adapter that hands skills alone (its spec then names no instruction
// file); Budget, the bound the sections share with what loads beside them (nil
// for none); Skipped, lines for the run's skip log ([skippedLog]); RepoConfig,
// for a harness that loads a checkout's own config only as a root it adds;
// Linked, for an importing spec, the directory where each linked checkout's
// text stands in one of its own ([handDirectories]).
// Workdir is the box's workspace, which every clone goes into: named, since a
// harness may start elsewhere and its script with it ([workdir]).
type launchConfig struct {
	Workdir          string            `json:"workdir"`
	State            string            `json:"state"`
	Agents           string            `json:"agents"`
	First            []string          `json:"first"`
	NestedSkillsOnly bool              `json:"nestedSkillsOnly,omitempty"`
	Budget           *launchBudget     `json:"budget,omitempty"`
	Skipped          []string          `json:"skipped,omitempty"`
	RepoConfig       *launchRepoConfig `json:"repoConfig,omitempty"`
	Linked           string            `json:"linked,omitempty"`
	checkoutSpec
}

// nestedConfig is what -config names for a nested adapter, written by
// checkout-launch: the state directory, the launch's Workdir, links followed,
// and the launch's spec; firing, not on the wire, is the
// firing's own bound where its adapter takes -room, in place of FiringLimit.
type nestedConfig struct {
	State   string `json:"state"`
	Workdir string `json:"workdir"`
	// Reads, for a start inside a checkout, is what a read in another one brings of its
	// instructions (claudereads.go).
	Reads []instructionSlot `json:"reads,omitempty"`
	checkoutSpec
	firing *firingBound
}

// maxSkillDescription is the most characters of a skill's description a
// listing carries: the Agent Skills specification's bound on the field.
const maxSkillDescription = 1024

// handedCheckout is a checkout claimed: its name in the workspace,
// its root, its instructions ("" for none), the files they were read from
// (parts, as the core read them; files, as a gate names them), whether they
// stand apart from the other checkouts' ([importedInstructions]), and the
// skills copied for it.
type handedCheckout struct {
	name, root, text string
	apart            bool
	parts            []instructionPart
	files            []string
	skills           []handedSkill
}

// instructionPart is one file of a checkout's instructions: its path and the
// text handed of it, for an adapter whose harness wraps each file by its path;
// unread for one a claim left out by its size alone ([fitClaim]).
type instructionPart struct {
	path, text string
	unread     bool
}

// handedSkill is a checkout's skill as the run lists it: its name, its
// description and the path of its copied SKILL.md.
type handedSkill struct {
	name, description, path string
	lines                   []string // its list's, where runs share the directory ([copyList])
}

// runCheckoutLaunch hands the checkouts in the run's workspace their
// instructions and skills as the run starts, and writes the state a nested
// adapter reads. Exit 0 once written, 1 where it could not write them or the
// home refused the start ([homeRefusal]).
func runCheckoutLaunch(ctx context.Context, f flags, stdin io.Reader, _, stderr io.Writer,
	getenv func(string) string) int {
	err := checkoutLaunch(ctx, f.config, stdin, stderr, getenv)
	var refused *homeRefusal
	switch {
	case errors.As(err, &refused):
		fmt.Fprintf(stderr, "notehelper: %v\n", err)
		return exitError
	case err != nil:
		fmt.Fprintf(stderr, "notehelper: handing the run's repositories their instructions: %v\n", err)
		return exitError
	}
	return exitDone
}

// workdir is dir, a launch's or its nested adapter's Workdir, its links
// followed, as a checkout's root is named. NEVER THE ADAPTER'S OWN DIRECTORY in
// its place: a script that stands elsewhere would find no checkout and say
// nothing.
func workdir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("the config names no workdir")
	}
	return filepath.EvalSymlinks(dir)
}

// checkoutLaunch is checkout-launch, a gated spec's gate read from stdin, and
// the base Gitlet's clones come from read from getenv ([gitURLVar]).
func checkoutLaunch(ctx context.Context, config string, stdin io.Reader, stderr io.Writer,
	getenv func(string) string) error {
	raw, err := readBounded(config, maxConfig)
	if err != nil {
		return err
	}
	var c launchConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("the launch config: %w", err)
	}
	if c.State == "" || c.Agents == "" || (c.Limit != nil && *c.Limit < 0) ||
		(c.FiringLimit != nil && *c.FiringLimit < 0) {
		return errors.New("the launch config names no state, no instruction file, or a negative limit or firingLimit")
	}
	if c.ImportInstructions && c.Linked == "" {
		return errors.New("the launch config imports the instructions and names no directory for a linked checkout's")
	}
	if !c.SkillSep.Valid() {
		return fmt.Errorf("the launch config's skillSep %q is neither %q nor %q", c.SkillSep, ":", "-")
	}
	if c.Budget != nil && !c.Budget.known() {
		return fmt.Errorf("the launch config's budget, form %q of %d bytes, is none the helper knows", c.Budget.Form,
			c.Budget.Bytes)
	}
	if c.Budget != nil && c.Budget.Form == budgetHermes && !c.Gated {
		// ITS ROOM CHARGES WHAT THE GATE ANSWERS: an ungated spec would claim
		// a checkout with no text and no name.
		return fmt.Errorf("the launch config's budget of form %q needs \"gated\": its room charges the "+
			"instructions Hermes's gate answers for each checkout", budgetHermes)
	}
	if c.RepoConfig != nil {
		if err = c.RepoConfig.check(); err != nil {
			return err
		}
		if err = c.RepoConfig.checkHome(); err != nil {
			return err
		}
	}
	if _, ok := listingRules[c.ListedAs]; c.ListedAs != "" && !ok {
		return fmt.Errorf("the launch config's listedAs %q is none of %q, %q, %q and %q", c.ListedAs, listedGrok,
			listedKimi, listedOpenCode, listedMuse)
	}
	if c.Gated {
		if c.gate, err = readGate(stdin); err != nil {
			return err
		}
	}
	work, err := workdir(c.Workdir)
	if err != nil {
		return err
	}
	var room *hermesRoom
	if c.Budget != nil && c.Budget.Form == budgetHermes {
		if room, err = hermesLaunchRoom(*c.Budget); err != nil {
			return err
		}
		c.room = room
	}
	if err = os.MkdirAll(c.State, 0o700); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(c.State, "handed"), nil, 0o600); err != nil {
		return err
	}
	keepSkipped(c.State, c.Skipped, stderr)
	c.outside = c.ImportInstructions && outsideImports(work, getenv)
	launchSpec, roots := c.checkoutSpec, []string(nil)
	var start *checkoutStart
	var form handedForm
	if c.RepoConfig != nil {
		form = handedForms[c.RepoConfig.Harness]
	}
	starts, asRules, listed := form.starts, c.RepoConfig != nil && !form.starts && !form.inside, ""
	switch {
	case form.inside:
		if start, listed, err = c.RepoConfig.startInside(c.State, work, c.First, getenv, stderr); err != nil {
			return err
		}
		if start != nil {
			if launchSpec.from, err = filepath.EvalSymlinks(filepath.Join(work, start.name)); err != nil {
				return err
			}
			launchSpec.outside = outsideImports(launchSpec.from, getenv)
		}
		launchSpec = start.native(c.RepoConfig.Harness, launchSpec)
	case starts:
		if start, err = c.RepoConfig.startIn(ctx, c.State, work, c.First, getenv(gitURLVar), stderr); err != nil {
			return err
		}
		launchSpec = start.native(c.RepoConfig.Harness, launchSpec)
	case c.RepoConfig != nil:
		if roots, err = c.RepoConfig.start(c.State, work, c.First, getenv(gitURLVar), stderr); err != nil {
			return err
		}
		launchSpec = c.RepoConfig.handedSpec(launchSpec, c.State)
	}
	handed, err := handCheckouts(ctx, c.State, work, c.First, launchSpec,
		unboundNames(&firingBound{left: math.MaxInt, count: byteCount, unitBytes: 1}), &skips{stderr: stderr})
	if err != nil {
		return err
	}
	if asRules {
		// HANDED AS RULE FILES, never as one section file: the harness keeps
		// only part of a rule past its bound, so each file is one rule.
		if err = c.RepoConfig.handRules(c.State, roots, handed, c.Reserved, &skips{stderr: stderr}); err != nil {
			return err
		}
	}
	var sections []string
	var apart []handedCheckout
	switch {
	case room != nil:
		if answer := hermesAnswer(handed, nil, room); answer != "" {
			sections = append(sections, answer)
		}
	case c.Budget != nil:
		sections = museSections(*c.Budget, work, c.Instructions, handed, &skips{stderr: stderr})
	}
	kept := make([]launched, 0, len(handed))
	for _, h := range handed {
		l := launched{Name: h.name, Root: h.root, Text: h.text}
		if start != nil && start.name == h.name {
			l.Start, l.Trusted, l.Own = true, start.trusted, start.own
		}
		kept = append(kept, l)
		switch {
		case c.Budget != nil || asRules || starts || h.text == "":
		case h.apart:
			apart = append(apart, h)
		default:
			sections = append(sections, checkoutSection(h))
		}
	}
	if err = writeLaunched(c.State, kept); err != nil {
		return err
	}
	if err = os.Remove(c.Agents); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(sections) > 0 {
		if err = os.WriteFile(c.Agents, []byte(strings.Join(sections, "\n\n")), 0o600); err != nil {
			return err
		}
	}
	if c.ImportInstructions {
		if err = c.handDirectories(len(sections) > 0, apart, listed); err != nil {
			return err
		}
	}
	spec := c.checkoutSpec
	if c.NestedSkillsOnly {
		spec.Instructions, spec.Limit = nil, nil
	}
	var reads []instructionSlot
	if form.inside && start != nil {
		reads = c.Instructions
	}
	nested, err := json.Marshal(nestedConfig{State: c.State, Workdir: work, Reads: reads, checkoutSpec: spec})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.State, "nested.json"), append(nested, '\n'), 0o600)
}

// addDirsFile is the file under a run's checkout state where checkout-launch lists, a path
// a line, the directories the harness is handed for their instruction file ([handDirectories]).
const addDirsFile = "add-dirs"

// handDirectories writes each of apart's text into a directory of its own under c.Linked,
// named after the checkout, and lists what the harness is handed: the sections' directory
// where there are any, then those. APART, because Claude Code reads a file as one markdown
// document: a fence or a comment one text leaves open would take the import lines behind it
// (measured on 2.1.310 and 2.1.358). So is listed, the checkouts whose config did not
// load ("" for none), which quotes what repositories wrote.
func (c launchConfig) handDirectories(sections bool, apart []handedCheckout, listed string) error {
	var dirs []string
	if sections {
		dirs = append(dirs, filepath.Dir(c.Agents))
	}
	hand := func(name, text string) error {
		dir := filepath.Join(c.Linked, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		dirs = append(dirs, dir)
		return os.WriteFile(filepath.Join(dir, filepath.Base(c.Agents)), []byte(text), 0o600)
	}
	for _, h := range apart {
		if err := hand(h.name, checkoutSection(h)); err != nil {
			return err
		}
	}
	if listed != "" {
		// A DOT FIRST, which no checkout's name has ([checkoutNames]).
		if err := hand(".crewlet-repo-config", listed); err != nil {
			return err
		}
	}
	return writeNames(filepath.Join(c.State, addDirsFile), dirs)
}

// checkoutHeader is the line a checkout's section opens with, naming it.
func checkoutHeader(name, root string) string { return "for `" + name + "` with root " + root }

// checkoutSection is h's instructions as the launch hands them: under its
// header, its files' texts in order.
func checkoutSection(h handedCheckout) string {
	return checkoutHeader(h.name, h.root) + "\n\n" + h.text
}

// launchedFile is the file under a run's checkout state where checkout-launch
// keeps every checkout it handed, in its order, with its instructions, for a
// runner that composes the launch again without some of them (copilot-launch).
const launchedFile = "launched.json"

// launched is one checkout checkout-launch handed: its name, root and
// instructions ("" for none), and whether it is the one the harness starts in
// ([checkoutStart]) and trusts, by which entries of the engine's.
type launched struct {
	Name    string   `json:"name"`
	Root    string   `json:"root"`
	Text    string   `json:"text"`
	Start   bool     `json:"start,omitempty"`
	Trusted bool     `json:"trusted,omitempty"`
	Own     []string `json:"own,omitempty"`
}

// writeLaunched writes kept to state's [launchedFile].
func writeLaunched(state string, kept []launched) error {
	raw, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(state, launchedFile), append(raw, '\n'), 0o600)
}

// readLaunched is state's [launchedFile].
func readLaunched(state string) ([]launched, error) {
	raw, err := readBounded(filepath.Join(state, launchedFile), maxLaunched)
	if err != nil {
		return nil, err
	}
	var kept []launched
	if err = json.Unmarshal(raw, &kept); err != nil {
		return nil, fmt.Errorf("%s: %w", launchedFile, err)
	}
	return kept, nil
}

// maxLaunched bounds [launchedFile] as read back: the instructions of every
// checkout under a harness with no limit, which Copilot refuses to start with
// far below this (its static budget, some 110,000 tokens at most).
const maxLaunched = 64 << 20

// skippedLog is the file under a run's checkout state a nested firing keeps
// what it left out in ([skips]), for the runner's script to print once the
// harness has stopped (internal/sandbox/executor's checkoutHome.saySkipped):
// no harness the runners drive puts a hook's stderr in the run's output
// (measured: Codex 0.171.0, and 0.172.0, keep it nowhere; Claude Code 2.1.330
// only in its session record; Grok Build, Muse Code, Copilot CLI and Pi drop
// it).
const skippedLog = "skipped"

// maxSkippedLog bounds [skippedLog]: printed at the error stream's end, of
// which the engine shows a failure up to sandbox.MaxFailureBytes (256 KiB less
// a reserve), it never pushes the harness's own last words out of what is
// shown. 64 KiB holds some 250 lines; the first that would pass it is
// replaced by [skippedCut], written once, and the rest dropped.
const maxSkippedLog = 64 << 10

// skippedCut is the line that ends a [skippedLog] cut at [maxSkippedLog].
const skippedCut = "notehelper: more was left out than the run keeps; the rest is not listed\n"

// skips is what a firing left out, a line each naming the checkout, the
// skill or tree, and why: held for the firing's answer ([skippedListing]),
// and, where keep names a file, appended to it under state's lock
// ([handCheckouts]) for the run's end, else said on stderr as it is found.
// One place each: a runner that prints the log and passes a firing's stderr
// on (Pi's) says each line once, and the helper's own trouble stays on
// stderr. A checkout that waits for a later firing's room is said on stderr
// alone: it is handed then, never left out.
type skips struct {
	stderr io.Writer
	keep   string
	lines  []string
	files  int // how many of lines, from the first, [skips.sayFiles] said
}

// say says one line of what the firing left out.
func (s *skips) say(format string, args ...any) {
	s.put(len(s.lines), fmt.Sprintf(format, args...))
}

// sayFiles says lines about a checkout's instruction files, ahead of every
// line about a skill: they name what a claimed checkout was not handed, and a
// cut listing keeps its first lines.
func (s *skips) sayFiles(lines []string) {
	for _, line := range lines {
		s.put(s.files, line)
		s.files++
	}
}

func (s *skips) put(at int, line string) {
	s.lines = slices.Insert(s.lines, at, line)
	if s.keep == "" {
		fmt.Fprintf(s.stderr, "notehelper: %s\n", line)
	}
}

// sayAll says each of lines ([skips.say]).
func (s *skips) sayAll(lines []string) {
	for _, line := range lines {
		s.say("%s", line)
	}
}

// kept appends s's lines to s.keep, within [maxSkippedLog], its trouble on
// stderr: a firing's answer is the model's, never held up by its log.
func (s *skips) kept() {
	if s.keep == "" || len(s.lines) == 0 {
		return
	}
	err := appendSkipped(s.keep, s.lines)
	if err != nil {
		fmt.Fprintf(s.stderr, "notehelper: keeping what the firing left out for the run's end: %v\n", err)
	}
}

// appendSkipped appends lines to the log at path, made where there is none,
// the first that would pass [maxSkippedLog] replaced by [skippedCut] and the
// rest dropped; a log that ends in the cut takes nothing more.
func appendSkipped(path string, lines []string) error {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // the run's own state
	if err != nil {
		return err
	}
	var out strings.Builder
	info, err := file.Stat()
	if err == nil && !endsCut(file, info.Size()) {
		for _, line := range lines {
			line = "notehelper: " + line + "\n"
			if info.Size()+int64(out.Len()+len(line)+len(skippedCut)) > maxSkippedLog {
				out.WriteString(skippedCut)
				break
			}
			out.WriteString(line)
		}
		_, err = file.WriteString(out.String())
	}
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	return err
}

// endsCut reports whether the log file, of size bytes, ends in [skippedCut].
func endsCut(file *os.File, size int64) bool {
	if size < int64(len(skippedCut)) {
		return false
	}
	tail := make([]byte, len(skippedCut))
	_, err := file.ReadAt(tail, size-int64(len(tail)))
	return err == nil && string(tail) == skippedCut
}

// keepSkipped appends lines to the run's [skippedLog] under state's lock, as
// a firing keeps its own: what a nested adapter's answer left out past its
// harness's bound, or the runner's lines a launch carries (its `skipped`);
// its trouble on stderr.
func keepSkipped(state string, lines []string, stderr io.Writer) {
	if len(lines) == 0 {
		return
	}
	err := func() error {
		lock, err := os.OpenFile(filepath.Join(state, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		defer func() { _ = lock.Close() }()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			return err
		}
		return appendSkipped(filepath.Join(state, skippedLog), lines)
	}()
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: keeping what the answer left out for the run's end: %v\n", err)
	}
}

// endedMarker is the file under a run's checkout state its runner's restore
// writes once the harness has stopped (internal/sandbox/executor's
// checkoutHome.restore), under state's lock, which a firing holds for all
// its work ([handCheckouts]): one that began finishes first, and one after,
// orphaned by the harness's end, claims nothing, so nothing is copied after
// the restore removed the run's copies. A box without flock(1) writes it
// unlocked, and there a firing already past its check may still copy.
const endedMarker = "ended"

// handNested is a nested adapter's firing under c ([handCheckouts]), within
// its room, else its spec's FiringLimit in bytes: the checkouts handed and
// what it left out, kept in [skippedLog] too.
func handNested(ctx context.Context, c nestedConfig, stderr io.Writer) ([]handedCheckout, []string, error) {
	said := &skips{stderr: stderr, keep: filepath.Join(c.State, skippedLog)}
	firing := c.firing
	if firing == nil {
		firing = &firingBound{left: math.MaxInt, count: byteCount, unitBytes: 1, names: newListingBudget().namesWithin(),
			namesCap: true}
		if c.FiringLimit != nil {
			firing.left = *c.FiringLimit
		}
	}
	spec := c.checkoutSpec
	spec.lockWait = nestedLockWait
	handed, err := handCheckouts(ctx, c.State, c.Workdir, nil, spec, firing, said)
	return handed, said.lines, err
}

// firingBound is what is left of a firing's bound on its instructions, and
// how it counts text: in bytes ([byteCount]), or as the harness reading the
// answer counts its characters ([utf16Count]).
type firingBound struct {
	left  int
	count func(string) int
	// unitBytes is the most bytes one unit of count takes, so a file's size
	// over it is the least it counts (1 a byte, 3 a UTF-16 unit, 4 a code
	// point); readCap, where above 0, the most units a file is read to whatever
	// left allows, a file past it kept unread for its adapter to name, not
	// left out.
	unitBytes, readCap int
	// names is what is left, in nameCount (bytes where nil), for all the answer
	// must name: the lines naming the files left out, each with its "\n- ",
	// nameCost's block naming a claimed checkout's files ([fitClaim]), and the
	// skills copied ([firingBound.lists]); namesCap whether no later firing names
	// more, so the first is taken even past it; namesUsed whether one took any;
	// namesSaid whether a wait was said.
	names                          int
	nameCount                      func(string) int
	nameCost                       func(name, root string, parts []instructionPart) int
	namesCap, namesUsed, namesSaid bool
}

// unboundNames is a firing bound with no bound on its names: a launch's.
func unboundNames(b *firingBound) *firingBound {
	b.names, b.namesCap = math.MaxInt, true
	return b
}

// namesWithin is what an answer listed within b holds for what it must name
// ([firingBound.names]), beside the left-out listing's head and a cut's line.
func (b *listingBudget) namesWithin() int {
	return max(b.left-b.count(skippedListing([]string{""})), 0)
}

// nameUnits is s's length in b's names.
func (b *firingBound) nameUnits(s string) int {
	if b.nameCount == nil {
		return byteCount(s)
	}
	return b.nameCount(s)
}

// lists is whether the answer names h's skills whole beside all else it must name, or,
// too long for any answer, first and cut. hold takes their room. Skills it does not are
// owed, not copied unnamed: a later firing, with a room of its own, lists them.
func (b *firingBound) lists(h handedCheckout) (hold func(), fits bool) {
	cost := b.nameUnits(skillsListing(h) + "\n\n")
	if cost > b.names && (b.namesUsed || !b.namesCap) {
		return nil, false
	}
	return func() { b.names, b.namesUsed = b.names-cost, true }, true
}

// byteCount is s's length in bytes.
func byteCount(s string) int { return len(s) }

// utf16Count is s's length as a JavaScript string's, in UTF-16 code units: one
// a character, two past U+FFFF, and one an invalid byte, which decoding
// replaces with U+FFFD once a sequence at most. A unit is never more than
// three bytes, so a byte bound three times a unit bound holds the same text.
func utf16Count(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

// fitFiring is parts within what is left of a firing's bound on its
// instructions, each counted with its frame ([framedCost]): each part that
// fits whole, in order, and the rest left out whole, each said by its path
// for the model to read there, never cut, as a cut file reads as the whole.
func fitFiring(parts []instructionPart, firing *firingBound, said *skips) []instructionPart {
	var kept []instructionPart
	for _, p := range parts {
		if cost := framedCost(p, firing.count); p.unread && firing.readCap == 0 || cost > firing.left {
			said.say("the instruction file %s is left out: it passes what is left of the firing's bound on "+
				"instructions; read it at that path", p.path)
		} else {
			firing.left -= cost
			kept = append(kept, p)
		}
	}
	return kept
}

// framedCost is what part p takes of a firing's bound, in count: its text,
// its path three times and 64 more, more than any adapter wraps a file in
// (qwen-nested: the path twice and 47 bytes; a checkout's section header, its
// root and 22 bytes, once per checkout; pi-nested: the path and 54 bytes, and
// once per checkout a label of its name, its root and 21 bytes, a file's path
// its root's and 10 bytes more), so the bound holds the answer whole.
func framedCost(p instructionPart, count func(string) int) int {
	return count(p.text) + 3*count(p.path) + 64
}

// skippedListing is what a firing left out, as a nested adapter hands it to
// the model, "" for nothing: a line each, so a model told of a repository's
// skill knows when one it looks for was not copied, and why.
func skippedListing(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return "# Left out of the repositories in the workspace\n\n- " + strings.Join(lines, "\n- ")
}

// maxListing bounds what one firing lists for the model, the skills it copied
// and what it left out: beside one checkout's instructions within Codex's
// default project_doc_max_bytes (32 KiB), 64 KiB more keeps an answer near
// 24,000 tokens at some four bytes a token, inside the 32,768-token
// additionalContextLimit a Codex run sets, so Codex hands it whole rather
// than spill it to a file. Past it the rest is cut, [listingCut] saying so.
const maxListing = 64 << 10

// listingCut ends a firing's listings cut at [maxListing].
const listingCut = "(The rest of this listing passes its 64 KiB bound and is not shown.)"

// listingBudget is one answer's bound on its listings, what is left of it, both as
// count counts them, the line a cut ends with, and whether they were cut. Every
// harness's answer is listed by it, so none lists by another rule ([listingBudget.listings]).
type listingBudget struct {
	bound   int
	left    int
	count   func(string) int
	cutLine string
	cut     bool
}

func newListingBudget() *listingBudget { return newListingBudgetWithin(maxListing) }

// newListingBudgetWithin is a budget of bound bytes. A bound below [maxListing] is the
// room the answer had, which its cut line names.
func newListingBudgetWithin(bound int) *listingBudget {
	cutLine := listingCut
	if bound < maxListing {
		cutLine = fmt.Sprintf("(The rest of this listing passes the %d bytes this answer had room for and is not shown.)",
			bound)
	}
	return newListingBudgetOf(bound, byteCount, cutLine)
}

// newListingBudgetOf is a budget whose listings, with the blank line before each,
// never pass bound as count counts them: the cut line and the separator before the
// block it ends are reserved, since a cut keeps at most what is left (its last newline
// standing in for the cut line's own). One too small to say a cut cuts nothing: it
// lists what fits it whole, or nothing.
func newListingBudgetOf(bound int, count func(string) int, cutLine string) *listingBudget {
	b := &listingBudget{bound: bound, count: count, cutLine: cutLine}
	b.left = bound - b.cost(cutLine)
	b.cut = b.left < 0
	return b
}

// cost is what block takes of b: itself and the blank line before it, nothing for "".
func (b *listingBudget) cost(block string) int {
	if block == "" {
		return 0
	}
	return b.count(block) + b.count("\n\n")
}

// take is block within what is left of b, block apart from the one before by
// a blank line: whole where it fits, else cut after its last line that does,
// with b's cut line, once; "" for an empty block and for every block after a
// cut.
func (b *listingBudget) take(block string) string {
	if block == "" || b.cut {
		return ""
	}
	if n := b.cost(block); n <= b.left {
		b.left -= n
		return block
	}
	b.cut = true
	kept, left := 0, b.left
	for line := range strings.Lines(block) {
		if left -= b.count(line); left < 0 || !strings.HasSuffix(line, "\n") {
			break
		}
		kept += len(line)
	}
	return block[:kept] + b.cutLine
}

// takeHalf is [listingBudget.take] of block within half the bound, the rest of what
// is left kept for what follows, which a cut of block does not cut.
func (b *listingBudget) takeHalf(block string) string {
	half := *b
	half.left -= b.bound / 2
	half.cut = b.cut || half.left < 0
	kept := half.take(block)
	b.left -= b.cost(kept)
	return kept
}

// listingCost is what block takes of a bound on listings: its bytes and the blank
// line before it, nothing for "".
func listingCost(block string) int {
	if block == "" {
		return 0
	}
	return len(block) + len("\n\n")
}

// appendNonEmpty is blocks with each of more that is not "".
func appendNonEmpty(blocks []string, more ...string) []string {
	for _, b := range more {
		if b != "" {
			blocks = append(blocks, b)
		}
	}
	return blocks
}

// listings is each handed checkout's skills' listing ([skillsListing]) and
// what the firing left out ([skippedListing]) within b, in the order they
// are shown (each checkout's, then the left out). THE SKILLS ARE LISTED WHOLE
// where they fit the bound alone, the left-out lines cut beside them: a skill is
// copied, and never listed again, on the word that this answer names it, as an
// instruction file's line is, which comes first of the left out and has its room
// ([firingBound.lists]). A list too long for any answer is cut, the left-out lines
// held to half. Where all of it fits, none is cut for the cut line's own room.
func (b *listingBudget) listings(handed []handedCheckout, skipped []string) (skills []string, left string) {
	left = skippedListing(skipped)
	skills = make([]string, len(handed))
	own := 0
	for i, h := range handed {
		skills[i] = skillsListing(h)
		own += b.cost(skills[i])
	}
	if own+b.cost(left) <= b.bound {
		return skills, left
	}
	long := own > b.left
	if long {
		left = b.takeHalf(left)
	}
	for i, listing := range skills {
		skills[i] = b.take(listing)
	}
	if !long {
		left = b.take(left)
	}
	return skills, left
}

// readNested is a nested adapter's config, refused where it names no state or
// workdir.
func readNested(path string) (nestedConfig, error) {
	var c nestedConfig
	raw, err := readBounded(path, maxConfig)
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		return c, err
	}
	if c.State == "" || c.Workdir == "" {
		return c, errors.New("it names no state and workdir")
	}
	return c, nil
}

// owedFile is the file under a run's checkout state naming each checkout handed
// without its skills: another run held the lock of the directory they go to, or
// the answer had no room to list them ([claimRoom]).
const owedFile = "owed"

// handCheckouts claims, under state's lock, each checkout under work no launch
// or firing has handed yet ([checkoutNames]) whose clone has finished
// ([cloneFinished]) and whose skills fit what is left of this firing's bound
// ([copyRoom]), planned before ([planCheckoutSkills]); one that does not fit
// waits for a later firing's fresh room, which takes one whose skills alone pass
// it with those that fit; skills whose shared directory another run has locked are
// owed ([owedFile]) by the firing that has the lock ([lockWait]). The claims are
// recorded in state before anything is handed: each one's instructions within the
// harness's limit, as a session started in it reads them, all of theirs within
// firing ([fitFiring]), and its skills copied as `<tag>:<skill>` ([copyPlanned]).
// What it leaves out is said to said, and kept where said asks, under the lock.
func handCheckouts(ctx context.Context, state, work string, first []string, spec checkoutSpec, firing *firingBound,
	said *skips) ([]handedCheckout, error) {
	spec.held = &homeNames{}
	lock, err := os.OpenFile(filepath.Join(state, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	if _, err = os.Lstat(filepath.Join(state, endedMarker)); err == nil {
		return nil, nil
	}
	defer said.kept()
	seen, err := readHanded(filepath.Join(state, "handed"))
	if err != nil {
		return nil, err
	}
	limit := math.MaxInt
	if spec.Limit != nil {
		limit = *spec.Limit
	}
	names, err := checkoutNames(work, first)
	if err != nil {
		return nil, err
	}
	owed, err := readNames(filepath.Join(state, owedFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	tags, was := newCheckoutTags(spec.Reserved), map[string]string{} // each one's tag
	for _, name := range seen {
		was[name] = tags.peek(name)
		tags.take(name)
	}
	room, spent := newCopyRoom(), false
	staging, stagingErr, asked := newCopyStaging(state, spec), error(nil), false
	defer func() {
		if spec.copies != nil {
			said.sayAll(spec.copies.release())
		}
	}()
	// lockable takes the shared directory's lock, once a firing, and is whether a
	// checkout's skills are settled now: where it was not had for a reason a later
	// firing meets too, they are left out, said.
	lockable := func() bool {
		if spec.Share != nil && !asked {
			asked = true
			if spec.copies, stagingErr = holdCopies(ctx, state, spec, spec.lockWait); stagingErr == nil {
				if unread := spec.copies.takeBack(ctx, state, staging, said); unread != nil {
					said.say("the copies the run made before could not be looked over: %v", unread)
				}
			}
		}
		return !errors.Is(stagingErr, errLockAwaited)
	}
	var claimed, late, owing []string // handed now; its skills alone; without them
	plans := map[string][]plannedSkill{}
	parts := map[string][]instructionPart{}
	// THE ANSWER'S ROOM DECIDES LAST: a checkout that waits spends none of
	// it ([claimRoom]); a gated spec's files are the gate's, so only the
	// room charges them, and an ungated one's only the firing ([fitClaim]).
	// Skills it has no room to list are owed, not copied unnamed.
	answers := func(name string) bool {
		if spec.room == nil {
			return fitClaim(work, name, limit, spec, firing, parts, said)
		}
		h := handedCheckout{name: name, root: filepath.Join(work, name)}
		if spec.gate != nil {
			g := spec.gate.Checkouts[h.root]
			h.text, h.files = g.Text, g.Files
		}
		return spec.room.take(h, said)
	}
	lists := func(name string, planned []plannedSkill, leftOut []string) (hold func(), fits bool) {
		h := handedCheckout{name: name, root: filepath.Join(work, name)}
		if _, again := was[name]; !again && spec.gate != nil {
			leftOut = slices.Concat(leftOut, spec.gate.Checkouts[h.root].Said)
		}
		for _, p := range planned {
			h.skills = append(h.skills, p.listed(spec))
		}
		if spec.room == nil {
			return firing.lists(h)
		}
		return spec.room.lists(h, slices.Concat(said.lines, leftOut))
	}
	for _, name := range names {
		tag, again := was[name]
		if again && !slices.Contains(owed, name) || !cloneFinished(filepath.Join(work, name)) {
			continue
		}
		if !again {
			tag = tags.peek(name)
		}
		if spec.gate != nil && !spec.gate.holds(filepath.Join(work, name)) {
			continue // finished after the gate was read: the next firing's gate holds it
		}
		if spec.Skills == "" {
			if answers(name) {
				claimed = append(claimed, name)
			}
			continue
		}
		if room.spent() {
			if !spent {
				fmt.Fprintln(said.stderr, "notehelper: this firing's copy bound is spent; the checkouts with skills left wait for the next")
				spent = true
			}
			if dirs, over := checkoutSkillDirs(filepath.Join(work, name), spec.handedTo(name)); len(dirs) > 0 || len(over) > 0 ||
				again || !answers(name) {
				continue
			}
			tags.take(name)
			claimed = append(claimed, name)
			continue
		}
		// ITS PLAN'S LINES ARE SAID ONCE ITS SKILLS ARE SETTLED: one that waits, or
		// is owed them, is planned again at every firing until then, unsaid.
		planSaid := &skips{stderr: io.Discard}
		planned, past := planCheckoutSkills(filepath.Join(work, name), tag, spec.handedTo(name), planSaid)
		if (past || !room.fits(planned)) && room.used {
			continue
		}
		if !again {
			if !answers(name) {
				continue
			}
			tags.take(name)
			claimed = append(claimed, name)
		}
		if len(planned) > 0 {
			hold, fits := lists(name, planned, planSaid.lines)
			if !fits || !lockable() {
				if !again {
					owing = append(owing, name)
				}
				continue
			}
			hold()
		}
		said.sayAll(planSaid.lines)
		if past {
			said.say("the skills of %s past one firing's bound are left out", filepath.Join(work, name))
		}
		var taken []plannedSkill
		for _, p := range planned {
			if !room.take(p) {
				said.say("the skill %s is left out: its %d entries of %d bytes pass what is left of the firing's bound",
					p.src, len(p.items), p.bytes)
				continue
			}
			taken = append(taken, p)
		}
		if plans[name] = taken; again {
			late = append(late, name)
		}
	}
	if len(claimed)+len(late) == 0 {
		return nil, nil
	}
	// CLAIMED BEFORE ANYTHING IS HANDED: a firing that dies past this point has
	// handed some of a checkout, never one the next firing claims again and
	// finds its skills' names taken by its own copies.
	if len(claimed) > 0 {
		if err = appendLines(filepath.Join(state, "handed"), claimed); err != nil {
			return nil, err
		}
	}
	if len(owing)+len(late) > 0 {
		owed = append(slices.DeleteFunc(owed, func(name string) bool { return slices.Contains(late, name) }), owing...)
		if err = writeNames(filepath.Join(state, owedFile), owed); err != nil {
			return nil, err
		}
	}
	handed := make([]handedCheckout, 0, len(claimed)+len(late))
	var records []copyRecord
	for _, name := range slices.Concat(late, claimed) {
		root := filepath.Join(work, name)
		h := handedCheckout{name: name, root: root}
		_, again := was[name]
		switch {
		case again: // its instructions were handed as it was claimed
		case spec.gate != nil:
			g := spec.gate.Checkouts[root]
			h.text, h.files = g.Text, g.Files
			said.sayAll(g.Said)
		case spec.ImportInstructions:
			h.text, h.apart = importedInstructions(cmp.Or(spec.from, work), root, spec.handedTo(name).Instructions, spec.outside, said)
		default:
			h.text, h.parts = joinParts(parts[name]), parts[name]
		}
		for _, p := range plans[name] {
			skill, uncopied := handedSkill{}, stagingErr
			if uncopied == nil {
				uncopied = staging.with(func(dir string) (err error) {
					skill, err = copyPlanned(ctx, p, spec.handedTo(name), dir, said)
					return err
				})
			}
			if uncopied != nil {
				said.say("the skill %s is left out: %v", p.src, uncopied)
				continue
			}
			h.skills = append(h.skills, skill)
			if spec.copies != nil {
				records = append(records, copyRecord{Name: p.name, Src: p.src, Command: p.command, Root: root,
					Bare: spec.ListedAs == listedGrok, Lines: skill.lines})
			}
		}
		handed = append(handed, h)
	}
	if len(records) > 0 {
		if err = keepCopies(state, spec, records); err != nil {
			said.say("the run's copies could not be recorded, so it takes none back if it stands still past its lease: %v", err)
		}
	}
	return handed, nil
}

// fitClaim is whether the checkout name under work may be claimed now for
// its instructions: its files read within limit and what is left of firing,
// one whose size alone passes that never read ([instructionPartsWithin]),
// fitted ([fitFiring]) into parts, the lines naming those left out said
// first ([skips.sayFiles]); those lines and firing's nameCost within its
// names. One past what is left waits for a later firing, said once, unless
// it would be the first to name any where no firing names more: a checkout
// is claimed for good, and a file it was not handed is the model's to find
// only by its name. An importing spec reads its files at hand, and a gated
// one takes them from its gate ([checkoutGate]), naming none here.
func fitClaim(work, name string, limit int, spec checkoutSpec, firing *firingBound,
	parts map[string][]instructionPart, said *skips) bool {
	if spec.ImportInstructions || spec.gate != nil {
		return true
	}
	root := filepath.Join(work, name)
	trial := &skips{stderr: io.Discard}
	read, _ := instructionPartsWithin(root, limit, spec.Instructions, firing, trial)
	try := *firing
	kept := fitFiring(read, &try, trial)
	cost := 0
	for _, line := range trial.lines {
		cost += firing.nameUnits(line + "\n- ")
	}
	if firing.nameCost != nil && len(kept) > 0 {
		cost += firing.nameCost(name, root, kept)
	}
	if cost > 0 && cost > firing.names && (firing.namesUsed || !firing.namesCap) {
		if !firing.namesSaid {
			fmt.Fprintln(said.stderr, "notehelper: this firing's room to name what it leaves out is spent; the "+
				"checkouts left wait for the next")
			firing.namesSaid = true
		}
		return false
	}
	firing.left, firing.names = try.left, firing.names-cost
	firing.namesUsed = firing.namesUsed || cost > 0
	parts[name] = kept
	said.sayFiles(trial.lines)
	return true
}

// checkoutNames is every checkout directly under work: the names in first
// that are one, in their order, then the rest by name. A name starting with
// a dot is never one, whether first names it or not: the run's own state
// sits under such names, and the launch and the hook hold to one rule.
func checkoutNames(work string, first []string) ([]string, error) {
	var names []string
	taken := map[string]bool{}
	for _, name := range first {
		if !taken[name] && checkoutName(work, name) {
			taken[name] = true
			names = append(names, name)
		}
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if name := e.Name(); !taken[name] && checkoutName(work, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// checkoutName reports whether name is a checkout directly under work: one
// path element, no leading dot and no control character (the handed file holds
// a name a line, and reading it back drops a line's trailing CR), a directory
// or a link to one, holding .git.
func checkoutName(work, name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsRune(name, filepath.Separator) ||
		strings.IndexFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return false
	}
	info, err := os.Stat(filepath.Join(work, name))
	if err != nil || !info.IsDir() {
		return false
	}
	_, err = os.Lstat(filepath.Join(work, name, ".git"))
	return err == nil
}

// instructionParts is root's instructions, file by file, each slot's in order
// (a slot of names its first regular file, links followed, within the
// checkout alone where Inside; a tree's files, [treeTexts]; where Once, none
// an earlier slot handed, [slotOptions]): each file's path and its text, cut to what is left of limit
// on a rune boundary, invalid UTF-8 replaced, and how many bytes they took
// ([joinParts] hands them as one text). A file the limit cut spends all of
// it, as a harness charging what it read hands nothing after it, never the
// bytes a split rune left. A file of whitespace alone, as a harness reads
// one, is its slot's file and hands nothing, charged nothing, unless the slot
// passes it over (SkipBlank).
func instructionParts(root string, limit int, slots []instructionSlot, said *skips) ([]instructionPart, int) {
	return instructionPartsWithin(root, limit, slots, nil, said)
}

// instructionPartsWithin is [instructionParts] for a claim within fit (nil for
// none): a slot's file whose size over fit's unitBytes, with its frame, passes
// what is left of fit is left out unread, never opened, and one read is read
// to at most unitBytes a unit left, past which it is left out too, so a file
// of any size costs a firing a stat.
func instructionPartsWithin(root string, limit int, slots []instructionSlot, fit *firingBound,
	said *skips) ([]instructionPart, int) {
	var texts []instructionPart
	spent := 0
	handed := handedFiles{}
	for _, slot := range slots {
		if slot.Tree != nil {
			for _, file := range treeTexts(root, *slot.Tree, said) {
				if !handed.first(file.real, slot.Tree.Once) {
					continue
				}
				text, n, cut := fitInstructions(file.raw, limit-spent)
				if n > 0 {
					texts, spent = append(texts, instructionPart{path: file.path, text: text}), spent+n
				}
				if cut {
					spent = limit
				}
			}
			continue
		}
		for _, name := range slot.Names {
			path := filepath.Join(root, name)
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if real, ok := slotFile(root, path, slot.slotOptions); !ok || !handed.first(real, slot.Once) {
				continue
			}
			room, most := limit-spent, math.MaxInt
			if fit != nil {
				most = fit.left
				if fit.readCap > 0 && fit.readCap < most {
					most = fit.readCap
				}
			}
			if fit != nil && most < math.MaxInt/max(fit.unitBytes, 1) {
				least := int((info.Size() + int64(fit.unitBytes) - 1) / int64(max(fit.unitBytes, 1)))
				if least+3*fit.count(path)+64 > most {
					texts = append(texts, instructionPart{path: path, unread: true})
					break
				}
				if bytes := fit.unitBytes * most; bytes < room {
					if info.Size() > int64(bytes) {
						texts = append(texts, instructionPart{path: path, unread: true})
						break
					}
					room = bytes
				}
			}
			text, n, cut := readInstructions(path, info.Size(), room)
			if cut && room < limit-spent {
				texts = append(texts, instructionPart{path: path, unread: true}) // it grew past the cap since its stat
				break
			}
			if n == 0 && !cut && slot.SkipBlank {
				continue
			}
			if n > 0 {
				texts, spent = append(texts, instructionPart{path: path, text: text}), spent+n
			}
			if cut {
				spent = limit
			}
			break
		}
	}
	return texts, spent
}

// handedFiles is the real paths of the files a checkout's slots handed.
type handedFiles map[string]bool

// first records real as handed and reports whether it may be handed: always,
// unless once and an earlier slot handed it.
func (h handedFiles) first(real string, once bool) bool {
	if once && h[real] {
		return false
	}
	h[real] = true
	return true
}

// slotFile is the real path of a slot's file at path, of the checkout at
// root, and whether the slot hands it: not where it is Inside and the file
// leads out of the checkout.
func slotFile(root, path string, o slotOptions) (string, bool) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path, !o.Inside
	}
	if !o.Inside {
		return real, true
	}
	realRoot, err := filepath.EvalSymlinks(root)
	return real, err == nil && within(realRoot, real)
}

// joinParts is parts' texts as one, apart by a blank line.
func joinParts(parts []instructionPart) string {
	texts := make([]string, len(parts))
	for i, p := range parts {
		texts[i] = p.text
	}
	return strings.Join(texts, "\n\n")
}

// readInstructions is the file at path, of size bytes, cut to room bytes on a
// rune boundary and made valid UTF-8, the bytes it took, and whether room cut
// it; "" and 0 for no room, an unreadable file and one of whitespace alone.
func readInstructions(path string, size int64, room int) (string, int, bool) {
	if room <= 0 {
		return "", 0, size > 0
	}
	raw, err := readBounded(path, int64(room))
	if err != nil {
		return "", 0, false
	}
	cut := size > int64(len(raw))
	text, n := instructionText(raw, cut)
	return text, n, cut
}

// fitInstructions is raw, a whole file, as [readInstructions] hands a file
// of its size within room.
func fitInstructions(raw []byte, room int) (string, int, bool) {
	if room <= 0 {
		return "", 0, len(raw) > 0
	}
	cut := len(raw) > room
	if cut {
		raw = raw[:room]
	}
	text, n := instructionText(raw, cut)
	return text, n, cut
}

// instructionText is raw as handed and the bytes it took: less the rune a cut
// split, valid UTF-8, "" and 0 for whitespace alone.
func instructionText(raw []byte, cut bool) (string, int) {
	if cut {
		raw = cutAtRune(raw)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return "", 0
	}
	return strings.ToValidUTF8(string(raw), "�"), len(raw)
}

// cutAtRune is b, cut where a byte limit fell, less the rune the limit split.
func cutAtRune(b []byte) []byte {
	for i := 1; i <= utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			return b
		}
	}
	return b
}

// checkoutTags gives each checkout the tag its skills are copied under: its
// name lower-cased, every byte but [a-z0-9] a hyphen, and where a reserved
// name or an earlier checkout took it, the first free `<tag>-<n>` from 2.
// Replaying the handed checkouts in their order gives each its tag again.
type checkoutTags map[string]bool

func newCheckoutTags(reserved []string) checkoutTags {
	t := checkoutTags{}
	for _, r := range reserved {
		t[r] = true
	}
	return t
}

// peek is the tag name would take now, nothing taken.
func (t checkoutTags) peek(name string) string {
	base := slug(name, "")
	tag := base
	for n := 2; t[tag]; n++ {
		tag = base + "-" + strconv.Itoa(n)
	}
	return tag
}

// take takes the tag name would take ([checkoutTags.peek]).
func (t checkoutTags) take(name string) { t[t.peek(name)] = true }

// slug is s lower-cased with every byte outside [a-z0-9] and keep a hyphen,
// byte by byte, so a multibyte character takes one hyphen a byte.
func slug(s, keep string) string {
	b := []byte(s)
	for i, c := range b {
		switch {
		case c >= 'A' && c <= 'Z':
			b[i] = c + 'a' - 'A'
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', strings.IndexByte(keep, c) >= 0:
		default:
			b[i] = '-'
		}
	}
	return string(b)
}

// renameSkill is a SKILL.md with its frontmatter's name set to name, every
// other line as it was, and the description it holds ([skillDescription]);
// false for a file that does not open with `---`, which no harness lists. A
// harness lists a skill by its frontmatter's name, and a seat's skill loads
// are reported by names a repository's never take. A name of "" drops the
// key, for a harness that then lists the skill by its directory's name.
func renameSkill(raw []byte, name string) ([]byte, string, bool) {
	text := strings.TrimSuffix(string(raw), "\n")
	if len(raw) == 0 {
		return nil, "", false
	}
	lines := strings.Split(text, "\n")
	if strings.TrimSuffix(lines[0], "\r") != "---" {
		return nil, "", false
	}
	var out strings.Builder
	out.WriteString(lines[0] + "\n")
	if name != "" {
		out.WriteString("name: \"" + name + "\"\n")
	}
	var front []string
	inFront, drop := true, false
	for _, line := range lines[1:] {
		l := strings.TrimSuffix(line, "\r")
		switch {
		case inFront && l == "---":
			inFront = false
		case inFront:
			if key, ok := frontKey(l); ok {
				drop = key == "name"
			}
			front = append(front, l)
			if drop {
				continue
			}
		}
		out.WriteString(line + "\n")
	}
	return []byte(out.String()), skillDescription(front), true
}

// frontKey is the key a frontmatter line opens, true where it opens one: a
// line starting with none of space, tab, `#` or `-`, up to its first colon.
func frontKey(l string) (string, bool) {
	if l == "" || strings.ContainsRune(" \t#-", rune(l[0])) {
		return "", false
	}
	key, _, ok := strings.Cut(l, ":")
	return strings.TrimRight(key, " \t"), ok
}

// skillDescription is the frontmatter's description on one line: a plain or
// quoted value, or a block's (`|`, `>`) indented lines joined by spaces, cut
// to [maxSkillDescription] characters.
func skillDescription(front []string) string {
	for i, l := range front {
		if key, ok := frontKey(l); !ok || key != "description" {
			continue
		}
		_, value, _ := strings.Cut(l, ":")
		value = strings.TrimSpace(value)
		if value != "" && strings.ContainsRune("|>", rune(value[0])) {
			var parts []string
			for _, next := range front[i+1:] {
				if next != "" && next[0] != ' ' && next[0] != '\t' {
					break
				}
				if part := strings.TrimSpace(next); part != "" {
					parts = append(parts, part)
				}
			}
			value = strings.Join(parts, " ")
		} else if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if r := []rune(value); len(r) > maxSkillDescription {
			value = string(r[:maxSkillDescription])
		}
		return value
	}
	return ""
}

// skillsListing is the skills copied for h as a nested adapter lists them,
// "" for none: each by its name, its description and its copy's SKILL.md,
// `- <name>: <description> (file: <path>)` as Codex lists a skill, for a
// model to read where its harness lists no skill copied during a session.
func skillsListing(h handedCheckout) string {
	if len(h.skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Skills of " + h.root + "\n\nEach is a set of local instructions to follow, stored in its " +
		"`SKILL.md` file; to use one, read that file.")
	for _, s := range h.skills {
		if s.description == "" {
			fmt.Fprintf(&b, "\n- %s (file: %s)", s.name, s.path)
			continue
		}
		fmt.Fprintf(&b, "\n- %s: %s (file: %s)", s.name, s.description, s.path)
	}
	return b.String()
}

// readBounded is the first n bytes of the regular file at path, or the whole
// file where shorter ([openRegular]).
func readBounded(path string, n int64) ([]byte, error) {
	file, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return io.ReadAll(io.LimitReader(file, n))
}

// readWhole is the regular file at path, refused where it is longer than n
// bytes: for a file whose first part alone would answer another question.
func readWhole(path string, n int64) ([]byte, error) {
	raw, err := readBounded(path, n+1)
	if err == nil && int64(len(raw)) > n {
		return nil, fmt.Errorf("%s is longer than the %d bytes it is read to", path, n)
	}
	return raw, err
}

// errNotRegular is a path opened for its bytes that holds no regular file.
var errNotRegular = errors.New("is not a regular file")

// openRegular opens path for reading without waiting, refused where it holds
// no regular file: a checkout's FIFO would block its open, and a device its
// read, at every firing, and its writer is whoever wrote the checkout.
func openRegular(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // the run's own state, or a checkout's file the harness itself would read
	if err != nil {
		return nil, err
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		if err == nil {
			err = fmt.Errorf("%s %w", path, errNotRegular)
		}
		return nil, err
	}
	return file, nil
}

// openDir opens dir for listing without waiting: a checkout's FIFO where a
// directory is looked for is refused at its open rather than blocking it.
func openDir(dir string) (*os.File, error) {
	return os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0) //nolint:gosec // a checkout's directory the harness itself would read
}

// errNotFileOrDir is a path a walk opened that holds neither a regular file
// nor a directory.
var errNotFileOrDir = errors.New("is neither a regular file nor a directory")

// checkoutFS is os.DirFS of a checkout whose every open waits on nothing, as
// [openRegular]'s: a walk or a glob opens what an Lstat or a listing found, and
// a FIFO the checkout's writer swaps in between is refused at its open rather
// than blocking it. Lstat, Stat and ReadLink open nothing.
type checkoutFS struct {
	fs.ReadLinkFS // os.DirFS(root): its Lstat and ReadLink
	root          string
}

// checkoutFiles is the checkout at root as every walk, glob and read of its
// harness config takes it: a [checkoutFS]. A test stands in for it to put a
// writer between a listing and its open.
var checkoutFiles = func(root string) fs.ReadLinkFS {
	return checkoutFS{ReadLinkFS: os.DirFS(root).(fs.ReadLinkFS), root: root}
}

// Open opens name without waiting, refused where it holds neither a regular
// file nor a directory.
func (c checkoutFS) Open(name string) (fs.File, error) {
	full, err := c.path("open", name)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(full, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // a checkout's file the harness itself would read
	if err != nil {
		return nil, err
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() && !info.IsDir() {
		_ = file.Close()
		if err == nil {
			err = &fs.PathError{Op: "open", Path: name, Err: errNotFileOrDir}
		}
		return nil, err
	}
	return file, nil
}

// Stat is what name holds, a link followed, opening nothing.
func (c checkoutFS) Stat(name string) (fs.FileInfo, error) {
	full, err := c.path("stat", name)
	if err != nil {
		return nil, err
	}
	return os.Stat(full)
}

// path is name under the checkout's root, refused as os.DirFS refuses it.
func (c checkoutFS) path(op, name string) (string, error) {
	if !fs.ValidPath(name) {
		return "", &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	return filepath.Join(c.root, filepath.FromSlash(name)), nil
}

// readHanded is the checkouts the run has handed, one name a line, in the
// order they were claimed.
func readHanded(path string) ([]string, error) {
	file, err := os.Open(path) //nolint:gosec // the run's own state
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	var handed []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		handed = append(handed, scanner.Text())
	}
	return handed, scanner.Err()
}

// appendLines adds lines to the file at path, made where there is none, and
// syncs it, so a line a later step relies on is on disk before that step.
func appendLines(path string, lines []string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the run's own state
	if err != nil {
		return err
	}
	_, err = file.WriteString(strings.Join(lines, "\n") + "\n")
	if err == nil {
		err = file.Sync()
	}
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	return err
}
