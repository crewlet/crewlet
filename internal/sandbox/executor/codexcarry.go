package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CODEX SESSION CARRIED BETWEEN BOXES is its rollout alone (codexrollout.go):
// a resume continues it in a CODEX_HOME that never held it, and in another cwd
// (measured on 0.171.0), and one that did opens it where its own database says
// it is ([codexRestore]). So the archive is a gzipped tar of ONE member, laid
// out as Claude Code's is ([archiveTar]): the scrub rewrites a `.jsonl` member
// line by line, as it does a Claude transcript. A pack copies the rollout's
// whole lines only, never a line Codex is still writing; the rollout is
// append-only, so a copy beside a working Codex is a prefix of the session and
// needs no lock ([Codex.PackSave]).

// The capabilities the carry gives [Codex], held at compile time.
var (
	_ carrier       = Codex{}
	_ saver         = Codex{}
	_ resumer       = Codex{}
	_ resumeReader  = Codex{}
	_ inPlaceGate   = Codex{}
	_ recordTrimmer = Codex{}
)

// codexCarryRelease is the one Codex release a box continues a carried
// session on, and the one whose session it continues: the newest, 0.171.0,
// on which the rollout's name, its portability to a fresh CODEX_HOME and
// another cwd, and a resume after SIGTERM were measured. Only the newest
// release of each harness is supported, so no ordering of releases is read.
const codexCarryRelease = "0.171.0"

// codexArchiveFormat is the layout a Codex run packs its session in: a gzipped
// tar of the rollout's whole lines as one member, named by the rollout's path
// under sessions/ ([codexMemberOf]) and restored to that path
// ([codexRestore]). A change to what is packed is a new format, which a box of
// this build refuses rather than reads.
const codexArchiveFormat = 2

// Resumes says Codex continues a session it reported: `exec resume <id>`
// continues the rollout of that thread, under the same id.
func (Codex) Resumes() bool { return true }

// ArchiveFormat is the layout a Codex run packs its session in ([carrier]).
func (Codex) ArchiveFormat() int { return codexArchiveFormat }

// VersionCommand prints a box's Codex release ([carrier]): `codex-cli 0.171.0`.
func (Codex) VersionCommand() string { return "codex --version" }

// layout is a Codex archive's: a gzipped tar of one `.jsonl` member
// ([codexArchiveFormat]).
func (Codex) layout() archiveLayout { return archiveTar }

// charges reports whether member is the rollout: Codex's count charges the
// bytes of the items its newest figure leaves out ([carrier.charges],
// [codexItems]).
func (Codex) charges(_, member string) bool { return codexIsMember(member) }

// Continues reports whether a session written by Codex release writer can be
// continued in a box whose Codex is release box ([carrier]): only where the
// box continues any session ([Codex.continuesInPlace]) and the writer is as
// [Codex.ContinuesWriter] holds it.
func (c Codex) Continues(box, writer string) (bool, string) {
	if ok, why := c.continuesInPlace(box); !ok {
		return false, why
	}
	return c.ContinuesWriter(writer)
}

// continuesInPlace reports whether a box whose Codex is release box continues
// a session at all, the copy it holds as much as one carried to it
// ([inPlaceGate]): only where box is exactly [codexCarryRelease]. Any other,
// older or newer or none that reads, starts fresh, saying which it found.
func (Codex) continuesInPlace(box string) (bool, string) {
	switch {
	case !releaseReads(box):
		return false, codexNoRelease
	case box != codexCarryRelease:
		return false, fmt.Sprintf(codexBoxRefused, codexReleaseFound(box), codexCarryRelease)
	}
	return true, ""
}

