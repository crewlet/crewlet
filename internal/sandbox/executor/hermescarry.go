package executor

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A HERMES SESSION CARRIED BETWEEN BOXES is the session's rows of Hermes's
// SQLite store, as TEXT: the archive is a gzipped tar of ONE member,
// [hermesArchiveMember], JSON lines holding the store's schema and the
// session's rows with its compaction lineage ([hermesCarryScript]), and a
// restore builds a new store from them, the full-text index refilled by the
// store's own triggers. Text, because the scrub rewrites a member's text and
// would break a database file's pages. Measured on 0.23.3: a restored store
// resumes the session with its whole history, in another home.

// The capabilities the carry gives [Hermes], held at compile time.
var (
	_ carrier         = Hermes{}
	_ saver           = Hermes{}
	_ resumer         = Hermes{}
	_ inPlaceGate     = Hermes{}
	_ recordTrimmer   = Hermes{}
	_ sessionSearcher = Hermes{}
)

//go:embed hermes_carry.py
var hermesCarryScript []byte

// hermesArchiveFormat is the layout a Hermes run packs its session in
// ([hermesArchiveMember]). A change to what is packed is a new format, which a
// box of this build refuses rather than reads. In format 1 the scrub had taken
// out the name of every state_meta row, so nothing restored from one continues.
const hermesArchiveFormat = 2

// hermesArchiveMember is the one member of a Hermes archive.
const hermesArchiveMember = "session.jsonl"

// charges is false: its meter counts nothing ([carrier.charges]).
func (Hermes) charges(string, string) bool { return false }

// Resumes says Hermes continues a session the runner named: `-c <title>`
// continues the session of that title, and its compaction lineage.
func (Hermes) Resumes() bool { return true }

// ArchiveFormat is the layout a Hermes run packs its session in ([carrier]).
func (Hermes) ArchiveFormat() int { return hermesArchiveFormat }

// VersionCommand prints a box's Hermes release ([carrier]).
func (Hermes) VersionCommand() string { return "hermes --version" }

// layout is a Hermes archive's: a gzipped tar of one `.jsonl` member.
func (Hermes) layout() archiveLayout { return archiveTar }

// Continues reports whether a session written by Hermes release writer can be
// continued in a box whose Hermes is release box ([carrier]): only where the
// box continues any session and the writer is as [Hermes.ContinuesWriter]
// holds it.
func (h Hermes) Continues(box, writer string) (bool, string) {
	if ok, why := h.continuesInPlace(box); !ok {
		return false, why
	}
	return h.ContinuesWriter(writer)
}

// continuesInPlace reports whether a box whose Hermes is release box continues
// a session at all, its own copy as much as a carried one ([inPlaceGate]):
// only on exactly [hermesFloor]. Any other, older or newer or none that
// reads, starts fresh, saying which it found.
func (Hermes) continuesInPlace(box string) (bool, string) {
	switch {
	case !releaseReads(box):
		return false, hermesNoRelease
	case box != hermesFloor():
		return false, fmt.Sprintf(hermesBoxRefused, hermesReleaseFound(box), hermesFloor())
	}
	return true, ""
}

// ContinuesWriter reports whether a session Hermes release writer wrote can be
// continued at all ([carrier]): only where the writer is exactly
// [hermesFloor], the release whose store this build reads and writes.
func (Hermes) ContinuesWriter(writer string) (bool, string) {
	if writer != hermesFloor() {
		return false, fmt.Sprintf("the session was written by %s, and only a session Hermes Agent %s wrote "+
			"is continued", hermesReleaseFound(writer), hermesFloor())
	}
	return true, ""
}

// hermesBoxRefused is why a box whose Hermes is not [hermesFloor] continues no
// session, the release found and the one needed: the engine's checks and the
// run's own gate say it alike ([hermesSessionGate]).
const hermesBoxRefused = "this box runs %s, and only Hermes Agent %s continues a session, the box's own " +
	"copy or one carried from another box"

// hermesNoRelease is why a box whose Hermes named no release this build reads
// continues no session.
const hermesNoRelease = "this box's Hermes named no release this build reads, so it continues no session, " +
	"its own copy nor one carried from another box"

// hermesReleaseFound is release as a reason names the Hermes found.
func hermesReleaseFound(release string) string {
	if release == "" {
		return "a Hermes that named no release"
	}
	return "Hermes Agent " + release
}

