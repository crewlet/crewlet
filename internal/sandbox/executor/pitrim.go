package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// trimRelease is the release Pi's trim was measured on ([trimmer]): the one
// release a session continues on ([piSupported]).
func (Pi) trimRelease() string { return piSupported() }

// piTrimAwk is the cut [Pi.trimRecord] runs over the session file twice. The
// first pass reads each line's own id and parentId, where 1.6.0 writes them and
// never inside a payload, and the newest compaction. The second walks the
// active branch as pi does, from the last line to the root (walk), and prints
// the header; of the branch's lines before the compaction's firstKept one, the
// kinds 1.6.0 reads there (keep), each linked onto the one kept before it; the
// firstKept line linked onto the last of them; and every line after it as
// written. It fails where the compaction or its firstKept line is not on that
// branch (a tree moved to before them resumes what the cut would leave out),
// the branch does not reach its root by lines each before its child's (of an id
// written twice pi reads the last), the header is no v3 session's, a line up to
// the firstKept one is of a shape 1.6.0 does not write, or nothing is left out.
var piTrimAwk = `function shape(l) {
  if (l ~ /^[{]"type":"custom(_message)?",/) {
    if (!match(l, /,"id":"[0-9a-f-]+","parentId":(null|"[0-9a-f-]+"),"timestamp":"[^"]*"[}]$/)) return 0
    is = RSTART + 7
  } else if (l ~ /^[{]"type":"[a-z_]+","id":"[0-9a-f-]+","parentId":(null|"[0-9a-f-]+"),"timestamp":"/) {
    is = index(l, ",\"id\":\"") + 7
  } else return 0
  id = substr(l, is); id = substr(id, 1, index(id, "\"") - 1)
  ps = is + length(id) + 13
  pl = (substr(l, ps, 4) == "null") ? 4 : index(substr(l, ps + 1), "\"") + 1
  return 1 }
function point(l, v) { shape(l); return substr(l, 1, ps - 1) v substr(l, ps + pl) }
function keep(l) {
  if (l ~ /^[{]"type":"(model_change|thinking_level_change)",/) return 1
  if (l ~ /^[{]"type":"message","id":"[0-9a-f-]+","parentId":(null|"[0-9a-f-]+"),"timestamp":"[^"]*","message":[{]"role":"system",/) return 1
  return index(l, "{\"type\":\"custom\",\"customType\":\"pi.virtual-model-state\",") == 1 }
function walk(i, n) {
  if (i == "") return 0
  for (n = 0; i != ""; i = par[i]) { if (!(i in at) || (n && at[i] >= n)) return 0; n = at[i]; on[i] = 1 }
  return 1 }
BEGIN { h = "{\"type\":\"session\",\"version\":3,\"id\":\""; c = "{\"type\":\"compaction\",\"id\":\""
  f = "\"firstKeptEntryId\":\""; p = "null" }
NR == FNR { if (FNR == 1) hd = (index($0, h) == 1)
  else if (substr($0, length($0)) != "}") { if (!bad) bad = FNR }
  else if (!shape($0)) { if (!bad) bad = FNR; last = "" }
  else { at[id] = FNR; last = id; par[id] = (substr($0, ps, 1) == "\"") ? substr($0, ps + 1, pl - 2) : ""
    if (index($0, c) == 1) { cn = FNR; cid = id; fk = ""; i = index($0, f)
      if (i) { fk = substr($0, i + length(f)); fk = substr(fk, 1, index(fk, "\"") - 1) } } }
  next }
FNR == 1 { k = (fk ~ /^[0-9a-f-]+$/ && (fk in at)) ? at[fk] : 0
  ok = hd && k && k <= cn && (!bad || bad > k) && walk(last) && (cid in on) && (fk in on)
  if (!ok) exit
  print; next }
FNR < k { if (keep($0) && shape($0) && (id in on) && at[id] == FNR) { print point($0, p); p = "\"" id "\"" } else cut++; next }
FNR == k { print point($0, p); next }
{ print }
END { exit !(ok && cut > 0) }`

// trimRecord cuts a session file to what 1.6.0's resume loads
// ([piTrimAwk]): pi walks the branch back from the last line by parentId,
// rebuilds the tools from every system message on it and reads the thinking
// level and model off it, so the lines before the firstKept one that it reads
// are kept and re-linked. A resume of the cut file sent the request a resume of
// the whole one did, byte for byte (measured; docs/concepts/code-sandbox.md).
func (Pi) trimRecord(src, dst string) string {
	return fmt.Sprintf(`awk %[3]s %[1]s %[1]s > %[2]s`, src, dst, shellword.Quote(piTrimAwk))
}
