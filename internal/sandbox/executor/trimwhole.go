package executor

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A PACK THAT TRIMS AT THE PACKED POINT KEEPS THE ARCHIVE IT CUT, beside the
// trimmed one, where its text provably fits the text bound: one pack, two
// archives, and a take at the kept bound reads the whole one, every other
// take the trimmed one as before. The box cannot tell text from media, so it
// bounds the text from above: the archive's plaintext less what it counts of
// the media the take keeps apart ([mediaLowAwk], a lower bound on it), grown
// by the most the take's scrub makes of a text ([scrubGrowth]), within what
// the text bound holds once gzipped ([wholeTextRoom]). ADR-0073's amendment "a
// trimmer's session is kept whole at the kept bound" has the argument.

// wholeArchiveOf is where a pack leaves the archive it cut beside the trimmed one at
// archive, and wholeWordOf its word on it ([wholeKept]): the trimmed one's
// cksum, which pairs the two, and whether the whole one is kept or why not.
// Beside it, so whatever removes an archive's files by its name removes them.
func wholeArchiveOf(archive string) string { return archive + ".whole" }
func wholeWordOf(archive string) string    { return archive + ".whole.word" }

// packFiles is every file a pack leaves at archive: the archive, its trim's
// word ([trimMarkOf]), its shed's ([planShedMarkOf]), the whole archive and its
// word.
func packFiles(archive string) []string {
	return []string{trimMarkOf(archive), planShedMarkOf(archive), wholeArchiveOf(archive), wholeWordOf(archive),
		archive}
}

// packUnmark is the shell a pack runs right before it moves its archive over
// dest: the words and the whole archive an earlier pack left there go first,
// so none describes this one. Always true.
func packUnmark(dest string) string {
	q := shellword.Quote
	return fmt.Sprintf("{ rm -f %s %s %s %s 2> /dev/null || :; }", q(trimMarkOf(dest)), q(planShedMarkOf(dest)),
		q(wholeArchiveOf(dest)), q(wholeWordOf(dest)))
}

// fraction is a ratio of two counts, num/den, held exact.
type fraction struct{ num, den int64 }

// atLeast is the greater of f and g.
func (f fraction) atLeast(g fraction) fraction {
	if g.num*f.den > f.num*g.den {
		return g
	}
	return f
}

// scrubGrowth is the most a take's scrub makes of a session's text, per byte
// it reads: the shape rules' ([redact.GrowthBound]); a configured value's
// marker over the shortest value the scrub takes ([minScrubBytes]); a
// credential's marker for the shortest member it stands in for, a number
// under the shortest credential key; and the rewrite's own, a byte that begins
// no rune written as U+FFFD's three.
var scrubGrowth = sync.OnceValue(func() fraction {
	num, den := redact.GrowthBound()
	g := fraction{int64(num), int64(den)}
	g = g.atLeast(fraction{int64(len(scrubMarker)), minScrubBytes})
	key := len(wholeCredentialKeys[0])
	for _, k := range wholeCredentialKeys {
		key = min(key, len(k))
	}
	for _, k := range credentialNames {
		key = min(key, len(k))
	}
	member := int64(len(`"":`) + key)
	g = g.atLeast(fraction{member + int64(len(`""`)+len(credentialMarker)), member + 1})
	return g.atLeast(fraction{int64(len("�")), 1})
})

