// Package search is the engine's keyword search: the index of the company's
// pages and work items, the fan-out that divides one search's scan across the
// data nodes, and the two indexes beside it, of chat and of Gitlet's changes.
//
// # One ranker, and no vectors
//
// A document is found by the words it holds, in any of their forms, and ranked
// by BM25: [textindex] is the analyzer and the arithmetic, and this package the
// index it reads. NOTHING IS EMBEDDED AND NOTHING RANKS BY MEANING (ADR-3368,
// which supersedes ADR-0028): that half took an account with a second vendor, a
// vector for every document in the replicated estate, a duty to keep them current
// and an index over them.
//
// # Which corpora are searched together
//
// [Sources] is the whole of it: the knowledge base's pages and the native
// tracker's work items, one index over both, so a search of either is a filter.
// The company's CHAT is deliberately outside it, with an index of its own here
// ([ChatIndexer]): one-line acknowledgements beside written pages would move the
// statistics both are ranked by, and hand every query to whoever typed the
// shortest reply (ADR-0071). Gitlet's changes have a third ([ChangeIndexer],
// ADR-0156), unranked, since a listing of changes keeps its order.
//
// # The index of changes' words
//
// [ChangeIndexer] indexes Gitlet changes' titles and descriptions (ADR-0156,
// which holds its keys, batches and rebuilds). Its first build walks newest
// first by id over the rows at or below the code log's applied prefix where it
// began, and a forward walk over code_changes.position, never past that
// prefix, keeps every later move, so a record this node retains is never
// passed. Each document is keyed by its id's mint time, so newest is the same
// on every node, and its postings are one range of the postings key, so an
// edit or a purge removes them with no term list kept. [ChangeIndexer.Holding]
// reads the narrowest of a search's scope and words first and answers the
// newest minted changes holding every word, with how far each walk reached and
// the code log's position its writes were decided from.
//
// # The index crosses the estate boundary
//
// [Indexer] keeps the BM25 inverted list over [textindex]'s analyzer. Its
// sources are replicated rows and its index is this node's own, so no query
// joins them: every comparison is a batch from each side, and the walk that
// replaces the join repairs a drifted row, where a version compare only ever
// noticed a source that moved.
//
// # No page that could be among the best is left out
//
// A search answers what weighing every document that holds one of its words
// would. A cut to those that hold a common word most often loses the page that
// holds two common words once each, which is what a search for both is after, and
// nothing in the answer says so.
//
// What affords it is that little of the common words is read. A question in plain
// words holds several that most documents hold, so their lists are the corpus many
// times over, and they are worth next to nothing. The rarest word is weighed
// first, and once all the words left can add less than what the last of the best
// already has, no document unseen can be one of them: the words left are only
// looked up, for the documents still in the running ([tally.settle]). What is read
// is ONE READ IN ORDER, off an index that holds all a search asks of a posting,
// its document's bucket, length and container among it, and what a word is worth
// is kept beside the postings (kb_terms) rather than counted.
//
// Chat, a corpus of millions, keeps a bound, and says what it left unread
// ([ChatCut]).
//
// # Shards and the fan-out
//
// Every page and work item indexed carries a SHARD, a stable hash of its own
// identity into 64 buckets, so a re-filed source keeps its bucket. Nothing
// routes on it: every data node holds every bucket, and it only divides a scan.
// It stands after the term in the index a list is read through, so a
// participant reads its own buckets of a list and no others. A coordinator
// divides the buckets across the live data nodes and merges what comes back BY
// SCORE, never by rank: a rank says how a document stands in its own slice, so
// merging ranks would order by placement (a rank 1 on a weak slice would tie
// with a rank 1 on a strong one). BM25 stays comparable because every node
// holds the whole corpus: the scan is bucket-limited and the statistics are
// global. An assignment that does not answer is named (buckets answered,
// buckets missing, absent nodes), never silently truncated, because a short
// result is indistinguishable from a short corpus.
//
// # The chat index is a second corpus
//
// [ChatIndexer]'s walk is forward only over chat_messages.version with a durable
// watermark, and its statistics are maintained and kept per room, because a
// term's document count off the postings is a range count the length of its list
// (some 160 ms a term at a year of chat) and because a search is ranked by the
// rooms it searches, never the company's. Rows that vanish are followed
// explicitly: the retention prune by a rotation over the rooms, the compliance
// erase by a forward walk over chat_deletions.version (markers are never
// pruned). A replaced estate is announced ([ChatIndexer.RequestRebuild]) and its
// index dropped a batch a sweep from a durable mark, since one transaction would
// hold the node's only writer. A search names the rooms its viewer may see, and
// one naming none is refused, not read as everything.
//
// Documents, rooms and speakers are numbered, and a term's list is read through
// (term, room, document), so a search reads the part of a list its rooms hold,
// and a document's number says how long ago it was posted. A search reads a word's
// list from its newest back, a stretch at a time ([chatReach]), as far as
// [maxChatPostings] allow, or its share of what [chatWholeWords] of them would read
// in a search of more, and looks the word up in the older messages a rarer word
// found. So every message posted since then is weighed for it, and an older one that
// says two common words and nothing rarer is what an answer may miss. IT SAYS SO:
// [ChatFound.Cut] names the words and the instant, unless no message left unread
// could be among the best. A question of more than [chatSearchWords] words is
// answered by its rarest, and by the rest too while those find less than a page.
//
// # Plan gates
//
// The index's plan gate plans the indexer's own statements and holds them
// complete with storetest.StatementLiterals over kb_docs, kb_postings and
// kb_terms, because its hand-written copies had drifted and could not fail.
//
// # A read of another domain's table is a named, exported statement
//
// This package reads tables it does not own (the tracker's tasks and
// relations, the knowledge base's page heads, Gitlet's changes) for the index,
// the backlinks and the index of changes' words. Each of those statements is a
// function returning the statement and its arguments ([TaskVersionsRead],
// [LinkedTasksRead] and the rest), and it is the one the reader runs, so the
// gate of the package that owns the table — the one that owns its indexes —
// plans exactly what runs. Written inline, none of them could be planned by
// anything but a copy, and a copy certifies a statement nobody runs.
package search