// ContinuesWriter reports whether a session Codex release writer wrote can be
// continued at all ([carrier]): only where the writer is exactly
// [codexCarryRelease]; one that names no release is refused. The writer is the
// release that LAST ran the session (the record's `--version`), never the
// rollout's session_meta.cli_version, which names the release that began it:
// a resume writes no new session_meta (measured on 0.171.0, CODEX-MEASURE §16.5).
func (Codex) ContinuesWriter(writer string) (bool, string) {
	if writer != codexCarryRelease {
		return false, fmt.Sprintf("the session was written by %s, and only a session Codex %s wrote is "+
			"continued", codexReleaseFound(writer), codexCarryRelease)
	}
	return true, ""
}

// codexBoxRefused is why a box whose Codex is not [codexCarryRelease] continues
// no session, its own copy nor a carried one, the Codex found and the release
// first: the engine's checks and the run's own gate say it alike
// ([codexSessionGate]).
const codexBoxRefused = "this box runs %s, and only Codex %s continues a session, the box's own copy or " +
	"one carried from another box"

// codexNoRelease is why a box whose Codex named no release this build reads
// ([releaseOf]: a bare MAJOR.MINOR.PATCH, never a pre-release) continues no
// session, said by the engine's checks and the run's own gate alike.
const codexNoRelease = "this box's Codex named no release this build reads, so it continues no session, " +
	"its own copy nor one carried from another box"

// codexReleaseFound is release as a reason names the Codex found.
func codexReleaseFound(release string) string {
	if release == "" {
		return "a Codex that named no release"
	}
	return "Codex " + release
}

// resumeRead reports whether release is the one whose resume this build read,
// [codexCarryRelease]: it replays the rollout whole, appends the new turn to
// the same file, and replays a call cut off by SIGTERM as `aborted`.
func (Codex) resumeRead(release string) bool { return release == codexCarryRelease }

// Pack packs session now ([carrier]), as the run's script does once Codex
// exits ([codexCapture]): into staged and over dest, its digest kept;
// [packNothing] where the box holds no rollout of it with a whole line,
// [packFailed] where no archive was made. Whether Codex may still be writing
// changes nothing: the rollout is append-only and only its whole lines are
// copied.
func (Codex) Pack(paths Paths, session, staged, dest string, _ bool) string {
	return codexOnDemand(paths, session, staged, dest)
}

// PackSave packs a save of rec's session beside a Codex that may still be
// working ([saver]), as [Codex.Pack] does. A record naming no session is
// refused before any script runs: a minting run that reported none has
// nothing a save could be filed under.
func (Codex) PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error) {
	if !sandbox.ValidSessionID(rec.id) {
		return "", fmt.Errorf("executor: the run names no Codex session %q, so none is saved", rec.id)
	}
	return codexOnDemand(paths, rec.id, staged, dest), nil
}

// codexOnDemand is a pack the engine makes of session outside the run's own
// script: [packNothing] where the box holds nothing of it to pack,
// [packFailed] where no archive was made.
func codexOnDemand(paths Paths, session, staged, dest string) string {
	return "sid=" + shellword.Quote(session) + " packed=\n" +
		codexPack(paths, staged, dest, fmt.Sprintf("exit %d", packNothing), fmt.Sprintf("exit %d", packFailed)) +
		fmt.Sprintf("[ -n \"$packed\" ] || exit %d\n", packFailed)
}

// codexCapture is the part of a run's script that packs the session its Codex
// ran in, the id in sid (on a fresh run, the one Codex minted and the script
// reported), once `exec` has exited and before the app-server stops: over [Paths.SessionCapture],
// made in [Paths.SessionStaging], trimmed by the box's release, n ([trimRelVar]).
// Nothing to pack is said nowhere, as Claude Code's capture says nothing
// ([claudeCapture]); a failed pack is said on the error stream, and the run's
// status is never the pack's.
func codexCapture(paths Paths) string {
	return trimRelVar + "=$n\n" + codexPack(paths, paths.SessionStaging(), paths.SessionCapture(), ":", ":")
}

