package executor

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// TRIMMED BEFORE THE BOUND (ADR-0073, "A kept session is what its harness's
// resume loads"): a pack the take would refuse whole keeps only what its
// harness's resume loads: its record's lines from its newest compaction on
// and, before it, what that release reads there ([recordTrimmer]: Codex its
// first line, Copilot all but the turns the summary replaced, Muse Code
// nothing, Gemini CLI and Qwen Code their first line, Hermes every row but the
// messages the compaction replaced, its settled admissions' results slimmed,
// OpenCode its `info` and kept turns, Pi its kept turns, settings and system
// messages, re-linked), never past a run's start it records ([trimStartVar]);
// or its store but the blobs no resume reads (Grok Build, [grokTrimmed]). It cuts
// the pack's copy and costs no model call. Only a measured release is trimmed
// ([trimmer]); a pack still past the bound once trimmed is refused.

// NO TRIM, BY HARNESS: Claude Code's own trim rewrites its transcript, and its
// subagent threads stay whole, since 2.1.310 continues one spawned before the
// newest compaction after a resume (measured); Kimi Code's replay folds every
// record before its compaction into the state it resumes. Neither is a
// [trimmer], so each packs whole.

// trimTarSlack is what the plaintext point leaves the tar's own bytes beside
// its members': a 512-byte header and up to 511 of padding a member, its long
// name's header pair, and the 1 KiB end. ONE MEBIBYTE holds every layout's
// members many times over, so the point is the members' bytes alone.
const trimTarSlack = 1 << 20

// trimPlainPoint is the members' bytes past which a pack trims: what the take's
// scrub reads at most ([scrubPlainMax]) less [trimTarSlack]. trimPackedPoint is
// the archive's bytes past which it trims: the text bound
// ([executorkeep.SessionMaxBytes]), which a pack cannot tell from a session's
// media, so the archive it cut is kept beside the trimmed one where its text
// provably fits, for a take at the kept bound ([wholeCheck]). AT THE BOUNDS,
// never below them: every pack trims, so no growth is left between a trim and
// a take.
const (
	trimPlainPoint  = scrubPlainMax - trimTarSlack
	trimPackedPoint = executorkeep.SessionMaxBytes
)

// sizePast is the shell test that the byte count in the shell variable v,
// digits only, is past bound; sizeWithin that it is within it. A count of more
// digits than bound's is past it unread, so a shell of 32-bit integers (mksh)
// compares only counts of bound's digits, under 2³¹ where bound is under 10⁹
// ([trimAt]'s are), and never reads a size past 2 GiB wrapped into one under
// bound. A count that is empty or no number is neither.
func sizePast(v string, bound int64) string {
	return fmt.Sprintf(`{ case $%[1]s in ''|*[!0-9]*) false;; *) [ ${#%[1]s} -gt %[2]d ] || [ "$%[1]s" -gt %[3]d ];; esac; }`,
		v, len(strconv.FormatInt(bound, 10)), bound)
}

// sizeWithin is the shell test that the byte count in v is within bound
// ([sizePast]).
func sizeWithin(v string, bound int64) string {
	return fmt.Sprintf(`{ case $%[1]s in ''|*[!0-9]*) false;; *) [ ${#%[1]s} -le %[2]d ] && [ "$%[1]s" -le %[3]d ];; esac; }`,
		v, len(strconv.FormatInt(bound, 10)), bound)
}

// sizeBelow is the shell test that the byte count in the shell variable a is
// below that in b, both digits only ([sizePast]): a has fewer digits, or as
// many and under 10⁹. A count of ten digits or more is past every bound a take
// reads, so whether it is below another of its length decides nothing.
func sizeBelow(a, b string) string {
	return fmt.Sprintf(`{ case $%[1]s in ''|*[!0-9]*) false;; *) case $%[2]s in ''|*[!0-9]*) false;; *) `+
		`[ ${#%[1]s} -lt ${#%[2]s} ] || { [ ${#%[1]s} -eq ${#%[2]s} ] && [ ${#%[1]s} -le 9 ] && `+
		`[ "$%[1]s" -lt "$%[2]s" ]; };; esac;; esac; }`, a, b)
}

