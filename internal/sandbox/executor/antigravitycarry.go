package executor

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// agyArchiveFormat is the layout an Antigravity CLI run packs its conversation
// in ([agyPackAt]) and restores ([agySessionGate]): one gzipped tar, first
// `conversations/<id>.db`, the conversation's store, which a resume reads
// whole in any home; then, where the box holds it,
// `brain/<id>/.system_generated/logs/transcript.jsonl`, the conversation's
// record, which a resume appends to where it finds it and starts afresh where
// it does not (measured on 1.5.30), and which the engine reads
// ([agyTranscriptMember]); then `crewlet-roots/<id>`, the roots it was ever
// given ([agyGiven]), where the box holds them; then its plan files
// ([sessionPlans]). The scrub rebuilds the store ([storeAside]). A layout an
// older reader cannot read is a new format.
const agyArchiveFormat = 1

// ArchiveFormat is the layout a run packs its conversation in ([carrier]).
func (AntigravityCLI) ArchiveFormat() int { return agyArchiveFormat }

// VersionCommand prints a box's Antigravity CLI release ([carrier]).
func (AntigravityCLI) VersionCommand() string { return "agy --version" }

// layout is a gzipped tar of the conversation's files.
func (AntigravityCLI) layout() archiveLayout { return archiveTar }

// charges is false: its meter counts nothing ([carrier.charges]).
func (AntigravityCLI) charges(string, string) bool { return false }

// meter is the take's meter of an archive ([carrier.meter]): no figure. This
// build reads no count or estimate of a conversation's next request off its
// archive. The archive is left to the caller, which drains it ([startMeter]).
func (AntigravityCLI) meter(context.Context, io.Reader, string, string, *passBudget) (meterReading, error) {
	return meterReading{}, nil
}

// Continues reports whether a conversation release writer wrote can be
// continued in a box of release box ([carrier]): only from [agySupported] to
// it, the one release the runner drives ([exactCarry]).
func (AntigravityCLI) Continues(box, writer string) (bool, string) {
	return exactCarry("Antigravity CLI", agySupported(), box, writer)
}

// ContinuesWriter is [AntigravityCLI.Continues] judged of the writer alone.
func (AntigravityCLI) ContinuesWriter(writer string) (bool, string) {
	return exactWriter("Antigravity CLI", agySupported(), writer)
}

// continuesInPlace is [AntigravityCLI.Continues] judged of the box alone
// ([inPlaceGate]): its script refuses any other release before it starts.
func (AntigravityCLI) continuesInPlace(box string) (bool, string) {
	return exactInPlace("Antigravity CLI", agySupported(), box)
}

// agyConversation is the shell word of the store of the conversation whose id
// the shell variable s holds.
func agyConversation(paths Paths) string {
	return shellword.Quote(paths.AgyConversations()) + `/"$s".db`
}

// agyTranscriptDir is the shell word of the directory the record of the
// conversation "$s" names is written in.
func agyTranscriptDir(paths Paths) string {
	return shellword.Quote(paths.AgyBrain()) + `/"$s"/.system_generated/logs`
}

// agyIDShape is the shell pattern an id the runner reads off its harness
// must not match: anything but a uuid's characters, so no id names a path.
const agyIDShape = `''|*[!0-9a-f-]*`