// Pack packs session now ([carrier]), as the run's script does once Hermes
// exits ([hermesFinish]). Whether Hermes may still be working changes
// nothing: the store is read in its own WAL mode, a consistent snapshot
// beside a writing gateway.
func (Hermes) Pack(paths Paths, session, staged, dest string, _ bool) string {
	return hermesOnDemand(paths, session, staged, dest)
}

// PackSave packs a save of rec's session beside a Hermes that may still be
// working ([saver]), as [Hermes.Pack] does.
func (Hermes) PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error) {
	if !sandbox.ValidSessionID(rec.id) {
		return "", fmt.Errorf("executor: the run names no Hermes session %q, so none is saved", rec.id)
	}
	return hermesOnDemand(paths, rec.id, staged, dest), nil
}

// hermesOnDemand is a pack the engine makes of session outside the run's own
// script: [packNothing] where the box holds nothing of it, [packFailed] where
// no archive was made. The carry script is the one the box's last run wrote.
func hermesOnDemand(paths Paths, session, staged, dest string) string {
	return "sid=" + shellword.Quote(session) + " packed=\n" + hermesCarryAlone(paths) +
		hermesPack(paths, staged, dest, fmt.Sprintf("exit %d", packNothing)) +
		fmt.Sprintf("[ -n \"$packed\" ] || exit %d\n", packFailed)
}

// hermesFinish defines the script's `finish`, run once Hermes and its gateway
// have stopped, on the run's own end and a teardown's alike: the session
// packed over [Paths.SessionCapture] ([hermesPack]), trimmed by the box's
// release, n ([trimRelVar]). Nothing to pack is said nowhere; a failed pack is
// said on the error stream, and the run's status is never the pack's.
func hermesFinish(paths Paths) string {
	return "finish() {\npacked= " + trimRelVar + "=$n\n" +
		hermesPack(paths, paths.SessionStaging(), paths.SessionCapture(), ":") + "}\n"
}

// hermesPack is ONE PACK, the run's script's, a pack on demand and a save
// alike, at the bounds a take keeps ([trimAt]): [hermesPackAt].
func hermesPack(paths Paths, staged, dest, nothing string) string {
	return hermesPackAt(paths, staged, dest, nothing, trimAt())
}

// hermesPackAt is a pack trimmed past at: the session titled sid dumped by
// the carry script ([hermesCarryRun]) under [hermesArchiveMember] with the
// launch it was created under, trimmed ([trimStaged], [trimPacked]), tarred
// and gzipped in staged, its digest recorded ([packDigest]) and moved over
// dest, its trim said beside it ([trimMarked]); packed=1 where it was. nothing
// is the shell run where the store holds no session of that title.
func hermesPackAt(paths Paths, staged, dest, nothing string, at trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	in, member := q(staged+"/in"), q(staged+"/in/"+hermesArchiveMember)
	capture, errs := q(staged+"/capture"), q(staged+"/error")
	repack := fmt.Sprintf(`tar -czf %s -C %s %s < /dev/null > /dev/null 2>> %s`, capture, in, hermesArchiveMember, errs)
	line(`pe=0`)
	line(`case "$sid" in ''|*[!A-Za-z0-9_-]*) pe=3;; esac`)
	line(`if [ "$pe" = 0 ] && ! [ -s %s ]; then pe=3; fi`, q(paths.HermesStateDB()))
	line(`if [ "$pe" = 0 ]; then`)
	line(`  if command -v tar > /dev/null 2>&1 && command -v gzip > /dev/null 2>&1; then`)
	line(`    rm -rf %[1]s; mkdir -p %[2]s || pe=1`, q(staged), q(staged+"/in"))
	line(`    [ "$pe" != 0 ] || case "$(hcarry dump %[1]s "$sid" %[2]s"$sid" %[3]s/%[4]s)" in "crewlet-carry ok") ;; "crewlet-carry none") pe=3;; *) pe=1; cp %[5]s %[6]s 2> /dev/null;; esac`,
		q(paths.HermesStateDB()), q(paths.HermesPolicy("")), q(staged+"/in"), hermesArchiveMember,
		q(paths.HermesCarryErrors()), q(staged+"/error"))
	line(`    if [ "$pe" = 0 ]; then if %[1]s && %[2]s && %[3]s && %[4]s && %[5]s && mv -f %[6]s %[7]s; then packed=1; %[8]s; else pe=1; fi; fi`,
		trimStaged(Hermes{}, at, member), repack, trimPacked(Hermes{}, at, member, staged, repack),
		packDigest(paths, "sid", staged), packUnmark(dest), capture, q(dest),
		trimMarked(dest)+"; "+wholeKept(paths, "sid", staged, dest))
	line(`    [ "$pe" = 0 ] || [ "$pe" = 3 ] || echo "crewlet: the session $sid was not packed to be continued in another box: $(cat %s 2> /dev/null)" >&2`,
		errs)
	line(`    rm -rf %s`, q(staged))
	line(`  else`)
	line(`    echo 'crewlet: this box has no tar and gzip, so the session was not packed to be continued in another box' >&2`)
	line(`  fi`)
	line(`fi`)
	line(`if [ "$pe" = 3 ]; then %s; fi`, nothing)
	return b.String()
}

