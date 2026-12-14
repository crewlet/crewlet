---
key: skill:retrieval_research
trigger:
  any_of:
    - tool: query_episodes
    - tool: search_knowledge
    - tool: get_work_item
    - tool: refresh_memory
phases: [execute]
required: false
title: Re-querying memory & knowledge after recon
summary: |
  After recon (chat thread, tracker work item, counterparty lookup)
  changes the picture, re-query memory / knowledge / episodes.
---

The `## Personal memory` and `## Similar prior work` blocks above were derived from the triggering message as it stood at turn start — before you had done any recon — and no team document was searched for you. After any tool call that materially changed your understanding of what this task is actually about (reading a chat thread, fetching a tracker work item, looking up a counterparty), query with a focused query — **even if a block already had entries** — because the turn-start search could not see what you have since learned. Skip it only when the trigger was already self-contained and you did no further recon.

- `query_episodes` — re-search your own past turns (`## Similar prior work`); recovering a past plan is cheaper than re-deriving it.
- `list_sessions` and `read_session` — when a past turn's account is not enough, find its session with `list_sessions` (`query` searches what each turn was asked and how it ended) and read what its run actually did with `read_session` (`match` finds the entries holding a word).
- `search_knowledge` — search team docs (playbooks, runbooks, ADRs, conventions) with a focused keyword query; open a full page body with `get_page`.
- `refresh_memory(context_hint=...)` — search your own notes by meaning with a 1-2 sentence summary of the enriched framing; without `context_hint` it lists your newest notes, including those `## Personal memory` had no room for.
