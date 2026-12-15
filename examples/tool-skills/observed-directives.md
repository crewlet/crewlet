---
key: skill:observed_directives
trigger:
  any_of:
    - tool: post_message
    - tool: reply_in_thread
    - tool: send_dm
    - tool: slack_conversations_add_message
phases: [execute]
title: Sharing observed directives
summary: |
  If a stakeholder told you a standing team rule (not a one-off
  preference), share it in your team channel or hand it to your lead.
---

If a stakeholder told you something during this turn that looks like a STANDING RULE for the team or org (not just a one-off preference about how they personally work with you), consider sharing it: post a brief note in your team's channel (`post_message` on the company's own chat, `slack_conversations_add_message` on Slack), or hand it to your team lead on the surface where the work lives (see the `getting-unstuck` skill). A note about how one person works with you is yours to keep in your own memory, which your harness keeps for you between turns; cross-agent application requires the rule to reach docs / channels other agents can read. Use judgement — do this for plausibly team-relevant directives, not for every interaction.