// codexPack is ONE PACK, the run's script's at its end, a pack on demand and a
// save alike, at the bounds a take keeps ([trimAt]): [codexPackAt].
func codexPack(paths Paths, staged, dest, nothing, compressed string) string {
	return codexPackAt(paths, staged, dest, nothing, compressed, trimAt())
}

// codexPackAt is a pack trimmed past at: the rollout of the thread whose id is
// in sid copied to its whole lines (wc counts the newlines, head copies that
// many lines of a file that only grows) as the member [codexMemberOf] names, trimmed
// ([trimStaged], [trimPacked]), tarred and gzipped in staged, its digest
// recorded ([packDigest]) and moved over dest, its trim said beside it
// ([trimMarked]); packed=1 where it was. nothing is the shell run where the box
// holds no rollout of sid with a whole line, compressed the shell run, after
// saying so, where it holds only one a person's Codex compressed that could not
// be written plain ([codexMaterialize]). An id with a character a pattern could
// misread finds no rollout.
func codexPackAt(paths Paths, staged, dest, nothing, compressed string, at trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	const member = `"$pm"`
	in, capture, errs := q(staged+"/in"), q(staged+"/capture"), q(staged+"/error")
	repack := fmt.Sprintf(`tar -czf %s -C %s %s < /dev/null > /dev/null 2>> %s`, capture, in, member, errs)
	line(`pf= pm= pn=0 pz= zw=`)
	line(`case "$sid" in ''|*[!A-Za-z0-9_-]*) ;; *) if command -v find > /dev/null 2>&1; then pz=$(find %s -type f -name "rollout-*-$sid.jsonl.zst" 2> /dev/null | LC_ALL=C sort | head -n 1); if [ -z "$pz" ]; then :; elif [ ! -f %s ]; then zw=%s; elif ! { %s; }; then zw=%s; fi; pf=$(find %s -type f -name "%s$sid.jsonl" 2> /dev/null | LC_ALL=C sort | head -n 1); else echo 'crewlet: this box has no find, so the session was not packed to be continued in another box' >&2; fi;; esac`,
		q(paths.CodexSessions()), q(paths.CodexNoteHelper()), q(codexCompressedNoHelper),
		codexMaterialize(paths, `"$sid"`), q(codexCompressedUnread), q(paths.CodexSessions()), codexRolloutHead)
	line(`if [ -n "$pf" ]; then %s; fi`, codexMemberOf())
	line(`if [ -n "$pm" ] && [ -f "$pf" ] && [ ! -L "$pf" ]; then pn=$(wc -l < "$pf" 2> /dev/null | tr -d ' '); fi`)
	line(`if %s; then`, sizePast("pn", 0))
	line(`  if command -v tar > /dev/null 2>&1 && command -v gzip > /dev/null 2>&1; then`)
	line(`    trm=%s/%s`, in, member)
	line(`    rm -rf %[1]s; if mkdir -p "${trm%%/*}" && head -n "$pn" "$pf" > "$trm" 2> %[2]s && %[3]s && %[4]s && %[5]s && %[6]s && %[7]s && mv -f %[8]s %[9]s; then packed=1; %[10]s; else echo "crewlet: the session $sid was not packed to be continued in another box: $(cat %[2]s 2> /dev/null)" >&2; fi`,
		q(staged), errs, trimStaged(Codex{}, at, `"$trm"`), repack,
		trimPacked(Codex{}, at, `"$trm"`, staged, repack), packDigest(paths, "sid", staged), packUnmark(dest),
		capture, q(dest), trimMarked(dest)+"; "+wholeKept(paths, "sid", staged, dest))
	line(`    rm -rf %s`, q(staged))
	line(`  else`)
	line(`    echo 'crewlet: this box has no tar and gzip, so the session was not packed to be continued in another box' >&2`)
	line(`  fi`)
	line(`elif [ -n "$zw" ] && [ -z "$pf" ]; then`)
	line(`  echo "crewlet: the session $sid was not packed to be continued in another box: nothing to pack: $zw" >&2`)
	line(`  %s`, compressed)
	line(`else`)
	line(`  %s`, nothing)
	line(`fi`)
	return b.String()
}

