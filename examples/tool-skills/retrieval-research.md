---
key: skill:retrieval_research
trigger:
  any_of:
    - tool: search_knowledge
    - tool: get_work_item
phases: [execute]
required: false
title: Searching knowledge and past turns after recon
summary: |
  After recon (chat thread, tracker work item, colleague lookup)
  changes the picture, search knowledge and your past turns.
---

No team document or past turn was searched for you at turn start. After any tool call that materially changed your understanding of what this task is actually about (reading a chat thread, fetching a tracker work item, looking up a colleague), search with a focused query, since only now do you know what to search for. Skip it only when the trigger was already self-contained and you did no further recon.

- `list_sessions` and `read_session` — recovering a past plan is cheaper than re-deriving it: find the turn's session with `list_sessions` (`query` searches what each turn was asked and how it ended) and read what its run actually did with `read_session` (`match` finds the entries holding a word).
- `search_knowledge` — search team docs (playbooks, runbooks, ADRs, conventions) with a focused keyword query; open a full page body with `get_page`.