// agySessionGate is the part of a run's script that names the conversation
// its harness continues (s, empty for one it mints), whether it continues
// the one asked (k) and, where it could not, why (w). As [grokSessionGate]:
// the box's copy is continued unless a carried archive holds what it does
// not (a digest not in [Paths.SessionDigests]), restored once it holds the
// store as a plain file and no link anywhere, its digest recorded; neither,
// the run starts a conversation of its own ([agyFallBack]), as it does for a
// root its start no longer adds ([agyGiven]). Continued after a person's
// reset, its plan files go first ([planDrop]).
func agySessionGate(session Session, paths Paths) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	if !session.Continues {
		line(`s= k=no w= ws= refused=`)
		return b.String()
	}
	carried := q(paths.SessionCarried())
	line(`s=%s k=yes w= ws= refused= h= d=`, q(session.ID))
	line(`case "$s" in %s) w='its id is no conversation id of Antigravity CLI';; esac`, agyIDShape)
	line(`[ -n "$w" ] || { [ -s %[1]s ] && [ ! -L %[1]s ] && h=1; }`, agyConversation(paths))
	line(`if [ -s %s ]; then d=$(cksum < %s 2> /dev/null) || d=; fi`, carried, carried)
	if session.Replaces {
		line(`if [ -n "$h" ] && [ -s %s ]; then h=; fi`, carried)
	} else {
		line(`if [ -n "$h" ] && [ -n "$d" ] && ! grep -qxF "$s $d" %s 2> /dev/null; then h=; fi`,
			q(paths.SessionDigests()))
	}
	line(`if [ -z "$w" ] && [ -z "$h" ]; then`)
	line(`  if [ ! -s %s ]; then w='it is not in this box, and no archive of it was carried here'`, carried)
	line(`  elif ! command -v tar > /dev/null 2>&1 || ! command -v gzip > /dev/null 2>&1; then w='this box has no tar and gzip to restore its archive with'`)
	line(`  elif ! { %s; }; then w='its archive could not be restored'`, agyRestore(paths))
	line(`  elif ! { %s; }; then w=%s`, recordDigest(paths, "s"), q(restoreDigestUnrecorded))
	line(`  fi`)
	line(`  rm -rf %s`, q(paths.SessionStaging()))
	line(`fi`)
	line(`rm -f %s`, carried)
	if session.DropsPlans {
		line(`if [ -z "$w" ]; then %s; fi`, planDrop(AntigravityCLIName, paths))
	}
	return b.String()
}

// agyFallBack is the part of a run's script that starts a conversation of its
// own where the one asked is not continued (w), saying why, its id kept as
// ws: on the brief told under the verdict the script stamps, roots_withheld's
// where it refused the conversation (refused, [agyGiven]) and
// restore_failed's otherwise ([sandbox.RunRequest.RefusedBrief]), and the
// wiring a new session is handed.
func agyFallBack(session Session, paths Paths, rewired bool) string {
	if !session.Continues {
		return ""
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	line(`if [ -n "$w" ]; then`)
	line(`  printf '%%s%%s\n' %s "$w" >&2`, q("crewlet: this run was asked to continue the Antigravity CLI "+
		"conversation "+session.ID+", and starts a new one instead: "))
	line(`  ws=$s s= k=no`)
	line(`  if [ -n "$refused" ] && [ -s %[1]s ]; then p=%[1]s; elif [ -s %[2]s ]; then p=%[2]s; fi`,
		q(paths.AgyRefusedBrief()), q(paths.AgyFreshBrief()))
	if rewired {
		// THE NEW CONVERSATION WIRED TO ITS OWN TOKEN, or not started:
		// [claudeSessionGate]'s reason.
		line(`  st=%s`, q(paths.AgyStageFresh()))
		line(`  if [ -f %s ]; then mv -f %s %s || { echo 'crewlet: the new conversation could not be wired to its notes, so the run does not start' >&2; exit 1; }; fi`,
			q(paths.AgyTakeConfigFresh()), q(paths.AgyTakeConfigFresh()), q(paths.AgyTakeConfig()))
	}
	line(`fi`)
	return b.String()
}

// agyGivenDir is [Paths.AgyGiven]'s name in agy's home, and so in an archive.
const agyGivenDir = "crewlet-roots"

// agyRestartRule is the rule a conversation the script started for a root its
// start no longer adds is told why by ([agyArgs]): no handed rule, each
// `<tag>-<n>.md`, nor the list of what did not load, takes its name.
const agyRestartRule = "crewlet-conversation-restarted.md"

// What a refused resume says ([agyGiven]): no record of its roots, or a root
// its start does not add.
const (
	agyGivenUnrecorded = "no record says which repositories it was given as roots, and Antigravity CLI loads " +
		"every repository a conversation was ever given on each resume"
	agyGivenWithdrawn = "a repository it was given no longer loads its config at this start (its trust was " +
		"withdrawn, or its checkout's config changed or left), and Antigravity CLI loads every repository a " +
		"conversation was ever given on each resume"
)

// agyGiven is the part of a run's script that keeps a resume from loading a
// root its start does not add: 1.5.30 resumes a conversation with every
// `--add-dir` it was ever given, each read as it stands (measured:
// testdata/agy/1.5.30/trust/measured.txt, M6). THE START'S ROOTS ARE WRITTEN
// ONCE, before agy starts ([agyStageRoots]), to a file of the run's own, gn, and
// a run that cannot write them does not start. agygiven names it for the
// conversation ([Paths.AgyGiven]), answering whether the record stands: a resume's before
// agy starts, its roots then holding the record's, and a new one's once agy
// names it ([agyThread]). A conversation continued with a recorded root its
// start does not add (a trust withdrawn, a checkout changed or gone), or with
// no record, is refused (refused, w), and the run starts one of its own, which
// loads exactly its own roots ([agyFallBack]).
func agyGiven(session Session, paths Paths) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	given := q(paths.AgyGiven()) + `/"$s"`
	line(`agygiven() { [ -n "$s" ] && { [ ! -e "$gn" ] || mv -f "$gn" %[1]s; } && [ -f %[1]s ]; }`, given)
	if !session.Continues {
		return b.String()
	}
	line(`if [ "$k" = yes ] && [ -z "$w" ]; then`)
	refused := q(string(AntigravityCLI{}.resumeRefusal()))
	line(`  if [ ! -f %[1]s ] || [ -L %[1]s ]; then refused=%[3]s w=%[2]s`, given, q(agyGivenUnrecorded), refused)
	line(`  else gl=; while IFS= read -r c; do [ -z "$c" ] || grep -qxF -e "$c" "$ch/roots" || gl="$gl ${c##*/}"; done < %s`,
		given)
	line(`    if [ -n "$gl" ]; then refused=%s w=%s; printf 'crewlet: the checkouts the conversation was given that this start does not add:%%s\n' "$gl" >&2; fi`,
		refused, q(agyGivenWithdrawn))
	line(`  fi`)
	line(`fi`)
	return b.String()
}