// trimRelease is the release Hermes's trim was measured on ([trimmer]): the
// one whose sessions it continues ([hermesFloor]).
func (Hermes) trimRelease() string { return hermesFloor() }

// trimRecord is the carry script's trim of the dump at src into dst
// ([hermesCarryScript]): every line but a session's inactive message rows
// below its newest active compaction summary, which 0.23.3's resume never
// loads, each settled admission's stored result slimmed of its copies of the
// turn's transcript as Hermes's own retirement slims one (measured: a resume
// of the trimmed dump sent the requests a resume of the whole one did;
// docs/concepts/code-sandbox.md). True only where it left a row out.
func (Hermes) trimRecord(src, dst string) string {
	return fmt.Sprintf(`[ "$(hcarry trim %s %s)" = 'crewlet-carry ok' ]`, src, dst)
}

// hermesSessionGate is the part of a run's script that names the session its
// Hermes runs in, as sid, whether it is the one asked to continue, as k, and
// why not, as w; and installs the run's overlay. The script creates sid where
// k is no (`--create-if-missing`) and continues it where k is yes: only on a
// box whose Hermes (n) is exactly [hermesFloor], in the session its box HOLDS
// ([Paths.HermesSessions]) unless a carried archive holds what the copy does
// not (a digest not among [Paths.SessionDigests]) or Hermes was cut off in it
// ([Session.Replaces]), when the archive is RESTORED ([hermesRestore]); only
// under the launch and model route Hermes froze with it ([hermesPolicy],
// `route`), once it holds the run's own standing instructions (`renew`), and
// while its client can load its history (`live`); refused is history_too_large
// where not ([Hermes.resumeRefusal]).
func hermesSessionGate(req sandbox.RunRequest, session Session, paths Paths, rewired bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	// THE LAUNCH KEPT AS IT STARTS, not once it exits, so a session whose
	// first launch was cut off still continues under it.
	keep := fmt.Sprintf(`printf '%%s%%s\n' %s "$PWD" > %s"$sid"`, q(hermesPolicy(req)), q(paths.HermesPolicy("")))
	if !session.Continues {
		line(`sid=%s k=no w= refused=`, q(session.ID))
		line(`%s`, keep)
		b.WriteString(hermesInstallOverlay(paths, paths.HermesOverlayStaged(), directHosts(req), hermesGuarded(req)))
		return b.String()
	}
	carried := q(paths.SessionCarried())
	line(`sid=%s k=yes w= refused= h= d=`, q(session.ID))
	line(`if grep -q "^$sid " %s 2> /dev/null && [ -s %s ]; then h=1; fi`, q(paths.HermesSessions()), q(paths.HermesStateDB()))
	line(`if [ -s %s ]; then d=$(cksum < %s 2> /dev/null) || d=; fi`, carried, carried)
	if session.Replaces {
		line(`if [ -n "$h" ] && [ -s %s ]; then h=; fi`, carried)
	} else {
		line(`if [ -n "$h" ] && [ -n "$d" ] && ! grep -qxF "$sid $d" %s 2> /dev/null; then h=; fi`,
			q(paths.SessionDigests()))
	}
	line(`if [ -z "$h" ] && [ ! -s %s ]; then w='it is not in this box, and no archive of it was carried here'`, carried)
	line(`elif [ -z "$n" ]; then w=%s`, q(hermesNoRelease))
	line(`elif [ "$n" != %s ]; then w="%s"`, hermesFloor(), fmt.Sprintf(hermesBoxRefused, "Hermes Agent $n", hermesFloor()))
	line(`elif [ -z "$h" ]; then`)
	line(`  if ! command -v tar > /dev/null 2>&1 || ! command -v gzip > /dev/null 2>&1; then w='this box has no tar and gzip to restore its archive with'`)
	line(`  elif ! { %s; }; then w='its archive could not be restored'`, hermesRestore(paths))
	line(`  elif ! { %s; }; then w=%s`, recordDigest(paths, "sid"), q(restoreDigestUnrecorded))
	line(`  fi`)
	line(`  rm -rf %s`, q(paths.SessionStaging()))
	line(`fi`)
	line(`rm -f %s`, carried)
	// THE LAUNCH HERMES FROZE WITH THE SESSION: a resume naming another model,
	// effort or round cap, or from another working directory, is refused or
	// runs in the old one (measured on 0.23.3), so it starts a session of its own.
	line(`if [ -z "$w" ] && [ ! -f %s"$sid" ]; then w='no launch of it was kept to continue it under'; fi`,
		q(paths.HermesPolicy("")))
	line(`if [ -z "$w" ] && [ "$(cat %s"$sid" 2> /dev/null)" != "$(printf '%%s%%s' %s "$PWD")" ]; then w='its launch (model, effort, round cap or working directory) is not the one Hermes froze with the session'; fi`,
		q(paths.HermesPolicy("")), q(hermesPolicy(req)))
	// THE MODEL ROUTE HERMES FROZE, which a resume keeps whatever the box's
	// configuration says (measured on 0.23.3), so a continued session would
	// keep a route its entry no longer names.
	line(`if [ -z "$w" ]; then case "$(hcarry route %s "$sid" %s)" in 'crewlet-carry ok') ;; 'crewlet-carry moved') w='its model route (provider, base URL or model) is not the one Hermes froze with the session';; *) w='the model route Hermes froze with the session could not be read';; esac; fi`,
		q(paths.HermesStateDB()), q(req.Model))
	// THE RUN'S OWN STANDING INSTRUCTIONS, in place of the ones Hermes froze
	// with the session (measured on 0.23.3: the resume then carries them).
	line(`if [ -z "$w" ] && [ "$(hcarry renew %s "$sid" %s)" != 'crewlet-carry ok' ]; then w='its standing instructions could not be renewed to this run'"'"'s'; fi`,
		q(paths.HermesStateDB()), q(paths.HermesSystem()))
	// A HISTORY ITS CLIENT CANNOT LOAD starts fresh on the fresh brief, which
	// hands the summary: 0.23.3's gateway answers a resume with every live row
	// in one frame its client caps at 8 MiB, and never drops a live row to fit
	// it. Hermes's own compaction (session.mutate compress,
	// gateway/session_mutation_compress.py) is not run instead: only a client
	// attaching past the CLI reaches it, and it is a model call the engine does
	// not record, sent the whole live history, past most models' windows at this
	// size. Counted never low (`live`); a history it cannot count is resumed,
	// and a resume Hermes refuses retires it ([sandbox.Result.ResumeRefused]).
	if bound := (Hermes{}).ResidentPeak().ResumesUpTo; bound > 0 {
		line(`if [ -z "$w" ]; then hl=$(hcarry live %s "$sid" %d); case "$hl" in 'crewlet-carry over '[0-9]*) refused=%s w="its history is ${hl#crewlet-carry over } bytes as Hermes resumes it, past the %d its client is let load in one frame, and Hermes drops no live row to fit it";; esac; fi`,
			q(paths.HermesStateDB()), bound, q(string(Hermes{}.resumeRefusal())), bound)
	}
	line(`if [ -z "$w" ]; then`)
	if rewired {
		line(`  rm -f %s`, q(paths.HermesOverlayFresh()))
	}
	b.WriteString(codexIndented(hermesInstallOverlay(paths, paths.HermesOverlayStaged(), directHosts(req), hermesGuarded(req))))
	line(`else`)
	line(`  sid=%s k=no`, q(session.Fresh))
	line(`  %s`, keep)
	line(`  printf '%%s%%s\n' %s "$w" >&2`, q("crewlet: this run was asked to continue the Hermes session "+
		session.ID+", and starts a new session instead: "))
	// THE FRESH BRIEF TOLD UNDER THE VERDICT THIS GATE STAMPS: history_too_large's
	// where it refused the session, restore_failed's otherwise
	// ([sandbox.RunRequest.RefusedBrief]).
	line(`  if [ -n "$refused" ] && [ -s %[1]s ]; then exec < %[1]s; elif [ -s %[2]s ]; then exec < %[2]s; fi`,
		q(paths.RefusedBrief()), q(paths.FreshBrief()))
	overlay := paths.HermesOverlayStaged()
	if rewired {
		line(`  rm -f %s`, q(paths.HermesOverlayStaged()))
		overlay = paths.HermesOverlayFresh()
		b.WriteString(codexIndented(hermesFreshRoutes(req, paths)))
	}
	b.WriteString(codexIndented(hermesInstallOverlay(paths, overlay, directHosts(req), hermesGuarded(req))))
	line(`fi`)
	return b.String()
}