// countHeld is the shell test that the count in the shell variable v, digits
// only, has at most nine: under 10⁹, so a shell of 32-bit integers (mksh) adds
// two such counts, or one and a number the engine wrote, unwrapped. A line
// count or number of more digits cuts nothing by it, and one that is empty or
// no number is not held either.
func countHeld(v string) string {
	return fmt.Sprintf(`{ case $%[1]s in ''|*[!0-9]*) false;; *) [ ${#%[1]s} -le 9 ];; esac; }`, v)
}

// linesPast is the shell that writes the lines of file (a shell word) past
// the first n, n the shell variable holding a line count (0 or more, digits
// only): tail reads the count itself, so a shell of 32-bit integers adds
// nothing to it, as $((n + 1)) would.
func linesPast(n, file string) string {
	return fmt.Sprintf(`{ if [ "$%[1]s" = 0 ]; then cat %[2]s; else tail -n +"$%[1]s" %[2]s | tail -n +2; fi; }`, n, file)
}

// trimPoints are the two points a pack trims past, and the two bounds the
// archive it cut is kept within beside the trimmed one ([wholeCheck]): the
// kept bound, and the text a take keeps inline once scrubbed ([trimAt] in
// production; a test's own, small enough to reach).
type trimPoints struct{ plain, packed, kept, room int64 }

// trimAt is every pack's: the bounds a take holds an archive to. Built at
// first use: its room reads the redaction's rules ([wholeTextRoom]), which no
// process that packs nothing (a push's hook) should pay for at init.
var trimAt = sync.OnceValue(func() trimPoints {
	return trimPoints{plain: trimPlainPoint, packed: trimPackedPoint, kept: executorkeep.SessionKeptMaxBytes,
		room: wholeTextRoom()}
})

// trimmer is a [carrier] whose pack trims its session past the bound, to what
// its harness's resume loads as measured on one release, and leaves its word
// beside the archive ([trimMarked]), which [Runner.trimOf] reads for that
// release alone.
type trimmer interface {
	// trimRelease is the release the rule was measured on: a session any other
	// release wrote is packed whole.
	trimRelease() string
}

// recordTrimmer is a [trimmer] whose trim cuts its record's lines ([trimStaged]
// and [trimPacked] where the pack stages its record, [trimTar] where it tars it
// in place).
type recordTrimmer interface {
	trimmer

	// trimRecord is the shell that writes into dst what of the record at src
	// the release's resume loads, true where it wrote a copy that leaves lines
	// out; false where src holds no compaction it reads past, or nothing
	// before it to leave out. Both are shell words.
	trimRecord(src, dst string) string
}

// trimRelVar is the shell variable a pack reads the release that wrote its
// session from: the run's script sets it from its own `--version`, and
// [Runner.packNow] from the record, for a pack on demand and a save.
const trimRelVar = "trel"

// trimStartVar is the shell variable a pack reads its run's start from, the
// place no trim cuts past ([sandbox.RunStart]): a chat file's lines before the
// run began ([chatRunStartFrom]) or the cursor an OpenCode run recorded
// ([openCodeRunStart]), 0 where the run began its session, unset where that is
// not known, which cuts nothing. The run's script sets it, and
// [Runner.packNow] from the record ([trimStartOf]).
const trimStartVar = "trs"

// trimStartOf is [trimStartVar]'s value for rec's run as h records it: its
// start's lines, or the cursor [runStartOf] reads its message from, each a
// word of letters, digits, `-` and `_`; 0 where it began its session; "" where
// none is known.
func trimStartOf(rec sessionRecord, h Harness) string {
	start, prefix := rec.runStart(h)
	switch {
	case start.Began:
		return "0"
	case prefix.Lines > 0:
		return strconv.FormatInt(prefix.Lines, 10)
	case start.After != "":
		return rec.from
	}
	return ""
}