// agyStagedShape is the shell answering whether v, a variable of a script's, is
// a name [Paths.AgyGivenStaged] may hold: `next.` and sixteen hex digits, so no
// path and no conversation's id. Each digit is listed, a range being the
// locale's.
func agyStagedShape(v string) string {
	return `case $` + v + ` in next.*[!0123456789abcdef]*) false;; next.????????????????) :;; *) false;; esac`
}

// agyStageRoots is the part of a run's script that writes the start's roots
// ([agyRoots]) to a file of the run's own, gn, its name drawn here, and gives a
// resume its record from it ([agyGiven]). THE NAME IS RECORDED BEFORE THE FILE
// IS MADE ([Paths.AgyGivenStaged]), so whatever stops the run, the file goes: by
// its script ([agyRunDir]), else by the clear before the box's next run
// ([AntigravityCLI.stagedGone]). A box killed and then removed has no next
// clear, so its file stays in a directory it shared, a few lines under a name
// no other run takes. A name not drawn whole, or one that is there already,
// starts nothing.
func agyStageRoots(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`gr=next.$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
{ %[1]s && printf '%%s\n' "$gr" > %[2]s && mkdir -p %[3]s && ( set -C; : > %[3]s/"$gr" ) && gn=%[3]s/$gr && cat "$ch/roots" > "$gn" && { [ "$k" != yes ] || agygiven; }; } || { echo 'crewlet: the run could not record which repositories its conversation is given, so it was not started' >&2; exit 1; }
`, "{ "+agyStagedShape("gr")+"; }", q(paths.AgyGivenStaged()), q(paths.AgyGiven()))
}

// stagedGone removes the roots file a run killed outright left ([homeStager]):
// the one [Paths.AgyGivenStaged] names, where that record is a file and the name
// of its shape ([agyStagedShape]); a name of another shape is passed over.
func (AntigravityCLI) stagedGone(p Paths) string {
	at := shellword.Quote(p.AgyGivenStaged())
	return `if [ -f ` + at + ` ] && [ ! -L ` + at + ` ] && IFS= read -r gr < ` + at + ` && { ` + agyStagedShape("gr") +
		`; }; then rm -f -- ` + shellword.Quote(p.AgyGiven()) + `/"$gr" 2> /dev/null; fi`
}