// trimRelease is the release Codex's trim was measured on ([trimmer]).
func (Codex) trimRelease() string { return codexCarryRelease }

// trimRecord keeps a rollout's first line, its session_meta, and everything
// from its newest `compacted` line on: all 0.171.0's resume loads, since it
// replays that line's replacement history in place of every line before it
// (measured: a resume of the cut rollout sent the request a resume of the
// whole one did; docs/concepts/code-sandbox.md). Each is matched as the
// release starts its line, so no payload naming either matches.
func (Codex) trimRecord(src, dst string) string {
	return fmt.Sprintf(`trb=$(grep -n -o '^[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"compacted","payload":' %[1]s | tail -n 1) && trb=${trb%%%%:*} && %[3]s && head -n 1 %[1]s | grep -q '^[{]"timestamp":"[^"]*","ordinal":0,"type":"session_meta","payload":' && { head -n 1 %[1]s && tail -n "+$trb" %[1]s; } > %[2]s`,
		src, dst, sizePast("trb", 2))
}

// CodexConfig is where the runner writes a Codex run's configuration, and
// CodexConfigFresh the same configuration wired to the fresh session a
// continued run may start instead ([sandbox.RunRequest.FreshWiring]); the
// session gate moves the one the run starts with to [Paths.CodexLiveConfig]
// ([codexSessionGate]). Under WorkDir, so a `git clean` cannot take them.
func (p Paths) CodexConfig() string { return p.WorkDir() + "/codex-config.toml" }

// CodexConfigFresh is [Paths.CodexConfig] wired to the fresh session.
func (p Paths) CodexConfigFresh() string { return p.WorkDir() + "/codex-config-fresh.toml" }

// CodexLiveConfig is the configuration Codex reads, `config.toml` in
// [Paths.CodexHome].
func (p Paths) CodexLiveConfig() string { return p.CodexHome() + "/config.toml" }