// hermesFreshRoutes hands the plugin of a continued run that started a session
// of its own the notes and skill-load routes under the job's other token, as
// the gate hands Hermes that token's overlay.
func hermesFreshRoutes(req sandbox.RunRequest, paths Paths) string {
	q := shellword.Quote
	var b strings.Builder
	move := func(fresh, url string) {
		fmt.Fprintf(&b, "mv -f %s %s || { echo 'crewlet: the new session could not be wired to its seat, so the run does not start' >&2; exit 1; }\n",
			q(fresh), q(url))
	}
	if req.Steer.Set() {
		move(paths.HermesNotesURLFresh(), paths.HermesNotesURL())
	}
	if len(req.Skills) > 0 {
		move(paths.HermesSkillsURLFresh(), paths.HermesSkillsURL())
	}
	return b.String()
}

// hermesInstallOverlay writes the run's managed scope from overlay: the box's
// own (`/etc/hermes`, which HERMES_MANAGED_DIR hides) with overlay's keys over
// it, through Hermes's own loader, and its .env stating NO_PROXY and no_proxy
// with hosts ([directHosts]), which Hermes loads last; what a save dropped of the
// home's own is stated again, and said ([Paths.HermesLastWord]). The run ends before
// Hermes starts where the overlay cannot be installed, or where Hermes would not
// run its servers as written (the carry script's `servers`), saying why. On guarded, Crewlet's own servers, a switch off, a
// tool filter or a header is left to [hermesGuard]. An answer the check cannot
// read refuses nothing, and is said ([hermesUnchecked]). Why: code-sandbox.md, "The box's Hermes must run the
// run's servers as the overlay writes them".
func hermesInstallOverlay(paths Paths, overlay string, hosts, guarded []string) string {
	q := shellword.Quote
	names, _ := json.Marshal(guarded) // names always marshal
	return fmt.Sprintf("ho=$(hcarry overlay %[1]s %[2]s %[3]s %[7]s); case \"$ho\" in 'crewlet-carry ok') ;; 'crewlet-carry unasked') %[5]s;;\n"+
		"'crewlet-carry short '?*) unchecked \"${ho#crewlet-carry short }\";;\n"+
		"*) echo 'crewlet: the Hermes overlay of the run could not be installed, so the run does not start' >&2; exit 1;; esac\n"+
		"hs=$(hcarry servers %[1]s %[4]s); case \"$hs\" in 'crewlet-carry refused '?*) printf 'crewlet: %%s, so the run does not start\\n' \"${hs#crewlet-carry refused }\" >&2; exit 1;; %[6]s esac\n"+
		"rm -f %[1]s\n", q(overlay), q(paths.HermesManaged()), q(strings.Join(hosts, ",")), q(string(names)), hermesPlatformsUnasked,
		hermesUnchecked("hs", "whether Hermes Agent runs the run's MCP servers as the run wrote them was not checked"),
		q(paths.HermesLastWord()))
}