// agyRestore is the restore of a carried archive of the conversation "$s":
// unpacked in staging; its store a plain file and no link anywhere in it,
// since its files are moved into the home and written by the harness; the
// box's copy, its write-ahead log, the record's directory and its roots
// removed; the store moved in, the record and the roots where the archive
// holds them (none, and the resume is refused: [agyGiven]), and its plan
// files over the box's ([planRestore]).
func agyRestore(paths Paths) string {
	q := shellword.Quote
	in := paths.SessionStaging() + "/in"
	logs := agyTranscriptDir(paths)
	return strings.Join([]string{
		"rm -rf " + q(paths.SessionStaging()),
		"mkdir -p " + q(in) + " " + q(paths.AgyConversations()),
		"tar -xzf " + q(paths.SessionCarried()) + " -C " + q(in) + " < /dev/null > /dev/null 2>&1",
		`y=` + q(in) + `/conversations/"$s".db`, `[ -f "$y" ]`, `[ ! -L "$y" ]`,
		`[ -z "$(find ` + q(in) + ` -type l 2> /dev/null)" ]`,
		`rm -f ` + agyConversation(paths) + ` ` + agyConversation(paths) + `-wal ` + agyConversation(paths) + `-shm`,
		`rm -rf ` + logs,
		`mv "$y" ` + agyConversation(paths),
		`t=` + q(in) + `/brain/"$s"/.system_generated/logs/transcript.jsonl`,
		`{ [ ! -f "$t" ] || { mkdir -p ` + logs + ` && mv "$t" ` + logs + `/transcript.jsonl; }; }`,
		`rm -f ` + q(paths.AgyGiven()) + `/"$s"`,
		`g=` + q(in) + `/` + agyGivenDir + `/"$s"`,
		`{ [ ! -f "$g" ] || { mkdir -p ` + q(paths.AgyGiven()) + ` && mv "$g" ` + q(paths.AgyGiven()) + `/"$s"; }; }`,
		planRestore(AntigravityCLIName, paths, q(in)),
	}, " && ")
}

// agyCapture is the part of a run's script that packs its conversation once
// its harness has exited ([agyPackAt]): nothing to pack is said nowhere, a
// failed pack on the error stream, and the run's status is never the pack's.
func agyCapture(paths Paths) string {
	return agyPackAt(paths, packAt{staged: paths.SessionStaging(), dest: paths.SessionCapture()}, trimAt())
}

// agyPackAt packs the conversation "$s" names into at.staged and moves it over
// at.dest, its digest kept ([packDigest]): its store, then its record where
// the box holds it, then its plan files ([agyArchiveFormat]), shed past shed's
// bound ([planShed]); packed=1 where it did. NEVER BESIDE A
// WORKING HARNESS, nor where a write-ahead log is left beside the store (a
// harness killed before it checkpointed): 1.5.30 keeps the store in WAL mode,
// writing the log while it runs and folding it in as it exits (measured), so a
// copy of the store alone then lacks the conversation's last steps, and one
// of both may be torn. Either is said and packs nothing; a save beside a
// working harness folds the log in instead ([agySaveAt]).
func agyPackAt(paths Paths, at packAt, shed trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	capture, errFile := q(at.staged+"/capture"), q(at.staged+"/error")
	db := agyConversation(paths)
	logs := agyTranscriptDir(paths)
	line(`case "$s" in %s) ;; *) if [ -s %s ] && [ ! -L %s ]; then`, agyIDShape, db, db)
	switch {
	case at.working:
		line(`  echo "crewlet: the conversation $s was not packed to be continued in another box: Antigravity CLI is still writing it, and its store cannot be copied whole beside its writer" >&2`)
	default:
		line(`  if [ -s %s-wal ]; then`, db)
		line(`    echo "crewlet: the conversation $s was not packed to be continued in another box: Antigravity CLI ended before it folded its write-ahead log into its store" >&2`)
		line(`  elif command -v tar > /dev/null 2>&1 && command -v gzip > /dev/null 2>&1; then`)
		line(`    set -- conversations/"$s".db`)
		line(`    if [ -f %[1]s/transcript.jsonl ] && [ ! -L %[1]s/transcript.jsonl ]; then set -- "$@" brain/"$s"/.system_generated/logs/transcript.jsonl; fi`, logs)
		b.WriteString(agyGivenMember(paths, "    "))
		b.WriteString(planMembers(AntigravityCLIName, paths, "    "))
		line(`    rm -rf %[1]s; if mkdir -p %[1]s && tar -czf %[2]s -C %[3]s "$@" < /dev/null > /dev/null 2>> %[4]s && %[5]s && %[6]s && %[7]s && mv -f %[2]s %[8]s; then packed=1; %[9]s; else echo "crewlet: the conversation $s was not packed to be continued in another box: $(cat %[4]s 2> /dev/null)" >&2; fi`,
			q(at.staged), capture, q(paths.AgyHome()), errFile, planShed(AntigravityCLIName, paths, shed, at.staged),
			packDigest(paths, "s", at.staged), packUnmark(at.dest), q(at.dest), planShedMarked(at.dest))
		line(`    rm -rf %s`, q(at.staged))
		line(`  else`)
		line(`    echo 'crewlet: this box has no tar and gzip, so the conversation was not packed to be continued in another box' >&2`)
		line(`  fi`)
	}
	line(`fi;; esac`)
	return b.String()
}

