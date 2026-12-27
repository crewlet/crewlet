package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// HERMES AGENT'S CHECKOUTS: Hermes 0.23.3's own code reads a checkout (its
// project context, injection scan and cut; its skill trust and quarantine), so
// the run asks it first: hermes-peek names the checkouts a firing may claim,
// the run's plugin (or, at launch, the carry script) has Hermes render each,
// and checkout-launch or hermes-nested claims them through that gate
// ([checkoutGate]), handing each whole where the room left allows, else by
// the files to read, else not yet ([hermesRoom]). The package doc's
// "Checkouts in the workspace" has the contract.

// budgetHermes is the [launchBudget] form of Hermes Agent's ephemeral system
// prompt, the launch's channel.
const budgetHermes = "hermes"

// launchBudget is the bound the launch's sections share with the text the
// harness reads beside them: Form, whose count applies ([budgetHermes],
// [budgetMuse]); Own, the files of the text beside them, the first that is
// there read ([launchBudget.own]); Bytes, the bound on both, Hermes's alone (Muse Code's is its
// reminder's own, [museRulesCap], so a muse budget names none).
type launchBudget struct {
	Form  string   `json:"form"`
	Own   []string `json:"own"`
	Bytes int      `json:"bytes"`
}

// own is the first limit bytes of the first of b's files that is there, none
// where none is.
func (b launchBudget) own(limit int64) ([]byte, error) {
	for _, file := range b.Own {
		if raw, err := readBounded(file, limit); !errors.Is(err, os.ErrNotExist) {
			return raw, err
		}
	}
	return nil, nil
}

// known reports whether b is a form the helper counts: Hermes's with a bound
// of bytes, or Muse's with none.
func (b launchBudget) known() bool {
	return (b.Form == budgetHermes && b.Bytes > 0) || (b.Form == budgetMuse && b.Bytes == 0)
}

// hermesRoom is what a Hermes answer has left, in its channel's count
// ([claimRoom]): the system prompt counts bytes, a tool result Python's
// characters. sep is what the next block's separator costs (a blank line, or
// nothing where no text precedes it); where names the channel for a checkout
// it names; whole holds the roots handed whole. listed is what of left the skills
// to list hold, their own bytes in it skills ([hermesRoom.lists]); tells whether the
// answer names what the firing left out.
type hermesRoom struct {
	left, sep      int
	count          func(string) int
	where          string
	whole          map[string]bool
	listed, skills int
	tells          bool
}

// hermesLaunchRoom is the room the ephemeral prompt leaves the launch's
// sections: b's bytes less the run's own text, as the script's $(cat) reads
// it, trailing newlines dropped, the blank line after it charged to the first
// block.
func hermesLaunchRoom(b launchBudget) (*hermesRoom, error) {
	own, err := b.own(int64(b.Bytes) + 1)
	if err != nil {
		return nil, err
	}
	r := &hermesRoom{left: b.Bytes, count: func(s string) int { return len(s) }, where: "the run's system prompt",
		whole: map[string]bool{}}
	if text := strings.TrimRight(string(own), "\n"); text != "" {
		r.left, r.sep = b.Bytes-len(text), len("\n\n")
	}
	return r, nil
}

// newNestedRoom is the room a tool's result has left, room characters, the
// answer following the result after a blank line.
func newNestedRoom(room int) *hermesRoom {
	return &hermesRoom{left: room, sep: len("\n\n"), count: utf8.RuneCountInString, where: "this tool result",
		whole: map[string]bool{}, tells: true}
}

// hermesLabel opens a checkout's block, as every runner's sections do.
func hermesLabel(h handedCheckout) string { return "for `" + h.name + "` with root " + h.root + "\n\n" }

// hermesNamed is h's block where its instructions are not handed whole: the
// files to read for them.
func (r *hermesRoom) hermesNamed(h handedCheckout) string {
	files := "the instruction files at its root"
	if len(h.files) > 0 {
		files = strings.Join(h.files, ", ")
	}
	return hermesLabel(h) + "read " + files + " for its instructions, which whole pass what " + r.where +
		" has room for"
}

