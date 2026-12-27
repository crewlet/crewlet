# Checks

A check is how Crewlet verifies that something happened: a step a person took at a vendor, a deploy that ran, a page that went live. Ask Crewlet's plans and agents' watches name a check; the engine makes it. Every check reads and none writes, every target is one the company holds, and no check adds a permission to anyone (`internal/check`).

## The five kinds

| Kind | Reads | As | Limits |
|---|---|---|---|
| `engine_read` | one GET route the [API reference](../reference/api-endpoints.md) documents, with a condition on one field of the answer | the caller: the person in a plan, the agent's own tool authority in a watch | the route's own authority |
| `requirement` | an integration setup requirement's own check (`GET /setup/integrations/{kind}/requirements/{field}/check`) | the person; plans only, since the route is an administrator's setup read | the route's budget |
| `vendor_probe` | one read an integration declares ([Vendor probes](#vendor-probes)) | the credential the engine already reads that integration with | offered only where that credential holds the read |
| `public_url` | an https GET of one of the company's own hosts: the status, and whether a literal is on the page | the engine, anonymous, no cookies | [Public URL checks](#public-url-checks) |
| `agent` | a seat asked to verify something only it can see, answered on a work item with `update_work_item`'s `verified` (`passed`, `failed` or `unknown`; its evidence is the seat's words and never part of the result) | that seat's own grants | one model turn of that seat per check, the only kind that costs one |

A re-check after a while is not a sixth kind: it is a wait step in a plan, or a [watch](../guides/worklet.md#watching-an-outside-check) on an agent's work item, over a vendor probe or a public URL check.

## What a check names

A check is a typed spec. A model fills it in; the engine validates every field against what the company holds before anything runs, and answers every fault at once.

```json
{"kind": "vendor_probe", "integration": "github", "probe": "workflow_run",
 "target": {"repo": "acme/web", "workflow": "deploy.yml", "branch": "main"},
 "cond": {"op": "equals", "value": "success"}}
```

- **Bound targets.** A repository, app, zone, project, monitor, seat or host must be one of the company's: from its config, or a record the engine wrote from the vendor's own API. Other parameters (a workflow file, a branch, a track) are held to a strict pattern under a bound one. A value a model read somewhere, such as another organisation's repository or a lookalike host, is refused. A plan and a watch bind the same values and hosts; in a plan, an integration's probes and values are offered only where the person may read its setup.
- **Conditions.** `equals`, `not_equals`, `exists`, `absent`, `contains`, `at_least`, `at_most` (numbers) and `changed` (against the first reading). A value is at most 200 bytes and never shaped like a credential. A `requirement` or `agent` check is decided by its own outcome and takes no condition.
- **Results.** `passed`, `failed`, `unknown` (a first reading kept to compare with, or a requirement the engine cannot see), `pending` (a vendor probe read something still in progress that does not meet the condition yet) or `error` (the read was refused or failed, a requirement whose route answers `unread` among them, which a plan records as `unread` in the route's words), with the engine's own sentence. A plan's card says it in a person's words, built from the check's own fields and never from a step's text: an agent's row at an integration by the agent, the vendor and the Agents tab's word for its status ("Site Reliability Engineer's App Store Connect row is not Refused"), any other read by what its route reaches and its field, a value the model wrote quoted and kept to letters, marks, digits, spaces and a key's punctuation, and a name it wrote put in words only where the engine knows it (a lane, an integration, a field the answer or probe declares) and quoted otherwise; a watch names the route's path, which the agent acting on it reads. Only a settled reading fails: a run queued or running, check runs not all finished with none failed, a deployment queued, in progress or not reported on yet, a Play release still rolling out (`inProgress`), an EAS build new, queued, in progress or being cancelled, and a Cloudflare zone initializing or pending are each `pending`. A reading that already meets the condition passes, and a `changed` check compares only a settled reading.

## No one's words reach the model through a check

A result shows what it read only where that is a typed value: a number, a boolean, a status, an id, a version or an instant. A field holding somebody's words (a title, a message) can still be tested with `equals`, `contains`, `exists` or `changed`; the result says whether it held, never what it says. A log search answers whether the literal was found, and a public page's body never leaves the engine.

## Vendor probes

Each built-in probe is declared in its integration's package and runs on that integration's typed client. It is offered only where the company's credential already holds its read, so no permission is ever added for one.

| Integration | Probe | Target | Reads | Credential and permission |
|---|---|---|---|---|
| GitHub | `workflow_run` | repo, workflow, branch | the latest run: conclusion, status, head sha, time | an installation token of an agent's GitHub App that holds the read, minted for the run with that one permission on that one repository and revoked after; Actions (Read) |
| GitHub | `run_log_contains` | repo, workflow, text | whether the latest completed run's logs hold the literal: the archive (at most 8 MiB, fetched through the public-address guard) is searched in the engine, and only the answer leaves; a miss while a newer run is still going is pending | the same; Actions (Read) |
| GitHub | `checks` | repo, ref | the combined check-run conclusion, leaving out runs an agent's own app posted | the same; Checks (Read) |
| GitHub | `deployment` | repo, environment | the newest deployment's newest state | the same; Deployments (Read) |
| Google Play | `track` | app, track | the newest release on a track: its status and version codes, in an edit that is discarded | the watching agent's own Google identity in a watch; the company reader in a plan; View app information |
| Google Play | `app_reachable` | app | whether the Android Publisher API answers for the app, and why not (`not_found`, `permission_denied`) | the same |
| Expo | `build` | project, platform, profile | the latest EAS build: status, versions, time | the atlas's robot token; the Viewer role |
| Cloudflare | `dns_record` | zone, name, type | whether the record exists, and its address for A, AAAA and CNAME (never a TXT record's words) | the provisioner token; Zone Read and DNS Read |
| Cloudflare | `zone_status` | zone | the zone's activation | the provisioner token; Zone Read |
| Datadog | `monitor` | monitor | the monitor's state: `ok`, `warn`, `alert`, `no_data` or `unknown` | the application key; `monitors_read` |
| Google Cloud | `api_enabled` | project, service | whether a service is `ENABLED` or `DISABLED` | the company's Google identity, only on projects where it holds `serviceusage.services.get` |

### An installed module's checks

A module's definition can write checks down, and each connection to it has them as `vendor_probe`s under the connection's name (`desk_eu.queue`). They are held to every rule on this page: a check only reads, with the company's own credentials, and goes the moment the connection does.

```yaml
checks:
  queue:
    about: What a queue is doing.       # what a person agrees to when it is installed
    needs: Read queues                  # what the credential must be allowed, in the vendor's words
    args:
      queue: {from: {setting: queues}}  # one of the values the company gave this setting
      view: {shape: {pattern: "[a-z]+", says: a view's name}, optional: true}
    get: https://api.example.com/queues/{args.queue}
    query: {view: "{args.view}"}
    fields: {state: queue.state, open: queue.open}   # the first is what a condition is about by default
    said: The queue {args.queue} is {state}.
    pending: {queue.state: [starting]}
    holds: {get: https://api.example.com/queues}
```

- **Arguments.** Each is one of the company's own values (`from`), or a text of a `shape`. At least one that is not optional is the company's own, and the request uses every one.
- **`said`** is the reading in a sentence. It takes only a status, an id, a version, a number or a time. Where a field holds anything else, or nothing, the engine's own sentence stands alone.
- **`pending`** is an answer about something not settled yet, in the conditions the rest of the definition uses.
- **`holds`** is a request the vendor says yes to where the credential may make the check. Without it the check is offered where `company.check` passes.
- Something the vendor doesn't have is a reading with no value, so `absent` passes.

An argument can also be one of what the connection has [on the atlas](atlas.md#what-a-modules-program-reads): `from: {atlas: service}` takes the services the vendor reported, by the name the vendor gives them. With a setting beside it, it is one of either.

Where one request can't answer, the module's program does:

```yaml
checks:
  project:
    about: How much of its limit a project has used.
    needs: Read projects
    args: {project: {from: {atlas: service}}}
    by: program
    fields: [state, used]
    said: The project {args.project} is {state}, with {used} used.
    holds: {by: program}
```

The program gets the check's name and arguments and gives a value for each field. It can't change anything at the vendor. The sentence stays the file's, so nothing a program says reaches a model as words.

## Public URL checks

An engine fetch of any address a model names would carry what the model read to whoever runs that address, with no click. So a `public_url` check reads only:

- the company's Cloudflare zones and every name under them;
- the public addresses of atlas entries;
- the domains or host names a connected module's program reported, where its definition [says they are the company's](atlas.md#what-a-modules-program-reads);
- a Google Play app's store listing (`play.google.com/store/apps/details?id=<app>`);
- the hosts listed in [`public_hosts`](../getting-started/configuration.md#top-level-fields-tier-b), for sites on no integrated DNS.

The address is https on port 443, with a path held to the one grammar a [vendor page's](assistant.md#what-it-can-do) path is, and no query. The fetch goes through the engine's public-address guard (ADR-0072), which judges each connection's actual address, so a name that resolves to a private address is refused at connect time. It sends no cookie, follows at most 3 redirects, each held again to https and the company's hosts, gives up after 10 s, reads at most 1 MiB, and says who asks (`User-Agent: Crewlet-Check/1.0`).