// codexSessionGate is the part of a run's script that names the session its
// Codex runs in, as sid ("" for one Codex mints), whether it is the one asked
// to continue, as k, and why not, as w; and installs the run's configuration.
// The script writes the record after it, resumes sid where k is yes, else
// starts a new thread whose minted id it reports ([reportSession]).
//
// It continues only on a box whose Codex (n, the bare release `--version`
// printed) is exactly [codexCarryRelease], its own copy included: the rollout
// its box HOLDS, unless a carried archive ([Paths.SessionCarried]) holds what
// the copy does not (a digest not among [Paths.SessionDigests]) or Codex was
// cut off in the copy ([Session.Replaces]); then the archive is RESTORED
// ([codexRestore]) and its digest recorded before the run goes on.
func codexSessionGate(session Session, paths Paths, rewired bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	if !session.Continues {
		line(`sid= k=no w=`)
		b.WriteString(codexInstallConfig(paths, paths.CodexConfig()))
		return b.String()
	}
	carried := q(paths.SessionCarried())
	line(`sid=%s k=yes w= h= d=`, q(session.ID))
	line(`rf=$(%s)`, codexRolloutPath(paths, session.ID))
	// A COMPRESSED ROLLOUT IS THE BOX'S COPY TOO, written plain below once
	// the box may continue it ([codexMaterialize]).
	line(`z=$(%s)`, codexCompressedRollout(paths, session.ID))
	line(`if { [ -n "$rf" ] && [ -s "$rf" ]; } || [ -n "$z" ]; then h=1; fi`)
	line(`if [ -s %s ]; then d=$(cksum < %s 2> /dev/null) || d=; fi`, carried, carried)
	if session.Replaces {
		// A COPY CODEX WAS CUT OFF IN is replaced by the archive whatever it
		// holds, as Claude Code's is ([claudeSessionGate]).
		line(`if [ -n "$h" ] && [ -s %s ]; then h=; fi`, carried)
	} else {
		line(`if [ -n "$h" ] && [ -n "$d" ] && ! grep -qxF "$sid $d" %s 2> /dev/null; then h=; fi`,
			q(paths.SessionDigests()))
	}
	// THE BOX'S RELEASE, for the copy it holds as for an archive, held as the
	// engine's checks hold it ([Codex.Continues], [Codex.continuesInPlace]):
	// n, the bare release the runner's `codex --version` printed
	// ([codexReleaseParse]); none continues nothing, nor one not exactly
	// [codexCarryRelease], older or newer.
	line(`if [ -z "$h" ] && [ ! -s %s ]; then w='it is not in this box, and no archive of it was carried here'`, carried)
	line(`elif [ -z "$n" ]; then w=%s`, q(codexNoRelease))
	line(`elif [ "$n" != %s ]; then w="%s"`, codexCarryRelease, fmt.Sprintf(codexBoxRefused, "Codex $n", codexCarryRelease))
	line(`elif [ -z "$h" ]; then`)
	line(`  if ! command -v tar > /dev/null 2>&1 || ! command -v gzip > /dev/null 2>&1 || ! command -v find > /dev/null 2>&1; then w='this box has no tar, gzip and find to restore its archive with'`)
	line(`  elif ! { %s; }; then w='its archive could not be restored'`, codexRestore(paths, session.ID))
	// CONTINUED ONLY ONCE ITS DIGEST IS RECORDED and read back, for the reason
	// Claude Code's restore is ([claudeSessionGate]).
	line(`  elif ! { %s; }; then w=%s`, recordDigest(paths, "sid"), q(restoreDigestUnrecorded))
	line(`  fi`)
	line(`  rm -rf %s`, q(paths.SessionStaging()))
	line(`elif [ -n "$z" ]; then`)
	line(`  if [ ! -f %s ]; then w=%s`, q(paths.CodexNoteHelper()), q(codexCompressedNoHelper))
	line(`  elif ! { %s; }; then w=%s; fi`, codexMaterialize(paths, `"$sid"`), q(codexCompressedUnread))
	line(`fi`)
	line(`rm -f %s`, carried)
	line(`if [ -z "$w" ]; then`)
	// A ROLLOUT CUT OFF MID-LINE is cut back to its last whole line. Codex
	// passes a fragment over and writes on past it (measured), but the
	// fragment stays in the file, and a pack copies whole lines alone: cut
	// here, the box's copy and every archive of it agree. Torn is where the
	// last byte is no newline, as wc counts it ([claudeSessionGate]'s torn).
	line(`  rf=$(%s)`, codexRolloutPath(paths, session.ID))
	line(`  %s`, tornCut())
	line(`  [ -z "$rf" ] || torn "$rf"`)
	// A COPY A PERSON MOVED GOES BACK TO THE PATH CODEX GAVE IT, and where they
	// put it becomes a link to it, as in a restore ([codexReplaced]). NEVER THE
	// OTHER WAY ROUND: a resume through a link records the path it leads to
	// (measured on 0.171.0), so Codex would refuse a copy moved on or put back
	// after. A file already there is left, and a link that cannot be made is
	// passed over.
	line(`  pf=$rf; %s`, codexMemberOf())
	line(`  if [ -n "$pm" ]; then pm=%s/$pm; if [ -L "$pm" ] || [ ! -e "$pm" ]; then { mkdir -p "${pm%%/*}" && mv -f "$rf" "$pm" && { to=%s && ln -s "$to" "$rf" || :; rf=$pm; }; } 2> /dev/null; fi; fi`,
		q(paths.CodexSessions()), codexReal("pm"))
	// SO DOES EACH PATH A LAUNCH HAD CODEX READ THE THREAD AT for the seat's
	// memory ([codexRememberedPlaced]), which its database names for good: linked
	// to the file itself, whatever place it was linked to before.
	line(`  %s`, codexKnownPaths(paths))
	// THE RUN'S OWN STANDING INSTRUCTIONS, in place of the ones the rollout
	// replays: Codex hands a resumed thread's model the developer message its
	// first turn recorded, whatever config.toml or thread/resume now says
	// (measured on 0.171.0), so the helper rewrites it (codex-renew). A box
	// that cannot starts a session of its own, never one on an earlier text.
	rh := q(paths.CodexNoteHelper())
	line(`  if [ ! -f %s ]; then w=%s`, rh, q(codexRenewNoHelper))
	line(`  elif ! { chmod 700 %s && %s -adapter codex-renew -config %s -rollout "$rf" < /dev/null; }; then w=%s; fi`,
		rh, rh, q(paths.CodexRenew()), q(codexRenewFailed))
	line(`fi`)
	line(`if [ -z "$w" ]; then`)
	if rewired {
		line(`  rm -f %s`, q(paths.CodexConfigFresh()))
	}
	b.WriteString(codexIndented(codexInstallConfig(paths, paths.CodexConfig())))
	line(`else`)
	line(`  sid= k=no`)
	line(`  printf '%%s%%s\n' %s "$w" >&2`, q("crewlet: this run was asked to continue the Codex session "+
		session.ID+", and starts a new session instead: "))
	// A NEW SESSION IS HANDED THE BRIEF WRITTEN FOR ONE where the run was
	// given it ([sandbox.RunRequest.FreshBrief]), and, where it was wired for
	// one ([sandbox.RunRequest.FreshWiring]), the configuration whose bridge
	// token tells the bridge it started its own: never the continued
	// session's token, whose skill guard it would be held to.
	line(`  [ ! -s %s ] || exec < %s`, q(paths.FreshBrief()), q(paths.FreshBrief()))
	config := paths.CodexConfig()
	if rewired {
		line(`  rm -f %s`, q(paths.CodexConfig()))
		config = paths.CodexConfigFresh()
	}
	b.WriteString(codexIndented(codexInstallConfig(paths, config)))
	line(`fi`)
	return b.String()
}