// trimCut is the shell that cuts the staged record at the shell word member to
// what t's resume loads, where it can, and says so in trw: `<bytes before>
// <bytes kept>`, and after them the run's start restated over the cut copy
// where the cut set trp ([chatTrimRecord]). Its status is never the pack's: a
// record it cannot cut is packed whole, for the take to refuse.
func trimCut(t recordTrimmer, member string) string {
	cut := member + ".trim"
	return fmt.Sprintf(`trp= && trz=$(wc -c < %[1]s | tr -d ' ') && { %[3]s; } && trk=$(wc -c < %[2]s | tr -d ' ') && mv -f %[2]s %[1]s && trw="$trz $trk${trp:+ $trp}"; rm -f %[2]s`,
		member, cut, t.trimRecord(member, cut))
}

// trimStaged is the shell a pack runs once it has staged its record at the
// shell word member and before it tars it: where the release in [trimRelVar]
// is t's and the member is past at.plain bytes, the member is cut
// ([trimCut]), past what any take reads whole ([sandbox.WholePlain]). It sets
// trw, "" where nothing was cut, and is always true.
func trimStaged(t recordTrimmer, at trimPoints, member string) string {
	return fmt.Sprintf(`{ trw= twk= twy=%s; if [ "$%s" = %s ] && tsz=$(wc -c < %s | tr -d ' ') && %s 2> /dev/null; then %s; fi; }`,
		sandbox.WholePlain, trimRelVar, shellword.Quote(t.trimRelease()), member, sizePast("tsz", at.plain),
		trimCut(t, member))
}

// trimPacked is the shell a pack runs once it has made its archive at
// staged/capture: where the record is not cut yet, the release is t's and the
// archive is past at.packed bytes, the member is cut and repack run again,
// the archive it cut kept aside where a take at the kept bound reads it
// whole ([wholeCheck], [wholeAside]). True unless that repack fails.
func trimPacked(t recordTrimmer, at trimPoints, member, staged, repack string) string {
	archive := shellword.Quote(staged + "/capture")
	return fmt.Sprintf(`{ [ -n "$trw" ] || [ "$%s" != %s ] || { tsz=$(wc -c < %s | tr -d ' ') && %s; } 2> /dev/null || { %s; %s; [ -z "$trw" ] || { %s; %s; }; }; }`,
		trimRelVar, shellword.Quote(t.trimRelease()), archive, sizeWithin("tsz", at.packed), wholeCheck(at, archive, mediaLowIn("", member)),
		trimCut(t, member), wholeAside(staged), wholeRepack(staged, repack))
}