// Pack packs session now ([carrier]), as the run's script does once its
// harness exits: [packNothing] where the box holds no store of it,
// [packFailed] where no archive was made, a working harness's among them
// ([agyPackAt]); a save beside a working harness is [AntigravityCLI.PackSave].
func (AntigravityCLI) Pack(paths Paths, session, staged, dest string, working bool) string {
	return "s=" + shellword.Quote(session) + " packed=\n" +
		agyPackAt(paths, packAt{staged: staged, dest: dest, working: working}, trimAt()) +
		fmt.Sprintf("case \"$s\" in %s) exit %d;; esac\n[ -s %s ] || exit %d\n[ -n \"$packed\" ] || exit %d\n",
			agyIDShape, packNothing, agyConversation(paths), packNothing, packFailed)
}

// PackSave packs rec's conversation beside a harness that may still be
// writing it ([saver]), in the layout of [agyArchiveFormat]: its store as the
// note helper's agy-save folds it, a crash-consistent copy at the store's last
// commit, then copies of its record and plan files. Refused unpacked: a record
// naming no conversation, or a release other than the one whose store the
// fold was measured on.
func (AntigravityCLI) PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error) {
	if !sandbox.ValidSessionID(rec.id) {
		return "", fmt.Errorf("executor: the run names no Antigravity CLI conversation %q, so none is saved", rec.id)
	}
	if ok, why := (AntigravityCLI{}).ContinuesWriter(releaseOf(rec.release)); !ok {
		return "", fmt.Errorf("executor: the conversation %s is not saved beside its working harness: %s", rec.id, why)
	}
	return "s=" + shellword.Quote(rec.id) + " packed=\n" + agySaveAt(paths, staged, dest, trimAt()), nil
}

// agySaveAt is the save of the conversation "$s" into staged, moved over
// dest, its digest kept ([packDigest]): the note helper's fold of the store
// ([agyNoteSaver]) and copies of the record and plan files under staged/tree,
// packed from there in [agyArchiveFormat]'s order, plan files shed past shed's
// bound ([planShed]). Copies, so a file the harness appends to is packed as one
// prefix of it. Exits [packNothing] where the box holds no store of it, and
// [packFailed] where no save was made, saying why.
func agySaveAt(paths Paths, staged, dest string, shed trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	tree, capture, errFile := q(staged+"/tree"), q(staged+"/capture"), q(staged+"/error")
	db, home := agyConversation(paths), q(paths.AgyHome())
	logs := agyTranscriptDir(paths)
	line(`case "$s" in %s) exit %d;; esac`, agyIDShape, packNothing)
	line(`if [ ! -s %s ] || [ -L %s ]; then exit %d; fi`, db, db, packNothing)
	line(`if [ ! -f %s ]; then echo %s >&2; exit %d; fi`, q(paths.AgyNoteHelper()),
		q("crewlet: the conversation was not saved: "+agyNoSaver), packFailed)
	line(`if ! command -v tar > /dev/null 2>&1 || ! command -v gzip > /dev/null 2>&1; then echo 'crewlet: this box has no tar and gzip, so the conversation was not saved' >&2; exit %d; fi`, packFailed)
	line(`set --`)
	line(`if [ -f %[1]s/transcript.jsonl ] && [ ! -L %[1]s/transcript.jsonl ]; then set -- "$@" brain/"$s"/.system_generated/logs/transcript.jsonl; fi`, logs)
	b.WriteString(agyGivenMember(paths, ""))
	b.WriteString(planMembers(AntigravityCLIName, paths, ""))
	line(`rm -rf %[1]s; if mkdir -p %[2]s/conversations && ( for m do mkdir -p %[2]s/"${m%%/*}" && cp %[3]s/"$m" %[2]s/"$m" || exit 1; done ) 2>> %[4]s && %[5]s && set -- conversations/"$s".db "$@" && tar -czf %[6]s -C %[2]s "$@" < /dev/null > /dev/null 2>> %[4]s && %[7]s && %[8]s && %[9]s && mv -f %[6]s %[10]s; then packed=1; %[11]s; else echo "crewlet: the conversation $s was not saved: $(cat %[4]s 2> /dev/null)" >&2; fi`,
		q(staged), tree, home, errFile, agyNoteSaver(paths, tree+`/conversations/"$s".db`, errFile), capture,
		planShed(AntigravityCLIName, paths, shed, staged), packDigest(paths, "s", staged), packUnmark(dest), q(dest),
		planShedMarked(dest))
	line(`rm -rf %s`, q(staged))
	line(`[ -n "$packed" ] || exit %d`, packFailed)
	return b.String()
}

