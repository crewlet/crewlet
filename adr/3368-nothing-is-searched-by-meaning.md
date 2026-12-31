# ADR-3368: Nothing is searched by meaning

- **Status:** accepted
- **Authority:** `internal/search`
- **Enforced-by:**
  - `internal/search.TestNoStatementRanksByAVector`
  - `internal/providers/llm.TestNoModelIsReachedOverAVendorsHTTPAPI`
- **Measured:** known-item searches over three sets of docs, one section a document, as the mean reciprocal rank (1 is always first). A section's own heading with one word in another form: 0.390 before a word's forms were one term and 0.519 after over this repository's docs, 0.599 and 0.748 over k0s's, 0.690 and 0.829 over Headscale's. The heading as written: 0.548 and 0.549, 0.768 and 0.783, 0.841 and 0.855. Hybrid search was not measured beside them: that takes a provider's key.
- **Cost-when-tried:** search by meaning, fused with search by words, was the default here. It took an account and a key with a second vendor, which was sent the opening of every page and work item and the text of every search. Each document's vector, 12 KiB at the 3 072 dimensions of the model the examples named, was on a log of its own and in every data node's estate, kept current by a fleet duty and read through an index trained, measured and rolled out by more records on that log (ADR-0028). A company with no key was served words alone, and every search surface carried a second answer to say so. Nothing but this one search ever read a vector: chat took none (ADR-0071), and a seat's memory had stopped.
- **Tag-status:** unreleased

## The decision

The engine's own search finds a document by the words it holds, in any of their
forms, and ranks what it finds by BM25 over an index each data node keeps for
itself. It computes no embedding, of a document or of a query, keeps no vector in
either estate, and has no search mode to choose. A company needs no account for
search beyond the one its model runs on, and no page's text leaves the fleet to
be indexed.

What a search by words misses is answered where words are read, in
`internal/textindex`: another form of a word, a word inside text written without
spaces.

## Why the obvious alternatives are wrong

**Hybrid search**, both lists fused, is what a reader expects a knowledge base
to have, and what this replaces. What it adds is the document that says the same
thing in other words, and a seat can ask again in other words for one more tool
call. The gap that was measured here was not one of meaning: it was `deploy` not
finding `deployed`.

**A model of embeddings inside the engine** takes the vendor and the key away
and keeps the rest: the log, the index, the duty and the second answer on every
surface. It adds a model file for each platform, and its arithmetic on every
write and every search, on nodes sized for neither.

**Keeping it behind a setting that is off** keeps all of it to be maintained for
whoever turns it on, as the one path nobody runs every day.

## What this does not decide

A company on a connected app's wiki searches with that app's own search,
whatever it ranks by. What a seat's harness indexes of a checkout is the harness's.

It does not say a search by words is as good as one by meaning for every corpus.
What would open this again is a set of real searches whose answers hold none of
their words, measured both ways.
