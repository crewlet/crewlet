# Architecture decision records

A decision that binds **more than one package** is recorded here. A decision
that lives inside one package is recorded in that package's own doc comment,
where `go doc` puts it beside the code — and it does not get a record here.

That single criterion is the whole of the filing rule, and it exists because
this repository has already paid for the alternative. `internal/textcut`,
`internal/whsec`, `internal/jsprovision`, `internal/httpx`,
`internal/api/httpjson`, `internal/tokens`, `internal/procgroup`,
`internal/runtoken`, `internal/clientsource`, `internal/hostbox` and
`internal/solo` all exist for one reason: a rule was written down twice, the
copies disagreed, and nothing compared them. `internal/jsprovision`'s own doc
names the failure exactly — *"five decisions spelled separately, each doc
comment asserting it matched the other with nothing enforcing that it did."*
A tree of records that restated package docs would be that failure with a
directory of its own. So an ADR here never restates its authority; it names it.

## Why these exist at all, when the package docs are this good

They do not exist because the reasoning was missing. Before the first record
here was written, the rule it carries was already stated correctly in
`internal/statelog/doc.go`, in `docs/guides/replication.md`, in
`docs/concepts/architecture.md` and in `CLAUDE.md`. It was still not taken into
account, and the reason is visible in the tree: **every rule here that has a
gate has never been re-litigated, and every rule held by prose alone has
decayed.**

The table below is the evidence, **as it stood when this directory was
created**. It is deliberately a historical record rather than a live one — two
of its rows acquired a gate in the same change that wrote it, and a table
edited to keep up would lose the only thing it is for, which is that the two
columns correlate.

| Rule | Held by, then | What had happened |
|---|---|---|
| No statement names both estates | a static walk | never broken |
| One store driver in the binary | a test | never broken |
| One outbound HTTP transport | a static walk | never broken |
| One writer of a live stream's config | a static walk | never broken |
| A skip is not a pass | `internal/skipgate` | never broken since |
| Every commit is signed off | a script | 61 of 361 commits missed it before the script |
| Fleet-agreement state belongs in coordination | prose | eight tables, four repair migrations — and a ninth found while writing this |
| The replicated estate is written only by an applier | prose | three bypasses, none reviewed as one |
| Every node-local table is swept on every node | prose, at the field that implements it | six of seven sweeps took the wrong default, including the audit log's |
| The Makefile matches `ci.yml` | prose | unchecked, and nothing would notice |

Every rule in the top half was still true. Every rule in the bottom half had
decayed, and the last of them is the sharpest: the rule was written out in full
at the definition of the very field that carries it, and six of the seven call
sites ignored it anyway. Reading is not enforcement.

So the load-bearing field of a record here is **`Enforced-by:`**, and the
record is the preface to the gate rather than a substitute for it. An ADR
whose `Enforced-by:` is `nothing` is allowed, and it must say so in that word,
and it is then listed in `adr.Unenforced` with a reason — two-sided,
so an entry that stops being true fails the build. Writing `nothing` is the
honest answer often enough that hiding it would be the worse outcome; what is
not allowed is leaving the question out.

## The fields, and how they differ from a generic template

A generic ADR template asks for Context, Options Considered, Decision and
Consequences. Four of those survive here under other names; three fields are
particular to this repository and one is missing on purpose.

| Field | What it is for |
|---|---|
| **Status** | `accepted` or `superseded`. A superseded record keeps its number and its text, and gains `Superseded-by:`. Numbers are never reused and a record is never edited into a different decision — the reasoning somebody acted on has to stay readable. |
| **Authority** | The ONE package or page whose own doc holds the detail. The record states the decision and why the obvious alternative is wrong; everything else stays at the authority, and the record is forbidden to restate it. This is the field that stops the tree becoming a second copy. |
| **Enforced-by** | A named test, a compile error, or the literal `nothing`. A test named here must exist, and one named with its package (`internal/engine.TestX`) must be declared in that package. More than one is listed beneath the field, one per line, and a new one goes at the end, so two changes adding gates at once merge instead of conflicting on one line. |
| **Measured** | The numbers the decision was settled on. This repository argues with measurements — 1.7 ms to create a consumer, 1 min 44 s against 50 ms for an index, K1 at 1.2, a delivery budget of 25 — and a Pros/Cons list discards the only thing that makes a decision hard to re-litigate later. Omit it only when there was genuinely nothing to measure. |
| **Cost-when-tried** | What the obvious alternative cost *when it was tried here*. Forensic rather than speculative, which is the difference from a generic "Considered Options" section: this repository has usually already run the experiment, and the incident is the argument. |
| **Tag-status** | `unreleased`, or the tag that first shipped the decision. A `v*` tag is the only compatibility boundary this project has, so a surface no tag has shipped can be changed outright — see `CONTRIBUTING.md`. Today every record reads `unreleased`; re-check with `git tag --merged` rather than trusting that sentence. |

There is no Consequences section. What a decision costs belongs in the same
paragraph as the decision, not in a list underneath it that nobody updates.

## Writing one

Copy `0000-template.md` and number it by the pull request that adds it: open
the pull request, then name the file `NNNN-a-short-imperative-title.md` and
its heading `ADR-NNNN` with that number, four digits or more (`2950-…`). Two
pull requests open at once never take one number, so neither renumbers its
record and every citation after the other merges. One pull request adds one
record, and `scripts/check-adr-numbers.sh` holds its number in CI. A record's
file is never removed: a decision undone is superseded by a new record, and one
whose code is gone stays with `Enforced-by: nothing`. A retitle renames the file
and keeps its number.

Then add the record's id to its authority's doc — a package doc comment for a
package, the page itself for a page — because the anchor is checked in both
directions:

- a record naming an authority whose doc does not carry the record's id fails;
- a doc carrying an id that no record declares fails.

That is what puts the decision in front of the person about to violate it.
`go doc ./internal/statelog` shows `ADR-0002` on its first screen, and the
record it names is a page long rather than the framework's whole argument.

The gate is `internal/adr`, it runs inside `make check`, and it is the thing
without which this directory becomes `docs/reference/design-decisions.md` —
which was this repository's ADR register under another name, carried fifteen
decisions, was referenced by nothing, was read by nobody, and had drifted into
six false statements by the time anybody checked.

## The records

The directory listing is the index: each file is named by its decision, and
each record states its own Status and Enforced-by. No table repeats them, so
two records added at once share no line.