// hermesUnchecked is the rest of a `case` on the carry script's answer in the
// shell variable answer: nothing on `ok`; a `short` answer's sentences said
// ([hermesCarryRun]'s `unchecked`), which name what was not checked and why;
// and where Hermes gave no answer, failed. The run goes on.
func hermesUnchecked(answer, failed string) string {
	return fmt.Sprintf(`'crewlet-carry ok') ;; 'crewlet-carry short '?*) unchecked "${%s#crewlet-carry short }";; *) unchecked %s;;`,
		answer, shellword.Quote(failed+" (Hermes Agent gave no answer)"))
}

// hermesUncheckedMax bounds what the session record's `unchecked` line holds,
// in bytes: the sentences of a box whose Hermes moved most of what a launch
// reads. The log's reader cuts it again ([sandbox.BoundFellBack]).
const hermesUncheckedMax = 2 << 10

// hermesRestore is the restore of a carried archive of session sid: unpacked in
// staging, its one member required to be a plain file, the box's gateway
// stopped, and the store made to hold it by the carry script's `reseat`: in
// place, in one transaction, where the store holds searched sessions to keep
// ([Paths.HermesSearchedHeld]), else a NEW store built beside the old and moved
// over it LAST, in the script's crash-safe order (swapped), so a box that holds
// it holds it whole; the restored session indexed.
func hermesRestore(paths Paths) string {
	q := shellword.Quote
	in := paths.SessionStaging() + "/in"
	from := in + "/" + hermesArchiveMember
	return strings.Join([]string{
		"rm -rf " + q(paths.SessionStaging()),
		"mkdir -p " + q(in) + " " + q(paths.HermesHome()),
		"tar -xzf " + q(paths.SessionCarried()) + " -C " + q(in) + " < /dev/null > /dev/null 2>&1",
		"[ -f " + q(from) + " ]",
		"[ ! -L " + q(from) + " ]",
		"endgw",
		"rs=$(hcarry reseat " + q(from) + " " + q(paths.HermesStateDB()) + " " + q(paths.HermesPolicy("")) +
			"\"$sid\" \"$sid\" " + q(paths.HermesSearchedHeld()) + ")",
		"case \"$rs\" in 'crewlet-carry ok '?*) rs=${rs#crewlet-carry ok };; *) false;; esac",
		// The store is the archive's alone now: no other session's index line or launch stays.
		"printf '%s %s\\n' \"$sid\" \"$rs\" > " + q(paths.HermesSessions()+".next"),
		"for f in " + q(paths.HermesPolicy("")) + "*; do [ \"$f\" = " + q(paths.HermesPolicy("")) +
			"\"$sid\" ] || rm -f \"$f\"; done",
		"mv -f " + q(paths.HermesSessions()+".next") + " " + q(paths.HermesSessions()),
	}, " && ")
}