// codexKnownPaths is the shell that links each path a launch had Codex read the
// thread in sid at ([codexRememberedPlaced]) to the real path of rf, its rollout
// ([codexReal]), where there is one.
func codexKnownPaths(paths Paths) string {
	return fmt.Sprintf(`[ -z "$rf" ] || ! to=%[4]s || cat %[1]s/%[2]s 2> /dev/null | while IFS= read -r pm; do case "$pm" in %[3]s"$sid".jsonl) pm=%[1]s/$pm; if [ -L "$pm" ] || [ ! -e "$pm" ]; then { mkdir -p "${pm%%/*}" && ln -sf "$to" "$pm"; } 2> /dev/null || :; fi;; esac; done`,
		shellword.Quote(paths.CodexSessions()), codexRememberedPlaced, codexRolloutDays+codexRolloutHead, codexReal("rf"))
}

// The reasons a continued Codex session is not renewed to the run's standing
// instructions ([codexSessionGate]), which its run's record says.
const (
	codexRenewNoHelper = "this box has no note helper for its machine, which renews the standing instructions " +
		"its rollout replays to this run's"
	codexRenewFailed = "its rollout's standing instructions could not be renewed to this run's"
)

// The reasons a session whose rollout a person's Codex compressed is not
// continued ([codexSessionGate]) or packed ([codexPack]).
const (
	codexCompressedNoHelper = "its rollout was compressed by the person's Codex, and this box has no note " +
		"helper for its machine to write it plain"
	codexCompressedUnread = "its rollout was compressed by the person's Codex and could not be written plain"
)