// trimTar is the tar of a pack that tars its members in place under root
// (a shell word) into staged/capture, its positional parameters the members,
// the first its record, rel: tar, the pack's own, unless the release in
// [trimRelVar] is t's and the record is past at.plain bytes. Then the record's
// whole lines are copied under staged/in, cut ([trimCut]) and tarred under the
// same name beside the other members; and where tar's archive is past
// at.packed, it is unpacked under staged/in, counted ([wholeCheck]), its
// record's whole lines cut and every member tarred again from there: what tar
// packed, never the tree its harness may still be writing. ONLY PAST A POINT,
// so every other pack is the one it was. A copy, an unpacking or a tar that
// fails is packed as tar packs it, untrimmed. True where an archive was made.
func trimTar(t recordTrimmer, at trimPoints, root, rel, staged, tar string) string {
	q := shellword.Quote
	in, capture, errs := q(staged+"/in"), q(staged+"/capture"), q(staged+"/error")
	record, member := root+"/"+rel, in+"/"+rel
	stage := fmt.Sprintf(`trn=$(wc -l < %[1]s | tr -d ' ') && %[3]s && mkdir -p "$(dirname %[2]s)" && head -n "$trn" %[1]s > %[2]s`,
		record, member, sizePast("trn", 0))
	cut := fmt.Sprintf(`( shift; tar -czf %[1]s -C %[2]s %[3]s ${1+-C} ${1+%[4]s} "$@" < /dev/null > /dev/null 2>> %[5]s )`,
		capture, in, rel, root, errs)
	retar := cut + ` || { trw=; ` + tar + `; }`
	unpack := fmt.Sprintf(`rm -rf %[1]s && mkdir %[1]s && tar -xzf %[2]s -C %[1]s < /dev/null > /dev/null && trn=$(wc -l < %[3]s | tr -d ' ') && %[4]s && `+
		`{ [ -z "$(tail -c 1 %[3]s)" ] || { head -n "$trn" %[3]s > %[3]s.w && mv -f %[3]s.w %[3]s; }; }`, in, capture, member,
		sizePast("trn", 0))
	repack := fmt.Sprintf(`tar -czf %s -C %s "$@" < /dev/null > /dev/null 2>> %s`, capture, in, errs)
	ours := fmt.Sprintf(`[ "$%s" = %s ]`, trimRelVar, q(t.trimRelease()))
	return fmt.Sprintf(`{ trw= twk= twy=%[10]s; if %[1]s && tsz=$(wc -c < %[2]s | tr -d ' ') && %[3]s 2> /dev/null && { %[4]s; } 2> /dev/null; then %[5]s; %[6]s; else %[7]s; fi; } && { [ -n "$trw" ] || ! %[1]s || { tsz=$(wc -c < %[8]s | tr -d ' ') && %[9]s; } 2> /dev/null || { { %[14]s; } 2> /dev/null && { %[11]s; %[5]s; }; [ -z "$trw" ] || { %[12]s; %[13]s || { trw=; %[7]s; }; }; }; }`,
		ours, record, sizePast("tsz", at.plain), stage, trimCut(t, member), retar, tar, capture,
		sizeWithin("tsz", at.packed), sandbox.WholePlain,
		wholeCheck(at, capture, mediaLowFound(in, `"$@"`)), wholeAside(staged), wholeRepack(staged, repack), unpack)
}

// trimMarkOf is where a pack leaves its word that the archive at archive was
// trimmed ([trimMarked]): beside it, so whatever removes an archive's files by
// its name or its pattern removes it too.
func trimMarkOf(archive string) string { return archive + ".trimmed" }

// trimMarked is the shell a pack runs once its archive is at dest: where it
// was trimmed (trw), the word `<archive bytes> <bytes before> <bytes kept>`
// beside it, of its record or, for a pack that leaves files out, of its
// members, and a chat file's restated run start after them ([trimCut]). Best
// effort: an archive with no word is kept as one that was not trimmed, which
// loses only the saying so.
func trimMarked(dest string) string {
	q := shellword.Quote
	return fmt.Sprintf(`{ [ -z "$trw" ] || printf '%%s %%s\n' "$(wc -c < %s | tr -d ' ')" "$trw" > %s 2> /dev/null || :; }`,
		q(dest), q(trimMarkOf(dest)))
}

// trimMarkMaxBytes is the longest word [Runner.trimOf] reads: three decimals
// of an int64 and their separators, then a run start's ([chatRunStartMax])
// and its own. A longer file is no word of a pack's.
var trimMarkMaxBytes = 3*19 + 3 + 1 + chatRunStartMax

