package executor

import "github.com/crewlet/crewlet/internal/shellword"

// claudeSelectorFloor is the oldest release whose instructions records were
// measured to show the memory selector's gate ([claudeMemoryTraces]). Below it
// only a picked file's attachment marks a run, so a selector that picked
// nothing is missed; and a pass a later release opens is not marked, since the
// gate reads a newer release as this one.
const claudeSelectorFloor = "2.1.330"

// claudeMemoryEvent is the type of the line a run's script adds where the
// run's memory selector ran: its request is in no result, per-model usage, cost
// or saved total, and no record of it is written (measured on 2.1.330), so the
// run's figure is short ([claudeEvents.spendGap]).
const claudeMemoryEvent = "crewlet.claude_memory_selected"

// claudeMemorySeen is where a run's script notes each trace of its memory
// selector the session's record held: `pick`, or a time and the index's state
// an instructions record left (`in`, `out`, or `-` for no change); and `unread`
// where its subagents' records were not each read, which the run's stream says.
func (p Paths) claudeMemorySeen() string { return p.WorkDir() + "/claude-memory-seen" }

// claudeMemoryLooks is where a run's selector watcher keeps, for the session's
// record, its inode, the bytes it has read of it and its size at that look.
func (p Paths) claudeMemoryLooks() string { return p.WorkDir() + "/claude-memory-looks" }

// claudeMemoryTraces is awk reading the selector's traces in a session's
// record, its lines filtered to them first: a file it picked reaching a model
// (`relevant_memories`, read where picks is set), and its gate (flag
// tengu_moth_copse or CLAUDE_MEMORY_STORES) keeping the index out of the
// instructions. Each run's start records them where they changed: an AutoMem
// entry at the index's path puts it in, a `changed` record's `removed` naming
// it takes it out, a whole one (a session's first, the first after a
// compaction) without it leaves it out (measured on 2.1.330). A line before
// since is not the run's; its time is its last `timestamp`, the record's own,
// written after the attachment (the line's only one on 2.1.330, measured). A
// string's quotes are escaped, so no tool's output holds a key these match.
const claudeMemoryTraces = `{ t = $0; ts = ""; while ((i = index(t, "\"timestamp\":\"")) > 0) { t = substr(t, i + 13); ts = substr(t, 1, 24) }
  if (since != "" && ts < since) next }
index($0, "\"attachment\":{\"type\":\"relevant_memories\"") { if (picks != "") print "pick"; next }
{ if (index($0, "\"path\":" ix ",\"type\":\"AutoMem\"")) st = "in"
  else if (index($0, "\"changed\":true")) st = index($0, ix) ? "out" : "-"
  else st = "out"
  print ts " " st }`

// claudeMemorySelected defines what reads a run's memory selector's traces off its
// session's records (s): cmtrace; cmlook, which notes the run's own
// ([Paths.claudeMemorySeen]) from the whole lines a record gained since its last look
// (none where its file and size held), from its start where it shrank or another file
// took its name, whole past [countHeld]; cmat, which reads the stream's init line once
// it is whole (one snapshot), never again (a rewritten stream keeps the first), and makes
// cm unknown where it names another directory than cm was judged in (cmdir, then that one,
// so it judges once) but the launch's other place (cmalt); cmmain, the watcher's look
// ([claudeMemoryWatch]); and cmselected, which stops the watcher, reads every record whole,
// the time bounding it, and says if the selector ran: a file picked, or an index holding
// notes beside a topic file as the run began (cm) left out at its end. Only a trim drops a
// trace, within a poll. Needless with such an index and memory off; blind to an empty or no index.
func claudeMemorySelected(paths Paths) string {
	q := shellword.Quote
	main := claudeSessionFile(paths)
	seen := q(paths.claudeMemorySeen())
	looks := q(paths.claudeMemoryLooks())
	agents := q(paths.ClaudeConfigDir()+"/projects/"+claudeProjectDir) + `/"$s"/subagents`
	picks, instructions := q(`"attachment":{"type":"relevant_memories"`), q(`"attachment":{"type":"instructions"`)
	return `cmtrace() { awk -v since="$1" -v picks="$2" -v ix="\"$cmdir/` + claudeMemoryIndex + `\"" '` + claudeMemoryTraces + `'; }
cmlook() { cmf=$1 cmo=$2; shift 2; crplain "$cmf" && cmi=$(LS_BLOCK_SIZE=1 ls -iln -- "$cmf" 2> /dev/null) || return 0
read -r cmi _ _ _ _ cmz _ <<CMLS
$cmi
CMLS
cmj=; cmq=0; cmy=; [ ! -f "$cmo" ] || read -r cmj cmq cmy < "$cmo" || :
[ "$cmj" != "$cmi" ] || [ "$cmy" != "$cmz" ] || return 0
` + countHeld("cmz") + ` || { grep -a -F "$@" "$cmf" | cmtrace "$ck" 1 >> ` + seen + ` && printf '%s 0 %s\n' "$cmi" "$cmz" > "$cmo"
return 0; }
{ [ "$cmj" = "$cmi" ] && ` + countHeld("cmq") + ` && [ "$cmq" -le "$cmz" ]; } || cmq=0
cmc=$(mktemp "$cmo.XXXXXX") || return 0
tail -c +$((cmq + 1)) "$cmf" 2> /dev/null | head -c $((cmz - cmq)) > "$cmc"; cmn=$(wc -c < "$cmc" | tr -d ' '); cml=0
[ "$(tail -c 1 "$cmc" | wc -l | tr -d ' ')" = 1 ] || cml=$(tail -n 1 "$cmc" | wc -c | tr -d ' ')
` + countHeld("cmn") + ` && ` + countHeld("cml") + ` && cmr=$((cmn - cml)) &&
head -c "$cmr" "$cmc" | grep -a -F "$@" | cmtrace "$ck" 1 >> ` + seen + ` && printf '%s %s %s\n' "$cmi" $((cmq + cmr)) "$cmz" > "$cmo"
rm -f "$cmc"; }
cmat() { [ -z "${cmad-}" ] && [ -s ` + q(paths.Stream()) + ` ] || return 0
cmb=$({ wc -c < ` + q(paths.Stream()) + `; } 2> /dev/null) && [ -n "$cmb" ] &&
  cma=$(head -c $cmb ` + q(paths.Stream()) + ` 2> /dev/null | grep -a -m 1 -F -- ` + q(claudeInitLine) + `) &&
  [ -z "$(head -c $cmb ` + q(paths.Stream()) + ` 2> /dev/null | tail -c 1)" ] || return 0
cmad=1; cma=$(printf '%s\n' "$cma" | sed -n 's/.*"memory_paths":{[^}]*"auto":"\([^"\\]*\)".*/\1/p')
case $cma in '~/'*) cma=$HOME/${cma#'~/'} ;; esac
cma=${cma%/}; [ -n "$cma" ] && [ "$cma" != "$cmdir" ] || return 0; [ "$cma" = "$cmalt" ] || cm=; cmdir=$cma; }
cmmain() { cmat; mkdir -p ` + looks + ` && cmlook ` + main + ` ` + looks + `/main -e ` + picks + ` -e ` + instructions + `; }
cmwrote() { ls -i ` + main + ` 2> /dev/null; wc -c 2> /dev/null < ` + main + `; }
cmselected() { [ -z "${cmw-}" ] || { kill "$cmw" 2> /dev/null; cmw=; }
cmat
{ ! crplain ` + main + ` || grep -a -F -h -e ` + picks + ` -e ` + instructions + ` ` + main + `
[ ! -d ` + agents + ` ] || ` + shellword.OverFound(`find `+agents+` -name '*.jsonl' -type f -print0`,
		`sh -c `+q(`grep -a -F -h -e `+picks+` "$@"; [ $? -lt 2 ]`)+` sh`) + ` || echo unread >> ` + seen + `; } 2> /dev/null | cmtrace "$ck" 1 >> ` + seen + `
! grep -q '^unread$' ` + seen + ` || printf '\n%s\n' '` + lostUnreadMark + `'
! grep -q '^pick$' ` + seen + ` || return 0
[ -n "${cm-}" ] && [ "$(cmwrote)" != "$cw" ] || return 1
cms=$(grep -E '^[0-9][^ ]* (in|out)$' ` + seen + ` | sort | tail -n 1); cms=${cms##* }; [ "${cms:-$cp}" != in ]; }
`
}