// codexInstallConfig writes config over [Paths.CodexLiveConfig], through a
// link as the home keeps it, ending the run before Codex starts where it
// cannot: a run on no configuration, or on another session's, is one the
// bridge cannot tell apart.
func codexInstallConfig(paths Paths, config string) string {
	q := shellword.Quote
	return fmt.Sprintf("mkdir -p %s && cat %s > %s && rm -f %s || { echo 'crewlet: the Codex configuration of the run could not be installed, so the run does not start' >&2; exit 1; }\n",
		q(paths.CodexHome()), q(config), q(paths.CodexLiveConfig()), q(config))
}

// codexIndented is lines, each indented by two spaces, as a branch of an if.
func codexIndented(lines string) string {
	return "  " + strings.ReplaceAll(strings.TrimSuffix(lines, "\n"), "\n", "\n  ") + "\n"
}

// codexRestore is the restore of a carried archive of thread: unpacked in
// staging, its one member required to be a plain file, the directory it goes to
// made, every rollout of the thread under sessions/ removed, compressed ones and
// links too, and the member moved to its own path LAST, so a box that holds it
// holds it whole and one that cannot make its directory keeps the copy it had.
// THE PATH IS THE ONE CODEX GAVE IT, and each one a copy was at becomes a link to
// it ([codexReplaced]).
func codexRestore(paths Paths, thread string) string {
	q := shellword.Quote
	in := q(paths.SessionStaging() + "/in")
	name := codexRolloutHead + q(thread+".jsonl")
	return strings.Join([]string{
		"rm -rf " + q(paths.SessionStaging()),
		"mkdir -p " + in + " " + q(paths.CodexSessions()),
		"tar -xzf " + q(paths.SessionCarried()) + " -C " + in + " < /dev/null > /dev/null 2>&1",
		"pm= && for pf in " + in + "/" + codexRolloutDays + name +
			`; do if [ -f "$pf" ] && [ ! -L "$pf" ]; then pm=${pf#` + in + `/}; fi; done`,
		`[ -n "$pm" ]`,
		"pf=" + q(paths.CodexSessions()) + `/"$pm"`,
		`mkdir -p "${pf%/*}"`,
		"to=" + codexReal("pf"),
		shellword.OverFound("find "+q(paths.CodexSessions())+" \\( -type f -o -type l \\) \\( -name "+q("rollout-*-"+thread+".jsonl")+
			" -o -name "+q("rollout-*-"+thread+".jsonl.zst")+" \\) -print0", "sh -c "+q(codexReplaced)+` _ "$to"`),
		"mv " + in + `/"$pm" "$pf"`,
	}, " && ")
}

// codexReal is the shell word for the path of the file $name holds, every link
// to its directory followed: what a link to a rollout is written with. Written
// through the box's own home, one in a `.codex` linked out of it would lead
// nowhere once that home is gone, in a directory that stays. Assigned, it fails
// where the directory cannot be entered.
func codexReal(name string) string {
	return `$(cd -P "${` + name + `%/*}" && pwd -P)/${` + name + `##*/}`
}

// codexReplaced removes each rollout after its first argument, the real path
// one is restored to ([codexReal]), and leaves a link to it there, under the
// plain name where the rollout was compressed. THE BOX'S CODEX OPENS THE PATH
// ITS OWN DATABASE NAMES, and refuses a paginated thread whose file is gone from
// it rather than look for another: the path Codex gave the file or, where Codex
// first saw it in a directory of the person's own, that one, which no name
// tells. Codex opens a link its database names, and its list and compression
// pass links over (measured on 0.171.0 and 0.179.0), as every reader here does
// (`-type f`), so the thread stays one file. An earlier link is made anew, so
// none is left stale; one that cannot be made is passed over, as the copy is
// gone by then.
var codexReplaced = `to=$1; shift; for f; do at=${f%.zst}; rm -f "$f" || exit 1; [ "` + codexReal("at") +
	`" = "$to" ] || ln -sf "$to" "$at" 2> /dev/null || :; done`
