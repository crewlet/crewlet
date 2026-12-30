# Search

How the knowledge search is answered, what it costs, and what a fleet can do
when the corpus outgrows one node's CPU.

> **This page is about the KNOWLEDGE corpus**: pages and work items, behind
> the `knowledge.Searcher` seam and the `search_knowledge` tool. Chat is
> searched too, but of this page only [how words match](#how-words-match) and
> the query's size apply to it: it has an index of its own, and no query reads
> both. See
> [Chatlet § Search](../concepts/chatlet.md#search) and
> [ADR-0071](../../adr/0071-chat-is-a-keyword-corpus-and-takes-no-vectors.md).
> Chat search is also the only search here with a **viewer**: every chat search
> is answered for its asker. The node that ranks it resolves the rooms that
> person may read and ranks over those alone, the index refuses a query that
> names no rooms rather than read it as every room, and an answer says how many
> rooms it searched.

Search is answered from **a data node's own tables**. Every data node holds the
whole corpus ([Scaling](../concepts/scaling.md)), so it answers with no lookup
leaving the machine and no dependence on a peer. A node without the `data` role
holds none of it and asks a data node ([When the estate does not
answer](#when-the-estate-does-not-answer)). A fleet can divide the **work**, not
the data.

---

## How words match

Every keyword search reads words one way: the knowledge base's, chat's, the one
over [Gitlet's changes](../concepts/gitlet.md#searching-changes-by-their-words),
a seat's over [its own sessions](../concepts/code-sandbox.md#a-seat-reads-its-own),
and the one over the engine's built-in documentation.

- **A word is found in any of its forms.** "deploys", "deployed" and
  "deployment" are one word to a search, by the published rules of the
  [English stemmer](https://snowballstem.org/algorithms/english/stemmer.html)
  with a few exceptions, which keep apart words a company tells apart
  ("product" and "production", "engine" and "engineer"). A word in another
  alphabet, or one holding a digit (`k8s`), is found as it is written.
- **The form you type counts most.** A ranked search counts any other form at
  about a third of it, so of two pages alike the one that uses your word comes
  first. Where nothing is ranked (a listing of changes, a seat's sessions), a
  word in any form is a match like another.
- **Case and accents don't count.** "uber" finds "Über", and "strasse" finds
  "Straße".
- **Text written without spaces is searched inside.** Chinese, Japanese, Korean,
  Thai, Lao, Khmer and Burmese are read as each two neighbouring characters, so
  a word is found anywhere in a sentence. A single character is found only where
  it stands alone.
- **A word is two or more letters or digits**, and anything else parts two:
  `deploy-pipeline` is "deploy" and "pipeline". A word is never matched by a
  piece of it (`dep` does not find "deploy"), and there are no phrases,
  wildcards or operators.
- **A name typed whole finds what writes it whole first.** A path, a metric, a
  setting, a host or a work item's key (`internal/search/fanout.go`,
  `PAY-123`) counts as it is written, beside its words, wherever a search ranks:
  pages, work items, chat and the built-in documentation. A name is words with
  one `.`, `_`, `-`, `/` or `:` between each two, up to 64 bytes in all, so an
  address is found with or without its `https://`.
- **What shares no word with the query is not found**, however close it is in
  meaning ([why](../concepts/knowledge-system.md#nothing-is-ranked-by-meaning)).
  Ask again in the words the text would use.

---

## The index, and the bucket each document carries

A search ranks by BM25 over the engine's own inverted list, in this node's
database: how often a document holds each word of the query, how rare the word
is in the whole corpus, and how long the document is.

Every indexed document carries a **search shard**: a stable hash of its identity
into 64 fixed buckets. See
[Every document carries a bucket](../concepts/knowledge-system.md#every-document-carries-a-bucket)
for what it is a function of and what it deliberately is not.

A search can be told to read only part of that range. On a single node nothing
tells it so: it reads every bucket.

---

## What a search takes, and what it answers

**A query is at most 400 bytes**, on every surface: a seat's `search_knowledge`,
`search_work_items` and `search_messages`, the operator's tools, the API's `knowledge`, `work_search` and `GET /chatlet/search`
(`bad_params`, naming the size and the limit), and the dashboard, which sends
nothing past it and says why. A longer query is **refused, never cut**: a search on its first part
answers another question, and past 400 bytes it is a pasted thread no ranker
improves.

**A hit shows the stretch of its document that holds the most of the query**,
wherever in it that stands, a word written once counting for more than one on
every line. A page found by its title alone shows its opening. On the dashboard
the words that matched are marked, in the forms the text writes them.

**Every answer says what it covered**, in `coverage`
([below](#when-part-of-the-corpus-is-not-scanned)), knowledge and work-item
searches alike. A `knowledge` question with no phrase searches nothing and says
whether this node could (`available`, and `reason` where it could not), which a
screen asks before anybody types.

---

## What one search costs

A search reads the lists of the words it asks for, the rarest first, so its cost
follows its **words** rather than the corpus: one a few documents hold is read in
under a millisecond, one that half of them hold in some fifty. The commonest words
of a question are hardly read: once they can bring no other page among the best,
they are only looked up in the pages already there. **No page that could be among
the best is left out**, so the one page that holds two common words once each is
found.

Measured over 50 000 documents, on two cores of a cloud server, the time nineteen
searches in twenty finish within (p95), by how many run on the node at the same
moment:

| Searched for | One at a time | Eight at once |
|---|---|---|
| a word 25 documents hold | 1 ms | 16 ms |
| three words, the commonest in 3 % of the documents | 6 ms | 63 ms |
| one word half the documents hold | 56 ms | 270 ms |
| five words, one of which half the documents hold | 28 ms | 140 ms |
| a question of ten words, seven of which a quarter to nearly all of the documents hold | 108 ms | 606 ms |

The last column is a node running a company: seats taking turns, the dashboard, a
person. The metric `crewlet.tracker.search.concurrency` says how many run at once
on yours; see [Metrics](../reference/metrics.md). These are one machine's figures,
so treat them as a projection until measured on yours;
[Replication](replication.md#three-things-ci-cannot-prove) says the same.

A search has a **one-second budget**, past which `search_slow` fires. A fleet
divides the scan well before that.

---

## When a fleet divides the scan

Above **50 000 documents**, a company with more than one data node divides the
buckets between them. Each scans its own contiguous range, returns its best
candidates *with their scores*, and the asking data node merges them.

The division is computed, not configured, and every node computes the same one:
sort the live data nodes' ids, give each a contiguous range, hand the remainder
to the first few. 64 buckets over three data nodes is 22, 21, 21.

Below that floor the asking data node answers alone: there even the costliest
search takes about a tenth of a second on one node, and dividing it would put
work on every data node and let a slow one leave a hole in the answer.

**A third of the buckets is not a third of the time.** Each participant finds a best
hundred of its own among fewer documents, so it reads further into the common words
before it can leave them: a question takes half the time, not a third. A rare word
is quick either way.

```mermaid
sequenceDiagram
    participant S as Seat's data node (asking)
    participant A as node-a
    participant B as node-b
    S->>S: scan buckets 0-21
    S-)A: slice request (assignment table)
    S-)B: slice request (assignment table)
    A--)S: top candidates for 22-42, with scores
    B--)S: top candidates for 43-63, with scores
    S->>S: merge by score
```

### What travels, and what does not

The request carries the query and the whole assignment table; each node answers
only for its own row. Nothing is durable: no stream, consumer, acknowledgement
or record afterwards. A request nobody serves never existed. Deliberate: a
search writing two records and an audit row per keystroke would make the audit
log a function of how often somebody typed.

---

## Why the merge is by score

Each node returns its top candidates **with their scores**, and the asking node
merges them into one list by score, never by rank. A rank says how a document
stands in its own slice, so merging by rank orders by placement: the best of a
weak slice would stand level with the best of a strong one, and ahead of its
second.

The scores are comparable because every data node holds the whole corpus, so how
many documents there are and how many hold each word come from its complete tables
whatever buckets it scanned. **The scan is bucket-limited; the statistics are
global.** The slices are disjoint, so the best of the whole corpus is among the
best of each.

---

## When part of the corpus is not scanned

A node that is restarting, overloaded or gone does not answer its assignment.
The asking data node holds the whole corpus and could have answered alone, which
is why a short answer must say so: one fewer result looks identical to a corpus
with one fewer document. There are two more ways not to cover an assignment.

- **Lexical index still building.** Every data node holds the whole corpus, but
  the **lexical index over it is each node's own**, built by its own walk on its
  own schedule. A node that joined minutes ago holds every document and can find
  none. It answers its range and says so, and the coordinator counts its buckets
  missing rather than merging an almost-empty answer under complete coverage. It
  clears when that node finishes its first lap over what the search reads:
  neither the pages nor the work items wait for the other's. It applies to the
  asking node too: a freshly booted node reports its own range missing on the
  search that finds it so, and gives that range to its peers for the half minute
  after.
- **Copy out of service.** A node whose copy is out of service for what the
  search reads (the tracker for a work-item search, the knowledge base for a
  knowledge search) is wrong rather than behind (its applier stopped, its rows
  below the log), and its index is over rows that stopped being the fleet's. It
  answers its range saying so and is counted missing the same way
  ([ADR-0079](https://github.com/crewlet/crewlet/blob/main/adr/0079-a-domains-fault-takes-only-its-own-copy-out-of-service.md)).

Both **last** (a first lap takes minutes; a copy stays out until it recovers or
its node adopts a snapshot) while every node holds the whole corpus, so the
others can scan that share. A node that hears a participant answer that it
covered nothing gives that node, **itself included** when its own scan said so,
**no range for half a minute** for searches of the same sources, and divides every
bucket among the rest; when every node is known not to cover, all are asked again.
Only the search that hears it is partial; the next is complete, and the node is
asked again once the half minute is up, which brings a recovered node back.

Every partial answer is **labelled in the answer itself**, not a log line on the
asking node: every answer carries
`coverage{nodes:[{id,answered,error}], complete, buckets_missing}`: every
participant, whether it covered its range and if not why (silent inside the
budget, still building its index, its copy out of service, or the fleet could
not be asked), and whether the asking node scanned that range in its place. A
seat's own `search_knowledge` and `search_work_items` answers say so in words,
because a seat reading five results of what should be eight would conclude the
other three do not exist. The `search_scoped` alarm reports the fraction of
searches answered that way; see [Alarms](../reference/alarms.md).

The two search alarms are kept apart because they cost different things:

| Alarm | What happened | What the answer lost |
|---|---|---|
| `search_scoped` | A node did not cover its assignment: silent, its lexical index not past its first lap, or its copy of what the search reads out of service. | A range of the corpus went unscanned. |
| `search_slow` | The searches this node coordinated (a seat's `search_knowledge` or `search_work_items`, a person's) are over their one-second p95 target. | Nothing yet. The corpus has outgrown what one node's share can scan in the budget. |

Each search is timed in `crewlet.tracker.search.scan.duration` by the node
that coordinated the scan, whichever node's request asked. A
connected wiki does its own searching and is not timed.

**The asking data node never needs the broker for what it can scan itself.** It
scans its own range directly. When it has given itself no range (its last search
said it could not cover that kind, so peers took its share), it still scans in
their place whatever range the peers leave uncovered (broker unreachable, peer
silent, peer covered nothing) before it answers; otherwise a broker hiccup would
be a fleet-wide outage of a read every data node can serve alone. The peers that
did not answer are named in the coverage, which stays complete. A range goes
missing only when neither its assigned node nor the asking node could cover it
(the asking node's own index still building, or its own copy out of service),
which its coverage entry for each missing range says.

### When the estate does not answer

The bucket division is how the corpus is scanned. A node without the `data` role
asks a data node (each holds the whole estate) to run the search, and a search
none could run is answered as **covering no node** (`coverage.nodes` empty,
`coverage.complete` false), not as an empty list: a seat is told the knowledge
base could not be searched, never "nothing matched". A work-item search no data
node could run is an error the caller is told, for the same reason. Bucket
coverage says something narrower: a search that ran, with a range unscanned.

---

## The index also derives a page's backlinks

The lexical index reads every page body and task description to tokenise it, and
the same read extracts the page ids the body links to (`/doclet/pages/<id>` or
the dashboard's `#/doclet/pages/<id>`, outside code) into this node's
`page_links` table. That is where a page's **Linked from** comes from (the
`page` answer's `linked_from`), so it has the index's staleness: a body saved a
moment ago lists its links once the next lap reads it. Links are read from pages
and tasks both, so they are answered by a data node whose copies of **both** the
knowledge base and the tracker are in service (the node asked, when its own copy
of either is out of service, is another one;
[ADR-0079](https://github.com/crewlet/crewlet/blob/main/adr/0079-a-domains-fault-takes-only-its-own-copy-out-of-service.md)),
and `linked_from_status: unavailable` when no data node's are.

Until a node has finished its first lap over both pages and tasks it cannot say
what links to a page, and the `page` answer says `linked_from_status: building`
rather than an empty list, which would read as "nothing links here".

**An upgrade that changes what the index derives needs no rebuild command.**
Every indexed row records the derivation it was built under (`kb_docs.derivation`,
compared against the build's `search.IndexDerivation`), and a row built under an
older one is re-derived on the next lap like a row whose source moved. Until
that lap finishes the node reports `building`.

---

## If search is slow

1. **Check the corpus against the fleet.** `search_slow` fires against the
   interactive p95 target. Adding a data node divides the buckets again with no
   configuration and no rebuild; a node without `data` takes no range.
2. **Check how many searches run at once**
   (`crewlet.tracker.search.concurrency`): they share the node's cores, so eight
   at once cost each several times what one costs alone.

There is nothing to tune: there is no shard count to set and no routing table.
The bucket count is fixed for a deployment's life: changing it re-buckets every
document, costing a full index rebuild rather than a rebalance.
