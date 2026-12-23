package executor

import (
	"context"
	"fmt"
	pathpkg "path"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A PLAN IS SHED BEFORE ITS SESSION IS REFUSED (ADR-0073's amendment "a
// session's plans and task lists travel with it"): a pack still past the bound
// once its record's lines are cut leaves plan files out, largest first, until
// it fits, keeping the record and every other member, and names each file it
// left out beside the archive ([planShedMarked]), which the take keeps on the
// capture ([executorkeep.ShedPlans]). Only a pack still past it with every plan
// file shed is refused whole. "Past" is the trim's own test at the packed
// point: plaintext past the plain point, or an archive past the packed point
// whose text the box cannot prove the kept bound holds ([wholeCheck]).

// planShedMarkOf is where a pack leaves its word on the plan files it shed
// ([planShedMarked]): beside the archive, as [trimMarkOf] is.
func planShedMarkOf(archive string) string { return archive + ".shed" }

// planShedSteps is how many plan files a pack sheds one at a time, each
// followed by a repack and a recount, before it sheds the rest at once: EIGHT,
// the files a capture names ([executorkeep.ShedPlansMaxNamed]). A runaway
// write is one file, so one step fits it; a session whose plans are many small
// files is not repacked once for each of them.
const planShedSteps = executorkeep.ShedPlansMaxNamed

// planShedUnnamed is the shell `case` pattern of a path the word cannot name:
// one holding a byte [executorkeep.ShedPathWithin] refuses, a newline among
// them. Such a file is shed by its size like any other and counted, never
// named; its name is never printed, so it cannot forge a line of the word.
const planShedUnnamed = `*[!A-Za-z0-9._/-]*`

// planShed is the shell a pack runs once its archive is at staged/capture, its
// positional parameters its members as tar packed them, before it is digested
// and moved: where runner keeps plan files ([PlanFiles]) and the box holds one
// of the session's, and the archive is past at ([planShedNeed]), the archive
// is unpacked under staged/shed, plan files are removed from there largest
// first and every member left is tarred again, until it is within at. Each
// shed file is said in psw as `<bytes> <path>;`, or `<bytes> ?;` where its
// name is [planShedUnnamed]'s. A pack still past at with
// every plan file shed, or whose repack fails, is put back as tar made it and
// psw emptied, for the take to refuse whole. Always true.
func planShed(runner string, paths Paths, at trimPoints, staged string) string {
	row := sessionPlans[runner]
	if row.Kind != PlanFiles {
		return `{ psw=; }`
	}
	q := shellword.Quote
	root := row.Root(paths)
	shed, capture, unshed := q(staged+"/shed"), q(staged+"/capture"), q(staged+"/unshed")
	errs := q(staged + "/error")
	present := make([]string, len(row.Paths))
	rels := make([]string, len(row.Paths))
	for i, p := range row.Paths {
		rel, test := planShellPath(p.Pattern)
		present[i] = planPresent(q(root), rel, test)
		rels[i] = rel
	}
	// THE PLAN FILES LEFT IN THE UNPACKED COPY, largest first, as `<bytes> <path>`,
	// or `<bytes> ?` for a name the word cannot hold: each name reaches the
	// shell as an argument, never split or globbed. Run only inside a command
	// substitution, whose subshell the cd leaves. A box holding none of one of the
	// places has find fail and is no failure; a batch that failed is, and ends the
	// shed with the pack put back.
	files := func(script, arg0, into string) string {
		return shellword.OverFoundInto(`{ find `+strings.Join(rels, " ")+` -type f -print0 || :; }`, `sh -c '`+script+`' `+arg0, into) +
			` 2> /dev/null`
	}
	size := `"$(wc -c < "$f" | tr -d " ")"`
	list := fmt.Sprintf(`cd %s && %s`, shed, files(fmt.Sprintf(`for f do case $f in (%[1]s) `+
		`printf "%%s ?\n" %[2]s;; (*) printf "%%s %%s\n" %[2]s "$f";; esac; done`, planShedUnnamed, size), "sh", "sort -rn"))
	// ONE UNNAMED FILE OF THE SIZE pf says, whichever: two of a size weigh the
	// same. The first sh to remove one leaves the mark the rest stop at.
	done := q(staged + "/shed.one")
	one := fmt.Sprintf(`{ rm -f %[1]s; ( cd %[2]s && psv=${pf%%%% *} && export psv && %[3]s ); [ -e %[1]s ]; }`, done, shed,
		files(fmt.Sprintf(`for f do [ -e "$0" ] && exit 0; case $f in (%s) [ %s = "$psv" ] && rm -f -- "$f" && : > "$0";; esac; done`,
			planShedUnnamed, size), done, ""))
	every := fmt.Sprintf(`( cd %s && %s )`, shed, files(fmt.Sprintf(`for f do case $f in (%s) rm -f -- "$f";; esac; done`,
		planShedUnnamed), "sh", ""))
	// "$@" HELD TO WHAT THE COPY STILL HOLDS: a plan file member shed whole goes.
	keep := fmt.Sprintf(`psk=$#; for psa do if [ -e %[1]s/"$psa" ] || [ -L %[1]s/"$psa" ]; then set -- "$@" "$psa"; fi; done; shift $psk`, shed)
	repack := fmt.Sprintf(`tar -czf %s -C %s "$@" < /dev/null > /dev/null 2>> %s`, capture, shed, errs)
	need := planShedNeed(at, capture, mediaLowFound(shed, `"$@"`))
	// A LINE NAMING NO FILE fails the shed whole. The rest's unnamed files go
	// together, once every line is read (every).
	named := fmt.Sprintf(`[ -f %[1]s/"${pf#* }" ] && rm -f %[1]s/"${pf#* }" && psw="$psw$pf;"`, shed)
	drop := fmt.Sprintf(`case ${pf#* } in ('?') %s && psw="$psw$pf;";; (*) %s;; esac`, one, named)
	dropListed := fmt.Sprintf(`case ${pf#* } in ('?') psw="$psw$pf;";; (*) %s;; esac`, named)
	step := fmt.Sprintf(`psi=0; while [ -n "$psn" ] && [ "$psi" -lt %[1]d ]; do psl=$(%[2]s) || { psg=1; break; }; `+
		`pf=$(printf '%%s\n' "$psl" | head -n 1); [ -n "$pf" ] || break; `+
		`%[3]s || { psg=1; break; }; %[4]s; %[5]s || { psg=1; break; }; %[6]s; psi=$((psi + 1)); done`,
		planShedSteps, list, drop, keep, repack, need)
	rest := fmt.Sprintf(`if [ -n "$psn" ] && [ -z "$psg" ]; then if psl=$(%[1]s); then pso=$IFS && IFS=$(printf '\n.') && IFS=${IFS%%.} && set -f && `+
		`for pf in $psl; do %[2]s || { psg=1; break; }; done; set +f; IFS=$pso; else psg=1; fi; `+
		`[ -n "$psg" ] || { %[6]s && { %[3]s; %[4]s; } || psg=1; } && %[5]s; fi`,
		list, dropListed, keep, repack, need, every)
	return fmt.Sprintf(`{ psw= psn= psg=; if { %[1]s; } && psz=$(wc -c < %[2]s | tr -d ' ') && psp=$(gzip -dc < %[2]s | wc -c | tr -d ' ') && `+
		`{ %[3]s || %[4]s; } 2> /dev/null && rm -rf %[5]s %[6]s && mkdir %[5]s && tar -xzf %[2]s -C %[5]s < /dev/null > /dev/null 2>&1 && `+
		`%[7]s && [ -n "$psn" ] && cp %[2]s %[6]s; then %[8]s; %[9]s; if [ -n "$psn" ] || [ -n "$psg" ]; then psw=; mv -f %[6]s %[2]s || :; fi; fi; `+
		`rm -rf %[5]s %[6]s %[10]s 2> /dev/null || :; }`,
		strings.Join(present, " || "), capture, sizePast("psp", at.plain), sizePast("psz", at.packed), shed, unshed,
		need, step, rest, done)
}

// planShedNeed is the shell that sets psn to 1 where the archive at the shell
// word archive is past at: its plaintext past at.plain, or the archive past
// at.packed and its text not proven within the kept bound by [wholeCheck],
// whose media count is count. The trim's own twk and twy are kept. A count that
// fails says nothing past, and leaves the archive as it is.
func planShedNeed(at trimPoints, archive, count string) string {
	return fmt.Sprintf(`{ psn=; psz=$(wc -c < %[1]s | tr -d ' ') && psp=$(gzip -dc < %[1]s | wc -c | tr -d ' ') && `+
		`if %[2]s; then psn=1; elif %[3]s; then pwk=$twk pwy=$twy; %[4]s; [ -n "$twk" ] || psn=1; twk=$pwk twy=$pwy; fi; } 2> /dev/null`,
		archive, sizePast("psp", at.plain), sizePast("psz", at.packed), wholeCheck(at, archive, count))
}

// planShedMarked is the shell a pack runs once its archive is at dest: where
// it shed plan files (psw), the word beside it: the archive's bytes, then the
// first [executorkeep.ShedPlansMaxNamed] shed, largest first, whose paths are
// named and within [executorkeep.ShedPathMaxBytes], `<bytes> <path>` a line,
// then `+ <files> <bytes>` of the rest. Best effort, as [trimMarked]: a shed with
// no word is a capture saying none.
func planShedMarked(dest string) string {
	q := shellword.Quote
	return fmt.Sprintf(`{ [ -z "$psw" ] || { printf '%%s\n' "$(wc -c < %[1]s | tr -d ' ')" && printf '%%s' "$psw" | tr ';' '\n' | `+
		`awk 'n < %[3]d && $2 != "?" && length($2) <= %[4]d { print; n++; next } { m++; b += $1 } END { if (m) printf "+ %%d %%.0f\n", m, b }'; } > %[2]s 2> /dev/null || :; }`,
		q(dest), q(planShedMarkOf(dest)), executorkeep.ShedPlansMaxNamed, executorkeep.ShedPathMaxBytes)
}

// planShedMarkMaxBytes is the longest word [Runner.shedOf] reads: the
// archive's size, each named file's size and path, and the rest's count and
// bytes, each a line.
var planShedMarkMaxBytes = 20 + executorkeep.ShedPlansMaxNamed*(20+1+executorkeep.ShedPathMaxBytes+1) + 2 + 20 + 1 + 20 + 1

// shedOf is what the box says its pack shed of archive's plan files
// ([planShedMarked]): read only for a runner that keeps plan files, and held to
// the archive it names by its size and to the session's own plan paths, so a
// word an earlier pack left beside another archive says nothing. Nil where it
// says nothing this build reads.
func (r *Runner) shedOf(ctx context.Context, box sandbox.Sandbox, archive sandbox.SessionArchive) *executorkeep.ShedPlans {
	row := sessionPlans[r.harness.Name()]
	if row.Kind != PlanFiles {
		return nil
	}
	mark, err := box.ReadTail(ctx, planShedMarkOf(archive.Path), planShedMarkMaxBytes)
	if err != nil {
		log.WarnContext(ctx, "executor_session_shed_unread", "harness", r.harness.Name(),
			"session", archive.SessionID, "error", err.Error(), "detail", "the box's word on the plan files "+
				"its pack shed could not be read, so the capture is kept naming none")
		return nil
	}
	if mark.Size == 0 {
		return nil
	}
	var shed *executorkeep.ShedPlans
	if mark.Size <= int64(planShedMarkMaxBytes) {
		shed = parseShedMark(string(mark.Data), archive.Size, row, archive.SessionID)
	}
	if shed == nil {
		shedMarkRefused(ctx, r.harness.Name(), archive)
	}
	return shed
}

// logShed says on this node the plan files archive's pack shed, held to the
// capture's bounds ([executorkeep.ShedPlans.Within]: eight named, each path
// within [executorkeep.ShedPathMaxBytes] of plain bytes, the rest counted).
// recorded says the capture names them too; while a node applying the executor
// log does not read a capture naming them (executordomain.ShedCaptureNeeds),
// this line is the only word of them: no other field says a shed honestly, the
// capture's loss being for a capture not kept, and its trim for the
// transcript's cut.
func logShed(ctx context.Context, harness string, archive sandbox.SessionArchive, shed *executorkeep.ShedPlans,
	recorded bool) {

	if shed == nil {
		return
	}
	log.InfoContext(ctx, "executor_session_plans_shed", "harness", harness, "session", archive.SessionID,
		"archive_bytes", archive.Size, "recorded", recorded, "named", len(shed.Files), "more", shed.More,
		"more_bytes", shed.MoreBytes, "shed", shed.Sentence())
}

// parseShedMark reads a pack's word on the plan files it shed
// ([planShedMarked]): the archive's size, which must be size, then each file's
// size and its path under one of row's paths for session, then the rest's
// count and bytes. Anything else is no shed.
func parseShedMark(mark string, size int64, row planStore, session string) *executorkeep.ShedPlans {
	body, ok := strings.CutSuffix(mark, "\n")
	lines := strings.Split(body, "\n")
	if !ok || len(lines) < 2 {
		return nil
	}
	if n, ok := markCount(lines[0]); !ok || n != size {
		return nil
	}
	var shed executorkeep.ShedPlans
	for i, line := range lines[1:] {
		first, rest, ok := strings.Cut(line, " ")
		if !ok {
			return nil
		}
		if first == "+" {
			more, bytes, ok := strings.Cut(rest, " ")
			files, okFiles := markCount(more)
			total, okBytes := markCount(bytes)
			if !ok || !okFiles || !okBytes || i != len(lines)-2 {
				return nil
			}
			shed.More, shed.MoreBytes = files, total
			continue
		}
		bytes, okBytes := markCount(first)
		if !okBytes || !shedPathOf(row, session, rest) {
			return nil
		}
		shed.Files = append(shed.Files, executorkeep.ShedPlan{Path: rest, Bytes: bytes})
	}
	if !shed.Within() {
		return nil
	}
	return &shed
}

// shedMarkRefused logs a shed word this build does not read as a pack's: the
// box is the run's own, so its word is held to the pack's shape, never trusted
// past it, and the capture is kept naming no shed.
func shedMarkRefused(ctx context.Context, harness string, archive sandbox.SessionArchive) {
	log.WarnContext(ctx, "executor_session_shed_unread", "harness", harness, "session", archive.SessionID,
		"detail", "the box left a word on plan files its pack shed that is not one a pack writes, so the "+
			"capture is kept naming none")
}

// markCount reads a count a box wrote: a canonical decimal above zero.
func markCount(s string) (int64, bool) {
	v, err := strconv.ParseInt(s, 10, 64)
	return v, err == nil && v > 0 && strconv.FormatInt(v, 10) == s
}

// shedPathOf reports whether p is a file of one of row's plan paths for
// session: the file a file pattern names, or one under a directory's.
func shedPathOf(row planStore, session, p string) bool {
	if !executorkeep.ShedPathWithin(p) {
		return false
	}
	for _, path := range row.Paths {
		named := strings.ReplaceAll(path.Pattern, sessionToken, session)
		if _, glob := planGlobDir(named); glob {
			// As the shell globs: no dot file, nothing below the directory.
			if ok, err := pathpkg.Match(named, p); err == nil && ok && !strings.HasPrefix(pathpkg.Base(p), ".") {
				return true
			}
			continue
		}
		if dir, isDir := strings.CutSuffix(named, "/"); isDir {
			if under, ok := strings.CutPrefix(p, dir+"/"); ok && under != "" {
				return true
			}
		} else if p == named {
			return true
		}
	}
	return false
}