// take reserves h's block and the separator before it: whole where it
// fits, else named, said, else nothing, and h waits; a checkout with no
// instructions takes none, while any room is left.
func (r *hermesRoom) take(h handedCheckout, said *skips) bool {
	free := r.left - r.listed
	if free <= 0 {
		return false
	}
	if h.text == "" {
		return true
	}
	if cost := r.count(hermesLabel(h)+h.text) + r.sep; cost <= free {
		r.left, r.sep = r.left-cost, len("\n\n")
		r.whole[h.root] = true
		return true
	}
	if cost := r.count(r.hermesNamed(h)) + r.sep; cost <= free {
		r.left, r.sep = r.left-cost, len("\n\n")
		said.say("the instructions of %s are named, not handed: whole they pass what %s has room for", h.root, r.where)
		return true
	}
	return false
}

// hermesListingRoom is the room, in characters, a list of skills longer than it is
// cut in ([hermesRoom.lists]); a shorter one waits until it fits. Hermes keeps no
// result under 8,000 characters whole on every model, so half of that leaves an
// ordinary answer its own, and a list is never owed for good for its length.
const hermesListingRoom = 4 << 10

// lists is whether h's skills are listed whole in what is left beside the line of a
// cut; or cut, the first the answer lists and [hermesListingRoom] left. leftOut, the
// lines the answer names, never decides it: they are cut for the skills
// ([listingBudget.listings]). hold reserves the room of both: a skill is copied,
// and no longer owed, only where the answer then names it.
func (r *hermesRoom) lists(h handedCheckout, leftOut []string) (hold func(), fits bool) {
	skills := r.skills + listingCost(skillsListing(h))
	all := skills + listingCost(newListingBudgetWithin(maxListing-1).cutLine)
	bound := min(r.left, maxListing)
	if all > bound && (r.listed > 0 || r.left < hermesListingRoom) {
		return nil, false
	}
	if r.tells {
		all += listingCost(skippedListing(leftOut))
	}
	return func() { r.listed, r.skills = min(all, bound), skills }, true
}

// hermesAnswer is what a Hermes run is handed of the checkouts claimed: each
// one's instructions as its room took them ([hermesRoom.take]), then the
// skills copied ([skillsListing]) and what was left out ([skippedListing]),
// within what the room has left and [maxListing], the left out cut for the
// skills ([listingBudget.listings]); "" for nothing.
func hermesAnswer(handed []handedCheckout, skipped []string, r *hermesRoom) string {
	var blocks []string
	for _, h := range handed {
		switch {
		case h.text == "":
		case r.whole[h.root]:
			blocks = append(blocks, hermesLabel(h)+h.text)
		default:
			blocks = append(blocks, r.hermesNamed(h))
		}
	}
	// IN BYTES, which no character count passes, from what the blocks left.
	b := newListingBudgetWithin(min(maxListing, r.left))
	skills, left := b.listings(handed, skipped)
	return strings.Join(appendNonEmpty(appendNonEmpty(blocks, skills...), left), "\n\n")
}

// peekConfig is what hermes-peek reads of a launch's or a nested adapter's
// config: the state, the workspace and the checkouts handed first.
type peekConfig struct {
	State   string   `json:"state"`
	Workdir string   `json:"workdir"`
	First   []string `json:"first"`
}

// runHermesPeek prints, as {"roots": [...]}, the root of each checkout a
// firing could claim now: finished ([cloneFinished]), not handed or still owed
// its skills ([owedFile]), in [checkoutNames]' order, none once the run is ended.
// It claims nothing, so the gate the run's Hermes then answers for them is read
// before any claim.
// With -left it prints instead, once the run is ended, the skip log's line for
// each, from the launch's gate on stdin ([hermesLeft]). Exit 1 where it cannot say.
func runHermesPeek(_ context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	waits, err := hermesPeek(f.config, f.left)
	switch {
	case err != nil:
	case f.left:
		var gate *checkoutGate
		if gate, err = readGate(stdin); err == nil {
			_, err = io.WriteString(stdout, hermesLeft(waits, gate))
		}
	default:
		err = json.NewEncoder(stdout).Encode(map[string][]string{"roots": waits.roots})
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: naming the checkouts a firing may claim: %v\n", err)
		return exitError
	}
	return exitDone
}