// agyGivenMember is the line of a pack that adds the roots the conversation
// "$s" was given ([agyGiven]) to its members, where the box holds them.
func agyGivenMember(paths Paths, indent string) string {
	given := shellword.Quote(paths.AgyGiven()) + `/"$s"`
	return fmt.Sprintf("%sif [ -f %s ] && [ ! -L %s ]; then set -- \"$@\" %s/\"$s\"; fi\n", indent, given, given,
		agyGivenDir)
}

// agyNoSaver is why a box holding no note helper saves no conversation: the
// helper is what copies the store beside its working harness. A run never
// starts without it ([agyHelper]), so only its removal since leaves none.
const agyNoSaver = "this box holds no note helper, which copies Antigravity CLI's store beside its working " +
	"harness"

// agyNoteSaver is the shell that has the box's note helper write out, the
// store of the conversation "$s" folded at its last commit (its agy-save),
// its error on errFile.
func agyNoteSaver(paths Paths, out, errFile string) string {
	h := shellword.Quote(paths.AgyNoteHelper())
	return "chmod 700 " + h + " && " + h + " -adapter agy-save -db " + agyConversation(paths) + " -out " + out +
		" < /dev/null > /dev/null 2>> " + errFile
}

// transcript reads an archive ([agyArchiveFormat]): its record, a line at a
// time ([transcriptBuilder.agyRecord]); the store is passed unread.
func (AntigravityCLI) transcript(ctx context.Context, b *transcriptBuilder, archive io.Reader) error {
	return b.chatArchive(ctx, archive, agyTranscriptMember, b.agyRecord)
}

// agyTranscriptMember reports whether an archive's member named name is a
// conversation's record: `brain/<id>/.system_generated/logs/transcript.jsonl`.
func agyTranscriptMember(name string) bool {
	parts := strings.Split(name, "/")
	return len(parts) == 5 && parts[0] == "brain" && parts[1] != "" && parts[1] != "." && parts[1] != ".." &&
		parts[2] == ".system_generated" && parts[3] == "logs" && parts[4] == "transcript.jsonl"
}

// agyChargeBytes is the fewest bytes an Antigravity CLI conversation's brief
// is counted at a token: one, the most tokens any estimate can make of n
// bytes, since 1.5.30's own estimate was not read.
const agyChargeBytes sandbox.Charge = 1

// sessionTraits is how a relaunch judges a continued conversation, each value
// the one that never under-counts its next request, since 1.5.30 compacts at
// a window its record does not state, and its box says no point:
// CallKeyingNone, as the bridge is handed no id of a call (measured);
// [agyChargeBytes].
func (AntigravityCLI) sessionTraits() sandbox.SessionTraits {
	return sandbox.SessionTraits{CallKeying: sandbox.CallKeyingNone, Charge: agyChargeBytes}
}
