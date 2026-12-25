package executor

import (
	"path"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// keptRecord is a record in the work directory that a launch's clear keeps
// for a later launch or a take: a held home file or the names of what a run
// added to the home, which the clear's put-backs read first
// ([homeKeeper]); a session's index or digests; a mark that the
// box's harness was set up once; the box's own login; where each harness last
// kept its memory, and which of it is a repository's; or the box's own setup and
// bin directories.
// Every other path a run's launch or script writes there is the clear's to
// remove ([Runner.launchClears], [clearGlobs], [Paths.memoryLaunchFiles]).
type keptRecord struct {
	at  string // the record's path, or a glob of its last element
	dir bool   // a directory, where any other record is a regular file
}

// keptRecords is every record the clear keeps, whichever harness the box ran.
func keptRecords(p Paths) []keptRecord {
	files := []string{
		// Held home files, put back by the clear ([putBackHome]).
		p.ClaudeHomeInstructions(), p.CodexHomeConfig(), p.CodexHomeInstructions(), p.CopilotHeldInstructions(),
		p.CopilotHeldSettings(), p.GrokConfigBox(), p.GrokHomeInstructions(), p.KimiHomeMCPConfig(),
		p.KimiHomeInstructions(), p.MuseHeldSettings(), p.MuseHomeRules(), p.PiHomeInstructions(),
		p.QwenHomeInstructions(),
		// What a run added to the home, taken out by name ([homeKeeper]).
		p.ClaudeRepoSkills(), p.CodexRepoSkills(),
		p.CopilotRepoSkills(), p.GrokCheckoutCopied(), p.HermesCheckoutSkillsCopied(), p.KimiCheckoutSkillsCopied(),
		p.MuseCheckoutCopied(), p.QwenCheckoutSkills(), p.QwenPlaced(),
		p.CopilotTrustAdded(),
		// What stood where a run wrote its skills, each a held file ([releaseRunSkills]).
		p.CodexSkillHeld("*"), p.GrokSkillHeld("*"), p.HermesSkillHeld("*"), p.MuseSkillHeld("*"),
		// The sessions the box holds, the database its last OpenCode run used,
		// the login a harness keeps in a database of its own
		// ([CredentialDocument]), where each harness last kept its memory
		// ([Paths.memoryStated]), and which of it lies in a checkout
		// ([Paths.memoryCheckouts]).
		p.SessionDigests(), p.OpenCodeDatabase(), p.HermesSessions(), p.HermesPolicy("*"), p.HermesSearchedHeld(),
		p.HermesLastWord(), // what a save dropped
		p.CredentialDocument(), p.memoryStated("*"), p.memoryCheckouts("*"),
		p.memoryLaunchLast(), // for the revert of a box whose launch failed ([setAsideRecord])
		// The debug logs the clear could not reach ([qwenDebuggedGone]).
		p.QwenDebugged(),
	}
	// A run's hold of the skills directory its copies are in ([releaseCopies]).
	for _, f := range []string{p.ClaudeRepoSkills(), p.CodexRepoSkills(), p.CopilotRepoSkills(), p.GrokCheckoutCopied(),
		p.HermesCheckoutSkillsCopied(), p.KimiCheckoutSkillsCopied(), p.MuseCheckoutCopied(), p.QwenCheckoutSkills()} {
		for _, record := range copyRecords {
			files = append(files, f+record)
		}
	}
	out := make([]keptRecord, 0, len(files)+5)
	for _, f := range files {
		out = append(out, keptRecord{at: f})
	}
	// The box's own Hermes home and Claude Code's; a link there is the next
	// script's to make again ([hermesOwnHome], [claudeHome]).
	return append(out, keptRecord{at: p.memorySetupCopy(), dir: true}, keptRecord{at: p.BinDir(), dir: true},
		keptRecord{at: p.OpenCodeData(), dir: true}, keptRecord{at: p.HermesRunHome(), dir: true},
		keptRecord{at: p.ClaudeRunConfig(), dir: true})
}

// keptInShape is the shell, run by the clear once its put-backs and mends have
// read what they keep, leaving each of records as its reader takes it: a file
// record that is a link or no regular file is removed, as a directory record
// that is a link or no directory is, and a directory record is opened. So a
// record a run left lost reads, at every later launch, as no record, and a
// write over it never fails (code-sandbox.md, "What a killed run left in a
// box's home"). Best effort, as the clear is: what stays is its writer's.
func keptInShape(records []keptRecord) string {
	q := shellword.Quote
	var files, dirs []string
	for _, r := range records {
		word := q(path.Dir(r.at)) + "/" + q(path.Base(r.at))
		if strings.ContainsRune(path.Base(r.at), '*') {
			word = q(path.Dir(r.at)) + "/" + path.Base(r.at)
		}
		if r.dir {
			dirs = append(dirs, word)
		} else {
			files = append(files, word)
		}
	}
	return "for f in " + strings.Join(files, " ") + `; do if [ -L "$f" ] || { [ -e "$f" ] && [ ! -f "$f" ]; }; then ` +
		`if [ -d "$f" ] && [ ! -L "$f" ]; then chmod -R u+rwx -- "$f" 2>/dev/null; fi; rm -rf -- "$f"; fi; done; ` +
		"for f in " + strings.Join(dirs, " ") + `; do if [ -L "$f" ] || { [ -e "$f" ] && [ ! -d "$f" ]; }; then ` +
		`rm -f -- "$f"; elif [ -d "$f" ]; then chmod u+rwx -- "$f" 2>/dev/null; fi; done`
}