// sessionSearch is every session: Hermes's session_search reads all its store
// holds, so a run's store holds the seat's other sessions beside its own
// ([hermesSearched]).
func (Hermes) sessionSearch(*sandbox.HarnessMemory, map[string]string, string, time.Time) sandbox.SessionSearch {
	return sandbox.SessionSearch{}
}

// searchesWriter binds a searched session to the releases a continued one is
// bound to: it is taken into the store as rows of its schema.
func (h Hermes) searchesWriter(writer string) bool {
	ok, _ := h.ContinuesWriter(writer)
	return ok
}

// hermesSearched is the part of a run's script, once the session gate has
// settled sid and k, that leaves the store holding sid's tree where k is yes
// (none where no) and the sessions of each archive handed
// ([Paths.SessionSearched]), named by its session id, AND NO OTHER: the carry
// script's `search`, under [hermesFloor]'s schema alone. The store keeps what
// it took in between runs, named with each archive's digest at
// [Paths.HermesSearchedHeld], so a run takes in only what is new or changed
// and deletes only what is no longer handed and an earlier run's own
// sessions, with every row naming them. Each one not taken, with why, is
// in srch for the run's record, and a delete the store refused in srchun. A
// store it cannot make so is said, and left as the gate made it. Why:
// code-sandbox.md, "Hermes searches the seat's other sessions".
func hermesSearched(paths Paths, searched []sandbox.SearchedSession) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	in, out, floor := q(paths.SessionStaging()+"/searched"), q(paths.HermesSearched()), hermesFloor()
	line(`srch= srchun=; rm -rf %[1]s %[2]s; mkdir -p %[1]s`, in, out)
	for i, s := range searched {
		at := q(paths.SessionSearched(i))
		line(`[ ! -f %[1]s ] || mv -f %[1]s %[2]s`, at, q(paths.SessionStaging()+"/searched/"+s.Archive.SessionID))
	}
	line(`if [ "$n" != %s ]; then`, q(floor))
	line(`  for f in %s/*; do [ ! -e "$f" ] || srch="$srch ${f##*/}:%s"; done`, in, executorkeep.SearchedBoxRelease)
	line(`  [ -z "$srch" ] || echo "crewlet: this box runs Hermes Agent $n, and the seat's other sessions are taken into its store under %s's schema alone, so this run's session_search finds none of them" >&2`, floor)
	line(`else`)
	line(`  t=; [ "$k" != yes ] || t=$sid`)
	// Nothing handed and no store: nothing to add or drop, so no interpreter starts.
	line(`  if [ -e %s ] || [ -n "$(ls -A %s)" ]; then`, q(paths.HermesStateDB()), in)
	line(`    case "$(hcarry search %s "$t" %s %s %s)" in 'crewlet-carry ok '[0-9]*) ;; *) echo "crewlet: the seat's other sessions could not all be added to the Hermes store, so this run's session_search finds only what the store holds: $(tail -n 1 %s 2> /dev/null)" >&2;; esac`,
		q(paths.HermesStateDB()), in, q(paths.HermesSearchedHeld()), out, q(paths.HermesCarryErrors()))
	line(`  fi`)
	line(`  [ ! -f %s ] || srch=$(sed -n 's/^skipped \([A-Za-z0-9_-]*\) \([a-z_]*\)$/\1:\2/p' %s | tr '\n' ' ')`, out, out)
	line(`  [ ! -f %s ] || srchun=$(sed -n 's/^unremoved //p' %s | head -n 1 | cut -c1-%d)`, out, out, searchUnremovedMax)
	line(`  [ -z "$srchun" ] || echo "crewlet: the sessions of the Hermes store this run neither continues nor was handed could not be deleted, so it was built again from this run's session: $srchun" >&2`)
	line(`  for f in %s/*; do [ ! -e "$f" ] || srch="$srch ${f##*/}:%s"; done`, in, executorkeep.SearchedNotTaken)
	index := q(paths.HermesSessions())
	line(`  { [ "$k" != yes ] || grep "^$sid " %[1]s 2> /dev/null; } > %[1]s.next; mv -f %[1]s.next %[1]s`, index)
	policy := q(paths.HermesPolicy(""))
	line(`  for f in %[1]s*; do [ "$f" = %[1]s"$sid" ] || rm -f "$f"; done`, policy)
	line(`fi`)
	line(`rm -rf %s`, in)
	return b.String()
}

