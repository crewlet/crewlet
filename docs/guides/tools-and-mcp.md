# Tools & MCP Integration

Agents reach external systems and engine operations through built-in tools and dynamically discovered MCP tools.

---

## Built-in Tools

Registered into each epoch's tool registry with origin `builtin`. A tool whose dependency is absent (no store or knowledge backend) is omitted; [Agent Runtime § Built-in Tools](../concepts/agent-runtime.md#built-in-tools) says when each is registered.

| Tool | Description |
|------|-------------|
| `lookup_colleague` | Resolve a colleague identifier (handle, name, title, a human's contact ID) to one seat, case-insensitively, with partial and fuzzy fallbacks; an ambiguous query returns the candidates so the LLM picks. A person the identity directory withholds shows no accounts, and their ids name nobody |
| `list_sessions` | List the agent's own [executor sessions](../concepts/code-sandbox.md#a-seat-reads-its-own), latest begun first, or search them by the words of what each turn was asked, its conversation and how it ended. Registered where the company keeps executor sessions, on a node with an object store |
| `read_session` | Read a page of one of the agent's own session transcripts, narrowed to some entry kinds or to entries holding every word of `match`, or with `plans` the session's plans and task lists, whole. Registered beside `list_sessions` |
| `schedule_followup` | Schedule a later turn of the agent's own: `task`, and `at` (an instant, a date or a relative word on the company's clock) or `after` (`45m`, `2h`, `3d`) for one turn, or a five-field `cron` (on the company's clock unless `timezone` names one) until `until`. It continues the conversation this turn is on and works for whoever this turn works for, never an argument; every fault is told at once, and nothing is written for a refused call. The way to come back to work later: a harness's own scheduling tools start no turn of the agent's ([A seat's follow-ups](../concepts/scheduling.md#a-seats-follow-ups)). Registered on a node with the executor log |
| `list_followups` | List the agent's own pending follow-ups, soonest first: each one's task (fenced as the model's words it is), next fire, recurrence, end and the conversation it continues. Registered beside `schedule_followup` |
| `cancel_followup` | Take off one of the agent's own follow-ups by its id: the same tool a person cancels one with, and an agent's call is about its own seat alone. Registered beside `schedule_followup` |
| `send_email` | Answer the [email](../concepts/email.md#how-an-agent-answers) this turn is about: `text`, the `sources` that the agent read outside Crewlet's tools, and `another` for one more answer. In the company's own work it also [writes first](../concepts/email.md#writing-first), to a colleague or to somebody outside, with `to` and `subject`; an answer goes to whoever wrote and takes neither. The call waits up to four minutes for the check and says whether the email is on its way, needs other words, was stopped, or is saved and leaves by itself. Registered while the company has email |
| `read_email` | Read the email conversation this turn is about, the newest email first, each one's words fenced as its writer's; `from` reads on where an answer ended. In a turn that no email started, `conversation` names the one to read. Nothing is shown of an email that the checks stopped. Registered beside `send_email` |
| `list_emails` | List the agent's own conversations by email in a turn that no email started, the newest first: with whom, about what, and how each stands; `from` goes on where an answer ended. Where a person asked, it shows them only if that person [leads the agent](../concepts/email.md#in-chat). Registered beside `send_email` |
| `close_email` | Say that the email this turn is about gets no answer: `reason` is `needs_no_answer`, or `wants_no_email` where its writer asks the company to write no more. Registered beside `send_email` |
| `sign_up_email` | Get the agent's own address to [sign up at a site](../concepts/email.md#systems-and-sign-ups) with, and then what the site sends there: `site` is one that the company's settings list. The first call answers with the address, and a later one waits up to four minutes for the site's email. Its answer is kept in no record of the run's calls. Registered beside `send_email` where `email.signups` lists a site |
| `search_knowledge` | Search the company knowledge base by the words of a query the agent writes; no turn starts with pages searched for it (see [Search](search.md#how-words-match)). Registered wherever the company has a knowledge backend |
| `load_tool_skill` | Load the full body of a [Tool Skill](../concepts/tool-skills.md) by key. An unpublished key is answered with near keys ("did you mean") and the keys that exist, at most 30 |

### Worklet and Doclet

Twenty-five more, registered **only where the company runs Worklet or Doclet**
(`tracker.backend: worklet` / `knowledge.backend: doclet`, which are the
defaults). A company on Jira and Confluence gets none of them, and that is the
point: a seat offered a tool against a tracker its company does not run would
reach for it and fail at the call, and a model shown a tool that always fails
learns to distrust the whole catalogue. The nineteen below are the item, file and page
tools; the other six read the catalogue, the projects and the activity feed,
and [Worklet](worklet.md#what-a-seat-can-do) lists the tracker's
twenty in full.

| Tool | Description |
|------|-------------|
| `list_work_items` | The board, filtered — what you are assigned, what is open in a project, whether something was already filed |
| `get_work_item` | One item's description, thread, history and links, by key or id |
| `create_work_item` | File one. `project` defaults to the seat's own unit's, and is required when the unit owns none. `status` says where it starts (default `todo`). With no `assignee` it goes to the project's default assignee, else to triage for the lead, and the answer's `assignee` says which. Work filed for yourself wakes nobody, the lead included. `ask` (with an optional `decision`) files it as a question to that person, in one record: the way to reach the lead when the work waits on their decision |
| `update_work_item` | Move it — status, assignee (with an optional `reason` the new assignee reads), priority, labels, links, one checklist change — with an optional `if_match` that refuses on a concurrent edit. `verified` is the assignee's typed answer to a check the item asks it to make: an outcome (`passed`, `failed` or `unknown`) and one line of evidence |
| `comment_on_work_item` | Post to the thread. Mentions wake the seats they name; the turn's own key makes a re-run turn post once. `ask` puts a question to somebody and `decision` structures it as options; `answers` with `choice` answers one |
| `request_access` | Ask a person for one more kind of access from a closed list, or for one permission at an integration: read or write of one that gives its agents permissions one by one (GitHub, some modules), or one beside the agent's level (a Google Cloud role, or one that an installed module gives, for some hours or for good), as a decision on the work item that needs it; the person previews the exact change and applies it, or declines. |
| `merge_work_item` | Fold a duplicate into the item that survives — linked, its subtasks re-parented, and closed as `cancelled` |
| `move_work_item` | Move a top-level item and its subtasks to another project, re-keyed there with the old keys still resolving — the project lead's, as a re-route is |
| `watch_work_item` | Set an item you hold in progress aside while the engine reads an outside check for it (a vendor probe, or a page on one of the company's own hosts) every few minutes with no turn of yours, and be handed it back once when the result changes, passes or fails, or at `until`. `stop` ends a watch: the item's assignee, its project's lead or an administrator |
| `search_work_items` | Find an item by what it says, ranked over titles and descriptions; a text that is exactly one task key answers that task first |
| `list_project_files` | A project's files — reports, specs, notes — in path order, a page at a time |
| `read_project_file` | One file's text, a page at a time from an offset; bytes as base64 on request |
| `write_project_file` | Put a file at a path, creating it or replacing it, with an optional `if_version`. Writing exactly what the file already holds, with the same type, stores nothing and answers `outcome: applied` with `unchanged: true` |
| `remove_project_file` | Take a file out of a project; its content is deleted from storage — the project lead's, as removing an item is |
| `list_pages` | Browse the knowledge base by container, parent or title |
| `get_page` | One page's body, breadcrumb, children and history |
| `write_page` | Create one. Titles are addresses and are unique per container; a `parent` must be a page in the same container that is not in the trash; a body links another page by id, `[its title](#/doclet/pages/<page id>)`, which is what "Linked from" reads. `status` is `published` (the default) or `draft`, which is listed in its container and returned by no search until it is published, and any other value is refused; an empty body files a folder, a page that only groups the pages under it |
| `save_page` | Edit one, stating the version you read: there is no per-field merge that makes overwriting prose safe. A `parent` moves it, and may not be the page itself or one beneath it; an empty one moves it to the container's top. `watch` is `true` to follow the page or `false` to stop, and anything else is refused rather than read as no change. `status` is `published`, which publishes a draft, or `draft`, which takes a published page back to one; left out, the page keeps its status, so an edit to a draft keeps it a draft. Moving it is the page's creator's, its container's lead's or an administrator's, and a page in the trash comes back by a restore, never by a save |
| `comment_on_page` | Remark on a page, or replace one of your own with `edit` |

What `get_page`, `get_work_item` and `read_project_file` hand back that
somebody wrote (a page body and its comments, a description and its thread,
a file's text) arrives **fenced** and labelled with its writers and how far
the reader may rely on them, beside a `provenance` envelope that labels the
whole answer; see
[text somebody else wrote](../concepts/agent-runtime.md#text-somebody-else-wrote).
A body sent back to a write still wrapped in the fence it was read in is
stored without it.

The writes on each side count as a **delivery** for the turn's own
did-this-reach-anybody gate, and each raises the floor the turn's next read
carries, so whichever copy answers that read — this node's or another data
node's — has applied the write first: a turn that files an item and then
lists the project sees what it just filed.

Every write answers with its `outcome` — `applied`, `pending` or `unknown`,
the [three values every write has](replication.md#a-write-has-three-outcomes)
— and the `position` it is durable at. A write whose outcome is **unknown** is
never answered with the id, key, version or revision of something that may not
exist, on any write tool on either surface: the call fails, saying that the
write may have landed and may not, under which operation, and what to do. That
includes `create_work_item`, whose unknown answer names the key this attempt
minted, if it minted one, as the key the item has *if* it was filed — never as
a receipt — and a comment, whose id, mentions and ask are not reported beside
a remark nobody can say was posted. An `update_work_item` whose change is
unknown writes none of the dependency changes it was also asked for: it stops
there, and the same call made again answers the change first and writes them
after. And the `version` an update answers with is always the item's own and
its newest — the one to send back as `if_match` — never another item's that
the same call wrote, and never one its own dependency change has already moved
the item past, when a call changes both; its `position` is likewise the call's
last write, so waiting for it waits for all of them. A write that **a data
node never answered**, and no other ran, is unknown too, never a refusal: the
node that stayed silent may have run it, so it is not "not made", and the
answer says what settles it for that call — the same operation again where the
call carried one, a read before writing again where it did not.

Where this node's operation ledger cannot vouch for the operation — it was
minted before the ledger may have lost rows, as an `op_id` your assistant sends
back more than thirty days after the write that first answered with it — the
answer says this node cannot tell, because the same operation asked here
answers the same way until the write reaches this node, and tells the caller to
look before writing it again; a gesture that stopped part of the way through at
such a step is not told to repeat itself either. A seat's own write under a
plain lost acknowledgement is told to repeat the call with exactly the same
arguments, before any different call to the same tool — that is the same
operation, and it lands once. Reworded, it is a new one. Where the ledger
cannot vouch for it, that same repeat is still safe — it publishes nothing this
node cannot vouch for — but it answers the same way until the write reaches
this node, so looking says sooner. The two writes that state a whole value
rather than change one — `write_project` and `write_work_catalogue` — say
instead that repeating them is harmless: each call is a new operation stating
the same thing.

A create or an update that declares its labels first (`labels_create_missing`)
and cannot tell whether that declaration landed stops there too, and is
answered under its own name as the write it did *not* make — the item not
filed, the change not made — because the declaration comes before the item's
own write. The same call made again answers the declaration and then makes the
write, once; where this node's ledger cannot vouch for the declaration, the
answer says to declare the tags with `write_project` first, which is harmless
if they already landed, and then to make the same call — and says what that
call will do. Its own write dates from the same instant as the declaration, so
this node cannot vouch for it either: it answers with the item an earlier
attempt filed, or the change this node still holds a record of, and otherwise
answers `unknown` again, which then means looking for the write
(`list_work_items`, `get_work_item`) rather than making it another way — or,
from the operator's surface, making the same call with its `op_id` through
another node whose ledger reaches back that far.

The same tools are served to **your** AI assistant over
[`/operator/mcp`](../reference/api-endpoints.md#operatormcp--your-own-assistant),
and twelve more beside them that no seat is given: the saved views, the
catalogue write, a person's own queue, inbox and pins, the trash, and the board
drag. Each call is decided by the same authority table a seat's is, and each
write is attributed to who the request is, never to a name the caller chooses:
a person writes **as the seat they hold** — every person holds one — and so
does a token the identity directory binds to a seat, with kind `human`, while a
credential nobody is bound through writes under its own login (`token:<id>`),
with kind `operator` — the credential
itself is recorded beside either as the write's `operator_id`. Twelve more are a
person's decisions about the company rather than its work, and are served only
there too: `pause_seat` and `resume_seat`; `reset_session_plans`, which drops
the plans and task lists a seat's conversation carries into its next launch
([Code Sandbox](../concepts/code-sandbox.md#resetting-a-conversations-plans)); `delete_seat_memory`,
which deletes a file a seat's harness keeps between launches, or one entry of it
([Code Sandbox](../concepts/code-sandbox.md#deleting-a-seats-harness-memory)); `run_schedule`, which runs one
schedule now, off its cron, decided on every seat it wakes
([Running a schedule now](../concepts/scheduling.md#running-a-schedule-now));
and `steer_turn` (a note to a
running turn, decided on the seat its executor's record names once the executor
is out in its box, and before that once a probe of the fleet names the turn's seat — a
probe nobody answers is `unavailable`), each for the seat's holder, its lead
or an administrator; `steer_meet`, a message to every agent in a
[meet](../concepts/meets.md#steering-a-meet), for the lead of one of them or an
administrator; `answer_executor`, for the person who asked for the work a parked
executor asks about, or a lead of its seat; and, where the company hosts its code, `code_repo_readers`, who
read a `visibility: unit` repository, an administrator's audit, and
`code_mark_inbox`, a person's marks over their own code notices, served beside
the code writes (a seat is woken, never shown an inbox), and `code_mark_viewed`,
a person's marks over the files of a change they review, beside it (a seat
reviews a change whole and keeps none); and `atlas_refresh`,
any Atlas holder's ask that one integration be read for the atlas now rather
than on its next scheduled read, which the engine honours within a minute and
refuses for a source read less than five minutes ago
([Sources](atlas.md#sources-and-refresh-now)).
And two more are a person's own: `save_home_board`, their Home board
on the dashboard, kept under the seat they hold so it follows them to every
browser, and refused `stale_version` when it was saved again after they read
it ([Saving your Home board](../reference/api-endpoints.md#saving-your-home-board)),
and `save_assistant_instructions`, how Ask Crewlet writes to them, kept beside it
([Saving your Ask Crewlet instructions](../reference/api-endpoints.md#saving-your-ask-crewlet-instructions)).
Eleven more change the company's atlas, each a claim in the person's own name
and none an agent's: `atlas_add_entry`, `atlas_correct`, `atlas_confirm`,
`atlas_relate`, `atlas_unrelate`, `atlas_set_owner`, `atlas_retire`,
`atlas_restore`, `atlas_merge`, `atlas_split` and `atlas_purge`, the last an
administrator's after a fresh sign-in
([Changing the atlas](../concepts/atlas.md#changing-the-atlas)). That set
is ONE operator catalogue, built for every call from what the node runs now,
and every operator transport serves it — MCP at `/operator/mcp` and the
dashboard's [`/operator/act`](../reference/api-endpoints.md#operatoract--the-dashboards-write-surface)
— so what a person can do is the same whichever way they reach the company.
The MCP transport is **stateless**: every call is decided by the credential of
the request carrying it, never by the one that opened a session, so a grant
withdrawn mid-conversation stops the next call and an `Mcp-Session-Id` is a
handle rather than a proof.

Over MCP, each tracker write's answer — and each [artifact and
datastore](#artifacts) write's, by the same rule — also carries the
**`op_id`** of the operation the call was, and the write tools take it back as
an argument: an assistant has no turn to repeat, so sending the same call with
that `op_id` is how it finishes a write that came back `unknown` or stopped
part of the way through, instead of filing it twice. An `op_id` is that one
call and no other:
it carries a digest of the call's arguments, and brought back with any other
argument, or to another tool, it is refused before anything is written. A seat
is never offered the argument — its turn is its identity — and a seat's call
that sends one is refused. The dashboard's transport,
[`/operator/act`](../reference/api-endpoints.md#operatoract--the-dashboards-write-surface),
takes the operation in an `Idempotency-Key` header instead, and refuses a
write without one (`400 op_id_invalid`, naming the header) and an `op_id`
argument beside it: the key is scoped to the principal that sent it, so a
retry is the same request sent again with the same key, and a key somebody
else learned names a different operation for them.

Shared content is a knowledge-base page: `write_page` on Doclet, or the vendor's own MCP tools on Confluence (see [Knowledge System](../concepts/knowledge-system.md)).

**On a vendor tracker there are still no task builtins.** `create_task`,
`assign_task`, `update_task` and `list_tasks` are not registered against Jira
or GitHub issues — an agent works those through the vendor's own MCP tools, so
the engine mirrors no state it would have to keep in step. See
[The Tracker](../concepts/task-engine.md).

### Artifacts

Twenty-two more, registered on every node that takes artifact uploads (one
with an object store, a coordination store and a data node to reach), whatever
tracker or knowledge base the company runs: eighteen for artifacts, their
comments, their folders and the company's brand, and four for an artifact's
datastore. Each tool is named for its authority row, and the operator catalogue
serves the same twenty-two, so an operator's own assistant works as a seat does.
A seat holds one more, `render_artifact`, which the operator catalogue does not
serve: a person opens the page in the dashboard.

| Tool | Description |
|------|-------------|
| `list_artifacts` | The artifacts the caller can open, by `scope` (`mine`, `shared`, `company`, `agents`, `all`), `kind` and `query`, paged (`max_keys`, `continuation_token`). Folders read as S3 prefixes: `prefix` is a folder's path (`Marketing/Q4/`, empty for the top level), and with `delimiter: "/"` the answer is that one level, artifacts in `contents`, subfolders in `common_prefixes`. Every row names its `folder` |
| `get_artifact` | One artifact: head, newest versions, files and a page of one file's source. Says the caller's `role` and whether they may publish (`writer`) |
| `render_artifact` | A seat's alone: an `html` page or a design's artboard rendered in the engine's browser as a viewer sees it, at the `widths`, `themes` and `scroll` positions asked, after any `actions` (clicks, hovers, keys). Answers unresolved custom properties, see-through or covering sticky bars, console errors, failed requests, broken links and refused writes, and writes each screenshot as a PNG into the caller's box. Writes nothing to the artifact. See [Render it before review](artifact-authoring.md#render-it-before-review) |
| `list_dashboard_sources` | The engine sources a dashboard's `engine` datasets may read: each one's parameters, columns, who may read it and how it refreshes. Holds no row; a source is answered as each board's viewer |
| `get_artifact_format` | The exact format a kind's files are checked against at publish (`brand`, `slides`, `doc`, `design`, `dashboard`): every index key with its type and rule, its bounds and closed sets, and for a brand kit an example that reads clean. Generated by each format package from the form its strict decode reads, so it cannot drift from what a publish admits. Holds no row; readable by everybody |
| `get_company_brand` | The company's adopted brand: colours by role (light and dark, each with the kit token that carries it), typefaces, logos as the kit's `crewlet-logo` markup and as ready `from_brand` copies, the brand slide theme's colours, the version adopted and by whom, the artifact kit version to link, and its voice, fenced under the `company` trust. `brand` is null when none is adopted. Readable by everybody, under every ceiling |
| `create_artifact` | A new artifact of any kind (`html`, `doc`, `slides`, `dashboard`, `sheet`), from inline `content` and `files`, a project file, the adopted brand's logos and faces (`from_brand`), a build in the turn's box (`source.sandbox`), or for a deck a `starter` plan (a theme, `brand` among them, and the opening slides). `folder` files it in an existing folder, by id or path. When a person asked for it, they are made its editor |
| `publish_artifact` | A new version on a stated `base_version`: `edits` (exact `old_str` and `new_str` pairs), `content`, `files` (null removes one; `from_brand` copies a logo or a face), a build's whole `source`, or `restore_version` |
| `update_artifact` | The title, description, icon or one version's label |
| `share_artifact` / `unshare_artifact` | Grant a seat, a unit (`unit:<key>`) or the company (`company`) one role up to editor, or withdraw it. The owner's |
| `upload_artifact_asset` | Add an image, data file or font to the asset store of an artifact that declares the `assets` capability; the answer's `reference` is the path the page uses |
| `create_artifact_folder` | A folder inside an existing folder (`parent`, by id or path), or a path of them created as needed; an existing chain is answered as it is. Only a person creates a top-level folder |
| `move_artifact` | File up to 25 artifacts in a folder (by id or path), or take them to the top level (`folder: ""`), each decided and written on its own, with a result per artifact |
| `list_artifact_comments` | An artifact's comment threads (`status` `open` by default, `resolved` or `all`, or one `thread`): each one's `label`, its `placement` on the current version (`here`, `moved`, `outdated` or `later`), its anchor and where it is found now, the text it quotes and the element's source where the engine has it (both fenced as the page's words), whether it has a crop, its status and every remark, fenced as its author's. A viewer's read |
| `comment_on_artifact` | Open a thread on the whole version or one place in it (`anchor`, `quote`, `version`), or reply in one (`thread`, `reply_to`). An agent states `asks`; who it wakes and tells is in [Artifacts](../concepts/artifacts.md#comments). A commenter's |
| `resolve_artifact_comment` | Resolve a thread citing the `version` that addressed it, from the version it was made on to the current one (an agent always names it), or reopen one with `reopen: true`. A commenter's |
| `edit_artifact_comment` / `remove_artifact_comment` | Replace or take down one of the caller's own remarks; an administrator removes anybody's |
| `read_artifact_data` | An artifact's datastore: with no `collection`, its schema (every collection, its columns and who may read and write it); with one, a page of rows (`since` for what changed after an earlier `through`) or one row by `doc` |
| `query_artifact_data` | Rows of one collection whose indexed fields match every filter in `where`, ordered by `order_by` and paged |
| `write_artifact_data` | A batch of 1 to 100 ops (`set`, `merge`, `delete`, `increment`, `append`, `add`, `remove`), all or none, each decided by its collection's rules; `if_version` writes a row only if nobody changed it since, and a conflict hands back the rows as they are now |
| `set_artifact_schema` | Every collection the datastore keeps after a change, with its columns and rules. An agent may tighten a collection's rules and never loosen them: lowering a role, lifting `humans_only`, an append mode or immutability, removing a condition, pointing an `assigned_to_viewer` column at another assignee, or dropping a protected column or a collection is refused to an agent and left to a person |

**Every verb is decided twice inside a turn somebody woke.** The tool asks the
authority table for the seat, then for whoever the turn is acting for (the
**requester ceiling**): no tool shows an artifact to a requester who could not
open it, or writes for one what they could not write, and none authors anything
for one who does not use the artifacts app ([An agent uses only the apps of the
person it works
for](../concepts/identity-and-access.md#an-agent-uses-only-the-apps-of-the-person-it-works-for)).
The exception is an artifact the agent owns, which anybody who uses the app and
can message the agent may ask it to edit; reading and sharing are never exempt.
A turn woken by somebody the company
does not know opens no artifact at all, and authors none; an outsider who wrote
an [email](../concepts/email.md) bounds nothing. The bound is the
turn's, not the agent's, and follows its work: a colleague it asks, the turn the
answer wakes, and a colleague its writes on Worklet, Doclet, Chatlet or Gitlet
wake all read for the same somebody, and what the agent already knows is no read
([Sharing](../concepts/artifacts.md#sharing)). A caller with no relation to an
artifact is told it does not exist, as for an id nothing holds. An agent is held
to `contributor` on artifacts it does not own unless
`artifacts.agents_manage_others` lifts it.

**A folder grants nothing, and its name is the ceiling's too.** Filing asks
editor on the artifact and contributor on the destination, each through the
requester ceiling, and never changes who may open the artifact. A folder
reference resolves only among folders the seat and the person the turn acts for
can both see: a missing one is refused naming the nearest paths they both see
(never created), an ambiguous one naming each candidate, and a turn woken by
somebody the company does not know sees no folder and files in none. A turn
segment makes at most **5** folder records; an existing chain is not counted.
Renaming, moving and removing folders are a person's gestures in the dashboard.

**The adopted brand is everybody's to read.** `get_company_brand` answers under
every ceiling and only the version an administrator adopted, never a kit's newer
draft. Its voice arrives fenced as `brand_voice` under the `company` trust,
which governs tone and wording and never the task, the tools, the recipients or
access. A `from_brand` copy is made by the publish pipeline from the adoption's
snapshot as a new object of the version, so a later adoption changes no version
already published.

**The datastore's rows are the ceiling too.** A row is answered only when the
person the turn acts for could read it by the collection's own read rule over
their role and record, and a write is stamped with the lower of the agent's role
and theirs, so the applier's column rules refuse for them what they could not
write themselves (an agent's own artifact excepted for writes, as above; never
for reads). What a write hands back is bounded like a read: a conflict's current
rows are only those the requester could read, so an edit to the agent's own
artifact asked by somebody it is not shared with answers the conflict with no
rows. Every row a data tool answers is fenced as text its writers wrote
(`artifact_row`, naming the row's creator and last writer), a conflict's rows
included. A turn writes at most **1,000** datastore ops; a retry of a call it
lost the answer to is not counted again. A comment thread's remarks are fenced
as their authors' words (`artifact_comment`), and the text it quotes as the
page's (`artifact_file`).

**An artifact in the trash serves no content.** `get_artifact`,
`read_artifact_data` and `query_artifact_data` refuse it, naming the trash and
its owner, as the dashboard's file and data routes do; a write to it is refused
until a person restores it.

**An administrator's override is recorded before anything is shown.** On the
operator surface, a person holding `admin` reads any artifact through the admin
path, and every such read (`get_artifact`, `read_artifact_data`,
`query_artifact_data`, and the live files a stale publish answers with) writes
the elevated-read record first, which the artifact's history shows its owner and
editors. A read whose record cannot be written shows nothing. An administrator
who holds a share reads and writes as that share.

**An agent working on an artifact is in its room.** A seat that reads an
artifact or its data (`get_artifact`, `read_artifact_data`,
`query_artifact_data`) appears in the artifact's room as an agent, viewing, and
one that writes it (`publish_artifact`, `update_artifact`,
`upload_artifact_asset`, `write_artifact_data`, `set_artifact_schema`,
`move_artifact`) as editing, focused on the version, collection or row the call
named, for 45 seconds after its last call, and only once the call was allowed. People viewing
the artifact see which agent is on which row.

**A publish names its base.** One over a version somebody published since is
refused `stale_version` and handed the live version, who published it and when,
the paths changed since the caller's base and the first page of each changed
text file, fenced as text that author wrote. Where this turn could not read the
artifact (a publish to the agent's own work asked by somebody it is not shared
with, or an administrator's read whose record could not be written), the refusal
carries the numbers, the author and the paths alone, and says so in
`live_files_withheld`. No tool takes `force`: discarding a colleague's newer
version is a present person's decision in the dashboard. Trash, restore, purge,
transfer and pins are not tools either.

**Where the bytes come from.** Inline content is at most 1 MiB decoded per call.
A build in the turn's box and a project's file are streamed: their digests are
declared to an upload the publish pipeline reserves first, each file is put
through the engine, and the version is decided only after every byte is read
back verified. A sandbox is never handed an upload URL; the engine lists the
directory through the box itself, holds every path to the workspace, and refuses
one file more than a version holds rather than truncating. The engine reads a
box only for the run working in it: a call the run makes over its own bridge
while its record reads `running`, attached as a reader, never resumed. A call
from another seat's turn, or from a run parked on a question, collected or torn
down, is refused `not_running`; a caller that is not an agent seat is refused
`forbidden`; a seat's call on a node that runs no sandbox is refused
`unavailable`
([Code Sandbox](../concepts/code-sandbox.md#how-a-coding-task-runs)). So a
seat's executor publishes a build larger than the inline bound from its box
before it finishes.

**Per turn**, an agent makes at most 20 publishes, 10 of them on one artifact,
and writes at most 128 MiB; past either the call is refused `turn_quota` and
told to stop and report. A file the object store has no room for is refused
[`store_full`](#when-a-tool-refuses), naming the file: nothing is published, and
the same call is refused until an operator makes room. A page or a design on an
engine that doesn't hold its
[runtime](../reference/artifact-runtime.md#versions-of-the-contract) is refused
`unavailable`, at its publish, its restore and its render alike. A version outside its
policy or its format is refused with every finding at once, the first 20 listed
and the rest counted, and a closed format's refusal points at
`get_artifact_format`. Any write tool (an artifact's or another) that answers a
policy refusal (`invalid`) four times in a row on one target (an artifact, a
work item; the whole tool where a call names none) appends a plain instruction
to stop retrying, raise a blocker on the work item if there is one or tell
whoever asked, and end the branch; a success on that target ends the run. The
run is logged as `tool_policy_refusal_loop` and counted once in
`crewlet.tools.policy_refusal_loops` when it reaches the limit
([ADR-0059](../../adr/0059-a-tools-contract-is-its-validators-and-every-fault-comes-back-at-once.md));
the call itself still runs, so a version that is finally right still publishes.
File text another principal wrote is
[fenced](../concepts/agent-runtime.md#text-somebody-else-wrote), and a long file
is read a page at a time from `offset`.
**Publishing delivers nowhere**: no artifact tool counts as a delivery, so a
seat asked in a chat thread posts the `url` every answer carries with its chat
tools. The bundled `skill:artifacts` [Tool Skill](../concepts/tool-skills.md)
teaches the design contract and how to shape and fill a datastore (a schema
before rows, batched writes, blind cells and guarded long text, `humans_only`
for approvals), and is enforced on the five tools that write bytes, a schema or
rows; `skills/crewlet-artifacts/SKILL.md` carries the same contract for your own
assistant, installed as the
[`company-architect` skill](../getting-started/ai-authoring.md#the-company-architect-skill)
is (copy the directory into your assistant's skills folder).

### Chatlet

Nine more, on the same terms and on the third axis: they are registered **only
where the company runs the engine's own chat** (`chat.backend: chatlet`, the
default). A company on Slack gets none of them and reaches its
workspace through Slack's own MCP tools instead, for the reason the
tracker section gives: a seat offered a tool against a surface its company does
not run fails at the call. They are the `chatlet` app's
([Identity and access](../concepts/identity-and-access.md)), which every seat
holds.

| Tool | Description |
|------|-------------|
| `post_message` | Say something new in a room, as a top-level message. `@handle` reaches one colleague; `@channel` in the text addresses the whole room, and the receipt says so back |
| `reply_in_thread` | Answer a message under its own thread. Threads are one level deep, so a reply to a reply carries the same root |
| `send_dm` | Say something privately to one colleague or a few, opening the conversation if it is not open. Never the place for an answer asked for in the open |
| `read_channel` | Read a room, newest first, or one thread in it, oldest first. The rest of the room is not handed to a seat at turn start, so it reads it here when its answer depends on what was said before |
| `list_channels` | The rooms this seat is in, most recently active first, with what each is for and the last thing said in it |
| `search_messages` | Find a message by what it **says**, ranked across every room this seat may read, at most forty to an answer, twenty unless asked; an answer from an index still being built, or one that [left older messages unread](../concepts/chatlet.md#search), says so rather than reading as nothing said. `read_channel` is the other half: one room, in order, from a point you name |
| `react_to_message` | Put one emoji on a message (`message_id`), or take yours back |
| `join_channel` / `leave_channel` | Move this seat's own membership, and nobody else's. A private room cannot be joined this way, and a unit's own room can be neither joined nor left: its membership is the org chart's, and either gesture would be undone by the next apply |

Every tool that takes a `channel` takes the room's id or its **name**: `#eng`
and `eng` are the same room. A name is the room's address, unique across the
company, so it resolves for any room the seat may read whether or not it is in
it: a public room, or a unit's own room, where a decision's outcome is often
promised. A private room's name resolves only for its members, and to anybody
else answers as a name nobody holds.

A message's `links`, at most eight on `post_message`, `reply_in_thread` and
`send_dm`, are each an absolute `http`, `https` or `mailto` address, kept
exactly as sent. A relative reference, a dashboard route (`#/...`) or any other
scheme is refused, naming every entry that is not one (`links[1]`).

What `read_channel`, `search_messages` and `list_channels` hand back that
somebody said (every message and snippet, under its author, and a room's topic
and purpose as the room's own label) arrives
[fenced](../concepts/agent-runtime.md#text-somebody-else-wrote), and a body sent
back to `post_message`, `reply_in_thread` or `send_dm` still wrapped in the
fence it was read in is posted without it.

**Three of them count as a delivery** for the turn's did-this-reach-anybody
gate: `post_message`, `reply_in_thread` and `send_dm`. The obligation is
*source-scoped*: a turn woken in a room owes an answer **in** a room. A reaction
is not a delivery: it wakes nobody and discharges nothing. A turn's write is
made once however often the turn is re-run: its key is derived from the turn's
unit of work and the call, and a join after a leave is a new join rather than
the first one's retry.

The same nine are served to **your** AI assistant and to the dashboard over the
[operator surface](../reference/api-endpoints.md#the-chat-gestures-only-a-person-makes),
as the seat the person behind the call holds, and eight more that no seat is
given:
`create_channel`, `open_dm`, `update_channel`, `add_channel_members`,
`set_channel_members`, `edit_message`, `delete_message` and `mark_chat_read`. A
seat corrects what it said by replying rather than rewriting it; a room, its
settings and its membership are the company's furniture; and a read cursor is a
person's attention, which a seat, woken rather than reading, does not have.
Every one of them is made as a seat, so a credential acting as itself is refused
them all, the reads included.

See [Chatlet](../concepts/chatlet.md) for who a message wakes, which of them owes a
reply, and the two things the axis deliberately does not do.
### The company's code

Thirty-nine more — thirteen that read, two of them a repository's changes,
one a commit's checks and one a search across every repository, and
twenty-six that change a branch, a repository, a change or a commit's checks,
purge a repository or import one — registered wherever
the company hosts its git repositories in the engine (`code.backend: gitlet`; see
[Gitlet](../concepts/gitlet.md)) — on every
node, whatever its roles, since a node holding no copy of the code log and no
`gitlet` role reaches both through the nodes that do. They are offered on the
terms the node's `/gitlet/` reads are: a node whose runtime was already running
when Gitlet was turned on offers them once it restarts into it, and one
that turned it off keeps them until that restart ([Turn it
on](gitlet.md#turn-it-on)). A company that hosts no code is given none of them,
and the operator catalogue serves the same forty-two, so an operator's own
assistant reads and changes the company's code exactly as a seat does — the
person as the human seat they hold, while they hold the Gitlet permission —
and reports their own CI's checks,
purges a repository's unreachable objects and imports a repository from
another host, which no seat does. The thirteen reads are reads: none counts as
a delivery, and the operator catalogue records no call to one. The twenty-nine
writes each deliver to Gitlet, so a turn woken about work on a repository that
answered by moving a branch, opening a change or reviewing one delivered; and
every call to one on the operator catalogue is recorded as any write is. A seat is offered twenty-six of them —
every write but `code_report_check`, `code_purge_unreachable` and
`code_import_repo`, each a person's alone — where
its `role.code.access` is `full_access`. Below it, no repository's grant lets
the seat change anything ([Who may read and
push](../concepts/gitlet.md#who-may-read-and-push)), so it is offered only
what its tier reaches of a change's conversation beside the thirteen reads,
and its prompt says nothing about changing code, rather than carrying tools it
would be refused on every repository on every round: a `read_only` seat —
what a seat that sets none runs at — comments on a change
(`code_comment_on_change`), and a `review` seat also asks for reviews
(`code_request_review`), reviews (`code_review_change`) and dismisses the
findings it raised (`code_resolve_finding`).

| Tool | Description |
|------|-------------|
| `code_list_repos` | The repositories the caller may read, by name, a page at a time (`limit` 1 to 100, 25 by default; `next` back as `cursor`), each with its owner, visibility, search mode, default branch and the commit it points at, the caller's access, its last push and its protection rules without their merge gates, filtered by `status` (`importing`, `active` or `archived`; all three when left out). A repository the caller may not read — or, in a turn a colleague seat woke, the colleague may not — is not listed, so a page can hold fewer rows than `limit`, or none, and still name a `next`. A repository whose rules alone are past one answer is listed without them, `protections_left_out` saying so, and the page ends at it |
| `code_get_repo` | One repository in detail — its rules, each with its merge gate and who last set it and when (`set_by`, `set_by_kind`: `agent`, `operator`, or `config` for a rule the company document declares, which names nobody; `set_at`), its size, live packs, branch and tag counts, the caller's access and last push, where its expunges stand (`expunge`: a purge asked and not yet served, the last one committed), and where it stands with other hosts (`remotes`: its mirrors, by address and variable name, and the import its create filled it from, with its chunks and the sentence it ended short on) — and a page of its branches with the commit each points at, 100 a page, narrowed to a namespace with `branches_prefix` (`seats/<handle>/`, `release/`). Rules past one answer beside the detail end at `protections_next`, which comes back as `protections_cursor` for the rest of them, a page at a time and alone, so a repository with every rule at its bounds is read whole. Asked by a person or a token, the answer carries the URL their git clones the repository from, on `api.external_url`; a seat is given none, because it reads through these tools |
| `code_resolve` | A branch, a tag, a whole ref or `HEAD` (the default branch) to the commit it points at now, so the calls after it can name that commit by its id: a call naming a commit by id resolves no ref, and reads the same commit however the branch moves meanwhile |
| `code_read` | A file's lines at a commit, a page at a time (`start_line`, `end_line`, `cursor`), or a directory's listing (`recursive` for every file below it); a binary file is answered by its size. A path that is not valid UTF-8 is named, and asked for, as `path_b64` |
| `code_diff` | What changed between two commits: the per-file stat, filtered by up to 64 `paths`, or one `file`'s patch, or every file's (`patches`, each fenced, a file's patch going on on the next page where it says `continues` and stopping before a line too long for one answer where it says `rest_omitted`), a page at a time, with renames detected unless `renames` is false |
| `code_compare` | How two commits relate: their merge base, whether either contains the other, how many commits each has that the other lacks, and the first page of what `head` changed since the merge base |
| `code_landed_in` | Whether a commit reached a branch (`target`, resolved to its tip now and never a commit id), the push that landed it there and kept it there, the push that introduced the commit, and what the Gitlet node's index of pushes covers ([Which push landed a commit](../concepts/gitlet.md#which-push-landed-a-commit)) |
| `code_log` | The commits that changed a file or a directory (`path`), or every commit, newest first from a commit (`rev`): each with its parents, its author and address as the commit states them, its committer (marked `engine_committed` where it is the engine's convention), its two dates, its subject and the push that introduced it, and the tags naming it (`tagged`, up to 8 a commit, newest first, with how many more), `limit` a page (1 to 100, 25 by default; `next` back as `cursor`). `grep` keeps the commits whose message holds its words (a literal, in any case, never a pattern), `since` (RFC 3339) those committed from then on, `until` (RFC 3339) those committed before then, and `pushed_by` (a seat's handle) those a push by that seat brought, `unjudged` counting the commits the server cannot attribute. A page ends sooner where its subjects fill it, and one the Gitlet node's time ended says so: it lists what it found and names where the next page begins ([A path's history](../concepts/gitlet.md#a-paths-history)) |
| `code_blame` | Which commit last changed each line of a file (`path`) at a commit (`rev`): every line with its commit, the line it was in that commit and its old path where the file was renamed since, and each commit once with its author, date, subject and the push behind it — at most 500 lines a call (`start_line`, `end_line`), a page at a time (`next` back as `cursor`) ([Who changed a line](../concepts/gitlet.md#who-changed-a-line)) |
| `code_list_changes` | Changes — a branch proposed into another, named like `web!42` — newest first, `limit` a page (1 to 50, 20 by default; `next` back as `cursor`): each with its title, state, branches, head and revision, owner, work item, version and, while it is live, its [merge readiness](../concepts/gitlet.md#merge-readiness) in a line. A call names what to list — a `repo`, a `work` item (named as `code_open_change` names one: a Worklet item's key, `ENG-42`, or its id, or any tracker's identity, `<backend>:<id>` — never `none`, since a change carrying no item is listed by its repository, owner or state; a key is resolved to the item's identity through the tracker, and an identity, a Worklet id bare or as `native:<id>` included, is listed as named, so a change still lists its siblings by the item it carries after that item's task is purged), a `state`, a `reviewer`, or `needs`: `review` or `fix` (a reviewer's or an owner's, the caller's own by default), `me` (both of the caller's) or `person` — and narrows it by the rest and an `owner` ([Reading changes](../concepts/gitlet.md#reading-changes)). A change of a repository the caller may not read — or, in a turn a colleague seat woke, the colleague may not — is not listed, so a page can hold fewer than `limit`, or none, and still name a `next` |
| `code_get_change` | One change, named by `change` — its number on `repo`, or its reference, `web!42` — a `part` at a time: `summary` (its row, description, authors, conversation counts and revisions, newest first, a page at a time), `merge_readiness` (each precondition, whom an unmet one waits on, who clears each standing blocker, and its head's recorded merge into its target), `files` and `diff` (a `revision`'s files from the base its facts record — its latest by default — and one `file`'s patch; with `since_revision`, what changed from that revision to it, kept to the files either touches: what to re-review), `findings` (each with `at`, where its lines are in the `revision` asked about — moved, outdated or gone), `reviews` and `comments`, each a page at a time (`next` back as `cursor`) ([A revision's facts](../concepts/gitlet.md#a-revisions-facts)) |
| `code_get_check_failures` | What a check of a commit said, named by `change` (its head, checked for its target) or `sha` (with `checked_for` where it was checked for more than one branch) and by `name`, its latest attempt unless `attempt` names another: its state and why it ended, its summary, the tail of its output and the failures its reports named, a page at a time (`next` back as `cursor`), and — where a failed run kept one — its log's size and `log.cursor`, which reads the log 32 KiB a page. Each cursor names the attempt it pages, so the pages stay on it while a later attempt ends or the change's head moves ([Reading a failed check](gitlet.md#reading-a-failed-check)) |
| `code_search` | The lines matching a search across every repository the caller may read that keeps a search index (`search: indexed`), or those its `repo:` filters name — a `search: grep` one only when named, at most eight. `query` is the filters, `repo:<name>`, `path:<glob>` and `ref:<ref>` (the default branch otherwise), then the text, at most 400 bytes: the one grammar a person's [search](gitlet.md#finding-code) reads. `mode` (`literal`, the default; `regex`, RE2 within a line; or `word`), `ignore_case`, and one `repo`, `path` and `ref` beside the text, joined to its filters. Each hit is a repository, a path, a line, its text and the file's blob id, read at the commit `tips` names, and names where its text matched (`matches`, byte offsets into it); `context` (0 to 3) answers the lines around each hit, fenced as its text, hits near each other sharing them; `per_file` answers at most that many hits of a file, each naming how many of its lines matched (`file_matches`); `coverage` names every repository that was not searched and why, and `truncated` with no `next` that lines went unread — narrow it with `repo:` or `path:`. A page at a time (`next` back as `cursor` with the same search): each page's search starts after the last line of the page before, at the commit that line was read at, and asks for what one answer holds, so a page costs the lines past its place and paging reaches every matching line. In a seat's turn every repository it names is resolved and held as a `repo` is, and a ref it names in each, once a turn; a ref that may be a seat's branch is searched only in repositories the search names |
| `code_commit_files` | A small change to a branch's files, built on Gitlet and landed as one push: `files`, one operation a path — `put` (`content`, or `blob_oid` of a file the repository holds; `mode` 100755 for an executable, 120000 for a link whose target is `content`), `edit` (`old`, which must occur exactly once, and `new`), `delete`, `move` (`to`) or `mode` (100644 or 100755) — onto the head the caller read (`expected_head`), or creating the branch from `base`. At most 1 000 operations, each path at most 64 components deep, and 1 MiB a call of operations and `message` as JSON spells them, where `<`, `>` and `&` take six bytes each; a change to build or test belongs in an executor |
| `code_revert` | The revert of one `commit` onto a branch's head (`expected_head`), under git's own message or a `message` of at most 1 MiB as JSON spells it. One that conflicts commits nothing, and answers each conflicted path with its stages' ids — base, ours, theirs, each readable with `code_read` — and the start of the file as git marked it |
| `code_cherry_pick` | One `commit`'s change onto a branch's head (`expected_head`), its message naming the commit it came from unless a `message` replaces it, held to `code_revert`'s bound; a conflict is answered as `code_revert`'s |
| `code_create_branch` | A branch created `at` a commit the repository holds |
| `code_delete_branch` | A branch deleted at the head the caller read (`expected_head`); its commits stay in the history, and the push history names its last head |
| `code_create_tag` | A tag created `at` a commit the repository holds: annotated, its tagger the caller, where a `message` is given, else lightweight. A tag that exists is refused, since a tag never moves |
| `code_delete_tag` | A tag deleted at the value the caller read (`expected_target`, an annotated tag's own object as `code_resolve` answers it); the push history names its last value |
| `code_create_repo` | A repository: a project owned by a unit (`owner`), or the caller's own scratch repository, `<handle>.<name>`, which `code.scratch` caps and expires once it sits idle. Either starts at `search: grep` |
| `code_update_repo` | One change a call: the settings (`description`, `default_branch`, `visibility`, `search` — `indexed` or `grep`, never `indexed` on a scratch repository — a project's `owner`, a project's `path_owners` — globs added to and taken from one owner at a time — and, a person's alone, a project's `mirror_from` and `mirror_to`, each set whole or removed by `{}`), `archived` (read-only, and back), or `rename_to` (the old name redirects to the new one for 30 days) |
| `code_delete_repo` | A repository deleted, restorable until its purge |
| `code_restore_repo` | A deleted repository brought back as it was, before its purge |
| `code_protect_branch` | The protection of one `pattern` (`refs/heads/<glob>`, `refs/tags/<glob>`) changed — `direct_push` (`persons` or `none`), `allow_force` and `allow_delete`, each named replacing that control and each left out kept as the rule has it (`persons`, off, off on a new rule) — or taken away (`remove`); and a branch's [merge gate](../concepts/gitlet.md#merge-gates) changed a field at a time — `merge_by`, `approvals`, `landing`, `owners_approve`, `delete_source`, `agents_edit_checks` each replacing that field, `checks` and `approvals_unless` an item at a time (`{"add": [...], "remove": [...]}`), `human_paths` a glob at a time (`{"put": [{"glob", "unless"}], "remove": [glob]}`), the rest kept — or taken away (`remove_gate`). It answers the rule as it now stands. A seat tightens a protection and only a person loosens one ([Who may change a protection](../concepts/gitlet.md#who-may-change-a-protection)) |
| `code_open_change` | A [change](../concepts/gitlet.md#changes) opened: a `branch` proposed into a `target` (the repository's default branch when left out), with a `title`, a `body`, as a `draft` or not, carrying a work item — the turn's own unless `work_item` names another, by a Worklet item's key (`ENG-42`), any tracker's identity (`<backend>:<id>`) or `none` — and, once it is open, asking the `reviewers` it names in a second write; an ask that did not finish leaves the change open and says why (`reviewers_not_asked`). It answers the change's reference (`web!42`) and its `version`. Every `@handle` the title and body name that is a seat of the company is told ([Who a change wakes](../concepts/gitlet.md#who-a-change-wakes)) — at most 32 a write, more refused naming the bound — as it is by the `title` or `body` an update sets, a review's summary and findings, and a comment's body |
| `code_update_change` | One thing about a change a call, held to the `version` the caller read (`expected_version`): what it says — any of `title`, `body` and `work_item` together — or `draft` (a draft, or ready for review), or its `target` |
| `code_close_change` | A change closed without merging it (`reason`), or with `reopen` a closed one opened again at its branch's head — held to `expected_version` as an update is |
| `code_request_review` | Reviewers asked of a change (`reviewers`, at most 32), or an ask withdrawn (`withdraw`), with a `note`. A seat asked must review the repository and not have written the change; a person asked must hold the Gitlet permission, and one without it is refused `not_permitted` ([Asking for review](../concepts/gitlet.md#asking-for-review)) |
| `code_review_change` | A review of a change's revision — its latest unless `revision` names one — as ONE record: a `verdict` (`approve`, `request_changes` or `comment`), a `summary`, up to 64 `findings` (each a `path`, a `side` — `new`, its head, by default, or `old`, its base — its lines, a `severity`, a `category`, a `title`, a `body` and a `suggestion`, the lines to put in place of its own) on files the revision changes, and `carries`, the reviewer's own standing findings that still stand: a review of a later revision supersedes every other one of theirs ([Reviews](../concepts/gitlet.md#reviews)). It answers the review's id and its findings' ids in the order raised |
| `code_comment_on_change` | A comment: a thread of its own — on a line, with an `anchor` (`path`, `line`, `side`, `revision`) — or a reply to a `thread` or a `finding`; with `thread`, `resolve` marks the thread resolved (`true`) or open again (`false`), after the reply where there is one; with `edit` (a comment's id), `body` replaces the words of a comment of the caller's own, which reads as edited ([Comments and threads](../concepts/gitlet.md#comments-and-threads)) |
| `code_delete_comment` | A comment deleted (`comment`, its id) by its author, a maintainer of the repository or a person: its words cleared and its place in its thread kept, every reply standing, and the excerpt of every notice that quoted it cleared. Deleting it again changes nothing; one the change does not hold is refused `comment_gone` |
| `code_resolve_finding` | Findings answered (`findings`, at most 64): `resolved`, `wont_fix` or `disputed` — an author's, which leave a blocker standing for its raiser to judge — or `dismissed` — its raiser's, a maintainer's or a person's, which clears it — with a `note` and, for `resolved`, the `commit` that answers them ([Findings](../concepts/gitlet.md#findings)) |
| `code_apply_suggestions` | The suggestions of the `findings` named (at most 64) — each a finding of the change that still stands, suggests lines and is on the new side — put in place of the lines they are anchored to on the change's source branch at the head the caller read (`expected_head`), as ONE commit of the caller's (`message`, a sentence naming the change by default): each where its finding was shown, all of them or none — an outdated one (`stale_version`, naming it) or two that overlap (`invalid`) apply nothing ([A review's suggestions applied](../concepts/gitlet.md#a-reviews-suggestions-applied)). Then each finding is answered `resolved` with the commit, in a second write; the applier becomes an author of the change, whose approval no longer counts |
| `code_rebase_change` | The change rebased onto its target's tip from the head the caller read (`expected_head`): its commits the target does not hold replayed oldest first, each keeping its author and author date, and its branch moved to them by one forced push of the caller's, held to the branch's protections as a force-push is. The first commit that conflicts stops it with nothing changed (`invalid`, naming the commit and each conflicted path); a change of more than 1 000 such commits, or holding a merge commit, is refused (`invalid`) ([A change rebased](../concepts/gitlet.md#a-change-rebased)) |
| `code_merge_change` | The change merged into its target from the head the caller read (`expected_head`), by `method` (`merge`, the default, `squash` or `fast_forward`), as one record its committer decides against the target's merge gate — or, on a target whose gate requires a check, put in its queue and answered with its place. A change its gate does not allow yet is refused `not_ready`, naming every unmet precondition and who each waits on; `delete_branch` (unsaid: a seat's branch unless a rule keeps it), `close_task` (the work item closed as a second write once it merges, decided as `update_work_item` is) and a person's `override_reason` ([Merging a change](gitlet.md#merging-a-change)) |
| `code_dequeue_change` | The change's entry taken out of its target's merge queue, at its enqueuer's, its owner's, a maintainer's or a person's ask; a change no queue holds is refused `not_found` (`not_queued`), since an entry no longer live never comes back by itself |
| `code_revert_change` | A merged change reverted by a change of its own: what its merge brought into its target undone onto the target's tip as one commit of the caller's, on a new branch (`seats/<handle>/revert-<n>`, or `revert-<n>` for a person) whose push opens "Revert <repo>!<n>" into the same target. A revert that does not apply cleanly is refused (`invalid`, naming each conflicted path), one of a change that is not merged `conflict`, and a revert branch already there `exists`; `merge` merges the revert's change as a second write, a merge it could not make said beside it ([Reverting a change](gitlet.md#reverting-a-change)) |
| `code_rerun_checks` | A commit's checks run again — named by `change` or `sha` as `code_get_check_failures` names them — each named in `checks` with the attempt the caller read as its latest (at most 16 a call), or with `all_failed` every check whose latest attempt ended without passing: each queued at the next attempt, at most ten. A seat reruns only an attempt its infrastructure or a stop ended (`errored`, `cancelled`), on a repository it may write or a change it wrote; a failure is refused it `rerun_genuine`. A check a person's CI reports is refused `native_check`: its CI runs it again |
| `code_report_check` | A person's own CI's check of a commit, reported onto the commit's checks — `status` `running` when it starts, then `passed`, `failed`, `errored` or `cancelled` with its `summary`, `tail`, `failures`, `tests` (`total`, `failed`, `skipped`), `log_lines` (the whole output's lines, so its tail is numbered), `tail_cut` and `url` — by `sha` (for `checked_for`, the default branch when left out) or `change`. A person's alone, never a seat's, and refused `native_check` for a check the engine has queued at that commit ([External CI](gitlet.md#external-ci)) |
| `code_purge_unreachable` | A repository's unreachable objects purged — every object no branch or tag reaches, such as a secret force-pushed away — by its maintainer, with no grace for what a ref drop left. A person's alone, with a fresh proof of who they are, never a seat's, and a token bound to nobody is refused. Answered once the request is recorded: the request, where it landed, the node that serves it, and what still holds the objects after (`holds`: the nodes' caches until each syncs past it, every backup taken before it commits — on the `nats` object store, before the store deletes them — and the object store for a day after, a versioned S3 bucket for as long as its own rules keep a deleted object's old version); the same call again is the same request, and one asked while another is open widens it. `code_get_repo`'s `expunge` says when it is served |
| `code_import_repo` | A project repository created and filled from one at another host — `url`, an https URL its home Gitlet node fetches — or, with `mirror`, kept in step with it as a pull mirror, which takes no push. `name`, `owner` (as `code_create_repo` takes one), `visibility` and `default_branch` as a create's; `credential` the NAME of the variable holding the source's token — one `code.remote_credentials` declares for the source's host, or the create is refused `not_permitted` — which the node resolves from the secret store and then its environment each time it dials; a token in its place is refused before anything is sent. A person's alone, never a seat's, and a token bound to nobody is refused. Answered once the create is recorded, the repository `importing` until its home has landed the source; the same call made again is the same create |

**One more is not in that table: `code_checkout`,** which an executor's run
alone is offered, beside `ask_and_wait`, and only on a node that serves
Gitlet. Neither the registry nor the operator catalogue holds it, so no
other phase and no person can call it. It checks one repository (`repo`) out
into the run's box, on a `branch` from a `base` (the seat's own branch from
its head by default), to `read` or `write` (`access`, by default write where
the seat may push the branch), with an optional cone of `paths`, a `change` to
work on, or an `open_change` to open from what the run pushes once it
succeeds. The repository is granted on the run's record before the call
answers, with the commands that clone it, and the box's git reaches nothing
the run did not check out ([Code
Sandbox](../concepts/code-sandbox.md#repositories-on-gitlet)).

**Nor are the two tools for the runs around a run:** `list_runs` and
`wait_for_run`, offered on an executor's run's surface beside
`ask_and_wait` when its launch found other runs in flight around it, its seat's or other seats' on its work,
including work one of the two filed or wrote
([A seat's runs see each other](../concepts/code-sandbox.md#a-seats-runs-see-each-other)).
`list_runs` takes nothing and answers each run's `turn_id`, `seat`, `this_seat`, `relation` (`same_item`,
`same_conversation`, `linked_item`, `on_what_you_wrote` or `wrote_what_you_are_on`), `stage`,
`work_item`, `same_requester`, `this_conversation` and `takes_messages`, and for
a run of the seat itself or one working for the same requester its `works_for_kind`
(`own`, `seat`, `credential`, `outsider` or `stranger`), `works_for`, `conversation` kind,
`branch`, `started` and `title`, the title fenced. `wait_for_run` takes a `turn_id`,
a `reason` and the `branch` the run pushed, records the wait, and tells the run
to end its turn.

**Nor is `hand_back_message`,** offered on every executor's run's surface
beside `ask_and_wait`, for a run to hand back a message it was given while it
worked that asks for work beyond its task
([Code Sandbox](../concepts/code-sandbox.md#notes-to-a-running-run)). It takes
`messages`, 1 to 32 ids, each as stated under the message's heading, and hands
them back all or nothing: each runs as its writer's own turn as soon as
the seat has room, unless it is about the work of one of the seat's runs, which it
then waits for, and the run owes it no answer. A message filed for an earlier
job of the run, one never served to it, one with no turn of its own left to
run, a meet's message (answered in the meet, or left with `leave_meet`) and any
once the run is ending are refused, each named; a note states no id.

**Nor are the seven meet tools:** `call_meet`, `speak_in_meet`,
`wait_in_meet`, `leave_meet`, `close_meet`, `answer_meet_outcome` and
`read_meet`, offered on an executor's run's surface beside `ask_and_wait` on
every launch whose node holds the meet desk, `call_meet` only where the run may
call one or another run of its seat is in flight. `call_meet` takes colleagues
by handle in `colleagues` and the seat's own runs by turn id in `runs`. Their
arguments and answers are in [Meets](../concepts/meets.md#the-tools).

**Nor is `wait_for_browser`,** offered on a browser seat's executor run's
surface beside `ask_and_wait`, for the run to wait while a person has taken its
browser ([Taking control of a seat's
browser](../concepts/code-sandbox.md#taking-control-of-a-seats-browser)). It
takes nothing and answers `outcome` (`ended`, `still_held`, `not_taken` or
`unavailable`), `ends` and `next`, what to do now. Each end is one the node
holding the seat saw since it last launched or picked up the run's job, and has
not told the run of, up to the four most recent, oldest first: `by` (the
person's seat handle), `from`, `to`, `ended_by`, a hand-back's `result` and
`note`, the note fenced as the person's words, and `tabs`, the tabs `opened` and
`closed` while they held it with `more` past those listed, each title and origin
fenced as a page's, `null` where no report of the box's came in time. An earlier
end, as before a park, a seat move or a restart of that node, is told at the
run's next browser call, where its box kept it. It answers at once where there
are ends to tell, once the box has reported each or 10 seconds after it, and
where that node knows nobody can take the browser at all, and otherwise waits
up to four minutes for the hold it finds, or one taken meanwhile, to end.

**Nor is `trust_repository_config`,** offered on an executor's run's surface
beside `ask_and_wait` where a harness of its seat's executor chain loads a
repository's own config only at a digest the seat trusted: Antigravity CLI
(hooks, servers, agents, plugins, rules, skills), GitHub Copilot CLI (hooks,
`.mcp.json` servers, settings, `.copilot/skills`) and Claude Code (hooks,
`.mcp.json` servers, settings, skills, commands, agents, output styles,
workflows). It records the seat's trust in
one digest of a repository's config for one `harness`: `repo` (a Gitlet name
the run checked out, kept by the repository's id, or a remote URL of another
host; a URL of the company's own Gitlet is refused with the name to pass
instead), the `digest` and `roots` (each config directory, or folder of
plugins Claude Code's settings add from the checkout, with its file and
byte counts), `reason`, and optionally `commit` and `branch`. The box's note
helper prints all but `reason` as one JSON object, run in the checkout as
`-adapter repo-config -harness <harness>`: a Gitlet clone named by its name,
any other by its remote's host and path, never a credential. The box digests
the files again at each start and loads them only while the digest matches, so
a file changed since loads nothing ([what an untrusted checkout is handed
instead](../concepts/code-sandbox.md#which-checkouts-config-loads)).
`harness` may be any harness of the seat's executor chain, not only the one
this run runs: a fallover launch runs another member, which loads its own
trusts. A seat holds at most 16 trusts of one repository and harness; one more
drops the oldest, named in `dropped`. With `revoke: true` it withdraws one,
named by `repo`, `harness` and `digest`. The answer's `result` is `trusted`,
`already trusted`, `withdrawn` or `nothing to withdraw`, the repository's
names under its label. Each call that reaches the engine is audited as
`repo_config_trust_acted`. An administrator lists every seat's trusts and
revokes one on **Settings › Access › Repository configs** or the seat's
Settings tab, or through [`/setup/access/repo-config-trusts`](../reference/api-endpoints.md#a-seats-trusted-repository-configs).
Each job a turn starts is handed the trust as it is then, so one given or
withdrawn while it waited to start counts for it.

**Every revision is a commit id or a ref.** A whole or abbreviated commit id
(7 or more hex digits) costs nothing; anything else — a branch, a tag, a
whole ref, `HEAD` — is resolved to the commit it points at as part of the
call, and every answer names what each ref resolved to and where. A branch
named like an abbreviation is named by its whole ref (`refs/heads/<name>`).

**What a turn pays.** What a repository is and what a ref points at are rows,
read at linearizable as every seat tool's reads are; what a commit id names is
the same object on every node, so a read by one is asked of the repository's
[home Gitlet node](../concepts/gitlet.md#the-home-gitlet-node) with no level of
its own — only a floor its copy is first brought to: this node's own pushes to
that repository, and the push that last moved each ref the call names. Never
where the call read its refs: that read is linearizable, and its position is
past every push, so a copy holding them all would be brought there for
nothing. A turn reads each repository it names once, at its first call naming
it — and again only after a read finds the name no longer names what it did:
another repository declared under it, or the one it named gone — and resolves
the refs a call names in one read, however many: a diff of two branches pays
one barrier, and reads both as they stood at the same moment. So a seat that
resolves a branch with `code_resolve` once and passes the commit id on pays
one barrier for the repository and one for the branch, however many files it
then reads. The operator surface has no turn, and reads the repository once a
call.

**Who may read** takes the Gitlet permission first: every code tool is the
`gitlet` app's, which every agent seat holds as it holds every app, and a
person's assistant is refused each one, naming `gitlet`, before anything is
read where its person or its token lacks it
([ADR-0110](../../adr/0110-reaching-a-repository-takes-the-gitlet-permission.md)).
Behind it, who may read is decided per repository, by the node that answers,
from its own chart: a person and a credential bound to no seat read every
repository, and a seat what its tier and its relation to the repository allow, so a
`visibility: unit` repository is absent from an outside seat's listing and
every read of it is refused `not_permitted` in Gitlet's own sentence
([Who may read and push](../concepts/gitlet.md#who-may-read-and-push)). No
argument names who reads. A node that cannot judge — one holding no chart yet,
a Gitlet node still filling its copy — answers about itself, and the call is told
to try again rather than that it may not read.

**And again for whoever woke the turn.** Inside a turn somebody woke, each call
is decided for them too, as the artifacts tools decide theirs: a turn a person
holding the Gitlet permission or an outsider's email woke reads what the seat may, a turn a colleague
seat woke only what both seats may — every other repository absent from its
listing, and a read of one refused naming the colleague — and a turn a
stranger, a person who may not act in the company now or a person without the
Gitlet permission woke reads nothing: every code tool is refused before
anything is read, and the seat is told why and that an administrator can give
the person Gitlet
([Reads made for somebody else](../concepts/gitlet.md#reads-made-for-somebody-else)).
The bound follows the turn's work: a colleague the seat asks reads for the same
somebody, and so does the turn the answer wakes.
An operator's own assistant calls the tools in no turn, for its caller alone.

**A repository's text is fenced.** A file's lines — a blame's among them —
and a patch are text its committers wrote — importers and outside contributors
among them — whom a read by commit id cannot name, so each arrives
[fenced](../concepts/agent-runtime.md#text-somebody-else-wrote) as `repo_file`
or `repo_patch` at trust `external`, naming no writer; so does every commit's
subject a history or a blame names, as `repo_commit`, a message its pusher
wrote. Every other string of an answer — a path, a ref, a description, a
commit's author and address — has the fence's escapes applied.

**A change's text names its writer.** A change's description, a review's
summary, a finding's body and suggestion, and a comment arrive fenced as
`change_description`, `change_review` and `change_comment` under the seat or
the person who wrote them, whom the change's rows record, at the trust that
writer earns from the reader — a description at `colleague` at the most once
the change has moved past its open, since an edit may have rewritten it by
somebody its row does not name. A patch `code_get_change` reads is a
repository's text, fenced as `code_diff`'s is.

**What a check said is nobody's.** A check's summary, the tail of its output,
each failure's message and every page of its kept log are what the commit's
code and its tests printed — or what a person's CI sent — so
`code_get_check_failures` and `code_get_change`'s `checks` part answer each
fenced as `check_log` at trust `external`, naming no writer.

**A change is read by its revisions.** A change's rows are read at
linearizable as a repository's are — once a call: a call that reads the change
twice, its findings beside the revision they are placed in or two revisions
to compare, makes its later reads at the position the first answered. Where
the turn has not read the repository yet — its first call naming it, and
every call on the operator surface, which has no turn — that first read
reads the repository too, so a change tool's call costs one barrier, never a
read of the repository and then one of the change. A call that needs only
where the change stands — its files, a patch, its findings, a write of its
conversation — reads its row and its head revision alone; the summary and
`merge_readiness` read its description, its authors, its conversation and
its readiness, which no other part answers. Its
files, a file's patch, what changed since an earlier revision and where a
finding's lines are now are reads by commit id of the heads and bases the
change's revisions recorded, asked of the home Gitlet node at the floor of the
pushes that moved them — never at the position the rows were read at. A
revision whose base its home has not recorded yet is answered as not yet
readable, a minute after its push at the most on a live change.

**A write is a push, and a retry is the same one.** Each of the five that
change a branch is an [engine-built commit](../concepts/gitlet.md#engine-built-commits):
the repository's Gitlet node builds it beside its copy and lands it as one push,
held to every rule a person's push is — the caller's grant, the protections,
the repository's bounds — and each of the five that change a repository is one
request a data node decides ([Repositories made by
tools](../concepts/gitlet.md#repositories-made-by-tools)). Who may is the
Gitlet permission first, then the repository's grant, decided where the change
is: a person holding the permission maintains every repository a tool made,
and a seat what its tier and its relation to the repository allow; a token
bound to nobody writes nothing. In a turn somebody woke, the write is decided
for them too, where it is decided: a colleague seat's turn changes only what
both seats may, and the seat's own work (its own `seats/<handle>/` branches
and the repositories it owns, never their name, visibility, owner or status);
a person's who holds the permission and an outsider's by email what the seat may; and a stranger's, a
person's who may not act in the company now or one's without the permission,
nothing at all, the seat's own work included. The change tools are held the
same way: a colleague must hold the access the write needs on the repository
(`review` to have a seat review a change, `read` for every other change
write), and a stranger or a person without the permission has a seat write
nothing of a change
([Writes made for somebody else](../concepts/gitlet.md#writes-made-for-somebody-else)).
And a write made in such a turn carries them on, so a colleague it wakes works
for them too ([An agent uses only the apps of the person it works
for](../concepts/identity-and-access.md#an-agent-uses-only-the-apps-of-the-person-it-works-for)).
Every call names one
operation — derived from the turn or a request's own key, or on the operator
catalogue the `op_id` the call was answered — so the same call made again,
after an answer that said the outcome is unknown, is the same push, and its
commit the same commit. A seat's write names its turn, the work item it is
charged to and the model the call was made on, on its push. A refusal is
answered in the class every write surface renders, by the one rule every
domain's are: a rule refusing the caller (its grant, a protection, its pushes
for the day) `forbidden`; the repository in a state that refuses the push
until somebody changes it (archived, or a pull mirror) `conflict`; the
repository at a limit on what it keeps (its bytes, its refs) `quota_exceeded`;
a change to make another way `invalid` — a conflict among them, its marked
text fenced as `repo_file` — and a ref whose path another ref holds `exists`;
a head that moved `stale_version`; and what waiting clears `unavailable`.

**A change's writes are each one write, decided where the change is.** A
change's lifecycle — an open, an edit, a draft's state, a retarget, a close, a
reopen — is decided by the repository's committer, and its conversation — an
ask for review, a review, a comment, an answer to findings — by the data node
that commits the repository, each from its own chart: whoever may push a
branch opens a change from it; its owner, a maintainer or any person steers
it; a seat that reviews the repository and did not write the change reviews
it; an author answers a finding, and its raiser, a maintainer or a person
dismisses one ([Changes](../concepts/gitlet.md#changes), [Reviews and
findings](../concepts/gitlet.md#reviews-and-findings)). Each call reads the
change once, at linearizable, for the id its write names it by, and the write
is decided at or past that read; an edit, a draft's state, a retarget, a close
and a reopen are also held to the `version` the caller read
(`expected_version`), and refused `stale_version` where the change moved since.
A call that makes a second write — an open asking its reviewers, a reply
marking its thread — makes it as a step of its own operation once the first
landed, and says on its answer if the second did not finish (`reviewers_not_asked`,
`thread_not_set`), the first standing all the same. A finding, and a comment
on a line, is anchored where its lines were read — the revision's head on the
`new` side, its recorded base on the `old` — so a later revision carries it to
where those lines went, its blob read in one read of the revision's diff, on
a file the revision changes. A refusal is answered in the class every write
surface renders: a rule of the change `forbidden`, a change that moved
`stale_version`, a branch already heading a live change `exists`, the change or
its repository in a state that refuses the write until somebody changes it (a
change closed or merged, a repository archived or a pull mirror) `conflict`,
and what is gone `not_found`. A merge follows the same rule: a draft, or a
change no longer open, is `conflict` too, and a merge that would take its
repository past the most it may keep `quota_exceeded`.

**A scratch repository a turn names stays while the turn does.** Every call
that names a scratch repository — a read or a write — first holds it from the
idle expiry for as long as the turn runs or its executor is parked, and a
create holds the repository it makes before it is made
([A scratch repository's idle expiry](../concepts/gitlet.md#a-scratch-repositorys-idle-expiry)).

**One page is one answer, never cut.** A Gitlet node answers a page of at most
56 KiB of JSON and says where the next begins; a listing these tools cut
themselves — repositories, branches — is cut whole-row and names where the next
page begins. A history's and a blame's pages are cut as the tools send them,
every subject's and every line's fence counted, so a hundred fenced subjects
are several pages and never one answer too large; a subject, an author or a
line too long for any answer is described by its size (`subject_bytes`,
`author_bytes`, `text_bytes`) rather than cut. A page whose text spells so many
fence markers that, escaped, it outgrows one answer is refused naming a
narrower read: a line range, fewer commits, or a file's lines in place of its
patch.

**And one no seat is given: `code_repo_readers`**, which the operator
catalogue serves beside the thirteen reads, on their terms — who read a
`visibility: unit` repository's contents over a range of company days (`from`
and `to`, both inclusive, the thirty days ending today where the call names
neither, at most 181 apart; `next` back as `cursor`): every credential and the
person it acted as, and every seat, that fetched the repository or read it
through these tools, with how often and how many bytes, summed over every node,
and on the first page how many readers a day's record had no room to name
([Who read it](../concepts/gitlet.md#who-read-it)). A `visibility: company`
repository's readers are not recorded, and its answer says so. It is an
**admin's**: its answer names the people who read a unit's code, so a person
who is not an admin is refused it before anything is read — and a seat is
never offered it, a seat watching who reads the code being a model watching the
people it works for. `GET /gitlet/repos/{name}/readers` answers the same pages
to a script.

**Nor is `code_mark_inbox`**, which the operator catalogue serves beside the
code writes: a person's own marks over their code notices — the ones the
`inbox` question answers under `source: "code"` — read, unread, snoozed, or
read through a position on the code log, one gesture at a time, exactly as
`mark_inbox` marks Worklet's. Each domain keeps the marks over its own
notices on its own log, so each has its tool. It writes the caller's own record
and nobody else's, and takes `gitlet` as `mark_inbox` takes `worklet`: a person
without it is listed no code notice to mark. A seat is never offered it: a seat
is woken, never shown an inbox ([How a person learns they have work](../concepts/humans-in-the-org.md#how-a-person-learns-they-have-work)).

**Nor is `code_mark_viewed`**, which the operator catalogue serves beside the
code writes: a person's own marks over the files of a change they review, each
at the object id and mode they read, kept while the change is a draft or open,
which the change's Files changed tab reads back. It writes the caller's own record
alone and takes `gitlet`. A seat is never offered it: a seat reviews a change
whole and keeps no viewed files ([Viewed files](../concepts/gitlet.md#viewed-files)).

**Nor is `artifact_mark_inbox`**, which the operator catalogue serves beside the
artifacts tools: a person's own marks over their comment notices, the ones the
`inbox` question answers under `source: "artifacts"`, on the artifacts log and
by the same rules. It names no app, since commenting on an artifact is a
relation to it, and writes the caller's own record alone.

### The deployment's health

Two read-only tools, `fleet_health` and `code_status`, read the deployment as
an administrator does: every live node with the alarms firing on it and
[what its machine is doing](fleet.md#what-each-machine-is-doing), the nodes that
take no work and why, the models, tool servers and nodes an alarm is about, and the
Gitlet nodes' caches and hottest repositories. One list on both
surfaces: a person's assistant holds them on the `admin` permission, and an
agent seat is offered them only where its role carries the grant
(`health_tools: true`); every other seat's surfaces leave them out. Neither
sets a threshold; the alarm table says what is wrong.

- `fleet_health` answers a page of nodes at a time by id (`limit` 1 to 100, 25
  by default; `next` back as `cursor`). `firing` narrows it to nodes with an
  alarm firing, counting the nodes that cannot say as `unevaluated`; `node`
  reads one node, with every figure of its machine. The alarms about one model, tool
  server or node (`alarms`), the nodes that take no work (`away`) and what the boxes
  on Kubernetes use together are on every page of a listing. What a node's engine
  failed at is that server's own output, and reaches a model
  [fenced as somebody else's words](../concepts/agent-runtime.md#text-somebody-else-wrote).
- `code_status` pages its Gitlet nodes the same way, the hot list on the first
  page alone; `node` reads one Gitlet node. A page asks only the Gitlet nodes it
  lists, so cost and wait do not grow with the fleet; the fleet's first page
  alone asks every Gitlet node, for its hot list.

In a turn somebody woke, a seat reads them only for an outsider who wrote it an
email or for somebody of the company who
may act: a turn a stranger woke, or a person who may not act in the company now,
is answered nothing by either. `code_status` also asks of them the Gitlet
permission. The repositories it names are held to the seat's grant, and in a
turn a colleague seat woke to that colleague's too
([Reads made for somebody else](../concepts/gitlet.md#reads-made-for-somebody-else)).
See [The health tools](fleet.md#the-health-tools).

### The company's atlas

Three read-only tools read the company's [atlas](../concepts/atlas.md), and an
agent holds two more that record in it. The three:
`atlas_search` finds entries by part of a name or key, or by id;
`atlas_get` reads one entry in full, named by its `id` or by its exact name or
key, with `used_by`, what relies on it; and `atlas_trace` walks from one entry
`up` to what depends on it (the default) or `down` to what it depends on, at
most six hops (`depth`) and fifty entries, and every relation rather than only
those a request travels through with `all`. A person's assistant holds them on
the `atlas` permission, and every agent seat holds them
([ADR-0127](../../adr/0127-reading-the-atlas-takes-the-atlas-permission.md)).
In a turn somebody woke, a seat reads the atlas only if they hold `atlas` too,
and its repositories only if they hold `gitlet`
([ADR-0109](../../adr/0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md)).

Two more are an agent's alone, and record in the atlas
([What agents record](../concepts/atlas.md#what-agents-record),
[ADR-0132](../../adr/0132-an-agent-records-in-the-atlas-only-what-a-call-of-its-own-turn-showed.md)):

| Tool | Arguments | What it records |
|---|---|---|
| `atlas_record` | `atlas_entry` (an id, or `kind:key`, which the atlas need not hold yet), `name`, `facts` (up to eight, each a `fact` and a `value`), `relation` and `to`, and `seen_in` | The entry, its facts and one relation, each a claim in the agent's voice naming the turn |
| `atlas_dispute` | `atlas_entry`, `reason` (`gone`, `wrong_value` with `fact` and for a fact that holds several a `value`, or `wrong_link` with `relation` and `to`), and `seen_in` | That the entry, fact or relation is not as the atlas holds it. Nothing is removed |

`seen_in` is required on both: the name of a tool the agent called in the same
turn, its own or the one its harness shows it under. The engine refuses a
record whose values that call's answer does not show, and sets trust from that
tool: a read of a server or of a vendor through the agent's own credential
makes it likely, a repository file likely as declared in code, anything else
unconfirmed and hidden until a person confirms it. The answer says which
(`evidence`, `shown_as`), how many claims were `recorded`, and how many the
atlas `already_known`. An agent cannot record a purpose, environment,
importance, owner or dependency, and a value shaped like a credential is
refused. A turn records at most 20 times and an agent at most 200 a day; past
either the call is refused as `quota_exceeded`. Neither tool is offered to a
person, and both are refused in a turn woken by somebody without `atlas`.
`atlas.agent_records: false` turns both off for the company.

**An agent reads an internal address only within its own reach.** A private IP
address or private-network host name is shown to an agent only on an entry its
own access reaches: a server its SSH access names, a tool server it is granted,
a model it calls, a repository it may read, or an account it holds at a vendor.
Any other entry keeps its name and loses its private values; an entry whose key
is itself a private address is left out with every relation to it; the answer
counts what it left out as `private_withheld`. A person holding `atlas` reads
every address.

**An agent never reads an unbacked record.** What an agent recorded with
nothing the engine could check behind it is left out of every agent's read.

**Every answer is fenced as text somebody else wrote**, labelled at the least
trust any writer of what it carries earns: the settings, the engine's records
and a person read as a colleague's, a vendor's listing as an outside party's. A
turn whose ask names an entry exactly is also handed a few lines about it
before it starts
([Systems in this work](../concepts/agent-runtime.md#systems-in-this-work)).

### Groups, and who may call each one

Holding a tool is not being allowed to call it. Every call to a built-in is
decided against the tool's own row in the engine's authority table, so an
agent offered `update_artifact` still edits only an artifact it holds the
editor role on. Each built-in an agent can be offered is filed in one group
and has a **gate**, which its authority row decides:

| Group | `group` | What its tools are for |
|---|---|---|
| Work items | `work` | Worklet, the company's tracker: read, file, discuss, move work |
| Projects | `projects` | Each project's settings and files |
| Knowledge | `knowledge` | The company's Doclet pages, and search over its knowledge |
| Chat | `chat` | Chatlet rooms and direct messages |
| Email | `email` | The agent's own email: answering it, reading a conversation, closing one ([How an agent answers](../concepts/email.md#how-an-agent-answers)) |
| Artifacts | `artifacts` | Documents, slides, sheets and dashboards agents make and share, and their data |
| Code | `code` | The company's Gitlet repositories: files, history, branches, changes, reviews, checks ([The company's code](#the-companys-code)); and `ask_to_merge` and `ask_to_deploy`, which hold a merge or deploy for approval ([Delegated Decisions](delegated-decisions.md#asking-to-merge-and-to-deploy)) |
| Health | `health` | `fleet_health` and `code_status` ([The deployment's health](#the-deployments-health)) |
| Atlas | `atlas` | `atlas_search`, `atlas_get` and `atlas_trace` ([The company's atlas](#the-companys-atlas)) |
| Servers | `servers` | The company's servers over SSH: `ssh_read`, `ssh_operate` and `ask_to_operate` ([SSH](../integrations/ssh.md#the-agents-tools)) |
| Growth | `growth` | Each growth product's tools, filed from its catalog: reads, recorded changes, and spend, publishing and account changes an administrator approves first ([The sixteen rules](../concepts/identity-and-access.md#the-sixteen-rules)) |
| Colleagues | `colleagues` | Finding a colleague, asking another agent a question |
| Memory and skills | `memory` | The agent's own sessions and follow-ups, and skills |

| `gate` | Who may call it |
|---|---|
| `everybody` | Any agent: `ask_to_merge` and `ask_to_deploy` among them, each call waiting for the company's delegate or a person who may approve it |
| `self` | The calling agent, about its own sessions, follow-ups, email and skills only |
| `worklet` | An agent that uses Worklet. `my_work` is here too: it reads the caller's own day only |
| `worklet_asked` | An agent that uses Worklet, or one an open ask on the item names |
| `project_lead` | The lead of the project the work item or file is in |
| `doclet` | An agent that uses Doclet |
| `chatlet` | An agent that uses Chatlet |
| `artifacts` | An agent that authors artifacts |
| `gitlet` | An agent that uses Gitlet: every Code tool. What it may do to a repository is its grant there |
| `atlas` | An agent that uses the atlas: every Atlas tool. It reads a private address only within its own reach |
| `artifact_viewer` | Anybody the artifact is shared with, as a viewer or more |
| `artifact_editor` | The artifact's editors who also author artifacts |
| `artifact_owner` | The artifact's owner |
| `health_tools` | An agent whose role carries the `health_tools` grant, since health is an administrator's read |
| `ssh_read` | An agent whose SSH access is on with a server |
| `ssh_operate` | An agent whose SSH access is at `operate`: `ssh_operate`, each call also waiting for the company's delegate, an administrator or a named approver, and `ask_to_operate` |
| `delegated_decisions` | An agent a rule of [delegated decisions](delegated-decisions.md) names a delegate: `review_delegated`, filed under Work items |
| `growth_read` | An agent on the tool's growth product at `read` or above: its reads |
| `growth_operate` | An agent on the product at `operate` or above: reversible changes, recorded, and spend or publishing, each call waiting for an administrator |
| `growth_administer` | An agent on the product at `administer`: account, access and irreversible changes, each call waiting for an administrator |

An administrator passes every app gate. A group whose surface the company does
not run is not there: a company on Jira holds no Worklet tool, one on Slack no
Chatlet tool, one that hosts no code no Code tool. Every Code tool's gate is
`gitlet`, which every agent seat holds as it holds every app
([ADR-0110](../../adr/0110-reaching-a-repository-takes-the-gitlet-permission.md)).
Which repository a call may read or change is decided per repository by Gitlet
itself, from the seat's `role.code.access` and its relation to the repository
([Who may read and push](../concepts/gitlet.md#who-may-read-and-push)), never
by the gate.

**And for whoever woke the turn.** Every app gate admits an agent in a turn of
its own. Inside a turn somebody woke, a call whose gate names an app (`worklet`,
`worklet_asked`, `doclet`, `chatlet`, `artifacts`, `gitlet`, `artifact_editor`)
is also decided for the app of whoever woke it. A person who does not use the
app, a person who may not act now and somebody the company does not know are
refused, and the agent is told which app the person lacks ([An agent uses only
the apps of the person it works
for](../concepts/identity-and-access.md#an-agent-uses-only-the-apps-of-the-person-it-works-for)).
The `worklet_asked` gate admits the person the ask names, app or not.

`GET /tools` and the `tools` push carry `group` and `gate` on every row (both
empty on an MCP server's tool, whose calls no authority row decides), and
`GET /mcp-servers` lists the built-ins group by group (see the
[API reference](../reference/api-endpoints.md#get-mcp-servers)).

### Per-Role MCP Servers (GitHub)

Agent seats on at the GitHub integration get a per-role instance of the [remote GitHub MCP server](https://github.com/github/github-mcp-server) (declared as a `shared: false` `http` entry in `mcp_servers`), giving them the full GitHub toolset for reading/reviewing/tracking code (issues, PRs, repos, code search, actions); code authoring is the seat's executor run's, with its own shell and git in its [box](../concepts/code-sandbox.md). See [GitHub Integration](../integrations/github.md).

### Where a tool comes from

Every registered tool records **who registered it**, because a tool an MCP
server serves has the same name, schema and call signature as one the engine
ships, and without the record a tool missing because its server failed to start
reads as a missing builtin.

`GET /tools` reports it as each tool's `source`, and the dashboard's **Settings › MCP & tools** page
reads it: a built-in is on its **Built-in tools** tab, and a server's tool on that
server's own page:

| `source` | Where the tool came from |
|---|---|
| `builtin` | Shipped by the engine, the [meet](../concepts/meets.md) tools too |
| `mcp:<server>` | Discovered on an MCP server. `<server>` is the **bare** template name, never the per-role instance: two seats' children of one template are the same integration. A [connected module's](#a-connected-modules-tools) tools are filed the same way, under the connection's name |

Those two are the whole grammar. A server that fails to start shows as a server
with no tools, and as a row of its own: every node re-publishes its MCP servers
on its [status record](../concepts/coordination.md#its-status-record) within a
renew period of a change (per server, instances counted), so the **Servers** tab
shows each as *Running*, *Partial*, *Failed*, *Waiting*, *Not started*,
*Not reported* or *Disabled* (turned off, [below](#turning-a-server-off)), with
what last went wrong in its [class's](#why-a-server-failed) few words
(`GET /mcp-servers`, everybody's, though only an administrator reads each
server's launch and the sentences: see [Who sees what](#who-sees-what); the
record carries each reason bounded, and the whole text is the node's
`mcp_server_failed` log line, or `server_exited` for one that
[went down after starting](#a-server-that-dies-or-will-not-start)). Clicking a
server opens its own page: see [The MCP & tools page](#the-mcp--tools-page).

### A connected module's tools

A [module](../getting-started/configuration.md#connecting-an-installed-module) can bring tools of its own, written down in its `module.yaml`. No server runs for them: each call is one request, which the engine fills in, signs and sends itself, or a question to the [program](../getting-started/configuration.md#a-modules-program) the module brings, which has the engine send as many as it takes. It can also name [MCP servers the app's vendor runs](#an-apps-own-mcp-servers).

- **Its name is `<connection>_<tool>`**: `find` of the connection `stripe` is `stripe_find`, and a second connection to the same app has `stripe_eu_find`. A connection whose name leaves a tool no room, or gives it the name another connection's tool has, is refused as it is made. A tool that would take a built-in's name is left out, and the connection's row in **Settings → Integrations** names it.
- **An agent has them where it is turned on** at the connection, but for those the module gives only from a [level](../getting-started/configuration.md#connecting-an-installed-module) on. [`mcp_limits`](#setting-each-tools-level) takes the connection's name as it takes a server's, and the module's own name for a tool.
- **Some ask an administrator before each call**: one that spends money, that customers read, or that manages the account ([ADR-0171](../../adr/0171-spend-public-and-admin-acts-are-held-for-an-administrator-never-a-delegate.md)). The agent says why, and the run [waits](#asking-a-person-before-a-tool-runs). The administrator reads every request as it would go out, without what signs it, and, where the module's program planned the call, what it changes: each value before and after, and any text whole. They answer **Allow once** or **Deny** within a day, after signing in again. What they allowed is sent once. If a setting, the module, the agent's level or anything the program says of the call but its notes and its amounts is different by then, nothing is, and the agent has to ask again. No limit takes the question away, and no [delegate](delegated-decisions.md) answers it. The connection's **Settings** tab lists what was asked and what came of it, to an administrator.
- **One that spends money stays within your caps**, which the connection's **Settings** tab sets for each ad account: the most one change may add to what the account can spend in a day, and the most it may spend in a day at all. The module's program says, in the account's own currency, what a call adds and what the account can spend already. A call past a cap, or for an account without both caps, is refused before anybody is asked, and the agent told why, with the figures. The administrator reads them beside the caps. Once they allowed it the engine holds it to the caps as they are by then, and it may add less than what they allowed, never more.
- **A tool can send files**: an app icon, the screenshots of a store listing. The agent names each as `artifact:<artifact id>/<path in it>`, for an asset of an [artifact](../concepts/artifacts.md) or a file of its live version. The agent has to be able to open the artifact, and so does [whoever it works for](../concepts/identity-and-access.md#an-agent-uses-only-the-apps-of-the-person-it-works-for). An administrator who is asked about such a call reads each file's name, size and type beside a link to it. They allow its content: once a newer version has another, nothing is sent. The module's program learns the same of a file, and never has its content. A call takes up to 20 files, and each request up to 64 MiB of them. A file goes out whole, in one request: an app that takes one in parts and asks for its MD5, as App Store Connect does for screenshots, gets none.
- **A program may ask about some calls only.** It says of each what it comes to. One that needs nobody's yes, such as pausing what it may not start, is made at once, and the connection's **Settings** tab lists it as well. One that comes to more than the module's file names for the tool is refused, and the agent told which of its tools asks for that much.
- **Each call goes out as the module's file says**: with the agent's own sign-in, or with the company's where the tool or the whole module has none for an agent.
- **What comes back is somebody else's words**, so it stands in a [fence](../concepts/agent-runtime.md). Where the file names the parts of the answer that matter, the agent reads those alone. An answer over 64 KiB is refused, and the agent is told how to ask for less.
- **A write that got no answer may have been done.** The agent is told so, and told to look before it asks again. The engine never sends one twice. A program that ends without an answer after it asked for a change is one too.
- **A missing or refused key is a person's to fix.** The agent is told which one and where it is filled in, and to pass that on.
- **A call is held to what the module says now.** An agent turned off or lowered, or a module updated, while a run is going has its next call refused and nothing sent.

#### An app's own MCP servers

Where a module names a server its vendor runs, the engine connects each agent to it over HTTP, as that agent. You add nothing under `mcp_servers`, and the engine starts no program for it.

- **Its tools stand beside the module's own**, under the connection: named `<connection>_<tool>`, had by the agents that are turned on there, and held back by the same `mcp_limits`. Whether one only reads is the server's own word, and one it says nothing about counts as a write.
- **Its writing tools run without asking anybody.** What they can do is set by the agent's own account at the app. To hold one tool back, for one agent or for a unit, set it to `approve` or `blocked` in [`mcp_limits`](#setting-each-tools-level). A tool whose definition changes waits for no review.
- **It is connected to while the agent is on and has all it signs in with**, by the node that runs the agent. A credential you replace, or an agent you turn off, ends the connection that was made with it.
- **Each request is signed as it is sent**, with that agent's credential, to the hosts the module declared and public addresses alone. An address you gave the connection yourself may be on a private network. The credential is taken out of whatever the server answers.
- **A server that is down costs those tools and nothing else.** The engine connects again on its own, and the connection's row in **Settings → Integrations** says whom it is down for and why, as of its last sync.
- **A module can have one for some connections only**, such as a server that the vendor runs for its own cloud and not for an installation of yours. An agent at any other connection is not connected to it, and its credential isn't sent there.
- **A tool can go without its name.** The module's own tool keeps a name both have, and of two servers the one the file names first. A name too long for a model to call is left out. The connection's row names each, and how short the connection's own name would have to be.
- **It is not on [the MCP & tools page](#the-mcp--tools-page)**, which holds the servers you added.

### What every server lists

A per-agent server (`shared: false`) starts one child per seat, on the node that
holds the seat, so no node runs the whole catalogue. Every node publishes what
its own instances list, per server, and keeps a watched copy of what the others
publish. That puts a per-agent server's tools in the catalogue (`GET /tools` and
the dashboard's `tools` push) on every node, and feeds one server's page
(`GET /mcp-servers/{name}`, everybody's in [two readings](#who-sees-what), see
the [API reference](../reference/api-endpoints.md#get-mcp-serversname)).

- **What a listing holds.** Per server, the union of the node's instances: each
  tool's name as offered and as the server names it, title, description, hints
  with your [overrides](#tool-annotation-overrides) applied, how many instances
  list it, and a digest of the server's own definition; beside them the
  server's identity and handshake instructions. Input and output schemas are
  stored once under the digest. A tool the server's entry
  [blocks](#setting-each-tools-level) is listed, marked blocked, so its page
  shows it, but it stays out of the catalogue: no agent is offered it.
- **The digest is the server's definition**: the name the server uses, title,
  description, both schemas and the hints the server declared, nothing of yours.
  Changing a `tool_prefix` or an override never reads as the server changing a
  tool.
- **Risk.** The page shows each tool's risk from its hints: `read_only` for a
  tool that says it changes nothing, `additive` for one that writes and says it
  is not destructive, `destructive` for everything else, a tool declaring no
  hints included. A tool reaches past the company unless it says it does not.
- **Written when it changes.** A node reads its listing at every heartbeat and
  writes it only when it moved.
- **Live nodes only.** A listing counts while its node holds its presence at the
  epoch it was written under: a draining node stops counting when it gives up
  its presence and removes its listings at shutdown, one that dies when its
  presence lapses, and the
  [maintenance sweep](../concepts/coordination.md#what-the-fleet-shares) removes
  what it left behind, with any schema no listing has named for two sweeps.
- **Every tool, bounded by bytes.** A listing names every tool its instances
  list: one left out could never be reviewed
  ([When a server changes a tool](#when-a-server-changes-a-tool)), so a call to
  it would ask a person for ever. A listing is remote input, so it is bounded by
  the bytes it is stored as, 896 KiB (under the 1 MiB a NATS server carries by
  default). A description is cut to 1,024 bytes and a title to 256; where
  hundreds of tools would still pass 896 KiB, every description and then every
  title is cut shorter, marked, until it fits. Instructions are cut to 4,096
  bytes. A definition whose schemas or words pass 64 KiB as stored is listed
  without being stored; a listing stores at most 1 MiB of definitions, a change
  waiting for a review first, then in tool-name order while they fit; a tool
  past that is listed without its arguments. Every bound counts bytes as
  stored, where `<`, `>` or `&` takes six.
- **At most 1,024 tools a server.** A server that lists more is refused, never
  cut: its instance does not start, and its failure says how many it lists and
  to narrow it with its own options (a toolset, a product or a read-only
  switch) or split it into several entries. The largest servers in use list a
  few hundred and an agent is offered at most 100 tools, so such a server is
  used through [a team's limits](#narrowing-a-server-for-a-team). A test of a
  server shows every tool it lists, its words cut shorter where hundreds would
  not fit one answer.

In the catalogue, a listed tool is added under a name nothing on the node
already holds: one tool per name, so a name a built-in or another server's tool
wins shows that tool. A server's page lists every tool its server lists.

### Who sees what

Over the API, what each MCP server is doing and which tools it serves is
everybody's. `GET /mcp-servers`, a server's `GET /mcp-servers/{name}` and the
catalogue, `GET /mcp-catalogue`, answer a member in a reading of their own
(`reading: "member"`): each server's name, title, purpose and whether it is on,
its state and counts on each node, why an instance failed in
[a class](#why-a-server-failed) and since when, each instance's seat and state,
every tool it lists with hints, risk and arguments, the tools not offered under
their names, how it signs in (`none`, `headers` or `integration`) and the
integration it reads, each tool's calls over the last week and how they ended,
and the curated catalogue.

A member's reading names no launch line, header, variable, account or call:
no command, arguments or address; no failure's or wait's sentence (it can quote
a server or name variables an instance waits for); not the headers or variables
a seat's credential goes in, nor the seats whose boxes are given the server; not
the server's instructions or what removing it would take with it; not who called
a tool (each tool's `seats`) nor any one call (`calls`, which names a seat, a
turn and an outcome); not which servers each agent holds or how many tools they
hand it (`agents`, read off the grants); and no community registry or search. An
administrator, whoever `config.read` admits, reads all of it
(`reading: "admin"`), and every change is theirs. A member's answer is built
from types of its own, copied field by field, so a field added to the
administrator's answer reaches no member until it is added to theirs; the
[API reference](../reference/api-endpoints.md#a-members-reading-of-mcp--tools)
lists every field each reading carries.

### How a server is used

A server's page answers how its tools were used over the last seven company
days, today included (`usage` and `calls` on `GET /mcp-servers/{name}`, see the
[API reference](../reference/api-endpoints.md#get-mcp-serversname)).

- **Every call is filed under the server whose tool it named.** A call the
  engine refused before any tool ran (the tool was not offered where it was
  called, or a [required skill](../concepts/tool-skills.md#required-skills--load-before-use-enforcement)
  was not loaded yet) is still that server's. A call to a name nothing
  registered is no server's.
- **Four outcomes, each call in exactly one.** `answered`; `failed`, the server
  answered with a failure of its own; `unavailable`, the server never saw the
  call because it was not running or its session ended under it; `refused`, the
  engine refused it before it ran.
- **Counts per tool, fleet-wide, for 181 days.** Each turn counts its own calls
  (every phase's and its executor run's, as the bridge recorded them) and states them on the record that ends it. Each data node sums
  its turns' counts into the seat's day in the replicated
  [`usage` domain](replication.md#the-compacted-domain-each-data-nodes-day),
  so the counts survive the node that made the calls. A call counts on the day
  its turn ended; a running or parked turn has counted nothing yet. Each tool's
  row carries the calls, the four outcomes, the time the calls that ran took
  between them (a mean is that over the calls less the refused ones), the newest
  call that ran, and the seats that made them.
- **Recent calls are the turns' own detail.** The newest 50 calls in the same
  days are read out of the phase records on every data node at query time, with
  which nodes answered. Each names the seat, turn, tool, instant, outcome, the
  class of a refusal and its duration. **Never its arguments or its result:**
  they are a model's and a server's words and can hold a credential or a
  customer's data, and they stay on the turn for whoever may read that seat's
  trail.
- **The turns that called a tool** are `GET /turns?server=<name>&tool=<tool>`
  (or `server=` alone for every tool of the server), read off the same counts
  each turn's ending states.
- **No argument is ever counted.** The counts are numbers per tool.

### The MCP & tools page

**Settings › MCP & tools** (`#/settings/mcp-tools`) is where an operator runs
the company's MCP servers and reads the engine's own tools. A member reads each
server's condition, its tools with their levels and call counts; an
administrator also reads each launch line, the alarms, the recent calls, who
each server reaches and each agent's tools, answers the calls held for
approval, and makes every change. The page draws what the engine answers
(`GET /mcp-servers` and a server's `GET /mcp-servers/{name}`) and decides
nothing itself: a server's state, a tool's risk, a failure's class and an
alarm's fix, who a server reaches, a tool's level and an agent's tool count are
the engine's.

- **Servers.** For an administrator, **Needs attention** lists each server an
  [alarm](#a-servers-alarms) stands on, with the one fix the engine names:
  **Try again** (now, whatever of it is down), **See its sign-in** (the
  server's Connection tab, which links its integration's Agents tab),
  **Change its prefix** (the tool prefix, in the edit wizard, for names no agent
  is offered) or **Answer it** (the calls the server's tools hold for
  approval). A server that stays down also links [the Advisor's finding of
  it](advisor.md#what-it-lists), with the cause once its model has looked, and
  the model may [test it or try it again](advisor.md#what-it-does-by-itself) by
  itself. Four
  figures follow (servers, running, MCP tools, and for an administrator the
  calls and changed tools waiting on them), then a row per server: how it
  connects, its state, tool count, the agents the engine grants it, and what
  last went wrong.
- **Agent access**, an administrator's: every agent by every server, with the
  tools it may call on each, its total, and the agents over the tool budget
  ([Each agent's tools, and the budget](#each-agents-tools-and-the-budget)).
- **A server's page** (`#/settings/mcp-tools/servers/{name}`):
  - **Overview**: each instance and its condition, when the server last
    answered, its latest [test](#testing-a-server) with **Test now**, what it
    reported itself as, and for an administrator the handshake instructions
    (shown to read, not handed to agents: a seat's harness reads the entry's
    [description](#saying-what-a-server-is-for)) and each call its tools hold
    for approval, answerable in place
    ([Asking a person before a tool runs](#asking-a-person-before-a-tool-runs)).
  - **Connection**: the address (any credential withheld) or the command,
    timeouts, tool prefix, how the engine signs in, and every header or variable
    by name with the `${VAR}` it reads and whether it is stored, never a value,
    each with **Replace**
    ([Storing a header or variable](#storing-a-header-or-variable)).
  - **Tools**: every tool the fleet lists with the engine's
    [risk](#what-a-tool-can-do), calls this week and
    [level](#setting-each-tools-level), the server's default, and the names not
    offered with the engine's reason.
  - **Access**, an administrator's: who gets the server and why each agent
    reaches it
    ([Choosing which agents get a server](#choosing-which-agents-get-a-server)).
  - **Activity**: the week's calls per tool, and for an administrator the
    newest calls and the calls held for approval.
- **Changes.** A server's menu offers [**Test**](#testing-a-server), **Edit**,
  [**Restart**](#restarting-a-server-now), **Disable** or **Enable**
  ([Turning a server off](#turning-a-server-off)) and **Remove**
  ([Removing a server](#removing-a-server)), which first shows what a dry run
  says names the server and the stored values only it reads, and holds the
  removal until you clear those in the same change. **Add server** and **Edit**
  open the wizard below.
- **Built-in tools.** The engine's own tools by
  [group](#groups-and-who-may-call-each-one), each with what it can do and who
  may call it; a tool opens in the drawer with its arguments. A tool's own
  address (`#/settings/mcp-tools/{tool}`) opens a built-in there and a
  server's tool on its server's Tools tab.

### Adding a server from the dashboard

**Add server** on Settings › MCP & tools (`admin`) is a wizard that writes the
same `mcp_servers` entry you would write in YAML, and stores the values it is
sent write-only. Its steps:

1. **Source.** A server from the [curated catalogue](#the-curated-catalogue-and-a-community-registry)
   (what the company already runs is listed apart as added); an **address**,
   which the engine checks before anything is added
   ([`POST /mcp-probe`](../reference/api-endpoints.md#post-mcp-probe)), saying
   what answers there, the sign-in it asks for and how many tools it lists, to
   nobody; a **pasted** `mcpServers` block (Claude, Cursor), VS Code `servers`
   block or registry `server.json`, read for its servers and their header or
   variable names and never run, its values left out for you to type where they
   are stored; or a **community** listing from the registry the company names,
   marked *Not reviewed*.
2. **Name**, and what the server is for.
3. **Connection.** The address, or the command, its arguments and variables, the
   tool prefix, and the start and call timeouts in seconds
   (`startup_timeout_seconds`, `request_timeout_seconds`), each left empty for
   the engine's default of 120 and 300.
4. **Sign-in.** The vendor's integration where the catalogue names one (each
   agent gets its own instance, signed in as itself, and which agents get it is
   set on that integration's Agents tab); [OAuth](#signing-in-with-oauth), with
   how the engine registers (Crewlet's published identity, registering
   automatically, or your own client with its id and secret), the scopes and the
   callback address to allowlist; a header;
   [client credentials](#signing-in-as-a-service-identity), a service identity's
   client id and secret; or none. What the address check or catalogue found is
   chosen already, and a registration the vendor's metadata rules out is not
   offered.
5. **Who gets it.** One connection for the company or one per agent, and every
   agent or the teams and agents you choose
   ([Choosing which agents get a server](#choosing-which-agents-get-a-server)).
   An integration's server takes its agents from the integration instead.
6. **Tool approvals.** The server's default level and each tool's level, over
   the tools a test of the draft lists, each starting at the engine's level
   ([Setting each tool's level](#setting-each-tools-level)).
7. **Test.** The entry as it would be written, with the values you typed,
   tested before anything is stored ([Before you save](#testing-a-server)). A
   per-agent server is tested as the agent you choose. The draft's levels are
   not sent: they decide how a call runs, never what the server lists. A service
   identity is tested by signing in with the secret you typed; a person's OAuth
   sign-in is not, since a draft is never sent the company's grant, so its test
   stops where the server asks for one.
8. **Review.** The engine's dry run: a problem is placed on the field it names,
   the step that holds it marked, and nothing is saved. A destructive tool left
   at Always allow is pointed out.

Saving writes the entry (`PUT /config/mcp-servers/{name}` with
`If-None-Match: *` for a new name, see
[configure via the API](configure-via-api.md)), then stores each value you
typed through [the values route](#storing-a-header-or-variable): tested, sealed
write-only, and the key pointed at the variable the engine chooses. No value is
ever written into the entry, and a value the server refuses stores nothing: the
entry stays saved and the wizard open on what is left, and saving again sends
only that. A per-agent server's own value is stored untested, since the engine
tests it as each agent, and so is the secret of your own client for a person's
OAuth sign-in, first sent when the grant renews. A service identity's entry
reads the variable its secret is stored under. A new server a person signs in
to with OAuth opens its **Sign in** next. The entry carries `access` only where
you chose teams or agents, and `tools` only where you set a level.

**Edit** opens the same wizard on a saved server, at the step its action is
about. The name stays, a stored value shows as stored and is replaced only if
you type a new one, and every field the wizard does not draw (timeouts,
annotations, `optional_keys`, `enabled`) is written back as it was. A
configuration another system manages refuses both. A name the configuration
already carries is refused on add; a name only a node still runs, from a
revision it has not applied past yet, is free. The name, prefix, keys and
address are held to [the naming rules](#naming-a-server-and-its-tools).
Editing a server that signs in with OAuth draws its sign-in as its `oauth`
block says it; a stored client secret stays unless you type a new one.

### Choosing which agents get a server

A server reaches an agent through one grant, `access` on its `mcp_servers`
entry, and through nothing else:

```yaml
mcp_servers:
  - name: search                 # no access: every agent seat
    command: search-mcp
  - name: linear
    transport: http
    url: https://mcp.linear.app/mcp
    headers: {Authorization: "Bearer ${LINEAR_KEY}"}
    access:
      units: [eng]               # every agent seat in eng and in every unit beneath it
      seats: [pm]                # and this agent seat by name
      except: [eng-intern]       # but not this one, though eng holds it
```

- **Absent, every agent seat** gets the server, including one added later.
  `access: {}` names nobody, which the configuration answers with an advisory
  (turn the server off with `enabled: false` if nothing should run it).
- **Written, exactly the seats it names.** A unit is named by its key (its
  `id`) and stands for every agent seat in it and in every unit beneath it, so
  an agent that joins the team gets what the team has. A seat is named by its
  handle. `except` leaves out seats a named unit holds. Names match exactly, as
  `lead:` and `manages:` do.
- **One grant for both kinds of server.** A shared server's one instance offers
  its tools to the seats it is granted to and no other: the tools are cut from
  every other seat's surface, its `tool_sources` and its prompt. A per-agent
  server (`shared: false`) starts a child for each seat it is granted to, and
  for nobody else.
- **A server reading each agent's own vendor credential is granted by the
  integration instead**: the agents on at its lane
  (`roles[].integrations.<lane>.enabled`, the integration's Agents tab) get it,
  because that lane is where the engine provisions, seals and binds each
  agent's credential. Such a server takes no `access`, and one written is
  refused. These are the servers that declare `seat_credentials` and the ones
  the engine recognises (see [Seat credentials the engine binds](#seat-credentials-the-engine-binds)).
- **A seat's `mcp_env` block holds values and grants nothing.** It is what the
  seat's child of a server it already gets is started with. These are refused,
  so a change to a grant fails the write instead of leaving a block that looks
  like one: a block for a server that does not reach the seat (naming the
  block), a unit's block for a server that reaches none of the unit's own
  agents, and an executor box's `sandbox.mcp.servers` entry for a server the
  seat is not granted. A server turned off is held to the same rule, since it
  keeps its grant for when it is turned back on. The blocks the engine reads by
  their own name (`github`, `atlassian`, `jira`,
  `confluence`) are the engine's as well as a server's, and are not held to it.
- **A grant names only what the company holds**: a unit key that is no unit's,
  a handle that is no seat's or is a person's (a person runs no tools), a name
  listed twice, or a seat both named and left out, is refused at its entry.
  Removing a seat or unit a grant still names is refused the same way, so a
  later seat or unit taking the same handle or key is never granted by a grant
  written for another: change the server's `access` first.

These are admission rules: a stored revision that breaks one still runs, by the
grant as written, and every node reports a warning on each apply. A server's
page answers who it reaches and why on its detail
([`GET /mcp-servers/{name}`](../reference/api-endpoints.md#get-mcp-serversname),
`reaches`, for an administrator).

#### Granting a server from the dashboard

An administrator chooses who gets a server on its **Access** tab, and on the
**Who gets it** step of the add and edit wizard. **Every agent** leaves
`access` out; **Chosen teams and agents** opens the company's teams, each
listing every agent beneath it at any depth: ticking a team writes its key to
`units`, ticking an agent outside a chosen team writes it to `seats`, and
unticking an agent a chosen team reaches writes it to `except`. Save writes the
entry through the configuration's own pipeline, and a name the engine refuses
is said on the form in the engine's words. The tab's table lists every agent
with the server's `reaches`: why the grant reaches it (every agent, through
which team, granted to it, or on at its integration) or that it does not, and
how many of the server's tools it may call. A server an integration signs in
for shows no picker: its agents are the ones turned on on that integration's
Agents tab, which the tab links to. The Access tab is the administrator's,
since `reaches` is.
### Setting each tool's level

Each tool a server lists runs at a level, set by `tools` on its `mcp_servers`
entry: `allow` runs it, `approve` asks a person before each call, `blocked`
never offers it.

```yaml
mcp_servers:
  - name: tracker
    transport: http
    url: https://mcp.example.com/mcp
    headers: {Authorization: "Bearer ${TRACKER_MCP_TOKEN}"}
    tool_prefix: tr_
    tools:
      levels:
        delete_project: blocked      # the server's own name, before tool_prefix
        merge_projects: approve
        list_projects: allow
  - name: billing
    command: billing-mcp
    tools:
      default: blocked               # every tool levels does not name
      levels:
        list_invoices: allow
        refund: approve
```

- **A tool nothing sets starts at the level its hints give it.** With no
  level of its own and no `default`, a tool its server marks read-only
  (`readOnlyHint: true`) runs at `allow`; every other tool, one with no hints
  included, starts at `approve` (declaring nothing reads as destructive). The
  hints read are those your `tool_annotations` leave, so an override marking a
  tool read-only lets it run. The server's detail shows each tool's level and
  `risk`, and the test of a draft answers each tool's `starting_level`, so
  levels can be decided before a server is added.
- **`allow` offers the tool and runs it.**
- **`approve` offers the tool and holds each call for a person**: see
  [Asking a person before a tool runs](#asking-a-person-before-a-tool-runs).
- **`blocked` never offers the tool.** It is never filed, so it is in no seat's
  surface: no agent is offered, lists or can call it, from a phase on the
  engine host (through `crewlet mcp-relay` and the tool loop) or an executor's
  box (through the bridge), on a shared server and on every seat's child of a
  per-agent one.
- **`levels` names a tool by the server's own name for it**, before
  `tool_prefix`: `delete_project`, not `tr_delete_project`. A name the server
  does not list sets nothing; the server's detail names each such level
  (`unlisted_levels`), as does the answer to a write of the levels
  (`unlisted`).
- **`default` is the level of every tool `levels` does not name**, including
  tools added later. Unset, each starts at its hints' level; `default: allow`
  runs every tool `levels` does not hold back.
- **An administrator still sees every tool.** The server's detail
  ([`GET /mcp-servers/{name}`](../reference/api-endpoints.md#get-mcp-serversname))
  lists each tool with its `level` and whether `tools.levels` names it
  (`custom`); `baseline` is the default (null where unset), so a blocked tool
  can be let through again from the page. The `tools` push
  every reader shares lists only tools an agent can be offered.
- **An executor box reaches a server whole.** A server a role's
  `sandbox.mcp.servers` lists is dialled by the harness inside the box, past
  the engine, so a level could not hold there. A box listing is therefore
  refused for any server not certain to run every tool at `allow`: only an
  entry saying `default: allow` and holding no tool back passes (one with no
  `tools` does not, since non-read-only tools start at `approve`). A level
  written on a server a box lists is refused at that box's entry. The seat
  still reaches the tools over the bridge, each at its level. A stored revision
  breaking the rule runs, its boxes given no such server, and warns.
- **A command an agent runs in its box is no server's tool**, so it has no level
  here. To have a person allow one first, name it in the settings Claude Code
  reads there
  ([What the harness itself asks](../concepts/code-sandbox.md#what-the-harness-itself-asks)).
- **A change of level restarts nothing**, nor does a change to `tool_prefix` or
  `tool_annotations`: the engine files the tools again from the listing it last
  answered, and instances run on. A call Always allow answers is made on the
  process it was held for.

The server's Tools tab writes the levels with
[`PUT /mcp-servers/{name}/tools`](../reference/api-endpoints.md#put-mcp-serversnametools),
a change of the named tools only, at an administrator's recent step-up, as one
revision of the company document.

#### Setting levels from the dashboard

A server's **Tools** tab shows each tool's level beside its risk, fifty at a
time with **Load more**. An administrator changes one tool's level with its
select, sends a tool with its own level (marked **Custom**) back to the
server's default, sets every tool the search and filter match at once (**Set N
tools**, loaded or not), and sets the server's default in the **Default for
this server** card, where **By each tool's hints** leaves `default` unset. Each
change is one `PUT /mcp-servers/{name}/tools` write, by the server's own name
for each tool, at a recent step-up the dashboard asks for first. A member reads
levels in words. The wizard's **Tool approvals** step sets the levels of a
server being added: it lists the tools the draft's test found, each at the
`starting_level` the engine answered, and writes only the levels changed.

### Asking a person before a tool runs

A call to a tool at `approve` is never made until a person answers it
([ADR-0077](../../adr/0077-a-tool-call-that-needs-approval-parks-its-run-in-the-shape-a-runs-ask-does.md)).

- **From an executor's run, the call parks the run.** The bridge records the
  call on the run's record as the question it waits on, shaped like a run's own
  question ([Mid-run clarification](../concepts/code-sandbox.md#mid-run-clarification-ask_and_wait)):
  who called which tool on which server, the three answers, and the work item.
  The harness is told the call was not made and to commit, push and end its
  turn; the run parks, its seat free. The question goes to the seat's lead and
  shows in their Inbox.
- **From any other phase, the call is refused.** The reviewer and the side passes run in one turn on the
  engine host with no run to park, so the call is refused as `forbidden` and
  the model is told the seat's own run, its executor, may ask.
- **In a turn that an email started, or that works for an outsider who wrote one, the
  call is refused**, from any phase and at once: [nobody is asked
  there](../concepts/agent-runtime.md#a-turn-that-asks-nobody).
  A tool the company set to `allow` runs as ever.
- **What the call would send stays sealed.** The arguments ride the run's
  record encrypted under the fleet keyring, never in the question, call log or
  ledger, and are shown only to an administrator (the MCP answer's
  `approvals`) and the seat's lead (the run on the executors board): as the
  call would send them to a person who may answer it while it waits, and with
  any credential in them replaced by a marker in every other view, a call
  already answered included.
- **An administrator or the seat's lead answers it**, with
  [`POST /mcp-approvals/{id}`](../reference/api-endpoints.md#post-mcp-approvalsid),
  a person and never Ask Crewlet:
  - **Allow once** makes the call; the run carries on with its result.
  - **Always allow** also sets the tool to `allow` on the server's entry, by
    the server's own name, as a configuration write at a recent step-up,
    before the call is made. A team's limit holding the tool at `approve`
    still holds for that team ([Narrowing a server for a
    team](#narrowing-a-server-for-a-team)).
  - **Deny** makes no call; the run is told it was refused.

  A chat reply in the conversation the run was started from never answers a
  held call, and `answer_executor` refuses one.
- **The call is made at most once.** The node holding the seat records the
  first answer, refuses a second (`409 stale_version` at the route), marks the
  call on the run's record before making it, and records what it returned. A
  later attempt at the same answer (after a node restart, or a relaunch refused
  after the call was made, by the seat's budget say) hands the run that result,
  or says the call may or may not have taken effect; it never calls again.
  Before an attempt, a tool blocked or changed since the call was held is not
  called and the run is told why; so is one a required tool skill covers that
  the carrying session has not loaded, which leaves the answer unused: the run
  can load the skill and call again, which asks afresh. Once the result is
  recorded, the call is added once to the run's calls (the bridged tool log
  beside its record) as the tool answered it, without arguments or result. The
  two are separate writes, so the record keeps the call's entry with the
  result: if the log write never lands, a stopped or lost turn's account and a
  later attempt read the call off the record, and the relaunch adds it to the
  log, at most once. A reply the approved call made counts as the turn's reply
  wherever the engine checks whether the turn replied, its delivery check and a
  stopped or lost turn's account included.
- **The run carries on where it stopped**, in its own session, told the
  answer and the call's result (its first 16 KiB): continued from the session
  the turn kept, in its own box or a new one (told what a new box changes), or,
  where nothing was kept, as the box it left holds it while that box is kept.
  Only where neither can be continued does a fresh run start, told the call,
  answer and result ([A relaunch continues the turn's
  session](../concepts/code-sandbox.md#a-relaunch-continues-the-turns-session)).
- **A call that waits raises an alarm.** After ten minutes (a third of the
  default pause TTL a parked run's box is kept for) it raises
  `mcp_approval_waiting` on its server ([A server's alarms](#a-servers-alarms)),
  and every answer is audited as an `mcp_server_acted` with the tool and the
  answer, never the arguments.

#### Answering a held call from the dashboard

A held call shows as a row naming the agent, the tool on its server, the work
item and (for whoever may approve) what the call would send, in the Inbox and
Home (as the run's decision), the live run's banner, the agent's page and its
server's Overview tab. **Allow once**, **Always allow** and **Deny** answer it
through `POST /mcp-approvals/{id}`; Always allow asks for a step-up first when
the session's proof is not recent. The row then says what the answer did and
stays until the list is read again. A call waiting past the grace raises the
server's alarm, whose fix opens the waiting calls on the server's page; the
server's **Activity** tab lists calls held for approval, with how each was
answered, while its run still holds it. The **Servers** tab's **Waiting on
you** figure counts calls waiting and servers whose changed tools wait for a
review.

### Narrowing a server for a team

An administrator grants a server and sets its tools' levels on its entry. A
team's lead narrows that for their own teams with `mcp_limits`, on a unit or a
seat, keyed by the server's name:

```yaml
units:
  - name: Platform
    id: platform
    lead: platform-lead
    mcp_limits:
      search: {enabled: false}         # not started for, or offered to, anybody beneath Platform
      tracker:
        tools:
          close_items: approve         # the server's own name, before tool_prefix
          delete_project: blocked
    roles:
      - name: SRE
        handle: sre
        mcp_limits:
          tracker: {tools: {merge_projects: blocked}}
```

- **`enabled: false` turns the server off** for the seat, or every agent seat
  beneath the unit at any depth: nothing of it starts and none of its tools is
  offered. The grant stands, so the seat's `mcp_env` values and box listing are
  kept for when the limit is lifted, as for a server turned off on its entry.
  `enabled: true` is refused: only the server's entry turns it on.
- **`tools` holds a tool at `approve` or `blocked`**, by the server's own name.
  `allow` is refused: only the server's entry lets a tool run.
- **The strictest wins.** A seat is held to its own block, that of every unit
  above it, and the server's entry: a server any turns off is off, and a tool
  runs at the strictest level any sets. A limit cannot bring back a tool the
  entry blocks or let an `approve` tool run unasked, and a lead cannot loosen
  what a lead above set.
- **A lead may only narrow.** A unit's lead writes the limits of the seats and
  units they lead as any other field of their team
  ([A lead edits their own team](../concepts/identity-and-access.md#a-lead-edits-their-own-team)).
  A write that lifts or loosens a limit any agent seat is held to is an
  administrator's, however done: removing an `enabled: false`, moving a tool
  from `blocked` to `approve`, removing a tool's limit, moving a seat out from
  under a unit's limits, or removing the unit. The refusal is `403
  unauthorized`, naming each seat it would widen (`why: widens`) and the limit
  as the seat is held to it (`mcp_limits.<server>.enabled`,
  `mcp_limits.<server>.tools.<tool>`). Lifting a limit the entry already holds
  as far, or one from a server the seat is not granted, widens nothing.
- **A limit names a server the company declares.** A block for no server is
  refused, and removing a server clears every limit naming it
  ([Removing a server](#removing-a-server)). A limit on a server not yet
  granted to the team is kept and holds from the day the grant does. A block
  holding nothing back (`{}`) is refused, as is a limit on a person's seat,
  which runs no tools.
- **An executor box reaches a server whole**, so a box listing is refused for a
  server a seat's limits hold a tool of back: take it out of the box, and the
  seat reaches its tools over the bridge, each at its level. A server a limit
  turns off is kept in the box listing and not given to the box.
- **Each seat's limits are on the server's detail.** `reaches` on
  [`GET /mcp-servers/{name}`](../reference/api-endpoints.md#get-mcp-serversname)
  carries `limited` for every seat a limit holds: whether it is off for the
  seat and every tool held back, each naming the unit whose limit holds it
  (null for the seat's own).

These are admission rules: a stored revision that breaks one runs, its limits
holding as written (a level this build cannot read blocks the tool), and warns.

#### Seeing a team's limits on the dashboard

An administrator sees the limits on the server's page as resolved per agent:
the **Access** tab says under an agent's reason that the server is off for it,
or how many tools are held back, and by whose lead (a team's, or the agent's
own); the **Tools** tab marks a tool *Held back*, naming on hover each team or
agent and the level. A lead writes limits through the entity routes
(`PUT /config/units/{id}`, `PUT /config/roles/{handle}`); the page gives a lead
no control, since a non-administrator lead reads no server's reach.

### When a server changes a tool

A tool's level is decided on the tool as its server defined it then, and holds
for that definition alone
([ADR-0078](../../adr/0078-a-tools-level-holds-only-for-the-definition-it-was-decided-on.md)).
A server may change a definition at any moment, so a tool it changes or adds
asks a person before each call until somebody looks at the change.

- **A server's first listing is accepted as it is.** You chose the server with
  it in front of you (the add flow tests it and shows each tool's starting
  level), so the node that lists it first records every tool's definition as
  accepted.
- **A changed or added tool asks first.** A tool listed under another
  definition (title, description, schema or annotations changed), or added
  after the first listing, is held at Needs approval while its level would let
  it run unasked: an executor's call parks its run and every other phase is
  refused it, as for `approve` ([Asking a person before a tool
  runs](#asking-a-person-before-a-tool-runs)). A tool that asks anyway, or is
  blocked, is not held further; its change only waits for review. An executor's
  box is given no server a tool of which waits; the seat reaches its tools over
  the bridge, where each call is decided.
- **A tool the server stops listing keeps its row**, marked removed, until
  somebody accepts that it went. One listed again after that is one the server
  added.
- **A change that claims less risk is flagged as loosened**: a destructive tool
  that now says it is not, a tool now saying it is read-only, or one that no
  longer says it reaches past the company. Read off the hints the server
  declared, never your overrides: the question is what the server now claims.
- **The server's page lists every change**: `changes` on
  [`GET /mcp-servers/{name}`](../reference/api-endpoints.md#get-mcp-serversname)
  names each tool with what moved (`added`, `removed`, or the parts: `title`,
  `description`, `schema`, `annotations`), the accepted definition beside the
  one listed now, whether it is loosened, whether it holds the tool, and when
  the fleet first saw it. A held tool's row answers its level as `approve` with
  `held: true`.
- **A change is shown whole.** A listing keeps the first KiB of each
  description, but the definition's digest covers every byte, so a server may
  change a sentence past that cut. Each definition is therefore also kept
  whole, once under its digest: its title, the title its hints carry, its
  description (up to 64 KiB) and its schemas (up to 64 KiB). A definition
  waiting for review is kept before any other within the 1 MiB a listing keeps
  of its definitions; the accepted one is kept as long as its acceptance
  stands. A part the engine still cannot show (past those bounds or that
  budget) is named in the change's `unshown`, and the review says it changed
  and is not shown, never that nothing changed.
- **Accept it or keep it blocked** with
  [`POST /mcp-servers/{name}/changes`](../reference/api-endpoints.md#post-mcp-serversnamechanges),
  naming each change by the digest of the definition you reviewed, at a recent
  step-up. A definition swapped in since your review is refused and nothing is
  decided, so a server cannot have a change accepted that nobody read. Keeping
  a tool blocked sets its level to `blocked` and records the definition you
  decided on. Decisions are written one by one; where the store fails one the
  route answers `503` naming the tools decided (`accepted`, `blocked`), those
  somebody decided first (`moved`) and those not decided (`undecided`); read
  the changes again and decide those.
- **Always allow on a held call accepts the definition the call was made
  under**, by the held call's digest, where a live listing names the tool under
  it, so the tool runs unasked from then on, across a server or engine restart.
  Where it accepts nothing the node logs why: the definition is accepted
  already, or the server's first listing is not yet (`mcp_held_definition_left`,
  `INFO`), or no live listing names the tool under that definition, because the
  server lists another since (awaiting review) or no node lists it now
  (`mcp_held_definition_not_accepted`, `WARN`, naming the definitions listed).
- **The engine lists a running server again** when the `ttlMs` its listing
  states runs out, held between one minute (a server cannot make the engine
  list it constantly) and fifteen minutes (nor opt out of being watched),
  fifteen when it states none, and, when it says its tool list changed, no
  sooner than a minute after its last listing.
- **A change that holds a tool raises `mcp_tools_changed`** on its server at
  once ([A server's alarms](#a-servers-alarms)), naming the tool and whether it
  now claims less risk. A removal, or a change to a tool that asks anyway,
  raises nothing. Every review is audited as an `mcp_server_acted`, action
  `review_changes`, naming the tools accepted and kept blocked. Accepting every
  change at once is one review naming each change by its digest, written and
  audited exactly as accepting each alone would be.

#### Accepting a server's changes automatically

A server you trust to change its tools without review (your own, or one whose
vendor you follow closely) can have each change accepted as it is listed, with
`tools.auto_accept_changes` on its entry:

```yaml
mcp_servers:
  - name: tickets
    transport: http
    url: https://mcp.example.com/mcp
    tools:
      default: allow
      auto_accept_changes: true    # off unless set; this entry only
```

- **Its tools can change what they do without review.** A changed, added or
  removed tool is accepted by the node that lists it, at the next beat of its
  listings (fifteen seconds), including a change that claims less risk: a tool
  left to its hints that now says it is read-only then runs at `allow`. Turn it
  on only for a server whose changes you would accept unread.
- **Each acceptance is audited** as an `mcp_server_acted` of the node itself
  (actor kind `system`), action `auto_accept_changes`, naming each tool and,
  in `changes`, what moved: its kind, the parts, whether it claims less risk,
  and the definition before and after (digest, title, description as a listing
  keeps it, and the declared hints). The accepted record says it was accepted
  automatically (`auto_accepted` on the detail's `before`).
- **It raises no `mcp_tools_changed`**: a change it will accept is not counted,
  so no Needs attention item is raised for it, and the server's page notes that
  its changes are accepted automatically.
- **It accepts definitions, nothing else.** Levels still decide every call: a
  tool at `approve` still asks, a `blocked` one stays blocked, and a call
  already waiting for a person's answer still waits for it. Turning it on
  accepts the changes waiting at that moment as well, at the next beat.
- **It is set per server.** No company-wide default exists, and a server added
  later, or added again under the same name, reviews its changes until its own
  entry sets it.
- **A tool listed under two definitions at once** (two nodes mid-upgrade, one
  of them still on the accepted definition) is left for a person, since
  accepting each in turn would flip the record at every beat; it raises
  `mcp_tools_changed` as ever. So is a removal while the server lists no tool
  at all, and a change no listing newer than the accepted record shows.

#### Reviewing a changed tool from the dashboard

A server's **Tools** tab marks a changed tool *Changed*, an added one *New* and
one no longer listed *Removed*, counts the changes with **Review**, and filters
them with **Changed**; the tab itself is marked while any wait. The alarm's fix
opens the same review. **Review** shows each change, one claiming less risk
first and flagged: a description or title as a text diff, the schemas whole
(with the arguments a line each above them where one was added, removed or
retyped), and each moved hint with its old word and new. A part the engine
cannot show is said to have changed and not to be shown. **Accept change** (for
a new tool, **Accept the new tool**) and **Keep blocked** decide it by the
digest of the definition shown, and a removal is accepted with **Accept that it
went**. A definition swapped since it was shown is refused and read again. The
**Servers** tab's **Waiting on you** counts servers with changes to review
beside calls waiting.

**Accept all N changes** accepts every change of the server in one decision,
from the review beside **Accept change**, or from the **Needs attention** row on
the server's page (and on the Tools tab) beside **Review**. It first lists each
change it accepts, a change that claims less risk flagged, under a title naming
the server and the count, and decides nothing until you press **Accept N
changes**. The list is fixed when it opens, and the press sends the digest of
each listed definition, so a definition swapped since is refused by name and
nothing is decided. Each change is recorded and audited exactly as accepting it
alone would be. A tool the fleet lists under two definitions at once is left
out, said under the list, and decided on its own.

**Accept tool changes automatically**, under **Default for this server** on the
Tools tab and on the add and edit flow's approvals step, sets
`tools.auto_accept_changes` ([above](#accepting-a-servers-changes-automatically)).
Turning it on asks first, saying that the server's tools can then change what
they do without review and how many changes waiting now it accepts. While it is
on, the server's Overview says so, the Tools tab raises only the changes it
leaves for a person, and an edit that moves the server's address warns on its
review step that the new address inherits the setting.

When two or more changes only reword a read-only tool, **Accept N wording
changes** accepts them together. A change qualifies when only its title or
description moved, every part it moved is shown, it claims no less risk, and
the tool is read-only both as the server declares it and as it runs here, your
overrides applied. The action first lists each tool with the words it changed,
one line each (hover a cut line for the whole), and nothing is decided until
you press **Accept N changes** there; **Cancel** returns to the review. The
list is fixed when it opens: a reading that brings another definition meanwhile
changes neither what is listed nor what is sent. The press sends the digest of
every listed definition in one decision, so a definition swapped since is
refused by name and nothing is decided. Where the engine decides some and could
not write the rest, the review says which, and reads the changes again. Any
other change (new or changed arguments, changed hints, a claim of less risk, a
tool that writes, a tool added or removed) is decided one by one, or with
**Accept all N changes**.

### Each agent's tools, and the budget

A model chooses less reliably from a long tool list. For an administrator,
[`GET /mcp-servers`](../reference/api-endpoints.md#get-mcp-servers) counts each
agent's MCP tools (`agents`) and flags every agent holding more than
`tool_budget`, 100:

- **One row per agent seat**, in the chart's order, with its unit and every
  server whose grant reaches it, on or off, each with why
  ([Choosing which agents get a server](#choosing-which-agents-get-a-server)),
  how many tools it offers the agent and the server's state.
- **A tool counts where an agent can be offered it.** Every tool listed at a
  level other than `blocked` counts, `approve` included. A blocked tool, a tool
  refused its name ([A tool's name](#a-tools-name)) and any tool of a server
  turned off do not. The agent's own limits apply
  ([Narrowing a server for a team](#narrowing-a-server-for-a-team)): a tool a
  limit blocks for it, or any tool of a server a limit turns off for it, does
  not count. The engine's own tools are not counted: `builtin_tools` says how
  many the agent is offered, every one but those the engine leaves off its
  surfaces, such as the health tools for an agent whose role carries no
  `health_tools` and, below `full_access`, the code writes
  ([Groups, and who may call each one](#groups-and-who-may-call-each-one),
  [The company's code](#the-companys-code)).
- **Each name counts once.** Two of an agent's servers listing a tool under the
  same name hand it one tool, so its total (`mcp_tools`) can be less than its
  servers' counts added up.
- **The count is what the grant hands the agent, whatever its servers are doing
  now.** A server that is down still counts the tools it listed, so an outage
  moves no agent across the budget. A per-agent server's children each list
  what their own agent's credential reaches, and each agent it reaches is
  counted the server's whole listing, the most any is offered, so the count errs
  toward flagging.
- **Past the budget is a warning, never a refusal.** A seat's harness keeps an
  MCP server's tools out of requests that do not need them, so nothing breaks;
  the model's choice suffers. To get back under it,
  [block](#setting-each-tools-level) tools it does not need, narrow who the
  busiest servers reach, or have its team's lead
  [limit](#narrowing-a-server-for-a-team) them.

The budget is 100: Windsurf loads at most 100 tools across all of a person's
MCP servers, under the 128 VS Code is widely reported to stop at. It is the
engine's, carried on the answer, and no setting moves it.

#### Each agent's tools on the dashboard

The page's **Agent access** tab draws `agents`: a row per agent, a column per
server with the tools it offers the agent (or the server's state, where not
running), the agent's total, and **Over 100** beside a flagged agent. A callout
names every agent over the budget. Choosing an agent shows its total against
the budget, each server it reaches with why and how many of its tools sit at
each level, and how many built-in tools it is offered. The tab is the
administrator's, since `agents` is.

### Turning a server off

`enabled: false` on an `mcp_servers` entry turns the server off and keeps
everything else. Nothing runs it:

- the shared instance, or every seat's instance, is stopped on the apply that
  turns it off;
- no seat is granted it, so its tools leave every seat's surface and its
  `mcp:<server>` leaves every seat's `tool_sources`;
- no executor box is given it, even where a seat's `sandbox.mcp.servers` lists
  it.

Everything that names it stays and is checked as before: the entry, every
seat's and unit's `mcp_env` block for it, and every box listing. A `${VAR}` it
would need is nobody's concern while it is off, so one resolving to nothing is
not reported. Its row on Settings › MCP & tools reads *Disabled*
(`state: disabled` on [`GET /mcp-servers`](../reference/api-endpoints.md#get-mcp-servers)),
and an integration's Agents tab says the agent's tool is not running where
every server that reads the integration's credential is off.

Set it back to `true`, or remove the key (on is the default), and the next apply
starts it with the credentials its seats kept. Removing a server instead takes
every block that names it: see [Removing a server](#removing-a-server).

### A browser on the engine host

A stdio server that launches Playwright MCP (the `@playwright/mcp` package, its
`playwright-mcp` command or its `mcr.microsoft.com/playwright/mcp` image) runs a
web browser on the engine host, outside every box, for every seat and phase
that reaches it: a page's words reach a model holding the seat's tools, beside
the engine's own keys. `crewlet validate` and a `/config` write advise each
such enabled server, at the command or argument that names Playwright MCP, as
*A browser on the engine host*, and every node logs it as a
[`config_advisory`](../concepts/configuration.md#what-an-applied-company-is-worth-knowing).
A seat that needs a browser gets one in its own container or kubernetes box
with `role.sandbox.browser: true` instead
([A seat's browser](../concepts/code-sandbox.md#a-seats-browser)): keep such a
server only where a browser on the engine host is what you mean.

### Removing a server

Beyond its own entry, a server is named from three places: every seat's and
unit's `mcp_env` block keyed on it, every seat's and unit's `mcp_limits` block
keyed on it, and every seat's `sandbox.mcp.servers` entry listing it. A field
naming a server the company does not declare is refused (an `mcp_env` block for
no server is read by nothing, a limit on no server would hold back whichever
server later takes the name, a box entry for no server gives the executor
nothing), so a server leaves the document with everything that names it, in one
revision.

`DELETE /config/mcp-servers/{name}` is that write. Sent with no body (or as a
`?dry_run=true` check) it is refused with the list of every field that names
the server, each located where it is written; sent with `"clear": true` it
removes the server and clears all of them. An `mcp_env` block the engine reads
for an integration under the same name (`github`, `atlassian`, `jira`, `confluence`) stays, since the integration still reads it.

The values a server and its blocks read are `${VAR}` references into the
credential store. Once it is gone some are read by nothing, and the dry run
lists those the store holds under `dependants.secrets`; name any in
`"delete_secrets"` and they are deleted once the removal is written. A value
another server, a seat's integration or a model still reads is listed under
`dependants.kept_secrets` with where it is read, and stays even when named,
since deleting it would sign that reader out. Deleting a value also takes
`secrets.write`, so Ask Crewlet can remove a server and leaves its values to
you. Removing a model works the same way. The whole request and its answers are in
[the API reference](../reference/api-endpoints.md#delete-configmcp-serversid-remove-an-mcp-server-and-clear-what-names-it).

A server the company is [signed in to with OAuth](#signing-in-with-oauth) gives
its sign-in up with it: once the removal is written, the grant is revoked at
the vendor where it offers that, and forgotten, as a sign-out does; the dry run
says so (`dependants.oauth`).

### Saying what a server is for

`description` is one line, at most 200 characters with no line breaks or tabs,
saying what the server is for. A seat's executor is handed it as the server's
own MCP instructions, which its harness puts before its model beside the
server's tools.

A server the executor's box runs itself
([`role.sandbox.mcp.servers`](../concepts/code-sandbox.md#mcp-inside-the-sandbox))
is reached past the bridge, so the run's
[standing instructions](../concepts/code-sandbox.md#what-a-harness-is-told)
give its description beside its name, under `## Your environment`.

A name like `internal` says nothing about what is behind it; the description
tells an agent which server to look in before it spends a call listing one.
Editing it reaches the next turn and restarts nothing. It is also on the
server's row of `GET /mcp-servers`.

### Naming a server and its tools

An entry's name, its `tool_prefix`, the keys of the values it is started with
and its address are each held to what every client that reads them can use. A
write that breaks one is refused at the field, saying what to write instead:

| Field | Rule | Why |
|---|---|---|
| `name` | Lowercase letters, digits and hyphens, starting and ending with a letter or a digit, at most 32 characters; not `crewlet`, `container` or `browser` | It is the origin of every tool the server serves (`mcp:<name>`), the key seats declare its credentials under, a route segment, and, for a server an executor's box runs, the middle of every tool name the harness hands its model (`mcp__<name>__<tool>`). `crewlet` is the seat's own tools' name; `container` is Claude Code's for its own container's tools, whose results it clears from a long session; `browser` is a browser seat's [own browser](../concepts/code-sandbox.md#a-seats-browser) in its box, which takes the place of a server of that name there |
| `tool_prefix` | Letters, digits, `_` and `-`, at most 49 characters | Put before every tool the server serves; a tool's whole name is at most 50 characters ([below](#a-tools-name)) |
| A key of an http server's `headers`, of a seat's or a unit's `mcp_env` block for it, or of its `seat_credentials` | An HTTP header name (RFC 9110's token): letters, digits and `-`, no space, colon or quote | The value is sent as a request header |
| A key of a stdio server's `env`, of a block for it, or of its `seat_credentials` | An environment variable name: letters, digits and `_`, not starting with a digit | The value is an environment variable of the server's process |
| `url` | `https`, or plain `http` only to this host or a private network, with no user name or password in it | Every request carries the server's credentials, which plain http to a public host hands to every network on the way, and an address is shown wherever the server is: a credential goes in a header |

Plain http is accepted for an address the public internet does not route
(loopback, private, link-local, shared or otherwise reserved, judged by the
rule every outbound dial uses), a one-label name (a container's or pod's
service name), `localhost`, and names under `.localhost`, `.local` (Kubernetes
`svc.cluster.local` included), `.home.arpa` and `.internal`: by what the
address says, never what it resolves to. An address with a `${VAR}` in it is
judged once that resolves, by the same rule: a server whose resolved address
breaks it is not started, fails on its row with the reason (the address is
never quoted, since a resolved one can carry a secret), and no executor's box
is given it.

A name's characters and length, the prefix, the keys, the address and the name
`browser` are admission rules: a revision stored before them still applies, and
`crewlet validate` and the warnings on a config read name each one, at the path
a write keeping it is refused at. The names `crewlet` and `container` are
refused at apply too, like every
[runnable rule](../concepts/configuration.md#what-a-stored-revision-is-held-to):
nothing applies a revision with a server under either.

#### A tool's name

Every tool is filed under the server's `tool_prefix` and its own name, run
together, in one namespace with the built-ins and every other server's tools.
Each harness then puts its own prefix in front (Claude Code's `mcp__crewlet__`),
and a model takes a tool name of at most 64 characters, of letters, digits, `_`
and `-` alone. A tool is therefore not offered, and never shortened to fit (a
shortened name is a new name two tools can share), when:

| `reason` | The tool |
|---|---|
| `characters` | holds any other character in its name |
| `too_long` | is longer than 50 characters with the prefix: what the longest prefix a built-in harness profile puts before the engine's tools leaves of 64. A profile with a longer prefix lowers it, for every company |
| `builtin` | has a built-in tool's name; built-ins are filed first |

A tool is **shadowed** where another server's tool of the same name is offered
in its place: among one node's servers the first by name keeps it, and in a
seat's surface a shared server's tool keeps it against the seat's own server's.
A `tool_prefix` on either server offers both.

Each node reports these per server on its status record, at most 8 of each with
the total, and
[`GET /mcp-servers`](../reference/api-endpoints.md#get-mcp-servers) gives each
server's `refused_tools` and `shadowed_tools` across the fleet, each with a
sentence saying what would offer it, beside `refused_count` and
`shadowed_count`. The node's log names each too (`mcp_tool_refused`,
`tool_name_collision`).
### The curated catalogue, and a community registry

Adding a server starts from the **curated catalogue**: the MCP servers this build knows, each with its address or launch line, the headers or variables it reads, how a static credential's value is spelled, the sign-ins its vendor offers, what an admin must do at the vendor first, and the day its facts were last read from the vendor (`read_at`). It is a table compiled into the engine and reviewed in pull requests, so every node answers it the same, with or without egress. `GET /mcp-catalogue` serves it (see the [API reference](../reference/api-endpoints.md#get-mcp-catalogue)).

| Entry | Server | Sign-in |
|---|---|---|
| `github` | GitHub's remote server | the GitHub integration (each agent's own app token), or a token header |
| `datadog` | Datadog's remote server, at your site's address | OAuth, or the `DD_API_KEY` and `DD_APPLICATION_KEY` headers. With the [Datadog module](https://github.com/crewlet/integrations/tree/main/modules/datadog) connected, each agent reads it as its own service account |
| `rovo` | Atlassian's Rovo remote server | OAuth, or an API token an organization admin has allowed |
| `linear` | Linear's remote server | OAuth, or an API key header |
| `notion` | Notion's remote server | OAuth |
| `sentry` | Sentry's remote server | OAuth |
| `stripe` | Stripe's remote server | OAuth, or an agent API key header |
| `cloudflare` | The Cloudflare API server | OAuth, or an API token header |
| `digitalocean` | DigitalOcean's MCP router | OAuth, or a token header |
| `google-cloud-monitoring` | Google's Cloud Monitoring server | Google Cloud integration (own hour-long token per agent), or bearer header |
| `google-cloud-logging` | Google's Cloud Logging server | Google Cloud integration (own hour-long token per agent), or bearer header |
| `google-cloud-compute` | Google's Compute Engine server | Google Cloud integration (own hour-long token per agent), or bearer header |
| `google-cloud-gke` | Google's Google Kubernetes Engine server | Google Cloud integration (own hour-long token per agent), or bearer header |
| `google-cloud-run` | Google's Cloud Run server | Google Cloud integration (own hour-long token per agent), or bearer header |
| `google-cloud-sql` | Google's Cloud SQL server | Google Cloud integration (own hour-long token per agent), or bearer header |
| `google-cloud-storage` | Google's Cloud Storage server | Google Cloud integration (own hour-long token per agent), or bearer header |
| `google-cloud-resource-manager` | Google's Resource Manager server | Google Cloud integration (own hour-long token per agent), or bearer header |
| `expo` | Expo's hosted server | OAuth, as the person who signs it in. With the [Expo module](https://github.com/crewlet/integrations/tree/main/modules/expo) connected, the EAS CLI in an agent's box signs in as the agent itself |
| `scaleway` | `scw mcp server serve`, one per agent | an API key's access key and secret, each agent's own in its `mcp_env`. scw 2.65.2 must be installed on every engine host that runs agent seats |
| `slack` | `slack-mcp-server` 1.3.0, one per agent | the Slack integration |
| `atlassian` | `mcp-atlassian` 0.23.1 for Jira and Confluence, one per agent | the Atlassian integration |
| `tavily` | `tavily-mcp` 0.2.22 | its API key variable |
| `postgres` | Postgres MCP Pro (`postgres-mcp` 0.3.0), restricted to reads | its connection string variable |

A local entry launched through a package runner names the exact release its facts were read against, and every page that launches the same package names the same release (one test holds them together).

**The same table recognises a configured server.** A server whose address or command matches an entry is drawn on Settings › MCP & tools with that entry's title and vendor mark, and `GET /mcp-servers` names it (`title`, `catalogue`, `vendor`). For the entries an integration serves, that recognition also binds each agent's own credential to a per-agent server (see [Seat credentials the engine binds](#seat-credentials-the-engine-binds)). An address is matched by whole host labels, never a substring.

**A community registry is off until the company names one.** Set `mcp_registry.url` to the https address of a registry that speaks the [MCP Registry](https://registry.modelcontextprotocol.io) v0.1 API. This is usually a mirror the company curates: the official registry is a preview, and its own guidance is that a host reads a subregistry of it.

```yaml
mcp_registry:
  url: https://registry.modelcontextprotocol.io
```

The add flow then offers a search of it beside the catalogue. A registry lists somebody else's description of somebody else's server, so:

- every result is marked **not reviewed**, and carries no read date, no integration and no fixed value; it gets a vendor's mark only when its address is that vendor's own host;
- it is a draft for the same add flow, test and save as a hand-typed address; nothing it says starts a process or skips a step;
- a result is offered only with a Streamable HTTP address that is https and fixed, or a package from the public npm or PyPI registry at an exact release, launched as `npx -y <package>@<release>` or `uvx <package>==<release>`. A listing that needs a runner argument, a package from another registry, a templated address, a field past its bound or text with a direction override is left out, and the answer counts it;
- a search reads at most a mebibyte and 20 results and gives up after 10 seconds. The engine dials the registry alone: never an icon, a repository or an address a listing names, and no redirect (a registry that moved is reported with where it points, for you to write);
- the registry address must be https, a private one included, because the launch lines a registry answers are only as trustworthy as the connection they came over.

### What a tool can do

Beside the origin, every catalogue row carries the **behavioural hints** the tool was registered with (what an MCP server advertised, plus whatever an operator overrode), where calling it lands, and, for a built-in, its group and who may call it:

| Field | What it says |
|---|---|
| `annotations.read_only` | The tool modifies no state |
| `annotations.destructive` | The tool may perform irreversible updates |
| `annotations.idempotent` | Repeat calls have no additional effect |
| `annotations.open_world` | The tool reaches entities outside the local system |
| `delivers` | **Where** a call puts something in front of somebody outside the turn; empty for a tool that reaches nobody |
| `group` | The built-in's [group](#groups-and-who-may-call-each-one), empty on an MCP server's tool |
| `gate` | Who may [call the built-in](#groups-and-who-may-call-each-one), empty on an MCP server's tool |

**Each hint is three-valued** (`yes`, `no`, `unknown`), and `unknown` means the server did not advertise the hint, not a soft `no`. An unannotated tool is **not** a known read: treating unknown as read-only would exempt most of a fresh server from the [delivery fence](../concepts/turn-engine.md).

`delivers` is not "was this served by MCP". A proven read-only MCP tool delivers nowhere, and the engine's own work-item comment tool delivers although it is a builtin. It is a first-party declaration made at registration; for an MCP tool it is the **server**, because nothing else says where the call lands.

The **Tools** screen shows the strongest thing a tool's hints positively assert, whether it reaches outside the company, where it delivers, and how many arguments its schema declares. A tool whose server advertised nothing shows as `unknown`: check that row before granting a seat a new server.

### A call is held to the schema its tool advertises

Every call to one of the engine's own tools, or to a connected module's, is checked against the JSON schema that tool hands the model, before the tool runs, whoever makes it (a seat's executor run over the tool bridge, a phase on the engine's host, an operator's assistant over `/operator/mcp`, or the work API). Every finding is named in one pass by its path and the shape the tool reads there ([ADR-0059](../../adr/0059-a-tools-contract-is-its-validators-and-every-fault-comes-back-at-once.md)). A third-party MCP server holds its own schema and is not checked here.

- **A value the tool would misread is refused before anything runs.** That covers:
  - a string or a number where `true` or `false` belongs;
  - an object or a list where a string belongs;
  - a fraction where a whole number belongs;
  - `"5 days"` where a number belongs;
  - a number spelt outside decimal notation (`"0x10"`, `"1_000"`);
  - a word where a number belongs;
  - anything but a list or a string where a list belongs.

  Each would be read as something else (`"true"` as false, 2.5 as 2) and write wrong data. The refusal (`invalid`) lists every finding of the call, so one corrected call answers them all.
- **What the tool decides on itself runs as before**: a missing required argument, a value outside a closed set, a number past its bound, a list too long. A refusal from the tool carries every finding of the call.
- **An argument the tool does not take is refused at the top level**, with every finding. An unknown key inside an object argument is noted, not refused. If the tool answers successfully while something was not read as sent, a note names it; a model or an MCP client reads it after the answer, and an act or work API answer, which a person reads, never carries it. The call is logged as `tool_args_outside_schema` and counted in `crewlet.tools.args_outside_schema`, by tool.
- **An argument sent as `null` is one nobody sent**, to the check and the tool alike: it changes nothing, and a `null` for an argument the tool does not take is not refused. A `null` is a value only where the tool's schema declares it one, and there it clears what it names: an update's `due`, `start`, `estimate_minutes` and `points`, and a project's `target_date` and `stuck_after_hours`. Inside an object argument a `null` is the object's to read, as a custom field's value in `fields` is cleared by one.
- **The lenient readings are kept**: a number or a boolean where a string belongs, one string or a comma-separated one where a list belongs, and a numeric string where a number belongs.

### When a tool refuses

A tool that cannot do what it was asked answers with a **failed result** rather than an error: the turn is fine, this call is not, and the sentence goes back to the model so it can retry with a better argument. The sentence is for a model, not a contract anybody else can parse.

The engine's **own** tools therefore also give the *kind* of refusal, a machine-readable class beside the sentence, which is what a surface that is not a model acts on:

| Class | What it means | What a caller should do |
|---|---|---|
| `invalid` | The request is wrong: an argument outside its grammar, a value past a limit of its own, or an argument naming *another* object that cannot take part (a parent in the trash, an archived task type). The sentence names which | Send something different |
| `not_found` | The item, page, skill or colleague the call is *about* does not exist | Stop; it is gone or was never there |
| `forbidden` | This caller may not do this here: outside a turn, somebody else's inbox or priorities, a view protected for its owner, a project's policy without the lead's authority, a reserved container | Ask whoever the sentence names |
| `stale_version` | The object changed after the caller read it | Read it again and decide from what it says now |
| `conflict` | The write lost its race to other writers, or the object the call is about is in a state that refuses it until somebody changes it: a room or a project archived, an item frozen in the trash, an artifact in the trash or being purged, a restore with nothing in the trash, or its own contents at their cap (a message carrying all its emoji, a label another version holds, a project keeping all its tags). The sentence names which | Read it again; a race clears on its own, and a state is changed by whoever the sentence names, after which the same call lands |
| `exists` | What the call would create is already there | Edit the existing one |
| `already_answered` | The question this answers has an answer | Read the answer |
| `reassignment_budget` | The item has been handed on as often as it may be | Do not reassign it again |
| `inbox_full` | A person's inbox list is at its ceiling | Mark older entries read |
| `quota_exceeded` | The write would take what is kept past a limit: the company's storage (an artifact's bytes, a datastore's footprint), which the sentence names with the setting an operator raises, or a cap on what one datastore holds (a collection's rows, one participant's rows, a store's collections and documents), which the sentence names. No permission lifts it | Remove what is no longer needed, or ask whoever sets the limit to raise it |
| `notes_full` | The running turn a note is for already holds as many notes as may wait unread | Send it again once the turn has read them, at its next step |
| `notes_spent` | The running turn or the meet has taken as many such messages as one takes: people's, or in a meet its members' own | Do not send it again; put the rest on the work item |
| `not_running` | The run, turn or meet the call addresses is not running, or not waiting for this | Nothing to act on |
| `company_held` | Whatever runs the engine [holds the company](operate.md#holding-the-company), so a call that would start new work (a schedule run now) was not made; nothing was spent | Ask again once the hold is lifted; nobody in the company can lift it |
| `store_full` | The object store has no room for the content the call would store (the fleet's NATS bucket holds as many bytes as it [reserves](../concepts/object-store.md#its-byte-reservation), or an S3-compatible bucket's provider [refuses the write for room](../concepts/object-store.md#an-s3-bucket--s3)), so nothing was stored or recorded. Waiting alone does not clear it | Tell an operator, who makes the room the sentence names. On NATS: move the files to a bucket, raise the bucket's reservation on an external broker, or let the collector remove what nothing names. On S3: free space or raise the quota at the provider, or let the collector remove what nothing names. The same call is refused until then |
| `vendor_forbidden` | The vendor a built-in reaches refused the agent's own credential with a 403, and the engine's grant of the permission the tool declares it needs is not in place, as the seat access ledger last observed it at the vendor. Every built-in declares that need (`search_knowledge` on a Confluence knowledge base needs read access to the spaces it searches; every other built-in reaches no vendor). The refusal names it from the declaration, never from the vendor's words: the permission is not in the agent's Crewlet grant, the fix is in Crewlet rather than at the vendor, and an administrator adds it under Settings, Integrations, the integration's card, Agents. A refusal of the company's connection (a seat with no credential of its own searches as the company) is the company's, said as such; a 403 the grant does cover, or one whose grant cannot be read, stays a plain failure; a 401 is the credential itself, expired or revoked, never a missing permission. |
| `unavailable` | This node cannot serve the call right now, or the company does not run what it needs: the node is behind its log, the log refused the read or the append (a maintenance or sealed fleet included), the coordination store did not answer, the event broker did not answer or this node's connection to it is reconnecting, this node's store was busy with other writes, the backend is not configured. A **condition**, which waiting clears. **Never** "it does not exist" | Retry, or use the backend the company does run |
| `internal_error` | This node failed at something of its own: a read of its own store that broke. Nothing about the call was wrong, and waiting does **not** clear it; the sentence is fixed and the error itself is in the node's log, never in the answer | Tell whoever runs the node; a retry fails the same way |

An argument that merely *names* something missing (a `parent`, a `waiting_on` item, an `assignee` nobody has) is `invalid`, not `not_found`: the fix is the argument, and the call is not about that object. The same holds for a state: a `parent` in the trash is `invalid`, the argument to change, while editing the item that is in the trash is `conflict`, its state. That is the [one rule](../reference/api-endpoints.md#which-class-a-refusal-is) every domain's refusals are classed by, on every surface.

**`invalid` is claimed, never assumed.** A write Worklet refuses on what it was asked (a field value it will not round, a parent in the trash, a value past its cap) is marked as such where the refusal is written; one the item or project refuses by its state is `conflict`. Any failure not marked is read as the node's: a condition waiting clears (the log refused the append, the coordination store or event broker did not answer, this node's store was busy) is `unavailable`, and a fault of the node's own (a read of its own store that broke) is `internal_error`. So a person is never told to change an input that was never wrong, nor invited to retry against a store that will fail the same way.

**A call refused before any tool ran is classed too.** A tool name nothing registered is `not_found`; a real tool this phase was not offered, or one a skill guard holds back until its skill is loaded, is `forbidden`.

**An MCP server's failure carries no class.** Its prose is the server's, and the engine will not guess a class from text it did not write; a reader that needs one treats an unclassified failure as the server's own. A person's surface answers one, and a first-party tool that failed without a class, as `internal_error`. What the engine refuses **about** a server is classed: a call to one that is not running (down and being restarted, or stopped), or whose session ended with the call in flight, is `unavailable`, in the engine's own words; one made while the server was replaced by a process that lists the tool otherwise is `stale_version`. See [A server that dies, or will not start](#a-server-that-dies-or-will-not-start).

---

## Extending the engine

Crewlet ships as one binary, and nothing under `internal/` is importable from outside its Go module, so an extension is never a library the engine loads. There are two other ways in, and neither changes the engine:

- **A tool server** brings tools, over MCP. It is a separate process (or a remote URL), carries its own credentials, can be written in any language, and a server that crashes takes down a tool group rather than the engine. Everything above about `mcp_servers` is that surface.
- **[A module](../getting-started/configuration.md#modules)** brings an integration: its settings, each agent's access, the webhook it receives and whom an event wakes, its tools, its checks and what the atlas reads. It is a file, with a WebAssembly program for what a file can't say, and an administrator installs it. Crewlet's own are in [crewlet/integrations](https://github.com/crewlet/integrations).

Two things they do not cover, and what to do instead:

- **A new tracker or knowledge backend.** What a company keeps its work and pages in is an in-tree Go interface, so another one is a pull request, not a config entry. (A chat can come [from a module](../getting-started/configuration.md#a-chat-from-a-module).) The integrations below are the engine's own, in its code. Those whose events it routes are [Slack](../integrations/slack.md), [Jira](../integrations/jira.md), [Confluence](../integrations/confluence.md) and [GitHub](../integrations/github.md), plus Atlassian's own Forge relay, and every one routes end to end. [Google Cloud](../integrations/google-cloud.md) and [SSH](../integrations/ssh.md) receive nothing yet: they provision each agent's credential and its tool only. A config block the engine cannot honour is refused rather than ignored, because a silently dropped integration block looks like a working one until somebody notices the messages never arrived.
- **Company-wide periodic work.** An MCP server is called by an agent; it gets no tick of its own. Schedule it as [cron work](../concepts/scheduling.md) against a seat, which gives it an agent, a turn, and the engine's at-most-once delivery across a fleet, rather than a loop that would run once per node.

---

## MCP Integration

Instead of hardcoded API wrappers for external tools (Jira, Slack, Confluence, GitHub, etc.), Crewlet uses the **Model Context Protocol (MCP)** for dynamic tool discovery, giving agents the full capabilities of external tools, not a curated subset.

### Architecture

```mermaid
flowchart TD
    subgraph ENGINE["Crewlet engine"]
        BRIDGE["<b>Bridge</b><br/>owns every MCP server:<br/>start, stop, restart on apply<br/>or when one dies"]
        STDIO["<b>stdio child</b><br/>the engine spawns the server<br/>and speaks JSON-RPC 2.0 over<br/>stdin/stdout"]
        HTTP["<b>HTTP / SSE client</b><br/>connects to an already-running<br/>server by URL"]
        REG[("<b>tool registry</b><br/>each discovered tool registered<br/>as <code>mcp:&lt;server&gt;</code>, globally<br/>or in a per-role map")]
        BRIDGE --> STDIO
        BRIDGE --> HTTP
        STDIO --> REG
        HTTP --> REG
    end
    SERVER[["the MCP server's own API<br/>(a tracker, a code host, a wiki)"]]
    STDIO -.-> SERVER
    HTTP -.-> SERVER
```

A stdio server is a process **tree** (`npx` execs a launcher that execs the real server), so the engine puts each child in its own process group and signals the group. Killing only the spawned pid leaves the grandchild holding the credentials and the port.

### Two Transport Modes

1. **Stdio (Crewlet launches the server)**: the engine spawns MCP servers as child processes (e.g., `uvx mcp-atlassian==0.23.1`), each in the directory the engine was started in, so a tool that takes a relative path, or confines paths to its working directory, reads from there. Crewlet manages the lifecycle: a shared server is started by the apply that declares it and a per-role one when its seat is claimed; each is restarted when its resolved spec moves or when it dies (see [A server that dies, or will not start](#a-server-that-dies-or-will-not-start)), and stopped when no longer declared, when its seat is released, or at shutdown (see [Shared vs per-role servers](#shared-vs-per-role-servers)). Communication is JSON-RPC 2.0 over stdin/stdout.

2. **HTTP/SSE (externally provided)**: the engine connects to an already-running MCP server via URL. Supports JSON and SSE response modes with automatic session management and reconnection.

### Handshake and server diagnostics

On connect the engine (identifying itself as `crewlet`) negotiates the newest protocol the server speaks: it probes `server/discover` first and falls back to the legacy `initialize` handshake. Servers on older MCP SDKs may log a one-time "unknown method" warning for the probe; it is harmless and stays out of your console (see below).

A stdio server's **stderr is never passed through raw**. Every line the child writes (banners, tracebacks, that probe warning) becomes a structured `server_stderr` DEBUG event attributed to the server, each `env` value of eight bytes or more that it repeats replaced by `[withheld]`. When a server fails to start, the last lines it wrote are surfaced with the failure as one `server_stderr_tail` ERROR event; that tail usually names the real cause (bad token, missing binary, import error). Run with `-debug` to watch a server's full stderr live.

### A server that dies, or will not start

Every server the engine runs is watched from start until stop. For a stdio server the engine waits on the process it launched, so a child that exits (a crash, an out-of-memory kill, a package runner that quit while its real server held the pipes) is noticed when it happens, not when the next call fails. For either transport, a session the connection reports ended counts too: the server closed its output while its process ran on, or a remote server forgot the session.

**Its tools stay listed, and refuse.** A call to one gets a failed result in the engine's own words, classed `unavailable` (see [When a tool refuses](#when-a-tool-refuses)). It names the server, what took it down (for a stdio child, its exit status) and when the next restart is, and never reports a broken pipe. A call in flight when the server went down, or when the engine stopped it (a revision removed or replaced it, or its seat was let go), is refused the same way. Unless the tool is annotated read-only, that result is also marked as possibly having taken effect (the call was sent and no answer came back), so the agent checks before repeating a write. The tools stay in the catalogue so the prompt does not change on every crash.

**The engine restarts it on its own**, once it has reaped whatever the old process left behind. This is also the schedule a failed start is retried on:

- A server's first death is restarted at once, whether it came up on its first start or on a retry of a failed start, and so is any death after its child had been up for **five minutes or more**: it was healthy, and a turn that needs it is being refused.
- Every other attempt waits **15 seconds** after a failed attempt, or after a restarted child that died again within five minutes, then **twice as long** after each attempt that does not bring it back, up to **5 minutes**. Each wait is spread by up to a fifth either way so a fleet does not retry one vendor in lockstep, which makes the longest six minutes. 15 seconds is one seat heartbeat and 5 minutes the interval a seat's persistent failure is repeated at, so a server that never comes back logs its failure about that often.

A restart that lists the same tools changes nothing anywhere. A restart that lists **different** tools (a newer package version fetched on relaunch, a vendor-dependent tool list) refiles the catalogue it belongs to: a shared server's into the company's catalogue and every held seat's surface, a per-role child's into its seat's. The next turn sees what the server serves now, and a shared server's new catalogue is pushed to every open dashboard.

**A shared server whose start failed is retried on the same schedule**, 15 seconds after the failed start and doubling from there. A vendor down at boot, or a DNS blip, costs that server's tools until it answers, not until the next apply; when it comes up, its tools reach every seat without one. A per-role child whose start failed is retried on the same schedule by its seat (see [Shared vs per-role servers](#shared-vs-per-role-servers)). A spec that can never launch (no command, no URL) is not retried, since nothing changes until a revision does.

**An apply asks every server it finds down to try again at once**, shared or a held seat's own, and starts its schedule again. It does not wait for the attempt, and does not restart a server whose spec has not moved. Re-activating the revision is therefore one gesture for a vendor you know is back; [restarting the server](#restarting-a-server-now) is the direct one, and it restarts a serving server too. The down server's tools stay where the apply files them, in the same order as when it is up, refusing until it is back.

**A per-role child is restarted only by the node that holds its seat.** The child is the seat's identity at the vendor, so before every restart it makes on its own the engine checks that this node can still prove it holds the seat's lease, the same check the seat's reconcile makes before starting a child. When it cannot, the restart is held back and asked again one heartbeat later, until the node proves the lease or lets the seat go; letting the seat go stops the child and every restart it had due. The seat's reconcile leaves a child that died to this watch rather than starting a second copy beside it, unless the child's resolved spec has moved (a revision edited it, or a credential it resolves was sealed or rotated); then it restarts the child into the new spec, as it does a running child whose spec moved. A child whose start failed is the reconcile's to retry.

**A restart into a new spec drops no call.** Only what the process runs from moves a spec: its command, arguments, environment, URL, headers, timeouts and the credentials they resolve, an issued one renewed included. The old process is stopped before the new one starts, so a seat's child never runs twice, but the calls in flight answer first: the restart waits for them, up to the server's request timeout (`server_replacement_waiting`). A call made while the server is replaced waits and is made on the new process, where it lists the tool unchanged at a level that asks no less; otherwise it is refused unsent, as `stale_version` where the tool changed and `unavailable` where the new process did not come up. A box's harness is told to wait that long for a call ([How long a box waits](../concepts/code-sandbox.md#the-tool-bridge--a-seats-own-tools-from-inside-a-box)).

On the node's [status record](../concepts/coordination.md#its-status-record), and so on the **Servers** tab of Settings › MCP & tools (`GET /mcp-servers`), a server that is down counts as failed, with what took it down, until it is back.

| Log event | Level | What it means |
|---|---|---|
| `server_exited` | error | A server's session ended under the engine: `cause` (for a stdio child, its exit status), `up_seconds`, and the child's last stderr lines in `stderr_tail` |
| `server_restart_failed` | error | An attempt the engine made on its own failed: `attempt`, `error`, and `retry_in_seconds` until the next |
| `server_restart_held_back` | warn | A per-role child's restart is waiting for its node to prove it holds the seat |
| `server_start_retry_scheduled` | info | A shared server's start failed and will be retried |
| `server_restarted` | info | The server is back: `attempt`, `down_seconds`, and what took it down in `was` |
| `server_catalogue_changed` | info | It came back with different tools: `added`, `removed` |
| `server_restart_requested` | info | A person's [restart](#restarting-a-server-now) ended its session, and a fresh one is starting at once |
| `server_replacement_waiting` | info | A restart into a new spec is waiting for `calls_in_flight` to answer before it stops the old process |
| `server_refiled` | info | A revision moved the server's tool levels, `tool_prefix` or `tool_annotations`: its tools were filed again and its process runs on |
| `mcp_restart_applied` | info | A node did what a [restart or a retry](#restarting-a-server-now) asked of it: its `mode` (`all`, or `down` for a retry), the `restarted` and `retried` instances, `by`, and `asked`, the request dated on this node's clock by its `age` in the coordination store |
| `mcp_restart_age_unread` | warn | The coordination store's clock could not be read as a restart or a retry was heard, so this node acted on what began before it heard the request (`age_unread`), what began since the request included |

A server that keeps logging `server_exited` soon after each `server_restarted` is crashing on something it is asked to do or on its own environment; its `stderr_tail` usually says which. A run of `server_restart_failed` is a server that cannot start at all, the same diagnosis as a failed first start (`server_stderr_tail` above).

### A server's health

Every node keeps each instance it runs in its own memory (a shared server's one child, and each held seat's own), and a server's page asks the nodes holding its instances when you open it. So [`GET /mcp-servers/{name}`](../reference/api-endpoints.md#get-mcp-serversname) lists each **instance**: the seat it runs for, the node running it, whether it is running, failed or waiting, since when, how many times it was restarted, the tools it serves, why it failed if it did, its last failure even once it is back, and when it last answered (a start that listed its tools, or a tool call that came back). Each node asked is named with whether it answered within two seconds; a node that did not is never read as one holding nothing, and a node on a different build, older or newer, is named as not answered for that reason. Every time on the page is on the clock of the node you asked: each node answers how long ago each thing happened, by its own clock, and the node you asked counts that back from when it heard the answer. So a node whose clock is off never makes its older failure the server's latest, and a time reads at most the answer's travel (within the two seconds) later than it was, never earlier.

The status record still carries, bounded, per node and server: since when its longest-failed instance has been down (the same instant across every retry of one outage), the class of the failure it names, and how many times its instances came back. A count that climbs while the server stays up is a server that flaps.

The page also carries what the engine decides from the configuration: how the engine signs in to the server (an integration's per-agent credential, values the configuration sets, or nothing), that a local server runs on the engine host, the startup and per-call timeouts in force (120 and 300 seconds where none is set), the integration a per-agent server reads and the keys it is started with, the seats whose box is given the server and the cell each box runs in, and one placement expected to fail: a local server given to a `container` box, whose image or setup steps must provide the command. A server's address is shown with any credential in it withheld: in its query, a path segment, its fragment or a user name.

### Why a server failed

A failure the engine records about a server carries a **class** beside its sentence, decided where the facts are: the HTTP status a remote server answered, what became of a local server's process, the dial. The sentence is the engine's, with what the server or its process said (redacted, and cut to 512 bytes).

| Class | What happened |
|---|---|
| `blocked_address` | An address a remote party named is one the engine does not dial: on a private network, this host or a cloud's inside. A server of your own serves its sign-in at its own address, which the engine follows wherever it is, or is given a header to sign in with instead |
| `dns` | The host did not resolve |
| `unreachable` | Nothing answered: a refused or timed out connection, a gateway answering 5xx for a server behind it, or a handshake past `startup_timeout_seconds` |
| `tls` | The server's certificate is expired, self-signed or names another host |
| `needs_sign_in` | A 401 asking for a Bearer token the engine did not send |
| `credential_rejected` | Any other 401: the credential was refused or has expired |
| `missing_permission` | A 403: the credential signs in and may not do what was asked |
| `no_endpoint` | A 404 or 405: no MCP endpoint at that address (a retired SSE address answers this way) |
| `not_mcp` | The address answered with a web page (a login page, a proxy, a captive portal), or a 400 that is not about the protocol's version |
| `old_protocol` | The server speaks none of the protocol versions the engine does |
| `rate_limited` | A 429: the server asked the engine to slow down |
| `empty_tools` | The server answered and listed no tool |
| `command_not_found` | A local server's command is not on the host's `PATH`, or is a path to nothing |
| `exited` | A local server's process exited, before it answered or after it had been serving |

A failure that fits none has no class; the engine never guesses one, since a wrong remedy sends you to fix the wrong thing.

### Restarting a server now

Two gestures start a server again without waiting for its schedule:

- **Try again**, on the server's alarm ([`POST /mcp-servers/{name}/retry`](../reference/api-endpoints.md#post-mcp-serversnameretry)), tries what is down now and leaves every serving instance alone. It ends nothing, so it is made as you press it.
- **Restart**, in the server's menu ([`POST /mcp-servers/{name}/restart`](../reference/api-endpoints.md#post-mcp-serversnamerestart)), starts every instance again, those that serve included, and asks you first. It is for a server that serves and misbehaves.

Both act on every node, and over the API on one agent's instance alone, with its `seat`. An administrator may ask for either without stepping up, since neither changes the configuration or a credential; Ask Crewlet prepares one for your approval.

The request is an ask every node hears once: each acts on the instances whose state began before it, dated on the node's own clock by how long the coordination store has held the request, never by the asking node's clock. An instance that is down is tried now, its schedule started again rather than at its next attempt up to six minutes away; an agent's instance whose first start failed gets a pass now; and under a restart, a serving instance's session ends and a fresh one starts at once. A request naming a seat is carried out only by the node that holds the seat and can prove it. Calls in flight when a session ends are refused as possibly having taken effect, as for any server that goes down. Neither is ever logged as the server failing, and each is recorded in the runtime audit as `mcp_server_acted`, refused ones included.
### A server's alarms

Each kind raises one [alarm](../reference/alarms.md) listing every server it stands on. Every data node judges them from every live node's status record, so they read the same on any node; a server turned off raises none.

| Alarm | Raised when |
|---|---|
| `mcp_server_failing` | No instance is serving, and one has been down longer than the restart schedule's ceiling plus a heartbeat (5m 15s) |
| `mcp_server_partial` | Some instances serve, and one that does not has been down that long: one node, one agent's credentials or one child that keeps dying |
| `mcp_server_waiting_long` | An agent's instance has been held back, unstarted, longer than an integration waits between two passes plus a heartbeat (5m 15s), for a credential that integration mints |
| `mcp_tools_refused` | A tool the server lists cannot be offered under its name ([A tool's name](#a-tools-name)): raised as soon as a node lists it |
| `mcp_approval_waiting` | An agent's run has waited ten minutes (a third of the default pause TTL, so an answer still carries the run on in the box it left) for approval of a call to one of the server's tools ([Asking a person before a tool runs](#asking-a-person-before-a-tool-runs)); read off the runs' records, naming the seat whose run waits |
| `mcp_tools_changed` | A tool the server changed since its level was decided, or added after its first listing, asks before each call though its level would run it unasked ([When a server changes a tool](#when-a-server-changes-a-tool)): raised at once, naming whether a change claims less risk than before |

The outage is measured from the instance that went down first, across its retries, so a server whose last serving instance goes down moves from `mcp_server_partial` to `mcp_server_failing` at once; the wait is measured likewise across the passes that hold the instance back.

Each alarm reaches you as every alarm does: the `crewlet.alarm.active` gauge, an `alarm_raised` and an `alarm_cleared` log line per server (named as `entry`), the health count, and [`GET /fleet`](../reference/api-endpoints.md#get-fleet), which lists it once for the fleet, under the server's name. [`GET /mcp-servers`](../reference/api-endpoints.md#get-mcp-servers) carries the standing ones in `alarms`, each server with the one gesture that fixes it: [another try](#restarting-a-server-now) of what is down (`retry`), the integration minting the agent's credential, the server's `tool_prefix`, the answer to the waiting calls (`approve`, each call in `approvals`), or the review of its changed tools (`review`, each change in `changes`). An administrator's Inbox lists each under **Needs you**, linked to the server's page.

### Testing a server

**Test** on a server's page ([`POST /mcp-servers/{name}/check`](../reference/api-endpoints.md#post-mcp-serversnamecheck)) tells you, stage by stage and without an agent calling it, whether the server works from where it runs. Each node opens its own connection exactly as it starts the server, walks it and closes it, timing each stage: for a remote server the address, name lookup, connection, TLS, MCP handshake and tool listing; for a local one the launch, handshake and listing. **A test never calls a tool**, and the server keeps serving. A shared server is tested on every node; a per-agent server for the seat you name, on the node holding it, with that agent's own credentials. An administrator may test without stepping up; Ask Crewlet prepares one for your approval.

Where a test stops, it names the stage and why, in the classes of [Why a server failed](#why-a-server-failed): a name nobody resolves at the lookup, a refused dial at the connection, a certificate at TLS, a sign-in, a refused credential or a non-MCP page at the handshake, a command not found or an exited process at the launch (with the process's last words). A server that answers and lists no tool it can be offered under is reported as working, with the finding `empty_tools`. Listed tools are shown as an agent would be offered them: risk, starting level (Always allow for a tool asserted read-only, Needs approval for every other), and why a tool would not be offered under its name.

The latest test of each server is kept fleet-wide and shown to every administrator: the last test to finish is shown, whatever any node's clock reads, and removing the server removes it. Its record is at most 64 KiB, which holds 32 nodes: where every node's sentences together are longer, each stage's sentence is cut to its head first, then each reason and failure, then the server's identity (its name, title, version and protocol version), each marked as cut, and no node or stage is left out. A test never shows a header or variable value, nor an address with a key in it. Each is recorded in the runtime audit as `mcp_server_acted`.

**Before you save.** The add and edit flows test the entry you are writing ([`POST /mcp-checks`](../reference/api-endpoints.md#post-mcp-checks)) as it would run once saved, with the values you typed and not stored yet, each read through the variable it will be stored under. The entry and values cross the fleet sealed under its keyring, bound to the one test. A draft runs a command on the engine host or dials an address with your values, so it needs the rights a write does (`config.write` and `secrets.write`, recent step-up) and passes the configuration's own checks first. Neither the test nor the typed values are kept.

**Checking an address.** When you type a remote server's address, the add flow checks it ([`POST /mcp-probe`](../reference/api-endpoints.md#post-mcp-probe)) with no credential: whether an MCP server answers, whether it lists its tools to anybody, needs a header, or asks for OAuth sign-in, and, from its OAuth metadata, the authorization server, the scopes offered and how the engine would register. The address you type may be on a private network. Every other address the check follows was named by the server, in its sign-in challenge or metadata, and is fetched only through the public-address guard (unless on the address's own origin), over https, following no redirect, so a server cannot point the engine at an internal address. One that tries is reported as `blocked_address`.

**A server's redirect.** A redirect to another origin (scheme, host, port) is not followed, by a test or the server's own connection: the failure names the address, which you can configure as the server's address if you trust it. A redirect on the server's own origin is followed, and configured headers are only sent to that origin.

### Storing a header or variable

A server's **Connection** tab lists every header (remote) or variable (local) it is sent, by name: the variable each reads, whether the secret store holds it and who stored it last, never its value. **Replace** (or **Set**, where the store holds nothing) stores a new one ([`PUT /mcp-servers/{name}/values/{key}`](../reference/api-endpoints.md#put-mcp-serversnamevalueskey)): what the server is sent under the key, whole, as the curated catalogue's format says (`Bearer <API key>`, for one).

1. **Tested first.** The server is tested as it would run with the new value, where it runs, before anything is stored ([Testing a server](#testing-a-server)), using the entry as the fleet's active configuration states it, so a value stored straight after its entry is written is tested before any node applied it. A value the server refuses stores nothing, and you are told the stage and reason. You can store a value untested, for a server you cannot reach yet.
2. **Write-only.** The value is sealed in the [secret store](../concepts/secret-store.md) on a row no reveal answers: the engine reads it for the `${VAR}` naming it, and neither `crewlet secrets get -reveal` nor the API's reveals hand it back, to anybody. To change it, store a new one.
3. **One gesture.** The key is pointed at the variable in the configuration (`Authorization: "${MCP_LINEAR_AUTHORIZATION}"`) as one revision, or, where it already read a variable of its own, that revision is re-activated, so the running server restarts with the new value either way.

The variable is the key's own where it already reads one nothing else reads; otherwise `MCP_<SERVER>_<KEY>`. For a per-agent server, a value can be one agent's (`MCP_<SERVER>_<KEY>_<AGENT>`, written into that seat's `mcp_env` block and tested as that agent), only for an agent the server is already granted to. A key an integration fills per agent (GitHub's token, for one) is never stored here.

The secret of the OAuth client a server signs in with is stored the same way, under the key `oauth.client_secret` (its own variable, else `MCP_<SERVER>_OAUTH_CLIENT_SECRET`), and listed on the Connection tab's **Sign-in** card rather than among the headers (`as: oauth` in the detail's `values`), with **Set** or **Replace**. It goes to the server's authorization server, never the server. A [service identity's](#signing-in-as-a-service-identity) is tested by signing in with it. The company's client of a person's [sign-in](#signing-in-with-oauth) is first sent at the grant's next renewal, which a test does not do, so store it with `test=false`. A server whose sign-in has no secret (`client: cimd` or `dcr`) refuses the key.

Storing a value is an administrator's, at a recent step-up; Ask Crewlet never does it, since a value it typed would sit in its conversation. A configuration another system manages refuses it; set the credential where that system reads it. Each store is recorded in the runtime audit as `mcp_server_acted` with the action `store_value`, naming the key and variable.

### Signing in with OAuth

Many remote MCP servers (Linear, Notion, Sentry, Atlassian, Cloudflare, Stripe) sign you in with OAuth rather than a header key. Crewlet signs **the company** in once, as a person who can approve the server's access at its vendor, and keeps that one grant for every agent the server reaches:

```yaml
mcp_servers:
  - name: linear
    transport: http
    url: https://mcp.linear.app/mcp
    oauth:
      client: cimd
```

`oauth.client` says how the engine registers at the server's authorization server, which [checking the address](#testing-a-server) tells you:

| `client` | How |
|---|---|
| `cimd` | The engine's published client metadata document: its client id is the address `/webhooks/mcp-oauth/client-metadata.json` on your engine's public address. Nothing is registered or kept. Needs `api.external_url` on https |
| `dcr` | The engine registers a client at the vendor when the sign-in starts (dynamic registration) and keeps what it is issued with the grant |
| `own` | A client you registered at the vendor beforehand: its `client_id`, and its `client_secret` (a `${VAR}`) where it has one. Its redirect URI is the Servers answer's `callback_url`; when the engine's public address moves, add the new one to the client, which the [redirect notice](advisor.md#platform-notices) asks for |

`scopes` lists what to ask for, at most 50, each at most 256 bytes; absent, the engine asks for the ones the server lists. A `client_id` is at most 2,048 bytes, and so is the engine's callback. Those are what the grant the sign-in makes can keep, so a sign-in whose authorization server gives a longer client id, issuer, resource or scope to ask for, or whose callback is longer, is refused before anybody is sent to consent, naming the server and the field; a scope the vendor grants unasked past 256 bytes is left out of the grant and logged as `oauth_scope_not_recorded`. `oauth` is refused on a per-agent server (`shared: false`), a local server, beside an `Authorization` header (the sign-in sends it), and in a seat's `sandbox.mcp.servers`: a box is handed a server's values once, at launch, and an access token runs out within the hour, so a box uses the bridge instead.

**Signing in.** Until somebody signs in, the server is not started and its state is `needs_sign_in`. **Sign in** on the Connection tab's **Sign-in** card, or on the `mcp_oauth_needs_sign_in` alarm (Settings › MCP & tools and the Inbox) ([`POST /mcp-servers/{name}/oauth`](../reference/api-endpoints.md#post-mcp-serversnameoauth)) takes an administrator who stepped up recently, never Ask Crewlet. It opens the vendor's consent page in a new tab (a blocked tab is offered as a link) and waits until the engine says the sign-in is approved or why it failed. The engine refuses an authorization server that does not offer PKCE with S256. On approval the vendor redirects the browser to `/webhooks/mcp-oauth` on your engine's public address, the engine exchanges the code, keeps the grant, and every node starts the server. A vendor that only redirects to allowlisted addresses (Atlassian, for one) is given the two addresses the Servers answer names: `callback_url` and `client_metadata_url`.

**What is kept, and where.** The refresh token, and the client a registration issued, are sealed in the company's secret store under an engine-owned name that no `${VAR}` reaches and no person can list, reveal or delete through Settings, Secrets. Who signed in and when, the authorization server, the scopes and the grant's expiry show on the **Sign-in** card, never a token. The grant also records the redirect URI the sign-in came back through. The access token is kept in each node's memory alone, never stored, logged or answered; each node renews its own as it runs out, one node at a time across the fleet, so a vendor that retires a refresh token at every renewal never sees a retired one. A server that refuses a token is sent one renewed token once; its refusal then stands. A grant is sent only to the address it was issued for: change the server's `url` and the server waits for a sign-in there.

**When a sign-in stops working.** A vendor that refuses a renewal for good (grant revoked, or the person's access ended) is asked no more: the server is stopped, its state is `needs_sign_in`, and the alarm `mcp_oauth_needs_sign_in` quotes the vendor's words. A grant whose vendor states its expiry raises `mcp_oauth_expiring` seven days before. Either way, signing in again replaces the grant, and the agents keep the server.

**Signing out.** **Revoke** on the **Sign-in** card ([`DELETE /mcp-servers/{name}/oauth`](../reference/api-endpoints.md#delete-mcp-serversnameoauth)) revokes the grant at the vendor where it offers revocation, forgets it here, and stops the server on every node. The page says whether the vendor revoked it; where it offers none, revoke the app's access in the vendor's settings too.

### Signing in as a service identity

A **service identity** is an OAuth client you register at the vendor that signs in as itself, with client id and secret and no person (OAuth's client credentials grant). The engine signs in as it whenever the server needs a token:

```yaml
mcp_servers:
  - name: vendor
    transport: http
    url: https://mcp.vendor.example.com/mcp
    oauth:
      grant: client_credentials
      client_id: crewlet-agents
      client_secret: ${VENDOR_CLIENT_SECRET}
      scopes: [read]
```

`grant: client_credentials` needs `client_id` and `client_secret` (a `${VAR}`) and refuses `client`: it is always your own client, so nothing is registered. An entry written through the API (`PUT /config/mcp-servers/{name}`, which the dashboard's wizard sends) may leave `client_secret` out: the write points it at `${MCP_<SERVER>_OAUTH_CLIENT_SECRET}`, the variable the secret is then stored under from the server's page, so it is never typed into the configuration. `scopes` are what each token asks for; absent, the vendor issues the client's default. Every rule of a [sign-in](#signing-in-with-oauth) holds too: a remote, shared server, no `Authorization` header beside it, never in a seat's `sandbox.mcp.servers`. `grant` left out is `authorization_code`, a person's sign-in.

**Nobody signs in.** The server starts as soon as it is configured. Its `oauth` view on the Servers answer says `grant: client_credentials` and is always `connected`, and **Sign in** answers `409`. Each node reads the server's sign-in metadata the first time it needs a token, refuses an authorization server that lists its issued grants without `client_credentials` or takes a client secret by no method the engine sends, and asks the token endpoint for a token. The secret goes by HTTP basic authentication, or in the request body where that is all the vendor takes, and only to a token endpoint on the server's own address or a public https address.

**What is kept.** Nothing but your configuration. Each node holds its access token in memory alone, never stored, logged or answered, asks for a new one shortly before it runs out, and once more when the server refuses it. With no refresh token, grant record or sealed row, a sign-out or removal has nothing to revoke.

**When the vendor refuses.** A refusal (revoked or rotated secret, a client not allowed the grant, a scope it will not issue) fails the server's instances in the vendor's words, classed `credential_rejected` or `missing_permission`, and raises `mcp_server_failing`. The refusal is held for the restart schedule's wait, so the vendor is asked at most once a wait; a new client id, secret or scopes is asked about at once. Store a new secret from the server's page ([Storing a header or variable](#storing-a-header-or-variable)), which tests it by signing in first.

---

## Per-agent identity

Each Role names its per-server credentials directly in `mcp_env`, so every agent authenticates as itself in external tools. A block holds values for a server the seat [is granted](#choosing-which-agents-get-a-server) and grants nothing itself. The engine applies these as **env vars** for `stdio` servers and **HTTP headers** for `http` servers — it stays tool-agnostic, reading only `mcp_env` (and, for the Slack transport, `integrations.slack`):

```yaml
roles:
  - name: Senior Engineer
    integrations:                          # per-agent transport identity (inbound webhook
      slack:                               #   verification + the working indicator)
        bot_token: "${ALICE_SLACK_BOT}"
        signing_secret: "${ALICE_SLACK_SIGNING}"
    mcp_env:
      atlassian:
        JIRA_USERNAME: "${ALICE_JIRA_USER}"
        JIRA_API_TOKEN: "${ALICE_JIRA_TOKEN}"
      slack:
        SLACK_MCP_XOXB_TOKEN: "${ALICE_SLACK_BOT}"   # same token, the Slack MCP subprocess
        SLACK_MCP_CHANNELS_CACHE: "/var/cache/crewlet/slack/alice-channels.json"   # this seat's own
      github:
        Authorization: "Bearer ${GITHUB_APP_TOKEN_SENIOR_ENGINEER}"   # its own GitHub App
```

`${GITHUB_APP_TOKEN_<HANDLE>}` is a token the engine issues, not one an operator stores: the installation token of the seat's own GitHub App, answered for that seat's servers alone and renewed before it expires by restarting the servers carrying it. See [Acting as the app](../integrations/github.md#acting-as-the-app-the-seats-token).

A Slack-enabled agent names its bot token in **both** `role.integrations.slack.bot_token` (notification transport) and `role.mcp_env.slack.SLACK_MCP_XOXB_TOKEN` (Slack MCP subprocess), both referencing the same `${VAR}`. Each Slack seat also names a channel cache no other seat uses: the Slack server keeps the channels its bot sees in a file named after the workspace alone, so seats naming none share one and each sees the private channels and DMs of whichever bot wrote it last ([Slack](../integrations/slack.md#configure-in-yaml)). The Atlassian token (`JIRA_API_TOKEN` / `CONFLUENCE_API_TOKEN`) and a GitHub credential (`Authorization: Bearer …`) live wherever the consuming MCP server reads them. `mcp-atlassian` takes an API token only beside its account (`JIRA_USERNAME` / `CONFLUENCE_USERNAME`): given a token alone it starts with none of that product's tools, and says why only on its stderr. A Data Center personal access token goes under `JIRA_PERSONAL_TOKEN` / `CONFLUENCE_PERSONAL_TOKEN` instead, on its own.

A per-role instance is launched with the base server config merged with the role's `mcp_env`.

### Seat credentials the engine binds

For an integration the engine manages an account or credential on (Atlassian, GitHub, Google Cloud, Slack), a seat's own credential is never named in `mcp_env`. The engine seals it under a name derived from the handle and binds it to every per-seat server (`shared: false`) that reads that integration's credential, whatever the server is called, for each seat on at that integration. The binding wins over any value a unit or seat wrote for the same key.

The `mcp_servers` entry says which variable or header a server reads, under `seat_credentials`:

```yaml
mcp_servers:
  - name: tracker
    transport: http
    shared: false
    url: "https://mcp.example.com/"
    seat_credentials:
      - kind: atlassian          # atlassian | github | google_cloud | slack
        field: EMAIL             # optional: Atlassian's TOKEN or EMAIL; empty is the credential itself
        key: X-Atlassian-User    # the variable (stdio) or header (http) the server reads
      - kind: atlassian
        key: Authorization
        prefix: "Bearer "        # text before the value
        as: header               # optional; must match the transport
```

An entry that declares nothing is bound by what the engine recognises it as, by command or address, through the [curated catalogue](#the-curated-catalogue-and-a-community-registry)'s recognition:

| Server | Recognised by | Reads |
|---|---|---|
| Google's managed Google Cloud servers | the host of each: `monitoring`, `logging`, `compute`, `container`, `run`, `sqladmin`, `storage` and `cloudresourcemanager`, each `.googleapis.com` | `Authorization: Bearer <the agent's issued access token>` |
| GitHub's remote server | `api.githubcopilot.com` | `Authorization: Bearer <installation token>` |
| GitHub's local server | a `github-mcp-server` command or image | `GITHUB_PERSONAL_ACCESS_TOKEN` |
| `slack-mcp-server` | the package name | `SLACK_MCP_XOXB_TOKEN` |
| `mcp-atlassian` | the package or image name | `JIRA_API_TOKEN`, `JIRA_USERNAME`, `CONFLUENCE_API_TOKEN`, `CONFLUENCE_USERNAME` |
| `scw mcp server serve` | the `scw` command with `mcp` | `SCW_SECRET_KEY`, `SCW_ACCESS_KEY` |

A value the entry writes for one of these keys (`headers`, `env`), or a seat's own block writes, is sent instead. A remote server the engine recognises is refused when a header its catalogue entry requires is sent by nothing: neither its entry nor any agent seat it reaches (a seat without it is reported on its own instance). An OAuth sign-in replaces the headers, and a local server is not judged, since it may read its host's own sign-in.

A declaration replaces the recognised keys rather than adding to them. A per-seat server named after one of these integrations that neither declares nor is recognised is reported on the integration as **tool declared but no credential binding**: it would start for every agent and act as nobody. The integration's Agents tab reports each seat's tool as live, waiting for its credential, or missing because no per-seat server reads it.

### Per-Unit Config

A unit declares its tracker project and knowledge container *identity* under `project` / `space` (inbound webhook routing and the team's write home; not a tool credential, and it does not scope knowledge reads). The keys are vendor-neutral: a Worklet project and Doclet container, or a Jira project and Confluence space. Per-agent tool credentials live in `mcp_env`, which the unit's direct agent seats inherit:

```yaml
units:
  - name: Backend
    id: backend                     # the unit's key; `name` above is display
    type: team
    lead: tech-lead                 # the lead seat's handle
    project: "BACK"                 # the unit's tracker project (integration identity)
    mcp_env:
      atlassian:
        JIRA_URL: "${JIRA_URL}"     # shared by the whole unit
    roles:
      - name: Tech Lead
        mcp_env:
          atlassian: { JIRA_USERNAME: "${TL_JIRA_USER}", JIRA_API_TOKEN: "${TL_JIRA_TOKEN}" }
      - name: Engineer
        mcp_env:
          atlassian: { JIRA_USERNAME: "${ENG_JIRA_USER}", JIRA_API_TOKEN: "${ENG_JIRA_TOKEN}" }
```

Inheritance: the unit's `mcp_env` is the base and a seat's own values override it variable by variable, so a seat setting one variable of a server keeps the unit's others for that server. Only the unit's **direct agent** seats inherit it. A child unit inherits nothing (it declares its own block), and a human seat inherits nothing: it runs no tools and may not carry an `mcp_env`.

---

## Shared vs per-role servers

`shared:` decides which of two things a server is, differing in lifetime as much as scope.

| | `shared: true` (default) | `shared: false` |
|---|---|---|
| What it is | One child for the company | A **template**: one child per agent seat it is [granted to](#choosing-which-agents-get-a-server) |
| Whose identity | Nobody's — it carries no seat's credentials | That seat's, from `role.mcp_env[name]` |
| Who can call it | Every agent seat it is granted to | Only the seat whose child it is |
| Lifetime | The config **epoch** — reconciled on every apply, stopped when a revision drops it | The seat's **lease** — spawned when this node claims the seat, reconciled in place on every apply while it holds it, killed when it releases it |
| Use it for | A shared knowledge base, a read-only reference server | A tracker, a chat backend, a code host — anywhere the action must be attributable to *this* agent |

**An `mcp_servers` edit takes effect on the next turn, not at the next restart**, and so does a seat's `mcp_env` and a credential a server resolves. Applying a revision reconciles every child this node runs (shared, and the per-role ones of every seat it holds) against the new spec, each `${VAR}` resolved through the secret snapshot that apply just re-read. A child whose resolved spec did not change is left alone; one added, removed, re-pointed, or whose credential was sealed or rotated since it started, starts, stops or restarts **only that child**. A seat mid-turn finishes on the tool surface it started with; its next turn renders the new one, the same next-turn promise [tool skills](../concepts/tool-skills.md) and the org chart make. Re-activating an unchanged revision is therefore how a rotated per-agent credential reaches the agent's own server, the same [rotation gesture](../concepts/control-plane.md#rotation) every other holder answers to.

A per-role child is reconciled just *after* the apply, by the node holding its seat, as the `seat_tools` step of [the convergence](../concepts/configuration.md#what-follows-a-published-company): a server the revision no longer declares for the seat is retired, a newly declared one started, one whose resolved spec moved restarted, all while the seat keeps its lease. A seat the revision removes has every child retired by the same step, before placement releases it, so its credentials stop acting at the vendor as soon as the company stops declaring the agent. The apply refiles each held seat's catalogue and returns; each seat then starts or restarts its children in the background and refiles its catalogue when done. A start can take up to twice `startup_timeout_seconds` (two minutes by default; once to connect, once to list tools), and an apply that waited would hold up everything after it, a newly added role among them, whose inbox drops mail until it exists. A restart stops the old child before starting the new one, so a turn starting in between still lists the old child's tools, and a call to one is refused, classed `unavailable`, as a server no longer running on this node; the next turn has the new child.

**A server is started only with what its configuration references.** Every `${VAR}` a server is started with must resolve before it starts: its own `env` or `headers`, its `url`, and, for a seat's child of a per-role template, the seat's own `mcp_env` block for it, its unit's block included, on the engine host and in an executor's box alike. An unresolved one is never handed to the server as an empty string, which a vendor's server either refuses or starts with and acts as nobody; the one exception is a key the server [declares optional](#a-key-that-may-go-without-its-value), which is left out instead. What the engine does depends on whether anything will fill the variable:

| The variable | The server | Where it shows |
|---|---|---|
| Is one a [provisioning pass](../concepts/integration-reconcile.md) mints for this seat, or an Atlassian account's token or address, and nothing that pass last reported stops it or leaves it unable to say | **Waiting**, not failed. It starts once the seal reaches the node: the pass that sealed it asks its node for a pass over its seats at once, and re-activates the revision so every other node's apply does the same | `mcp_server_awaiting_credential` (info), naming the variable and the minting integration; on **Settings › MCP & tools** the row counts it as *waiting*, the server reads *Waiting* where nothing else is wrong, and its page lists each waiting instance |
| Is one such a pass mints, and its last report says it cannot until a person acts — its own credential is missing or refused, an administrator has an app or a setting to switch on, or this seat's account could not be made or was switched off by somebody else — or the integration is being disconnected | **Failed**, with the finding that pass recorded, the same one the integration's card shows. The wait would have no end until somebody acts, so it is not reported as one | `mcp_server_credential_missing` (error) when the seat's pass meets it; the row counts it as failed from the first heartbeat after the integration reports it, and as waiting again from the first after it clears |
| Is one such a pass mints, and what that pass last reported cannot say whether it holds this seat up: a person owes one of its last pass's findings and one names something, and this node has not read those findings yet, could not read them, or the integration's [findings record](../concepts/integration-reconcile.md#what-a-surfaces-records-keep) was cut where it may have named this seat | **Failed** (held, never waiting), saying `whether the <kind> integration will mint ${…} cannot be read: ` and why. A stop the engine judged before stands. Findings not read yet are read off the heartbeat's path and judged by the next heartbeat | `mcp_server_credential_unsure`: info while the findings are only being read, warn for a read that failed or a cut record; the row counts it as failed, with the same sentence |
| Is one nothing this engine runs mints — a secret nobody stored, a reference to a name nobody holds, or a variable set to an empty value; for a shared server, every variable is this | **Failed**, naming the variable and the remedies: seal it (`crewlet secrets set`, or for a seat's credential the integration's own `provision` command where it has one), which a running node re-activates the company for as it stores it (`POST /config/reload` for a value stored with the engine stopped), or set it in the engine's own environment and restart the engine — a running engine never reads an `export` made after it started; for an empty value, seal a value; and, where the server can run without it, list the key under the server's `optional_keys` — offered for the server's own settings, never for a seat's own credential (the identity its child acts as) nor a variable the `url` needs | `mcp_server_credential_missing` (error); the row counts it as failed, with the same sentence |

None of these is retried on the restart schedule below: nothing about a held-back server changes until the secret snapshot does, and every change to the snapshot runs the seat's pass again and reconciles the shared servers: a revision, the re-activation a `crewlet secrets set` through a running node or a provisioning pass makes, and (for a seat) the pass the sealing node asks for itself, which does not wait on that re-activation. A held-back shared server is therefore never handed to its bridge, whose supervision would retry it, and starts on the apply that follows its secret's arrival. What a person does at an integration is the one change no pass sees, so a held-back child's row is judged again on every pass of the node's status record against what the integration last reported. A running server whose credential stops resolving (a sealed token deleted by a disconnect that removed the seats' accounts, or by hand) is stopped by the same rule (`mcp_server_retired`, naming the variable), rather than left acting at the vendor on the value it started with. The seat's mailbox does not wait for a held-back child: an identity not yet existing at the vendor, or waiting on a person, is nothing the seat's first turn can be asked about there.

**A key that may go without its value is declared, and left out.** A host setting passed through by name may legitimately be unset; listed under the server's `optional_keys`, its key is left out of what the server is started with when its value does not resolve, rather than holding the server back — see [A key that may go without its value](#a-key-that-may-go-without-its-value).

**A credential provisioned after the seat was claimed still reaches its child.** A seat is claimed as soon as its node can run it, and an integration minting each agent's identity (an Atlassian API token, a Scaleway key) can seal it a moment later. The child waits, as above, and starts once the seal reaches the node holding the seat. An apply landing while the seat is still being claimed is folded into the claim, so the seat's mailbox opens only once its children are started from the newest snapshot.

**A per-role child belongs to a seat, not to a node.** Each node claims a slice of the company and spawns children only for the seats it holds, so processes spread across the fleet rather than run N times over. A seat that moves to a peer takes its identity with it: the credentials in a child *are* that seat, and one left running after the lease moved would let the old node keep acting as an agent it no longer serves.

**Each seat gets its own surface**, a correctness property. Two children of one template publish the *same tool names*, so one shared catalogue would keep whichever registered last and hand it to everyone: every seat calling one child, acting under one agent's identity in the tracker, invisibly. A claimed seat therefore gets its own registry (the company's catalogue plus its own children's tools) and its own bridge (holding only its own children).

**A template starts a child for the seats it is granted to and no other**, whatever `mcp_env` blocks a seat holds ([Choosing which agents get a server](#choosing-which-agents-get-a-server)). A seat granted a template whose values it does not supply has its child held back for the missing value, named on the server's page, rather than started with an empty credential (see [A key that may go without its value](#a-key-that-may-go-without-its-value)).

**A server that will not start costs its own tools and nothing else.** The seat keeps its builtins and the other servers keep working, and the Tools room shows that server's **group missing**. It is logged as `mcp_server_failed` with the reason. Failing the apply instead would take a working company offline because one vendor's binary was absent from an image.

**A seat's child that will not start is retried while the seat is held**: 15 seconds after the first failed attempt, then twice as long after each failure, up to five minutes. Each wait is spread by up to a fifth either way so a fleet's seats do not retry one vendor in lockstep, making the longest six minutes (`mcp_seat_retry_scheduled` gives each one). The base is one seat heartbeat and the ceiling the interval a stuck seat's alarm repeats at, so a recovered vendor is noticed within six minutes. An apply retries at once and restarts the series. A spec that can never launch (no command, no URL) is not retried, since nothing changes until a revision does; neither is a server held back for an unresolved value (above), since nothing changes until the secret snapshot does. Every server is retried on this schedule: a shared server whose start failed, and any child that dies after starting (see [A server that dies, or will not start](#a-server-that-dies-or-will-not-start)).

**No child is started for a seat this node cannot prove it holds.** A pass that an apply or a retry runs, rather than the claim, starts nothing unless the seat's lease is still live by this node's clock: a peer may own the seat once it has lapsed, and the child would be a second copy of that agent. Releasing the seat ends a start in flight rather than waiting out its startup timeout, and disarms the retry.

---

## YAML Configuration

**All** tool servers go in `mcp_servers`, including `atlassian` (Jira/Confluence), Slack and GitHub. The `integrations.jira` / `.confluence` / `.slack` / `.github` sections carry only non-tool config (admin credentials, webhook secrets). Per-agent identity comes from `role.mcp_env[name]`: env vars for `stdio` servers, HTTP headers for `http` servers:

```yaml
mcp_servers:
  # stdio, shared by all agents; it advertises no annotations, so these say
  # its tools only read (see Tool annotation overrides below)
  - name: tavily
    description: Searches and reads the public web
    command: npm
    args: ["exec", "--yes", "--", "tavily-mcp@0.2.22"]
    env: { TAVILY_API_KEY: "${TAVILY_API_KEY}" }
    tool_annotations:
      tavily_search:   { read_only: true, open_world: true }
      tavily_extract:  { read_only: true, open_world: true }
      tavily_crawl:    { read_only: true, open_world: true }
      tavily_map:      { read_only: true, open_world: true }
      tavily_research: { read_only: true, open_world: true }
  # stdio, per-role (Jira + Confluence share one mcp-atlassian)
  - name: atlassian
    shared: false
    command: uvx
    args: ["mcp-atlassian==0.23.1"]
    env: { JIRA_URL: "https://mycompany.atlassian.net" }
  # stdio, per-role Slack; its write tools exist only when switched on
  - name: slack
    shared: false
    command: npm
    args: ["exec", "--yes", "--", "slack-mcp-server@1.3.0", "--transport", "stdio"]
    tool_prefix: "slack_"
    env: { SLACK_MCP_ADD_MESSAGE_TOOL: "true", SLACK_MCP_REACTION_TOOL: "true" }
  # http, per-role remote GitHub MCP (token supplied per agent)
  - name: github
    transport: http
    shared: false
    url: "https://api.githubcopilot.com/mcp/"

roles:
  - name: Senior Engineer
    integrations:
      slack: { bot_token: "${ALICE_SLACK_BOT}", signing_secret: "${ALICE_SLACK_SIGNING}" }
    mcp_env:
      atlassian: { JIRA_USERNAME: "${ALICE_JIRA_USER}", JIRA_API_TOKEN: "${ALICE_JIRA_TOKEN}" }
      slack:
        SLACK_MCP_XOXB_TOKEN: "${ALICE_SLACK_BOT}"
        SLACK_MCP_CHANNELS_CACHE: "/var/cache/crewlet/slack/alice-channels.json"
      github:    { Authorization: "Bearer ${ALICE_GH_TOKEN}" }
```

The Slack entry's two `env` switches are required: `slack-mcp-server` registers no posting tool until `SLACK_MCP_ADD_MESSAGE_TOOL` is set, so without it a Slack seat reads messages and answers none. Set them in `env`, not `--enabled-tools`: a list given only on the command line registers the tool, but the call reads the environment and refuses every post. `SLACK_MCP_CHANNELS_CACHE` is per seat, for the reason the previous section gives ([Slack](../integrations/slack.md#configure-in-yaml) has both).

Environment variables, HTTP header values and an http server's `url` support `${VAR}` references, whole (`"${TOKEN}"`) or embedded (`"Bearer ${TOKEN}"`), so secrets stay out of config files. A reference resolves from the [secret store](../concepts/secret-store.md), then the engine's process environment, when the engine builds the server. The value is baked into the child's environment or the connection's headers, so a rotation reaches it only when that server is rebuilt ([Secret Store § Propagation](../concepts/secret-store.md#propagation) says which gesture rebuilds which child). Every reference must resolve before the server starts, except under a key in the server's `optional_keys`, which is left out instead ([above](#a-key-that-may-go-without-its-value)). `command` and `args` are passed as written.

### What a stdio server's environment is

A stdio server gets an **explicit** environment, never the engine's own. The engine's environment holds what Tier A's `${VAR}` references resolve from (the keyring that signs every session cookie and state-log record, every `api.auth.tokens` value, any credential in an external `stream.url`), its collector credential (`OTEL_EXPORTER_OTLP_HEADERS`), and often operator provisioning tokens (`GITLAB_ADMIN_TOKEN`). A registry-sourced server that logs its environment on a crash, forwards it to its children or reports it in telemetry would carry them off. So a child gets exactly these layers, the last winning:
| Layer | What | Why |
|---|---|---|
| The host allowlist | `PATH`, the locale (`LANG`, `LANGUAGE`, `LC_ALL`, `LC_CTYPE`, `LC_NUMERIC`), `TERM`, `TZ`, the TLS trust variables (`SSL_CERT_FILE`, `SSL_CERT_DIR`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`) and the proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY`, `http_proxy`, `https_proxy`, `all_proxy`, `no_proxy`) | What a process needs to run at all. It is the same list every child the engine starts is handed — a harness and a local sandbox get it too |
| The engine user's locations | `HOME`, `USER`, `LOGNAME`, `TMPDIR` and the XDG base directories (`XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `XDG_RUNTIME_DIR`) | A server launched through `npx` or `uvx` runs as the engine's user and keeps its package cache under that user's `HOME` |
| A container runtime's own settings — **only** when the server's `command` is `docker` or `podman` | Every `DOCKER_*`, `CONTAINER_*`, `CONTAINERS_*` and `PODMAN_*` variable, `REGISTRY_AUTH_FILE` and `DBUS_SESSION_BUS_ADDRESS` | A server published as an image (`command: docker`, `args: ["run", "-i", "--rm", …]`) *is* the runtime's CLI, and a rootless runtime finds its daemon through `DOCKER_HOST`: without it the CLI dials the system socket and fails at the daemon with a permission error that names nothing you set. It is the same rule the [local sandbox](../concepts/code-sandbox.md) drives the runtime with. What the image itself receives is what `args` passes it — a bare `-e NAME` there copies `NAME` from this environment, so name it in `env:` |
| What the config declares | The server's `env:`, then the seat's `mcp_env` for it, which wins variable by variable | The server's settings and its identity, resolved as above — a key in `optional_keys` whose value does not resolve is not set at all |

**Anything else a server reads is declared.** For a variable the table does not carry (a vendor SDK's conventional key, a private registry's `NPM_CONFIG_REGISTRY`, an `LD_LIBRARY_PATH` its runtime needs), name it in `env:`; a `${VAR}` reference there passes the host's own value through. A host setting that may be unset goes under `optional_keys`, or the server is not started on a host that does not set it ([A key that may go without its value](#a-key-that-may-go-without-its-value)):

```yaml
mcp_servers:
  - name: tavily
    command: npx
    args: ["-y", "tavily-mcp@0.2.22"]
    env:
      TAVILY_API_KEY: "${TAVILY_API_KEY}"            # the store, then the host
      NPM_CONFIG_REGISTRY: "${NPM_CONFIG_REGISTRY}"  # a host setting, passed on by name
    optional_keys: [NPM_CONFIG_REGISTRY]             # left out where the host sets none
    # it advertises no annotations, so these say its tools only read
    # (see Tool annotation overrides below)
    tool_annotations:
      tavily_search:   { read_only: true, open_world: true }
      tavily_extract:  { read_only: true, open_world: true }
      tavily_crawl:    { read_only: true, open_world: true }
      tavily_map:      { read_only: true, open_world: true }
      tavily_research: { read_only: true, open_world: true }
```

A server that relied on an undeclared variable fails to authenticate or install until it is declared; its stderr, surfaced as `server_stderr_tail`, usually names it.

**This is not isolation.** The server runs as the engine's user, so it can read whatever that user can, including the Tier A file and the engine's `/proc/<pid>/environ`. The explicit environment only stops the engine *handing* secrets to code that never asked. To keep an untrusted server away from them, use a different user or a container around the server. Declaring a stdio server runs its `command` on every engine host that runs seats, so give `admin` as you would give shell on those hosts ([What admin runs](../concepts/identity-and-access.md#what-admin-runs)).

### A key that may go without its value

A host setting passed by name (`NPM_CONFIG_REGISTRY` above, unset on most hosts) may legitimately resolve to nothing, and a value cannot say so. The server says so by listing the **key** under `optional_keys`; every other reference is required ([Shared vs per-role servers](#shared-vs-per-role-servers)).

A listed key whose value does not resolve (any reference in it) is **left out, whole**: the child starts without the variable, or the request goes without the header, as Kubernetes does for an `optional` secret reference. It is never passed empty or half-resolved (`"Bearer ${TOKEN}"` with `TOKEN` unset would be `"Bearer "`, a credential that looks set).

- **By key, not by variable.** Seats point one key at variables of their own (`${ALICE_X}`, `${BOB_X}`), and one variable can sit under an optional key and a required one.
- **The list is the server's and covers every value it is started with**: its own `env` or `headers` and every seat's or unit's `mcp_env` block for it. A seat's key replaces the server's whole before resolution, so a seat value that resolves to nothing leaves the key out instead of falling back to the server's value, which for an identity key would start the seat's child as whoever the template names.
- **An http header is one header in any case**: `optional_keys: [authorization]` declares the `Authorization` header, and a seat's `authorization` replaces the template's rather than going out beside it. Two spellings of one header where nothing says which is sent (two keys of one map, or a unit's block and one of its members') are refused when the document is written.
- **A value a [provisioning pass](../concepts/integration-reconcile.md) mints for the seat is waited for, whatever the declaration.** Left out, the child would start without its identity and act as nobody until the seal.
- **The `url` is never optional**: a server is dialled at it.
- **An entry that leaves nothing out is refused** when the document is written: a variable's name where its key belongs, a variable only the `url` references, a key no value carries, or a key whose values reference nothing. Unchecked, the intended key stays required and the server is not started on any host lacking its value.
- **Not the shell's `${VAR:-}`.** The reference grammar parses no shell expansion, so a sandbox setup script survives resolution untouched.

`empty_env_vars`, the warning a stdio child's start logs naming a key whose value is empty, is therefore never about a reference: it means the configuration writes an empty string.

### Tool annotation overrides

The engine derives behaviour from a tool's [capabilities](../concepts/tool-capabilities.md); for example the delivery check counts a call of a tool not proven a read, classified from the MCP `readOnlyHint` / `destructiveHint` / `openWorldHint` annotations the server advertises. For a server that advertises none, supply them per server via `tool_annotations` (keyed by bare tool name). `tavily-mcp` 0.2.22 advertises none: its five tools only read the web, but unannotated each counts as a possible delivery, so a search-only turn can pass the [delivery check](../concepts/tool-capabilities.md#the-delivery-check-did-this-answer-reach-anybody) and counts as having [acted](../concepts/tool-capabilities.md#did-this-turn-act-outside-the-engine): its `no_action` is sent back and the turn reviewed, and one that broke is given up rather than redelivered. With the keys below each is a read of the world, which neither delivers nor counts as acting, so such a turn may end quietly, and one that broke comes back:

```yaml
mcp_servers:
  - name: tavily
    command: npm
    args: ["exec", "--yes", "--", "tavily-mcp@0.2.22"]
    env: { TAVILY_API_KEY: "${TAVILY_API_KEY}" }
    tool_annotations:
      tavily_search:   { read_only: true, open_world: true }
      tavily_extract:  { read_only: true, open_world: true }
      tavily_crawl:    { read_only: true, open_world: true }
      tavily_map:      { read_only: true, open_world: true }
      tavily_research: { read_only: true, open_world: true }
```

Keys accept snake_case (`read_only`) or MCP camelCase (`readOnlyHint`); overrides win over what the server advertised. A key naming no tool the server lists overrides nothing. The server's row on **Settings › MCP & tools** names the keys no started instance lists, on its Tools tab (`unlisted_annotations` in [`GET /mcp-servers`](../reference/api-endpoints.md#get-mcp-servers)): every one, unless they outgrow a node's 16 KiB status row, when it names the first by sort and says how many more there may be, and each instance's `tools_discovered` log line names the keys its own listing does not answer, which can be right, since a per-role child lists only the tools its seat's credentials reach. Every tool server, including `atlassian`, `slack` and `github`, is an `mcp_servers` entry, so `tool_annotations` is declared there. This and a server's `tools` levels ([Setting each tool's level](#setting-each-tools-level)) are the *only* places tool names appear in config for behaviour; the engine never hardcodes them. See [Tool Capabilities](../concepts/tool-capabilities.md).

---

## How Tool Calls Work

To the LLM, builtin and MCP tools are identical JSON-schema tool definitions, served together to the seat's harness as the tools of one MCP server, `crewlet`, which the harness calls in its own loop and the engine answers through the dispatch below ([Tool calls on this host](../concepts/llm-backends.md#tool-calls-on-this-host)). The name `crewlet` is therefore reserved: no `mcp_servers` entry may take it.

**Tool resolution order:**

1. **Per-role MCP tools**: checked first (role-specific credentials)
2. **Global tools**: builtin tools + global MCP tools

**Tool output is returned to the LLM in full, as the tool wrote it.** A binary body is described in one line rather than inlined, and nothing else is rewritten: results are **never length-truncated**, since a truncated result silently hides content the agent reasons over. The same holds across the engine: the turn's trigger text, the turn-start prefetch blocks (except a long chat thread's middle, below), the tool catalogue, the draft handed to Review, coalesced notification digests, and the knowledge-base search query all carry their full text.

**A built-in tool's answer may carry a picture the model sees**, beside its text: an agent reading a comment on its artifact sees the crop of the region the commenter marked. At most two images an answer, each a PNG, JPEG or WebP of at most 256 KiB, its type read from the image's own bytes. Anything else is refused where the answer is taken, and the call fails saying why. A picture cannot be [fenced](../concepts/agent-runtime.md#text-somebody-else-wrote), so **a tool that attaches an image says in its text who made it**, and an image with no text beside it is refused. The harness is handed the text first and each image after, so a harness that reads no image still reads the answer; the operator surface (`/operator/mcp`) answers an assistant the same way. Every record of the call (the phase record's `tool_executions`, the bridge's ledger update, the surface's own) keeps the text as the model read it and only each image's type and size. An MCP server's image is not passed on: it stays the one line describing it, since nothing the engine wrote says whose picture it is.

**Where a bound is unavoidable, the engine never just cuts the text.** A cut keeps an opening, and a reader takes an opening for the whole (a message's greeting for the message). So text somebody acts on is carried whole where it is bounded upstream, and where not, one of four shapes applies:

| Shape | Where | Why |
|---|---|---|
| **Keep both ends** | a turn card's one-line account | The reader acts on what the text set out to say and how it ended, and cannot page it. The opening and the end are kept in whole lines or words, with a note where the middle was saying how much was left out and where to read it whole (`textcut.Middle`); a cut at one end reads as the whole |
| **Refuse** | a `secrets` value, a Slack app manifest name, a search query past 400 bytes, a purge reason too long for its one-line record, an executor's `ask_and_wait` question past 300 bytes, or its context past 16 KiB, refused to the executor before anything is recorded so it rewrites them; an executor's report or result line read back from its box past 32 MiB (its event and error streams are read as streams and from their end instead, and the refused piece is described by its size); in the dashboard, a title, a view's name, a question or a save note past the engine's cap, said under the field before the press | The value is *stored* or *sent on*, so half of it is a lasting half-fact. The caller can shorten and retry; the refusal names the field and the limit |
| **Describe, don't quote** | a task's description and a long custom-field value on a history row (`N bytes`), free text past 600 bytes on a row, a set on a row (what joined and left rather than both sides), a vendor's refusal body (an HTML page's title rather than its markup) | A history row is a log line kept forever on every data node; it says what moved and by how much, and the change record beside it holds the text |
| **Say it, in whole units** | a prior-work ledger payload past its budget (an argument value or a failed call's error, shown by its size and digest); a long chat thread's middle at turn start (left out, counted); an executor's report or failure past what its record carries (whole lines, the rest counted); a launch's transcript (whole lines from its start and its end, 64 KiB and 191 KiB, its middle counted), the end of its error stream's redaction (2 MiB, the start it leaves out said by size) and its delivered refs (16 KiB of whole refs, the rest counted); an MCP server's stderr tail and a control command's output (its first 256 KiB in whole lines, as far as their redaction settles, the rest counted); error text on an event (`events.Diagnostic`, redacted, then 64 KiB, head kept); a vendor refusal past 2 KiB (marked); a knowledge snippet or an inbox excerpt (a preview of something one click away, marked) | The full text cannot travel (an unbounded subprocess, or an event the queue would REFUSE, costing the whole record), or it is a preview of something the reader can open; so it carries a marker and, where the rest is available, says how |

Two rules run through the table. **Bound the render, never the record**: the stored row is usually the only copy. And **drop whole units where you must**: an entry, a line, a member, never the middle of a sentence. A cut with neither property is a bug, not a budget.

See [Agent Runtime](../concepts/agent-runtime.md) for the full execution loop.