// hermesLeft is the skip log's line for each checkout of waits, which no firing
// will hand now: one owed its skills lacks those alone; another's names the files to
// read for its instructions as a firing's named block does ([hermesRoom.hermesNamed]):
// the ones the gate read them from, the instruction files at its root where the
// gate answers nothing for it (Hermes could not render it, or it was cloned since),
// none where the gate found no instructions there.
func hermesLeft(waits hermesWaits, gate *checkoutGate) string {
	why := "since the run ended before a tool call could hand them"
	if waits.off {
		why = "since the run hands no checkout after its launch"
	}
	var b strings.Builder
	for _, root := range waits.roots {
		owed := slices.Contains(waits.owed, root)
		lacks := "its instructions and skills"
		if owed {
			lacks = "its skills"
		}
		b.WriteString("crewlet: " + root + " is not handed " + lacks + ", " + why)
		g, held := gate.Checkouts[root]
		switch {
		case owed:
		case !held:
			b.WriteString("; read the instruction files at its root for its instructions")
		case len(g.Files) > 0:
			b.WriteString("; read " + strings.Join(g.Files, ", ") + " for its instructions")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// handOffFile, in a run's checkout state, marks a run that hands no checkout after
// its launch (internal/sandbox/executor's hermesNestedOff).
const handOffFile = "nested-off"

// hermesWaits is the checkouts [runHermesPeek] names, those of them owed their skills
// alone, and whether the run hands none after its launch.
type hermesWaits struct {
	roots, owed []string
	off         bool
}

// hermesPeek is what waits under the config at path: nothing once the run is
// ended, but for left, which asks what waited then.
func hermesPeek(path string, left bool) (hermesWaits, error) {
	none := hermesWaits{roots: []string{}}
	raw, err := readBounded(path, maxConfig)
	if err != nil {
		return none, err
	}
	var c peekConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return none, fmt.Errorf("the config: %w", err)
	}
	if c.State == "" {
		return none, errors.New("the config names no state")
	}
	work, err := workdir(c.Workdir)
	if err != nil {
		return none, err
	}
	if _, err = os.Lstat(filepath.Join(c.State, endedMarker)); err == nil && !left {
		return none, nil
	}
	seen, err := readHanded(filepath.Join(c.State, "handed"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return none, err
	}
	owed, err := readNames(filepath.Join(c.State, owedFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return none, err
	}
	was := map[string]bool{}
	for _, name := range seen {
		was[name] = !slices.Contains(owed, name)
	}
	names, err := checkoutNames(work, c.First)
	if err != nil {
		return none, err
	}
	waits := none
	_, off := os.Lstat(filepath.Join(c.State, handOffFile))
	waits.off = off == nil
	for _, name := range names {
		root := filepath.Join(work, name)
		if was[name] || !cloneFinished(root) {
			continue
		}
		waits.roots = append(waits.roots, root)
		if slices.Contains(owed, name) {
			waits.owed = append(waits.owed, root)
		}
	}
	return waits, nil
}

// runHermesNested is one firing of a Hermes run's nested hand, which the
// run's plugin runs after each of the main loop's tool calls (internal/
// sandbox/executor's hermes_plugin.py, its transform_tool_result) with the
// gate its Hermes answered for the checkouts hermes-peek named on stdin and
// -room, the characters the tool's result has left before Hermes would spill
// it to a file: it claims each checkout whose block fits ([hermesRoom]), the
// rest waiting for a later firing, and prints what it hands
// ([hermesAnswer]) for the plugin to add to the result. Exit 0 whatever
// happened, as [runCodexNested], its trouble on stderr.
func runHermesNested(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	c, err := readNested(f.config)
	if err == nil && !c.Gated {
		err = errors.New("it names no gate, which a Hermes firing reads")
	}
	if err == nil {
		c.gate, err = readGate(stdin)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the nested config: %v\n", err)
		return exitDone
	}
	room := newNestedRoom(f.room)
	c.room = room
	handed, skipped, err := handNested(ctx, c, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: handing a checkout's instructions: %v\n", err)
	}
	_, _ = io.WriteString(stdout, hermesAnswer(handed, skipped, room))
	return exitDone
}