// claudeMemoryBefore is the part of a run's script that keeps, just before its
// harness starts, what its selector mark starts from: as cmdir, the memory's
// directory its launch named ([Paths.memoryAnnounced]), and as cmalt the place
// it restored it to as well, whose files are the same notes; as cp, the index's state
// the session's instructions records leave; as ck, the second the run's records
// begin at, BY TIME, NEVER BY LINE, since a compaction trims the transcript to
// the history from it on and renames that over it ([claudeLocalGCFloor]); as cw,
// the record's inode and size, which a harness that wrote nothing leaves; and
// as cm, from [claudeSelectorFloor] on, whether the index held notes beside a
// topic file, without which the selector asks nothing (measured).
func claudeMemoryBefore(paths Paths) string {
	q := shellword.Quote
	main := claudeSessionFile(paths)
	return `cmdir= cmalt=; [ ! -f ` + q(paths.memoryAnnounced()) + ` ] || { IFS= read -r cmdir; IFS= read -r cmalt; } < ` +
		q(paths.memoryAnnounced()) + ` || :; [ -n "$cmdir" ] || cmdir=${chout:+` + q(paths.ClaudeRunConfig()+"/projects/"+claudeProjectDir+"/memory") + `}
cmdir=${cmdir:-` + q(paths.claudeMemoryDir()) + `}
cp=; ! crplain ` + main + ` || cp=$(grep -a -F '"attachment":{"type":"instructions"' ` + main + ` 2> /dev/null |
  cmtrace '' '' | grep -v ' -$' | tail -n 1); cp=${cp##* }
ck=$(date -u +%Y-%m-%dT%H:%M:%S); cw=$(cmwrote); : > ` + q(paths.claudeMemorySeen()) + `; rm -rf ` + q(paths.claudeMemoryLooks()) + `
cm=; if at ` + floorArgs(claudeSelectorFloor) + `; then [ ! -s "$cmdir"/` + q(claudeMemoryIndex) +
		` ] || ! find "$cmdir"/ -type f -name '*.md' ! -name ` + q(claudeMemoryIndex) +
		` 2> /dev/null | grep -q . || cm=1; fi`
}

// claudeMemoryWatch is the watcher beside a run's harness that notes its
// selector's traces in the session's own record as they appear, each
// [spawnedRecordsPoll], until cmselected stops it: a trim drops only what was
// written within a poll of it. Only from [claudeLocalGCFloor] on, where a run's
// transcript is trimmed, and only that record: the trim rewrites the session's
// file alone, never a subagent's (read in 2.1.304, 2.1.310, 2.1.322 and
// 2.1.330), which cmselected reads whole. Its output goes nowhere, so a sleep
// it leaves behind holds none of the script's.
func claudeMemoryWatch() string {
	return `cmw=; if at ` + floorArgs(claudeLocalGCFloor) + `; then ( while ! gone $$; do cmmain; sleep ` +
		spawnedRecordsPoll + `; done ) > /dev/null 2>&1 & cmw=$!; fi
`
}