// searchUnremovedMax bounds the reason a run's record gives for a delete its
// store refused ([hermesSearched]): a KiB, executorkeep.UnkeptReasonMaxBytes,
// which the collected record holds it to again.
const searchUnremovedMax = executorkeep.UnkeptReasonMaxBytes

// hermesCarryRun defines the script's `hcarry`: the carry script run under
// Hermes's own interpreter, through its launcher's --run-module, since it
// reads Hermes's own modules and a python3 on a box's PATH need not be
// Hermes's (the 0.23.3 image's is, measured). The launcher runs modules, so the
// script goes through the standard library's cProfile, whose output is
// discarded; it keeps no exit status, so the answer is the last line printed.
//
// And `unchecked`, which says on the run's error stream what a launch could not
// check or loses, and keeps it in $unc for the session record: nobody reads the
// error stream of a run that succeeds.
func hermesCarryRun(paths Paths) string {
	return "unc=\nunchecked() { printf 'crewlet: %s\\n' \"$1\" >&2; unc=\"$unc${unc:+; }$1\"; }\n" +
		fmt.Sprintf("hcarry() { CREWLET_HERMES_OWN_HOME=\"$hhown\" hermes --run-module cProfile -o /dev/null %s \"$@\" < /dev/null 2> %s | tail -n 1; }\n",
			shellword.Quote(paths.HermesCarry()), shellword.Quote(paths.HermesCarryErrors()))
}

