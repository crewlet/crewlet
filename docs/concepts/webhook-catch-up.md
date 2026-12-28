# Webhook Catch-up

Webhooks reach the engine directly, and nothing in front of it stores them. A delivery that arrives while a node starts or drains is answered `503` with a `Retry-After`, and waits at its vendor. What happens to it next depends on the vendor:

| Vendor | Sends a failed delivery again on its own | Keeps a delivery it can send again | What the engine does |
|---|---|---|---|
| Slack | Yes, a few times within minutes | No | Reports an app whose events Slack may have switched off ([below](#slacks-switched-off-events)) |
| Jira | Yes | No | Nothing more is needed |
| GitHub | No | Three days | Asks GitHub to redeliver it, once a node is ready |
| GitLab | No | Seven days, GitLab 17.4 and later | Asks GitLab to resend it, once a node is ready, and wakes a hook GitLab stopped calling |
| The app of an [installed module](../getting-started/configuration.md#connecting-an-installed-module) | It depends on the app | As long as the module says (`webhook.missed`), a week at most | Where the module says so, has its program ask the app to send it again, once a node is ready |

The decision and why the alternatives were rejected are in [ADR-0193](../../adr/0193-a-node-that-begins-to-serve-asks-github-and-gitlab-to-redeliver-what-failed.md).

---

## Nothing the vendor's API returns is published

A catch-up asks the vendor to send a delivery again, and the redelivery re-enters through the same signed route as the original: GitHub's `X-Hub-Signature-256` and GitLab's `webhook-signature` are verified as for any delivery, and the edge's claim and memory decide whether it is new. The engine never reads a payload back through a vendor's API and publishes it, so a catch-up adds no path by which an unsigned payload reaches a seat, and no relay's word decides when or whether a delivery arrived.

## What a node asks for when it begins to serve

A node asks once its own readiness verdict holds, the one `/ready` answers: configured, not draining, and able to serve from the replicated estate. Until then an orchestrator may not route to it, a redelivery fails again, and GitLab counts every failure toward switching the hook off. It reads each hook this engine registered that delivers to it, and each agent's own GitHub App hook that does:

- **GitHub:** the organization hook and each repository hook whose delivery URL is this engine's `/webhooks/github`, read with `integrations.github.token`, and each agent's app hook that delivers to `/webhooks/github/<handle>`, read as the app. It lists the attempts of the last three days and asks for a redelivery through `POST .../deliveries/{id}/attempts`.
- **GitLab:** the group hook and each project hook carrying this engine's hook name whose URL is this engine's `/webhooks/gitlab`, read with the group Owner token. A hook of the name left at an old address is not asked: GitLab resends only through a hook whose URL is unchanged. It lists the events GitLab logged as server failures in the last seven days and asks for a resend through `POST .../events/{id}/resend`.
- **An installed module:** each address of the connection whose secret this node holds, the company's `/webhooks/<connection>` and `/webhooks/<connection>/<handle>` of each agent that is on and has what it signs in with. The module's program reads what the app tried to deliver there, over all the webhooks that lead to it, and has the app send one again. Which are owed, how many and at what pace is the engine's to say, as for the others. A webhook the app stopped calling is the program's to switch on. As it does, it may have the engine keep when, so that the next integration pass reports what the app never sent there as `deliveries_missed`, naming the agent at an agent's address. That needs a module whose program [sets up the webhook](../getting-started/configuration.md#a-modules-program) of that address: no pass asks about another one.

The credentials are the ones that registered the hooks, so a catch-up needs no grant of its own. A module's program asks with the company's, and about an agent's address with the agent's too. A vendor that cannot be read is logged as `webhook_catchup_unreadable` and skipped; the next start reads it again. A round with nothing to read, because no company revision is active or no public base names where vendors deliver, logs `webhook_catchup_skipped` with which.

### Which deliveries

Only a failure a redelivery can cure: a delivery that got no answer at all (a refused connection, a timeout) or a `5xx`. A `4xx` is the edge refusing the delivery itself, a signature that did not verify or a body too large, and sending it again earns the same answer.

A delivery is skipped when the fleet already took it, by a later attempt or by a person's own redelivery ([the delivery memory](#the-delivery-memory)), and when it was already redelivered three times, across every start: it is left for a person.

A failure whose newest attempt came before the memory began is skipped too. The memory begins when its edge record is first written: on the first start of an engine that keeps one, and again when the bucket was lost. A person may have resent such a delivery while nothing remembered it, and GitLab lists failures only, so the success would not show. Each drain counts these as `older` in its log line.

### Who asks

The hooks of one vendor credential are drained under one fleet claim: the organization token's hooks together, each agent's GitHub App alone, every GitLab hook under the group Owner token, and each address of a module's connection alone. Of the nodes starting together one asks with each credential, and a rolling restart asks once per node with every repeat a skip. A node drains again one claim's life after its first round (six minutes): a redelivery the first round sent into a claim a stopped node still held is answered `503`, and the second round asks for it once that claim has lapsed.

A failure that happens while a node serves, such as a broker outage answering `503`, is asked for by the next node to begin serving, since every start reads the whole of each vendor's window.

### At what pace, and when it stops

A vendor limits the credential, not the hook, so one pace spaces every ask spent on a credential: GitLab allows five resends a minute for every hook of a group or project, so the GitLab token asks at most once every thirteen seconds; a GitHub credential once a second; a module's address as slowly as the module says, once a second where it doesn't. A round asks at most a hundred times per credential; the next start asks for the rest.

A refusal for the vendor's rate limit (GitHub's `403` or `429` with its rate-limit headers, GitLab's `429`) ends the credential's round, and the credential is not asked again before the wait the vendor named, a minute when it named none. A wait that reaches past the second round is logged as `webhook_catchup_rate_limited`, and the next start asks for the rest.

A round stops a hook at its first failed ask, and goes on with the others, also with those that lead to the same address. GitLab switches a hook off after four failures in a row, so a catch-up that kept asking a hook that still fails would switch it off itself. GitLab answers a resend only once the engine has, so a resend the fleet did not take counts as a failed ask too, and so does one of which a module's program says that it was not taken. Each drain logs `webhook_catchup_done` with what it asked, or `webhook_catchup_stopped` with why it stopped.

## A hook GitLab switched off

GitLab stops calling a hook that failed four times in a row, for a minute at first and longer with every failure, and for good after forty. A catch-up, and every [integration pass](integration-reconcile.md), reads the hook's `alert_status` and wakes a hook GitLab holds off with a test push event, the one call that switches it back on once the engine answers it `2xx`.

What GitLab did not send while the hook was off it never logged, and no API reads it back. The engine does not invent those events. It remembers when each hook was switched back on, whichever woke it, and the GitLab integration reports `deliveries_missed` naming the hook and that moment for seven days, as long as GitLab keeps the hook's own log of the failures that switched it off, so a person can review what changed in that span. A test delivery that does not switch the hook back on is reported as `ingress_blocked`.

## The delivery memory

A redelivery keeps its delivery id, and arrives days later, far past the five minutes a delivery's claim lasts. So the edge remembers every delivery it took of GitHub, of GitLab and of a module whose app is asked to send one again, by that id, in the `crewlet_deliveries` coordination bucket, whose age is eight days (`coord.DeliveryRetention`), past GitLab's seven. A delivery the fleet remembers is answered `200` with `"status": "duplicate"` however late it comes, and its record restarts its age, since the vendor logs a resend as a fresh entry with its own window. The bucket holds what one retention's deliveries bring and never more.

A claim another request holds, for a delivery nobody remembers yet, is a delivery in flight or one whose node stopped before it published. The edge answers it `503 unavailable` with a `Retry-After`, never `duplicate`, so a delivery is never lost to a node that stopped holding it.

### Each vendor's delivery id

| Vendor | Delivery id | Why that one |
|---|---|---|
| GitHub | `X-GitHub-Delivery` | The same on every attempt and on a redelivery, and at every hook the event is sent to, of which the first to bring it wakes everybody it is for |
| GitLab | `webhook-id`, inside the signature | The same value as `Idempotency-Key`, and the same on a resend. `X-Gitlab-Event-UUID` is not signed and names the request behind an event, so two events of one request share it while a resend of one event does not |
| An installed module's app | What the module names (`webhook.id`), with the agent whose address it came to | The app sends each address its own copy of one event, all under the event's one id |

## Slack's switched-off events

Slack switches off the events of an app whose deliveries failed for an hour, and only a person can switch them back on; no API reports it. So every serving node records each minute that the fleet's edge serves, and the first node to serve after an hour or more in which none did records the absence and logs `webhook_edge_was_away`. The hour, the absence's span and every delivery's time are the stamps the coordination store put on its records, judged against that store's clock, so a node whose own clock runs an hour ahead neither silences the record nor makes an absence up ([ADR-0210](../../adr/0210-every-instant-a-store-stamps-is-judged-on-its-own-buckets-clock.md)). The edge also remembers when each agent's Slack app last took an event.

The Slack integration then reports `deliveries_missed` for every agent's app that took no event since the edge came back, worded as events Slack *may* have switched off: an app in a quiet workspace takes nothing either. The finding names the apps, and the remedy is to open each app's Event Subscriptions page and switch events back on where Slack shows them off. It goes once the app takes an event, and is not reported for an absence that ended more than eight days ago, when an app's last event has aged out of the memory and a quiet app cannot be told from an idle one.

## What it does not do

- **It does not ask for a failure from before the memory began.** A person who wants one sent again resends it by hand.
- **It does not replay a delivery the fleet took.** A person who redelivers a delivery by hand after it was taken gets `duplicate`. Asking again for one the engine never took still works.
- **It does not switch Slack's events back on.** That is a person's action at Slack; the engine reports it.
- **It does not report an absence longer than eight days.** The record of when the edge last served ages out with the bucket.
- **It does not read back what GitLab never sent.** The span is reported instead.