// trimOf is what the box says its pack trimmed of archive ([trimMarked]):
// read only for a [trimmer] on its release, and held to the archive it names
// by its size, so a word an earlier pack left beside another archive says
// nothing. The zero value where it says nothing this build reads, or the box
// could not be asked: the word says what was kept, never whether it is.
func (r *Runner) trimOf(ctx context.Context, box sandbox.Sandbox, archive sandbox.SessionArchive) sandbox.ArchiveTrim {
	t, ok := r.harness.(trimmer)
	if !ok || archive.Version != t.trimRelease() {
		return sandbox.ArchiveTrim{}
	}
	mark, err := box.ReadTail(ctx, trimMarkOf(archive.Path), trimMarkMaxBytes)
	if err != nil {
		log.WarnContext(ctx, "executor_session_trim_unread", "harness", r.harness.Name(),
			"session", archive.SessionID, "error", err.Error(), "detail", "the box's word on whether its "+
				"pack trimmed the session could not be read, so the capture is kept saying it was not")
		return sandbox.ArchiveTrim{}
	}
	if mark.Size > int64(trimMarkMaxBytes) {
		return sandbox.ArchiveTrim{}
	}
	return parseTrimMark(string(mark.Data), archive.Size)
}

// parseTrimMark reads a pack's word on its trim ([trimMarked]): three
// decimals and a line break, the first the size of the archive it describes,
// which must be size, the bytes before the cut above those kept, and those
// above zero; or those three and a run start restated, read as
// [chatRunStartOf] reads a `from`, within the bytes kept. Anything else is no
// trim.
func parseTrimMark(mark string, size int64) sandbox.ArchiveTrim {
	line, ok := strings.CutSuffix(mark, "\n")
	fields := strings.SplitN(line, " ", 4)
	if !ok || len(fields) < 3 {
		return sandbox.ArchiveTrim{}
	}
	var prefix sandbox.LinePrefix
	if len(fields) == 4 {
		if prefix = chatRunStartOf(fields[3]); prefix.Lines == 0 {
			return sandbox.ArchiveTrim{}
		}
	}
	var n [3]int64
	for i, f := range fields[:3] {
		v, err := strconv.ParseInt(f, 10, 64)
		if err != nil || v <= 0 || strconv.FormatInt(v, 10) != f {
			return sandbox.ArchiveTrim{}
		}
		n[i] = v
	}
	if n[0] != size || n[1] <= n[2] || prefix.Bytes > n[2] {
		return sandbox.ArchiveTrim{}
	}
	return sandbox.ArchiveTrim{RecordBytes: n[1], KeptBytes: n[2], Prefix: prefix}
}

// trimmedPrefix is where a trimmed archive's run began ([sandbox.LinePrefix]):
// its pack's restatement over the cut copy, where the record named a start
// (recorded) at least as long; none otherwise, since the record's names lines
// the cut left out. The take checks it against the archive's bytes as it
// checks the record's ([prefixCheck]).
func trimmedPrefix(trim sandbox.ArchiveTrim, recorded sandbox.LinePrefix) sandbox.LinePrefix {
	if recorded.Lines == 0 || trim.Prefix.Lines > recorded.Lines {
		return sandbox.LinePrefix{}
	}
	return trim.Prefix
}

// logTrim says what a take's archive was trimmed of, where it was
// (executor_session_trimmed): the bytes before the cut and kept, as the box
// counted them ([trimMarked]); and the plan files it shed, where it shed any
// (executor_session_plans_shed).
func logTrim(ctx context.Context, harness string, archive sandbox.SessionArchive) {
	if shed := archive.Trim.Shed; shed != nil {
		log.InfoContext(ctx, "executor_session_plans_shed", "harness", harness, "session", archive.SessionID,
			"archive_bytes", archive.Size, "named", len(shed.Files), "more", shed.More)
	}
	if !archive.Trim.Trimmed() {
		return
	}
	log.InfoContext(ctx, "executor_session_trimmed", "harness", harness, "session", archive.SessionID,
		"release", archive.Version, "archive_bytes", archive.Size, "record_bytes", archive.Trim.RecordBytes,
		"kept_bytes", archive.Trim.KeptBytes, "whole", string(archive.Trim.Whole))
}