// hermesLauncherRefusal is the script's answer to its first call through the
// launcher failing with no word of the carry script's: it ends the run, naming the
// `hermes` found, where that one runs no module. An install from a checkout has two,
// its virtual environment's own and the launcher Hermes writes, and only the second
// does; `--version` tells them not apart (measured on 0.23.3 and 1.0.8). JUDGED BY
// RUNNING ONE, `this` for the words no other answer holds, never by a path, and only
// here, so a launch that goes well starts Hermes no more often. The launcher's folder
// is named only where one that runs a module is there.
func hermesLauncherRefusal(paths Paths) string {
	return `hmodule() { "$1" --run-module this < /dev/null 2> /dev/null | grep -q '^The Zen of Python'; }
hlauncher() {
  hf=$(command -v hermes); ! hmodule "$hf" || return 0
  ht=$(readlink -f "$hf" 2> /dev/null)
  hd='the folder of the launcher that ` + "`hermes pm install`" + ` writes'
  for hp in "$hf" "$ht"; do
    hl="${hp%/*}/../../.hermes/bin"
    if [ -x "$hl/hermes" ] && hmodule "$hl/hermes"; then hd=$(cd "$hl" && pwd); break; fi
  done
  hs=$(tail -n 3 ` + shellword.Quote(paths.HermesCarryErrors()) + ` 2> /dev/null | tr '\n' ' ' | head -c ` + strconv.Itoa(hermesLauncherSaidMax) + `)
  printf 'crewlet: the first hermes on this box'"'"'s PATH, %s%s, does not run a Python module (--run-module), which a run needs%s. It is likely a virtual environment'"'"'s own, not Hermes Agent'"'"'s launcher: put %s first on PATH. The run was refused before Hermes Agent started.\n' "$hf" "$([ "${ht:-$hf}" = "$hf" ] || printf ' (%s)' "$ht")" "${hs:+ (it said: ${hs% })}" "$hd" >&2
  exit 1
}
`
}

// hermesLauncherSaidMax bounds what [hermesLauncherRefusal] quotes of Hermes: its
// three lines on a command it does not know are some hundred and twenty bytes.
const hermesLauncherSaidMax = 300

// hermesCarryAlone is [hermesCarryRun] for a command outside a run's script, under
// the Hermes home the box's last run had: one of the box's own is a directory,
// where any other is a link ([hermesOwnHome]).
func hermesCarryAlone(paths Paths) string {
	return fmt.Sprintf("hhown=; [ -L %[1]s ] || [ ! -d %[1]s ] || { HERMES_HOME=%[1]s; export HERMES_HOME; }\n",
		shellword.Quote(paths.HermesRunHome())) + hermesCarryRun(paths)
}

// hermesCarryAsk runs args of `hcarry` as an exec of its own, on the Hermes the
// run was launched with: in a login shell, whose profile may name the one an
// installer put in the home, the box's own bin directory first ([withBoxBin]),
// and under the run's own home ([hermesCarryAlone]). An exec's own PATH may hold
// none, or another. [hermesCarryAnswer] reads it.
func hermesCarryAsk(paths Paths, args string) string {
	return "sh -lc " + shellword.Quote("PATH="+shellword.Quote(paths.BinDir())+`:"$PATH"; export PATH`+"\n"+
		hermesCarryAlone(paths)+"hcarry "+args)
}

// hermesCarryAnswer is what [hermesCarryAsk] answered: its last line, since the
// profile a login shell reads may print before it.
func hermesCarryAnswer(res sandbox.ExecResult) string {
	return string(lastLine([]byte(strings.TrimSpace(res.Stdout))))
}

// meter is the take's meter of a Hermes archive ([carrier.meter]): no figure.
// This build reads no count or estimate of a Hermes session's next request off
// its archive, as for Kimi Code ([Kimi.meter]); a Hermes run's window is read
// off the plugin's record at collection ([hermesEvents.reportedWindow]).
func (Hermes) meter(context.Context, io.Reader, string, string, *passBudget) (meterReading, error) {
	return meterReading{}, nil
}

// hermesChargeBytes is the fewest bytes a Hermes session's brief is counted at
// a token: one, the most tokens any estimate can make of n bytes, since
// Hermes's own count is not read ([kimiChargeBytes]).
const hermesChargeBytes sandbox.Charge = 1

// sessionTraits is how a relaunch judges a Hermes session, each value the one
// that never under-counts its next request: Hermes compacts at a share of its
// model's window this build does not read before the run (the run reads the
// window after, [hermesEvents.reportedWindow]).
func (Hermes) sessionTraits() sandbox.SessionTraits {
	return sandbox.SessionTraits{CallKeying: sandbox.CallKeyingNone, Charge: hermesChargeBytes}
}