// wholeTextRoom is the most text a take keeps inline, as its scrub writes it,
// that still seals within the text bound: gzipped at its worst
// (executorkeep.GzipMostBytes), beside every member the spool and the media's
// cuts open.
var wholeTextRoom = sync.OnceValue(func() int64 {
	slack := int64(executorkeep.SpoolMembersMostBytes+2*executorkeep.MediaMaxCount*executorkeep.GzipMemberBytes) +
		wholeMarkerRoom()
	lo, hi := int64(0), int64(executorkeep.SessionMaxBytes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if executorkeep.GzipMostBytes(mid)+slack <= executorkeep.SessionMaxBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
})

// wholeMarkerRoom is what a take writes inline for the tokens the box counts
// as media and does not keep apart whole: at most [keptApartFloor] of them,
// each two markers, the longest any scrub writes ([redact.LongestMarker],
// [scrubMarker], [credentialMarker], [undecidedMarker]). Two, because a token
// is kept apart or redacted whole, with at most a media prefix and its own
// marker, and a match decided before it may write a marker that ends inside
// it, standing for bytes the count took out of the text.
var wholeMarkerRoom = sync.OnceValue(func() int64 {
	return 2 * keptApartFloor * int64(max(redact.LongestMarker(), len(scrubMarker), len(credentialMarker),
		len(undecidedMarker)))
})

// keptApartFloor is the fewest first occurrences a take at the kept bound
// keeps apart ([mediaPlan.paced]): its pace less what its text's own keep
// paces, the spool at its most ([executorkeep.GzipMostBytes] of the kept bound
// and every member it opens).
var keptApartFloor = func() int64 {
	most := executorkeep.GzipMostBytes(executorkeep.SessionKeptMaxBytes) + executorkeep.SpoolMembersMostBytes
	return max(executorkeep.KeptPaceMiB-2-paceUnits(most+max(most/8, 64<<10)), 0)
}()

// mediaLowAwk is the awk that counts, in the files a take reads as JSON
// ([parsedExts]), the bytes a take at the kept bound keeps apart, at most:
// every complete string token whose bytes as they stand are a payload
// ([mediaRun]: well-formed base64 of one alphabet, after a data URI's head of
// restricted names), its first [keptApartFloor] occurrences within the kept
// bound. Read a quote at a time (RS), never split into fields, so no awk's
// field limit binds a line of any length. The take classes the same tokens
// lexically, so only a key (`:` after it), which it keeps inline in a unit that
// parses, is passed over, and a token a line (in a file of lines) or the file
// ends inside is no token to either. A pattern naming `/` is a string: busybox
// hands a regex literal's `\/` to regcomp as it stands, a backslash inside a
// bracket expression, which would class an escaped token as one alphabet.
var mediaLowAwk = sync.OnceValue(func() string {
	exts := make([]string, len(parsedExts))
	for i, e := range parsedExts {
		exts[i] = strings.ReplaceAll(e, ".", `\.`) + "$"
	}
	return fmt.Sprintf(`function run(t,    h, n, p) {
	if (substr(t, 1, 5) == "data:") {
		if (!match(t, "^data:[A-Za-z0-9][-A-Za-z0-9!#$&^_.+]*/[A-Za-z0-9][-A-Za-z0-9!#$&^_.+]*;base64,")) return 0
		h = substr(t, 6, RLENGTH-13)
		p = index(h, "/")
		if (p-1 > %[1]d || length(h)-p > %[1]d) return 0
		t = substr(t, RLENGTH+1)
	}
	n = length(t)
	if (t ~ "[^-A-Za-z0-9+/=_]" || (t ~ "[+/]" && t ~ /[-_]/)) return 0
	p = match(t, /=+$/) ? RLENGTH : 0
	if (p > 2 || index(substr(t, 1, n-p), "=") || (p ? n %% 4 : n %% 4 == 1)) return 0
	return n
}
function decide(after,    n) {
	if (after ~ /^[ \t\r\n]*:/) return
	n = run(tok)
	if (n < %[2]d || seen >= %[3]d || sum + n > %[4]d) return
	seen++
	sum += n
}
function scan(f, lines,    r, ins, pend) {
	ins = 0; pend = 0; tok = ""
	while ((getline r < f) > 0) {
		if (ins) {
			if (lines && index(r, "\n")) { tok = ""; continue }
			tok = tok r
			if (match(r, /\\+$/) && RLENGTH %% 2 == 1) { tok = tok "\""; continue }
			ins = 0; pend = 1
			continue
		}
		if (pend) { decide(r); pend = 0 }
		ins = 1; tok = ""
	}
	close(f)
}
BEGIN {
	RS = "\""
	for (i = 1; i < ARGC; i++) {
		if (ARGV[i] ~ /%[5]s/) scan(ARGV[i], ARGV[i] ~ /%[6]s/)
	}
	printf "%%d\n", sum
	exit
}`, mediaHeadPartMax, mediaMinBytes, keptApartFloor, executorkeep.SessionKeptMaxBytes,
		strings.Join(exts, "|"), exts[0])
})

// wholeCheck is the shell a pack runs on the archive it is about to cut,
// at the shell word archive, before its record is cut: twk=1 where the
// archive is within at.kept and its text provably within at.room once the
// take scrubs it, counted by count (a shell command printing [mediaLowAwk]'s
// count), and else twy says why ([sandbox.WholeOutcome]). Always true. Its
// arithmetic multiplies nothing, it compares a size or a count only of no more
// digits than what it is held to ([sizeWithin]), and it takes a plaintext of
// more digits than [wholeTextPast] as it, so a shell of 32-bit integers (mksh)
// holds it.
func wholeCheck(at trimPoints, archive, count string) string {
	past := strconv.FormatInt(wholeTextPast(at), 10)
	return fmt.Sprintf(`{ twk= twy=%[6]s; { tsz=$(wc -c < %[1]s | tr -d ' ') && %[2]s && twy=%[7]s && gzip -t < %[1]s && `+
		`twp=$(gzip -dc < %[1]s | wc -c | tr -d ' ') && { [ ${#twp} -le %[9]d ] || twp=%[4]s; } && twm=$( %[3]s ) && `+
		`[ ${#twm} -le ${#twp} ] && [ "$twm" -ge 0 ] && [ "$twp" -ge "$twm" ] && twy=%[8]s && [ $((twp - twm)) -le %[5]d ] && `+
		`twk=1 twy=; } 2> /dev/null; :; }`,
		archive, sizeWithin("tsz", at.kept), count, past, wholeTextFits(at), sandbox.WholeSize, sandbox.WholeCounter,
		sandbox.WholeText, len(past))
}

// wholeTextFits is the most text a whole archive at at may hold: its growth
// within the room, (plain − counted) × num ≤ room × den, as a bound on the
// text alone, so the box multiplies nothing.
func wholeTextFits(at trimPoints) int64 {
	g := scrubGrowth()
	return at.room * g.den / g.num
}

// wholeTextPast is a plaintext past [wholeTextFits] at any count [mediaLowAwk]
// gives (at most [executorkeep.SessionKeptMaxBytes]): a plaintext of more
// digits stands as it in the box, whose integers may hold no more.
func wholeTextPast(at trimPoints) int64 {
	return wholeTextFits(at) + executorkeep.SessionKeptMaxBytes + 1
}

// mediaLowIn is the shell command printing [mediaLowAwk]'s count of files (shell
// words), relative to the shell word dir where it is set.
func mediaLowIn(dir, files string) string {
	awk := "LC_ALL=C awk " + shellword.Quote(mediaLowAwk()) + " " + files
	if dir == "" {
		return awk
	}
	return "cd " + dir + " && " + awk
}

// mediaLowFound is the shell command printing [mediaLowAwk]'s count of the
// regular files found under members (shell words) relative to the shell word
// dir: a link is no file tar packed, and a directory member is its files.
func mediaLowFound(dir, members string) string {
	return `( tf=$(cd ` + dir + ` && find ` + members + ` -type f) && IFS=$(printf '\n.') && IFS=${IFS%.} && set -f && ` +
		`set -- $tf && ` + mediaLowIn(dir, `"$@"`) + ` )`
}

// wholeAside is the shell a pack runs once its cut is made and before it
// packs the cut copy over staged/capture: where twk says the archive it cut
// is kept, it moves it aside to staged/whole. Always true.
func wholeAside(staged string) string {
	q := shellword.Quote
	return fmt.Sprintf(`{ [ -z "$twk" ] || mv -f %s %s 2> /dev/null || twk= twy=%s; }`, q(staged+"/capture"),
		q(staged+"/whole"), sandbox.WholeRoom)
}

// wholeRepack is repack, the pack of the cut copy, run again with the whole
// archive let go where it fails beside it: the box's room is the whole one's
// before the trimmed one's.
func wholeRepack(staged, repack string) string {
	return fmt.Sprintf(`{ %s; } || { [ -n "$twk" ] && rm -f %s && twk= twy=%s && { %s; }; }`, repack,
		shellword.Quote(staged+"/whole"), sandbox.WholeRoom, repack)
}

// wholeKept is the shell a pack runs once its trimmed archive is at dest: the
// whole one it kept aside in staged moved beside it, its digest recorded as
// the trimmed one's is ([packDigest]); and, where it trimmed, its word: the
// trimmed archive's cksum, then `whole` or why it kept none. Best effort,
// never the pack's status: a whole archive with no word beside it is never
// read ([Runner.wholeBeside]).
func wholeKept(paths Paths, session, staged, dest string) string {
	q := shellword.Quote
	whole := q(staged + "/whole")
	return fmt.Sprintf(`{ [ -z "$twk" ] || [ -f %[1]s ] || twk= twy=%[6]s; `+
		`[ -z "$twk" ] || { d=$(cksum < %[1]s) && %[2]s && mv -f %[1]s %[3]s; } 2> /dev/null || { rm -f %[3]s; twk= twy=%[6]s; }; `+
		`[ -z "$trw" ] || { twc=$(cksum < %[4]s) && printf '%%s %%s\n' "$twc" "${twk:+%[7]s}${twy}" > %[5]s; } 2> /dev/null || `+
		`rm -f %[3]s %[5]s 2> /dev/null || :; }`,
		whole, recordDigest(paths, session), q(wholeArchiveOf(dest)), q(dest), q(wholeWordOf(dest)), sandbox.WholeRoom,
		sandbox.WholeKept)
}

// wholeWordMaxBytes is the longest word [Runner.wholeBeside] reads: a cksum's
// two decimals and its separator, and the outcome's.
const wholeWordMaxBytes = 2*20 + 2 + 16

// wholeBeside is what the pack that left the trimmed archive said of the whole
// one beside it ([wholeKept]): its outcome, held to that trimmed archive as it
// stands by its cksum, so a word an older pack left beside another archive
// says nothing ([sandbox.WholeUnsaid]). Read only for a trimmer's release.
func (r *Runner) wholeBeside(ctx context.Context, box sandbox.Sandbox, archive sandbox.SessionArchive) sandbox.WholeOutcome {
	word, err := box.ReadTail(ctx, wholeWordOf(archive.Path), wholeWordMaxBytes)
	if err != nil || word.Size == 0 || word.Size > wholeWordMaxBytes {
		return sandbox.WholeUnsaid
	}
	fields := strings.Fields(string(word.Data))
	if len(fields) != 3 {
		return sandbox.WholeUnsaid
	}
	outcome := sandbox.WholeOutcome(fields[2])
	size, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || size != archive.Size || !outcome.Valid() {
		return sandbox.WholeUnsaid
	}
	res, err := box.Exec(ctx, "cksum < "+shellword.Quote(archive.Path),
		sandbox.ExecOptions{TimeoutSec: wholeCksumWait.Seconds()})
	if err != nil || res.ExitCode != 0 || strings.Join(strings.Fields(res.Stdout), " ") != fields[0]+" "+fields[1] {
		return sandbox.WholeUnsaid
	}
	return outcome
}

// wholeCksumWait bounds the box's cksum of a trimmed archive: 48 MiB at the
// slowest box read the take is allowed ([sandbox.SessionPackWait] spends a
// mebibyte a second on far more), well within a minute.
const wholeCksumWait = time.Minute

// wholeRead opens, for a take at the kept bound (maxBytes past the text
// bound), the whole archive the pack that trimmed archive kept beside it
// ([wholeKept]) and describes archive as it, untrimmed; nil otherwise, with
// archive's Trim saying why not ([sandbox.ArchiveTrim.Whole]).
func (r *Runner) wholeRead(ctx context.Context, box sandbox.Sandbox, archive *sandbox.SessionArchive,
	maxBytes int64) io.ReadCloser {

	outcome := r.wholeBeside(ctx, box, *archive)
	switch {
	case outcome != sandbox.WholeKept:
		archive.Trim.Whole = outcome
		return nil
	case maxBytes <= executorkeep.SessionMaxBytes:
		archive.Trim.Whole = sandbox.WholeBound
		return nil
	}
	// ONE OPEN, SIZED BY IT: what it streams is the file that open found, at
	// most its bytes then, so nothing moved over it once sized is read.
	path := wholeArchiveOf(archive.Path)
	body, size, err := box.OpenTail(ctx, path, maxBytes)
	if err != nil {
		archive.Trim.Whole = sandbox.WholeUnsaid
		return nil
	}
	if size == 0 || size > maxBytes {
		_ = body.Close()
		archive.Trim.Whole = sandbox.WholeUnsaid
		return nil
	}
	log.InfoContext(ctx, "executor_session_kept_whole", "harness", r.harness.Name(), "session", archive.SessionID,
		"release", archive.Version, "archive_bytes", size, "trimmed_bytes", archive.Size)
	archive.Path, archive.Size, archive.Trim = path, size, sandbox.ArchiveTrim{}
	return body
}
