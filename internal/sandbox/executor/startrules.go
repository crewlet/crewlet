package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// startRules is the file a run hands its checkouts' instructions in where its
// harness reads none but the home's and those of the directory it starts in:
// one of the run's own, beside the checkouts in that directory. WHOLLY THE
// RUN'S OR WHOLLY SOMEBODY ELSE'S: where the directory has instructions of its
// own, or is a repository itself, whose work the file would join, none is
// written there, and the standing instructions name the sections instead
// ([startRules.sentence]).
type startRules struct {
	dir string
	// reads is every name the harness reads one file of dir by, the first
	// there; a harness's own settings can add more ([startRules.look]).
	reads []string
	// asked is what the launch's look found, which the script reads again
	// ([startRules.place]).
	asked string
	// name is the file's fixed name, where the harness knows no other, and sum
	// the digest of what the run wrote there, which alone makes it the run's
	// again; else each run's file has a name of its own ([leased]).
	name, sum string
	lease     leased
	box       string // [Paths.Box]
}

// startRulesName is a run's own name for its file in a directory other runs
// may start in too, hidden from a listing.
func startRulesName() (string, error) {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("executor: naming the run's instruction file: %w", err)
	}
	return ".crewlet-run-" + hex.EncodeToString(raw[:]) + ".md", nil
}

// startRulesNames is the glob of every such name.
var startRulesNames = ".crewlet-run-" + strings.Repeat("[0-9a-f]", 12) + ".md"

// startRulesTaken and startRulesFree open what the launch's look writes.
const (
	startRulesTaken = "taken"
	startRulesFree  = "free"
)

// look asks box whether the directory is somebody else's: whether it holds one
// of the names the harness reads, more among them, or is a repository. given
// says it is whatever box answers: the launch lays the seat's own instructions
// there after this, or the harness's names could not be read. The answer is
// kept for the script, the names after it.
func (s startRules) look(ctx context.Context, box sandbox.Sandbox, more []string, given bool) (bool, error) {
	names := []string{".git"}
	for _, n := range append(append([]string{}, s.reads...), more...) {
		if n != "" && !strings.ContainsAny(n, "\n\x00") {
			names = append(names, n)
		}
	}
	res, err := box.Exec(ctx, `for f in `+shellQuoteAll(under(s.dir, names))+`; do `+
		`if [ -e "$f" ] || [ -L "$f" ]; then echo `+startRulesTaken+`; break; fi; done`, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return false, fmt.Errorf("executor: asking the box whether %s has instructions of its own: %w", s.dir, err)
	}
	taken, answer := given || strings.TrimSpace(res.Stdout) == startRulesTaken, startRulesFree
	if taken {
		answer = startRulesTaken
	}
	if err = box.WriteFile(ctx, s.asked, []byte(answer+"\n"+strings.Join(names, "\n")+"\n")); err != nil {
		return false, fmt.Errorf("executor: recording whether %s has instructions of its own: %w", s.dir, err)
	}
	return taken, nil
}

// under is names, each below dir.
func under(dir string, names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = path.Join(dir, n)
	}
	return out
}

// sentence is what the standing instructions say where the directory is
// somebody else's: where the sections are.
func (s startRules) sentence(sections string) string {
	return "If `" + sections + "` exists, it holds the instructions of the repositories in `" + s.dir +
		"`: read it before you work in one of them."
}

// place is the shell writing the sections, in a file at the quoted path
// sections, into the directory once checkout-launch made them, and setting rp
// where it did. What it cannot hand so is said in the log at the quoted path
// said, and the file stays where the standing instructions name it.
func (s startRules) place(sections, said string) string {
	q := shellword.Quote
	return strings.NewReplacer("ASKED", q(s.asked), "DIR", q(s.dir), "SECTIONS", sections, "SAID", said,
		"WRITE", s.write(sections), "TAKEN", startRulesTaken,
		"UNREAD", unstarted("what its launch found in the run's start directory could not be read")).Replace(
		`rp=; if [ -s SECTIONS ]; then rpt= rpo=; { IFS= read -r rpt; while IFS= read -r rpn; do `+
			`if [ -e DIR/"$rpn" ] || [ -L DIR/"$rpn" ]; then rpo=$rpn; break; fi; done; } < ASKED || UNREAD; `+
			`if [ "$rpt" = TAKEN ]; then echo "crewlet: the instructions of the repositories in" DIR "are in" SECTIONS`+
			`", which the run's standing instructions name: the directory has instructions of its own or is a `+
			`repository itself, so the run writes none there" >> SAID; `+
			`elif [ -z "$rpo" ] && WRITE; then rp=1; `+
			`else echo "crewlet: the run was not told of the instructions of the repositories in" DIR": they are in" `+
			`SECTIONS", and could not be written beside them${rpo:+, where $rpo stands since the launch}" >> SAID; fi; fi`) + "\n"
}

// write is the shell writing the run's file. ONE OF A FIXED NAME REPLACES NONE:
// it is written whole beside its place, its digest recorded, and linked there,
// which fails over anything that stands there; on a filesystem with no links
// it is made only where nothing is, and goes again when it isn't whole. The
// digest stays only for a file the run did write: another run's can hold the
// same text. What fails is place's to say.
func (s startRules) write(sections string) string {
	q := shellword.Quote
	if s.name == "" {
		return `rps=$(cat ` + q(s.lease.record) + `) && { cat ` + sections + ` > "$rps"; } 2> /dev/null`
	}
	return strings.NewReplacer("SECTIONS", sections, "STAGED", q(s.staged()), "FILE", q(s.dir+"/"+s.name), "SUM", q(s.sum)).Replace(
		`{ rm -f STAGED && { cat SECTIONS > STAGED; } 2> /dev/null && cksum < STAGED > SUM && ` +
			`{ ln STAGED FILE 2> /dev/null || ( set -C; exec 3> FILE && { cat STAGED >&3 || { rm -f FILE; exit 1; }; } ) 2> /dev/null; }; ` +
			`rps=$?; rm -f STAGED; [ "$rps" = 0 ] || { rm -f SUM; false; }; }`)
}

// staged is where a file of a fixed name is written before it is linked.
func (s startRules) staged() string { return s.dir + "/.crewlet-rules." + s.box }

// release is the shell taking the run's file away once its harness has
// stopped, or before the next launch: one of the run's own name by that name;
// one of a fixed name only while it is what the run wrote, so one changed
// since, by the run too, is the directory's own from then on. The digest stays
// while the file cannot be removed.
func (s startRules) release() string {
	if s.name == "" {
		return s.lease.release()
	}
	q := shellword.Quote
	return strings.NewReplacer("STAGED", q(s.staged()), "FILE", q(s.dir+"/"+s.name), "SUM", q(s.sum)).Replace(
		`{ rm -f STAGED 2> /dev/null; if [ -f SUM ] && [ ! -L SUM ]; then if [ -f FILE ] && [ ! -L FILE ] && ` +
			`[ "$(cksum < FILE)" = "$(cat SUM)" ] && ! rm -f FILE 2> /dev/null; then ` +
			`echo "crewlet: the run's instructions of its repositories stay in" FILE": its directory cannot be written" >&2; ` +
			`else rm -f SUM; fi; else rm -rf SUM; fi; }`)
}
