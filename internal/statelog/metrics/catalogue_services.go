package metrics

// serviceInstruments is the instruments of the services beside the state log: search, the change feed, the
// notification service's inbound group, the work pickup, the object store's S3 requests and the code sandbox's
// session spools.
func serviceInstruments() []Instrument {
	return []Instrument{
		// ---- search ---------------------------------------------------
		{
			Name: TrackerSearchScanDuration, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: nil,
			Shows: "One search's scan, recorded by the node that coordinated " +
				"it and held to a second at p95 (`search_slow`).",
		},
		{
			Name: TrackerSearchConcurrency, Kind: KindGauge, Unit: UnitCount,
			Attributes: nil,
			Shows: "Searches this node is coordinating at once. Each one's " +
				"scan competes for the same cores and disk, so read it beside " +
				"the scan's duration.",
		},
		{
			Name: TrackerSearchAnswers, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"coverage"},
			Shows: "What each answer actually covered: whether every bucket " +
				"of the corpus was scanned (`complete`) or some were not " +
				"(`scoped`). `search_scoped` is a FRACTION of this counter, " +
				"and a short answer is indistinguishable from a short corpus " +
				"without it.",
		},

		// ---- the change feed ------------------------------------------
		{
			Name: TrackerFeedUnreadable, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"source"},
			Shows: "Change records this build could not translate into a " +
				"wake, once per delivery. Such a record is handed back for a node " +
				"that can read it, with a backoff, and dead-lettered once it is an " +
				"hour old, so its wake waits until then and has no other symptom; " +
				"`feed_unreadable` fires on it. Upgrade the node past it.",
		},
		{
			Name: TrackerFeedDeferred, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"source", "reason"},
			Shows: "Change records handed back for a peer that can read them, " +
				"once per delivery: a field (`newer_record`) or an envelope " +
				"(`newer_envelope`) a newer build writes, or a frame sealed under " +
				"a key this node does not hold (`unknown_key`). A rolling upgrade's " +
				"or a key rotation's ordinary traffic for its minutes; one that " +
				"keeps rising after the roll is a node left on the older build or " +
				"the old keyring, whose records are dead-lettered after an hour.",
		},
		{
			Name: TrackerFeedDeadLettered, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"source", "reason"},
			Shows: "Change records a feed stopped handing back after an hour " +
				"and kept as a dead letter in CREWLET_DLQ, frame and all, by why " +
				"(the deferral reasons, or `untranslatable`). Each is a wake " +
				"nobody has had until a node whose feed starts able to read it " +
				"replays it; `feed_dead_lettered` is raised from the first. " +
				"Counted once across the fleet, by whichever data node takes the " +
				"record's dead-letter claim, whichever of its keeps stored the " +
				"entry; a node whose claim the coordination store could not " +
				"decide counts the record anyway.",
		},
		{
			Name: TrackerFeedDeadLetterExpired, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"source"},
			Shows: "Dead letters the dead-letter stream's retention " +
				"(stream.event_retention_hours) let go before any node replayed " +
				"them: wakes lost for good. Counted once across the fleet, by the " +
				"first data node whose alarm reading saw the entry within a beat " +
				"of its expiry and then gone, through a claim a replay or a discard " +
				"that drops an entry takes first, so a replayed or discarded entry " +
				"is never counted. An expiry across a restart of every data node is " +
				"not counted: a node starts with no sight of what it had seen.",
		},
		{
			Name: TrackerFeedDeadLetterDiscarded, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"source"},
			Shows: "Dead letters an operator discarded (`crewlet feeds discard`, " +
				"`POST /feeds/dead-letters/{id}/discard`): wakes given up for good " +
				"by somebody's decision rather than lost to the retention. Counted " +
				"once across the fleet, by the node that served the discard, " +
				"through the claim a replay and the expiry count take, so an entry " +
				"a replay, its expiry or another discard took first is not counted; " +
				"each is a `changefeed_dead_letter_discarded` line naming who " +
				"pressed it.",
		},

		// ---- platform mail ----------------------------------------------
		{
			Name: PlatformMailQueued, Kind: KindGauge, Unit: UnitCount,
			Shows: "Mail waiting for the operator's mail hook (`platform_mail`), as " +
				"this node's last sweep of the fleet's queue read it; recorded by the " +
				"nodes running workers. A number that climbs is a hook that is down, " +
				"slow or answering 429, and past 1000 an invitation's mail is " +
				"not queued and its link is its issuer's to send.",
		},
		{
			Name: PlatformMailAttempts, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"outcome", "status"},
			Shows: "Attempts to hand a mail to the mail hook, by what came of each " +
				"(`sent`: the hook took it; `refused`: never sent; `retried`: no answer, " +
				"a cap, an outage or an answer that is not the hook's) and by the hook's " +
				"status: each one the contract names by its code, any other 5xx as `5xx`, " +
				"any other status as `other`, no answer as `none`. A `refused` at `401` is " +
				"a key the hook does not know and fails every mail; a run of `retried` " +
				"with no `sent` is mail waiting on the hook.",
		},
		{
			Name: PlatformMailExpired, Kind: KindCounter, Unit: UnitCount,
			Shows: "Mail dropped unsent because its link expired while the hook did " +
				"not take it: an invitation nobody was told of. Any is worth an alarm; " +
				"each is a `platform_mail_expired` line.",
		},
		{
			Name: PlatformMailNotQueued, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"reason"},
			Shows: "Invitations whose mail was never queued, so their issuer was " +
				"shown the link to send instead: `full` (1000 mails already waiting), " +
				"`refused` (a field the hook would refuse, such as a name holding a " +
				"domain) or `unavailable` (the coordination store did not answer).",
		},

		// ---- push notifications -----------------------------------------
		{
			Name: PushMessages, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"service", "outcome"},
			Shows: "Attempts to hand a push message to a browser's push service, by whose " +
				"it is (`google`, `mozilla`, `apple`, `microsoft`, `other`) and what came of " +
				"it (`delivered`: the service took it; `gone`: it has no such browser, which " +
				"is removed unless it was added seconds ago; `refused`: it will not take the " +
				"message or this node's signature; `retry`: no answer, an outage or a cap). A " +
				"service with `retry` and no `delivered` is one this node can't reach: its " +
				"people are told nothing until it can. A run of `refused` from every service " +
				"is this node's clock.",
		},

		// ---- the notification service's inbound group ------------------
		{
			Name: NotifyInboundDeadLetterExpired, Kind: KindCounter, Unit: UnitCount,
			Shows: "Deliveries the notification service's inbound group never " +
				"handled — a newer record's wake an older node passed until its " +
				"budget was spent, or one a node that shed or stopped handed back " +
				"last — that the dead-letter stream's retention " +
				"(stream.event_retention_hours) let go before any node's replay " +
				"delivered them: wakes lost for good. Counted once across the fleet, " +
				"by the first data node whose alarm reading saw the entry within a " +
				"beat of its expiry and then gone, through a claim a replay that " +
				"drops an entry takes first, so a replayed entry is never counted. " +
				"`inbound_dead_lettered` is raised while any waits.",
		},

		// ---- the work pickup ------------------------------------------
		{
			Name: WorkPickups, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"outcome"},
			Shows: "What each work pickup decided for an idle agent seat this " +
				"node holds (ADR-0112): `woken` when it handed the seat its " +
				"next ready item (an urgent or due one also to a seat that " +
				"was running a turn or had mail waiting, ADR-0159 and " +
				"ADR-0162), " +
				"`nothing_ready` when the seat holds no " +
				"ready work, `all_offered` when it was handed every ready " +
				"item at its current version already, `cooldown` and " +
				"`claimed` when the fleet's claims held it back, and " +
				"`unknown` when a read, a claim or the publish failed; the " +
				"`work_pickup_skipped` line names the error. Ready work that " +
				"sits while this counts only `cooldown` or `all_offered` is " +
				"seats declining it.",
		},

		// ---- a busy seat's router ------------------------------------
		{
			Name: SeatWakesRouted, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"outcome", "rule"},
			Shows: "What the router of a seat whose executor run holds it " +
				"decided for each wake reaching the seat, once per wake and job " +
				"(ADR-3065, ADR-0169): `joined` when it handed the " +
				"wake to the run, `refused` when the run's record took no " +
				"more, and `left_queued` when it waits on the inbox; and " +
				"below the seat's cap, `waited` for each " +
				"wake set aside behind the run it relates to, by a " +
				"seat that decides what it takes on, or until there is room " +
				"for its run (whatever else was counted " +
				"of it, and again each time the seat weighs it and lets it wait), " +
				"and `started` for each related to no " +
				"run, which starts a turn beside them. `rule` names what decided: " +
				"for a comment on the run's work or an event about it, whoever caused it, its " +
				"`conversation`, `work_item`, `read` (another conversation " +
				"the run read a message of), `wrote` (a " +
				"record the run created or wrote) or `commit` (a check that " +
				"failed on a commit the run's box made); `lead` for a message a lead of " +
				"the seat put to it about none of its runs' work; `intake_same_work` " +
				"for one of a conversation the seat gave the run, which a seat set to " +
				"`sandbox.concurrency: auto` may do with new work; `handed_over` for " +
				"one another of the seat's runs gave the run as it ended; what kept any " +
				"from the run: `paused` while the seat or its " +
				"company is, `record_closed` for a job that had ended, `wakes_spent` " +
				"past the wakes a job and a turn take, `wake_too_large`, or " +
				"`other_whom` where one of the two works for an outsider who wrote " +
				"an email and the other for somebody else; `run` " +
				"for a wake waiting on a run other than " +
				"by its conversation; for such a seat's other decisions " +
				"on new work, `intake_now`, " +
				"`intake_finish_first` or `intake_save_usage`, `intake_failed` for " +
				"one it could not make, whose work starts, `intake_due` for work " +
				"started unasked because every run it waited on has stopped, or " +
				"because it came back once let start, and " +
				"`intake_spent` for work left waiting unasked past sixteen " +
				"decisions beside the same runs; `room` for a wake waiting for " +
				"room on the node, `quota` for one waiting for room in the " +
				"quota of its box's namespace, `sealed` for one whose " +
				"conversation's sealed box could not be restored yet and " +
				"`email` for an email's while email is off or whoever wrote can't be " +
				"told, where the seat may have no run at all; or `none`. `wakes_spent` climbing " +
				"is a seat whose runs are written to faster than they read, and " +
				"`intake_failed` climbing one whose `intake` chain is failing. The " +
				"`seat_wake_left_queued`, `seat_wake_aside` and `seat_intake_decided` " +
				"lines name the reason.",
		},
		{
			Name: SeatRunCalls, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"tool", "outcome"},
			Shows: "What became of each call an executor's run made to the tools " +
				"for the runs in flight around it (ADR-0176), by `tool` (the " +
				"run tool called, or `wait_answered` for the engine's answer " +
				"to a wait): `listed`, `waited`, " +
				"`resumed` when a wait's run left its seat and the wait was " +
				"answered, `failed` when a store or the publish failed, or " +
				"`refused_` and the reason (`self`, `unknown_run`, `requester`, " +
				"`not_working`, `cycle`, `caller_done`, `invalid`, `unreachable` " +
				"for a run of another seat, or its sessions, that the caller's " +
				"may not call into a meet). " +
				"`refused_requester` climbing is runs of one seat working for " +
				"different people on the same work. The `seat_run_*` lines name the runs.",
		},
		{
			Name: SeatMeetCalls, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"tool", "outcome"},
			Shows: "What became of each call an executor's run made to the meet " +
				"tools (docs/concepts/meets.md), by `tool` (the meet tool called; " +
				"a speak's wait counts as a wait): `started`, or `not_started` " +
				"when a needed colleague could not join; `sent`; a wait's end: " +
				"`heard`, `other_mail`, `no_message_yet` or `parked`; `left`; " +
				"`put` for an outcome, `done` and `missing` for the answers to one, " +
				"`closed` for a close on whoever was not done; `unread` for one of " +
				"these held up because something said to its caller had not reached " +
				"it; `read`; `failed` when a store or the " +
				"publish failed; or `refused_` and the reason (`unknown_meet`, " +
				"`not_in_meet`, `left`, `closed`, `no_outcome`, `outcome_stands`, " +
				"`budget`, `everyone_waits`, `awaited`, `meets_full`, " +
				"`caller_done`, `apart`, `invalid`). `not_started` climbing is seats " +
				"calling colleagues who are busy, paused or choosing to stay out; " +
				"`closed` against `put`, meets closed before everyone in them was " +
				"done; `refused_budget`, meets " +
				"talking past their 16 messages. The `seat_meet_*` lines name the meet.",
		},

		// ---- the object store's S3 requests ---------------------------
		{
			Name: ObjectsS3Attempts, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"operation", "outcome"},
			Shows: "Every attempt this node's S3 client sent its bucket, by S3 " +
				"`operation` (the API's own name: `HeadObject`, " +
				"`GetObject`, `PutObject`, `CreateMultipartUpload`, " +
				"`UploadPart`, `CompleteMultipartUpload`, " +
				"`AbortMultipartUpload`, `DeleteObject`, `DeleteObjects`, " +
				"`ListObjectsV2`, `ListMultipartUploads`, and S3 Express's " +
				"`CreateSession`) and what the bucket made of it (`outcome`): " +
				"`answered` — served, a success or a refusal such as a missing " +
				"key; `throttled` — asked to slow down (`503 SlowDown`, any " +
				"`429`, MinIO's `SlowDownRead` and `SlowDownWrite`), which cuts " +
				"the node's gate; `failed` — any other answer: a server error " +
				"that is no throttle, or a status no request expects, such as a " +
				"redirect to another region; `unreached` — no answer at all: a " +
				"connection refused or reset, a name that did not resolve, a TLS " +
				"failure, or an attempt never sent because its S3 Express " +
				"session could not be had; `stalled` — the bucket stopped " +
				"moving the attempt for a minute: took no more of its body, " +
				"acknowledged none of it at the node's socket and sent none of " +
				"its answer, so the request was given up; `ended` — the " +
				"attempt's own deadline or its caller ended it in flight. An " +
				"operation's RETRIES are " +
				"this counter's total for it, less the count of " +
				"`crewlet.objects.s3.request.attempts` for it, plus that " +
				"histogram's `unsent` count for it. `throttled` rising is the " +
				"fleet over the bucket's rate for the prefix (S3 serves 5 500 " +
				"reads and 3 500 writes a second a prefix); `failed` the " +
				"bucket's own fault; `unreached` the network or the endpoint.",
		},
		{
			Name: ObjectsS3GateLimit, Kind: KindGauge, Unit: UnitCount,
			Shows: "How many attempts this node's S3 client lets its bucket " +
				"hold at once while a throttle holds it back — seven tenths of " +
				"the most the node had out at once when the bucket last " +
				"throttled it, one more each round of answers — and zero while " +
				"nothing does: the gate lifts a minute after the bucket's last " +
				"throttle. Above zero for long is a fleet held over the " +
				"prefix's rate; every request of the node — git syncs, the " +
				"collector, backups, people's files — shares what it allows.",
		},
		{
			Name: ObjectsS3GateWaiting, Kind: KindGauge, Unit: UnitCount,
			Shows: "Attempts of this node's S3 client waiting in line for the " +
				"gate, first come first served: what a throttle is costing the " +
				"node now. High while `crewlet.objects.s3.gate.limit` stays low " +
				"is a node sending more than the prefix will take from it — its " +
				"requests wait rather than fail, until their own deadlines.",
		},
		{
			Name: ObjectsS3RequestAttempts, Kind: KindHistogram, Unit: UnitCount,
			Attributes: []string{"operation", "outcome"},
			Shows: "How many attempts each request of this node's S3 client " +
				"took, observed once as it ends, by `operation` and how it " +
				"ended (`outcome`): `answered` — the bucket's final answer, a " +
				"success or a refusal; `given_up` — the bucket answered nothing " +
				"but failures (server errors that are no throttle, or no answer " +
				"at all) from the first to a bound drawn for it between forty " +
				"seconds and a minute after it, or stopped moving one of its " +
				"attempts for a minute (`stalled` on the attempts counter), so " +
				"the request was not asked again and its caller was told the " +
				"bucket's last answer; " +
				"`ended` — its deadline or its caller ended it after at least " +
				"one attempt, one still throttled among them; `unsent` — it " +
				"ended before its first attempt, observed at zero: its deadline " +
				"or its caller ended it while it waited at the gate (the gate " +
				"starving the node's requests), or it was refused before " +
				"sending; `failed` — a failure asking again cannot change, such " +
				"as a certificate the node does not trust, or an S3 Express " +
				"session that could not be had for it. Nothing counts a " +
				"request's attempts but its deadline and that bound, so the " +
				"tail is how long the bucket made requests wait: a p95 above " +
				"one is a bucket throttling or failing, and `given_up` above " +
				"zero is a bucket that failed every attempt for most of a " +
				"minute, or held one for a whole minute without moving it.",
		},

		// ---- the code sandbox -----------------------------------------
		{
			Name: ExecutorSpoolWait, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: []string{"outcome"},
			Shows: "How long each final take of an executor run's session " +
				"waited for room to spool it on this engine process, before " +
				"it held anything else, by `outcome`: `taken`, it got its " +
				"room (at once unless other final takes held it: saves never " +
				"wait, are not counted here, and leave a final take its " +
				"room); `refused`, the room stayed full for the whole " +
				"minute, so the take kept nothing, stamped its capture " +
				"refused as `no_spool_room`, and the turn's next launch " +
				"continues its newest kept capture and says so " +
				"(`crewlet.executor.session.not_continued`), logged as " +
				"`executor_session_not_kept` with `waited_seconds`, `bytes`, " +
				"`room_bytes` and `others_held_bytes` (a standby's refusal " +
				"counts too, logged at info, and costs nothing unless the " +
				"read it stands by for fails); `ended`, the take's " +
				"own time ran out first. `refused` above zero beside short " +
				"`taken` waits is a room (481.17 MiB, five takes' spools at the " +
				"sealed bound) too small for the takes that end at once on " +
				"the node; beside a `taken` tail of tens of seconds, a store " +
				"uploading too slowly for the minute. Both are engine " +
				"constants, not settings: report it with both readings. A " +
				"take whose session store found no room to rebuild in the " +
				"process's rebuild room (800 MiB) within the minute is " +
				"refused as `no_spool_room` too, and is not a wait here.",
		},
		{
			Name: ExecutorBoxRoomWait, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: []string{"place", "outcome"},
			Shows: "How long each run of this node waited for room to start, " +
				"by `place`: `node`, the memory and processors it needs of the " +
				"node's machine (deployment's \"The boxes' line\"); `quota`, " +
				"its box's pod in the quota of the boxes' namespace, which the " +
				"company's nodes share. A run whose box is made anywhere else " +
				"is not counted. By `outcome`: `admitted`, from the message it " +
				"starts on, at once where it fit; `ended`, the launch was " +
				"stopped or the node stopped while it waited. A turn that " +
				"launches again on the node's machine, or needs more of it " +
				"than it was given, is counted once more for that launch. A " +
				"long `admitted` tail is more work than room: at `node`, give " +
				"it more memory or processors, raise `node.boxes` where that " +
				"sets less than it has, or add a node; at `quota`, raise the " +
				"quota. A message that waits is logged as " +
				"`sandbox_turn_waits_for_room` and a launch as " +
				"`sandbox_launch_waits_for_room`, with what the run needs, " +
				"what is held and the room there is, and a message that waits " +
				"for the quota as `sandbox_turn_waits_for_quota`, with what it " +
				"is short of.",
		},
		{
			Name: ExecutorBoxRoomMemory, Kind: KindGauge, Unit: UnitBytes,
			Attributes: nil,
			Shows: "Bytes of memory held for the runs in boxes on this node's " +
				"machine, each what it may need at most, from its turn's start " +
				"until its job is over. A paused box holds none. At the room " +
				"the node has (logged as `engine_box_room` when it starts) for " +
				"long, with `crewlet.executor.box_room.wait` counting, is a " +
				"node short of memory for its runs.",
		},
		{
			Name: ExecutorBoxRoomCores, Kind: KindGauge, Unit: UnitCount,
			Attributes: nil,
			Shows: "Processors held for the runs in boxes on this node's " +
				"machine, each what its agent's last runs used on average, for " +
				"as long as it holds its memory. At the room the node has for " +
				"long, with `crewlet.executor.box_room.wait` counting, is a " +
				"node short of processors for its runs.",
		},
		{
			Name: ExecutorBoxRoomCorrected, Kind: KindCounter, Unit: UnitBytes,
			Attributes: nil,
			Shows: "Bytes a recount of this node's box budget from its runs' " +
				"records corrected: room held for a job no record names, or " +
				"none for one at work, logged as " +
				"`sandbox_box_budget_corrected`. Above zero is a job whose " +
				"end missed giving its room back: report it with the log line.",
		},
		{
			Name: ExecutorReadingsDropped, Kind: KindCounter, Unit: UnitCount,
			Attributes: nil,
			Shows: "Readings of its runs this node let go because, charged " +
				"what each holds after its read, they held more than the " +
				"budget its memory lines size: the least recently advanced " +
				"until the rest fit, or one that alone holds past it " +
				"(`sandbox_reading_dropped`). That run's collection reads its " +
				"event stream from the first byte rather than going on from " +
				"the reading, so it is slower, never wrong. Steadily above " +
				"zero is a node whose runs' readings hold more than its memory " +
				"sizes them for: give it more memory.",
		},
		{
			Name: ExecutorReadingsCountsOverBudget, Kind: KindCounter, Unit: UnitCount,
			Attributes: nil,
			Shows: "Times the counts of this node's capped runs alone came to " +
				"hold more than the budget of its readings of its runs " +
				"(`sandbox_reading_counts_over_budget`): a count is never let " +
				"go while its run works, so the node then holds more than it " +
				"sized. Above zero is a node whose runs' caps are large for its " +
				"memory: give it more, or lower the caps " +
				"(`reading_counts_over_budget`).",
		},
		{
			Name: ExecutorNextTurnBox, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"outcome", "reason"},
			Shows: "Launches of a conversation's next turn continuing its last " +
				"turn's session, by the box they ran in: `outcome` `in_place`, " +
				"the box the last turn left, kept where it ran, with no `reason`; " +
				"`recreated`, that box with its container made again over its home " +
				"(the runtime had lost it or refused its start); `restored`, one " +
				"restored from its archived box; `fresh`, a new box on a fresh " +
				"checkout, by `reason`: `not_kept` (none was: its cell keeps none, " +
				"as `kubernetes` with no `storage_class`, its keep was refused, it " +
				"was released with its session, or its record went without " +
				"saying why), `taken` (another turn took it first, and may have " +
				"kept it since), `elsewhere` (kept on another node), `gone` (its home " +
				"left this node's disk, alone or with the whole volume, or a kubernetes home's claim was deleted " +
				"outside the engine), `unknown_host` (no record here, and a " +
				"node applying the executor log, mid rolling upgrade, reads no " +
				"end naming the keeping node), `mismatch` (its harness, cell, " +
				"image or setup changed), `evicted` (the node's kept-box budget " +
				"or free disk, or a kubernetes namespace's claim quota), `aged` (past seven days), `failed` (logged as " +
				"`sandbox_kept_take_failed`), `archive_missing` (its sealed home could " +
				"not be read back whole), " +
				"`too_large` (it sealed past 1,280 MiB), `archive_off` (kept on " +
				"another node, and the object store is not s3), or kept on another node, asked to seal it, and " +
				"`keeper_refused` or `keeper_gone` (no engine runs on that " +
				"node and none is starting), " +
				"`setup_unknown` (its last launch's listing of what its setup left " +
				"in its harness's shared memory is unknown), " +
				"`claim_unreachable` (a kubernetes home whose claim no pod could " +
				"mount within the take's wait), `unstartable` (three launches in " +
				"a row failed in it), or `unanswered` (what holds it did not answer for 15 minutes, for a turn " +
				"whose messages cannot wait: a meet's start, or a turn that resumed). Mostly " +
				"`evicted` is a node whose `kept_boxes_max_bytes`, or a namespace " +
				"whose claim quota, is too small for its conversations.",
		},
		{
			Name: ExecutorBoxArchiveBytes, Kind: KindHistogram, Unit: UnitBytes,
			Attributes: []string{"base"},
			Shows: "The sealed size of each box this node archived when it left " +
				"the node's kept-box budget, for its conversation's next turn on " +
				"whichever node runs it, by `base`: `delta`, " +
				"a container box's home against its cached setup, or `whole`. " +
				"Near 1,280 MiB is a seat whose boxes are about to be deleted " +
				"rather than moved (`too_large`): keep build outputs out of the " +
				"home, or let the turn rebuild them.",
		},
		{
			Name: ExecutorBoxArchiveRestore, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: []string{"base"},
			Shows: "How long each restore of an archived box into a new box " +
				"took on this node, from its download's start to the box being " +
				"live, by `base` (`delta` or `whole`). A box at its bound " +
				"restores in about 45 s on two cores; much longer is a slow " +
				"object store or box disk.",
		},
		{
			Name: ExecutorBoxArchiveWait, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: []string{"answer"},
			Shows: "How long a conversation's next turn launched on this node, " +
				"or the check before one while its message waits, waited for the " +
				"node keeping its last turn's box to seal it to move here, by " +
				"`answer`: `sealed` (restored next), `unsealed` (no box to move, " +
				"its reason counted on `crewlet.executor.next_turn.box`), " +
				"`busy`, `returning` (a failed launch was still giving the box back as " +
				"the turn's wait ran out), `later` (the coordination store, the log or " +
				"the object store did not answer the keeper, so the message waits), `refused`, `withdrawn` (the keeper draining or restarting), " +
				"`none` (no answer within the six minutes a launch waits), " +
				"`unserved` (no process of that node serves the ask: gone, or an " +
				"older build) or `unsent`. Near six minutes is a keeper sealing at " +
				"the bound against an object store slower than 22 MB/s.",
		},
		{
			Name: ExecutorKeptBoxesBytes, Kind: KindGauge, Unit: UnitBytes,
			Attributes: nil,
			Shows: "Bytes this node's kept boxes hold on its disk: each box kept " +
				"after its turn for its conversation's next turn, its home and a " +
				"container's writable layer, until a next turn takes it or it is " +
				"released. Held at `providers.sandbox.local.kept_boxes_max_bytes` by " +
				"evicting the longest idle.",
		},
		{
			Name: ExecutorSpoolHeldBytes, Kind: KindGauge, Unit: UnitBytes,
			Attributes: nil,
			Shows: "Bytes this engine process's executor-session spools hold " +
				"of the room they share (481.17 MiB): each save's and final " +
				"take's, from before its pack until its upload ends, its " +
				"sealed spool's at the sealed bound while it packs and its " +
				"archive's counted size after, beside its scrub's spool's " +
				"until the scrub ends. Near the room for long is a node whose takes outrun " +
				"its uploads, where `crewlet.executor.spool.wait` starts " +
				"counting `refused`; above zero with no run ending or saving " +
				"on the node is a spool never given back. The session stores " +
				"its takes rebuild take a room of their own beside it " +
				"(800 MiB), which this does not count.",
		},
		{
			Name: ExecutorSessionNotContinued, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"reason", "instead", "summary"},
			Shows: "Collected executor launches that did not continue the " +
				"newest session their turn or conversation left, counted " +
				"once per launch where its record is published, by " +
				"`reason` (the loss: `too_large`, `keep_failed`, " +
				"`no_spool_room`, `store_refused`, `log_refused`, " +
				"`capture_late`, `release_floor`, `box_refused`, " +
				"`restore_failed`, `box_lost`, `unstated`, and the deliberate " +
				"`context_exhausted`, `request_refused`, `resume_refused`, " +
				"`resume_unstarted`, " +
				"`roots_withheld`, `history_too_large`, " +
				"`harness_changed`, `budget_floor`, `entry_changed`, `node_memory`), " +
				"`instead` " +
				"(`fresh`, a session of its " +
				"own; `older`, an older one) and `summary`, what the brief the run read " +
				"handed of the lost session's newest compaction summary (`handed`; " +
				"`none`, none kept, or none newer than the older session it continues; " +
				"`unread`, kept and not read, which the launch's " +
				"`executor_session_summary_unhanded` line says why of). Every launch that had a session " +
				"to continue is also an event of the `session_carry` " +
				"objective, bad for every reason but the deliberate ones. A " +
				"rising fault is read beside the launch's " +
				"`executor_session_not_continued` and the capture's " +
				"`executor_session_not_kept` lines, which name it.",
		},
		{
			Name: ExecutorSessionHoldings, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"harness", "outcome", "reason"},
			Shows: "Readings of the session of a run cut off, made for the run that " +
				"continues it: which of the calls past its last save point the " +
				"session holds, so that only the others are told again. By the " +
				"`harness` that wrote it and `outcome`: `held`, every call it was " +
				"asked about; `part`, some or none; and, where every call is told " +
				"again, `unknown_form`, a kind of record or a field this build does " +
				"not know; `cannot_tell`, a shape its harness's resume is not known " +
				"to send one way, which `reason` names; `unread`, any other reason. Each logs " +
				"`executor_session_holdings_read` or `executor_session_holdings_unread`, " +
				"which names why. `unknown_form` rising for one harness is a release " +
				"that writes something new.",
		},
		{
			Name: ExecutorResumeShort, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"harness"},
			Shows: "Runs that continued a session and whose first request held under " +
				"three quarters of the tokens the session's last request had " +
				"carried, with no compaction between, for Claude Code alone. An " +
				"alarm, never a proof: it sees only a loss of more than a quarter " +
				"of a session, so a note, a message or a tool's answer left out " +
				"never shows here unless it alone is that much, as one large call " +
				"with no result can be, and a model that drops its earlier " +
				"thinking, or counts the same words otherwise, can raise it with " +
				"nothing lost. " +
				"Rising with a new release is a resume to look at: each logs " +
				"`sandbox_resume_short` with the release and both sizes.",
		},
		{
			Name: ExecutorSpendGaps, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"kind", "harness"},
			Shows: "Launches whose spend this node published short of what they spent, by `kind` " +
				"(`unknown`, no figure: the launch counts zero; `cut`, the figure is a lower bound) and " +
				"`harness`. Either kind raises `spend_unread`, unless the run's own stop or a message to it " +
				"made the gap; a `cut` draws as \"at least\" its figure. " +
				"The launch's record names which read fell short in `spend_gap_why`. " +
				"Rising for one harness is a release whose usage this build does not read.",
		},
		{
			Name: ExecutorSubagentGaps, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"kind", "harness"},
			Shows: "Launches this node published that ended without a sub-agent's answer reaching their " +
				"main agent, by `kind` (`cut`; `unknown`, the records that would say were not read) and " +
				"`harness`: the launch's report says its answer is not the whole of its work. Rising for " +
				"one harness is runs ended at their deadline or cap with sub-agents still working.",
		},
		{
			Name: ExecutorCollectWithheld, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"piece", "reason"},
			Shows: "Pieces of a run's box this node's reads of it refused or did not " +
				"show, by `piece` (`error_stream`, the end a failure and a transcript " +
				"show; `event_stream`; `whole_piece`, the result, report, session " +
				"record or another file read whole; `session_record`, a harness's " +
				"record walked for its notes and newest summary; `request_record`, a " +
				"harness's own record of its agent steps, counted against the turn cap) and `reason` " +
				"(`bound`, the error stream's read ran out of time first; `refused`, the redaction " +
				"stream refused the text; `changed`, the file was cut or written over " +
				"while it was read, or read short; `grown`, a file read whole grew " +
				"meanwhile; `too_large`, past the whole-read cap; `not_regular`; " +
				"`unreachable`, a path that leads out of the box or into the engine's own directory, loops or is closed by its permissions; " +
				"`unsettled`, a stream still being written whose redaction had settled " +
				"too little to show its end; `unreached`, a record the run's own script " +
				"ended before reading). The " +
				"failure or transcript says each, never quoting the piece. `bound` " +
				"rising is boxes or redaction slower than a collection's room; " +
				"`changed` or `grown` above zero is something in a box still writing " +
				"after its job ended.",
		},
		{
			Name: ExecutorSessionTrimmed, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"harness", "whole"},
			Shows: "Executor session captures kept trimmed, by the `harness` " +
				"that wrote them and why the `whole` archive its pack kept beside " +
				"the trimmed one was not kept instead (`bound`, a take at the " +
				"text bound; `text`, its text not provably within 48 MiB; " +
				"`size`, past 94 MiB; `plain`, cut past 256 MiB of plaintext; " +
				"`room` or `counter`, the box's room or count failed; " +
				"`unsaid`, its box said nothing this build reads): a pack past " +
				"a kept session's bound (256 MiB " +
				"of plaintext, or 48 MiB packed) kept only what the harness's " +
				"resume loads, leaving out history from before its newest " +
				"compaction that the resume does not read, so Sessions and the " +
				"seat's session reads no longer show it. Counted once a capture " +
				"lands; each take of one logs `executor_session_trimmed` with the " +
				"bytes before the cut and kept. A trim is a keep, not a loss: a " +
				"session still past the bound once trimmed is counted by " +
				"`crewlet.executor.session.not_continued` as `too_large`. A " +
				"steady rate is long sessions working as designed; one harness " +
				"rising alone is its sessions growing faster between compactions.",
		},
		{
			Name: ExecutorSessionCarryFallback, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"harness", "reason"},
			Shows: "Takes at the kept bound whose scrub refused, as more than " +
				"48 MiB of text, the whole archive a pack kept beside a trimmed " +
				"one after its box had held that text within the bound, by the " +
				"`harness` that wrote it and `reason`: `fell_back`, the take " +
				"priced the trimmed archive's scrub at the read and scrub paces " +
				"it measured of the whole one's, found its time left held it, " +
				"and kept the trimmed archive (counted trimmed too, `whole` " +
				"`text`); `no_time`, its time left did not, and the take was " +
				"refused as before (`crewlet.executor.session.not_continued` " +
				"`too_large`); `overran`, the trimmed archive's scrub was still " +
				"running at the take's deadline, which ended it as any take; " +
				"`refused`, the trimmed archive failed otherwise (moved since " +
				"the take sized it, or its scrub refused it), and the take was " +
				"refused with that error, which the log line carries. " +
				"Each logs `executor_session_carry_fallback` with the box's " +
				"room, the text found, both paces, the trimmed archive's need " +
				"and the time left. Any count is the box's estimate of a " +
				"session's text proved wrong: report it with the log line.",
		},
		{
			Name: ExecutorHomeCuts, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"reason"},
			Shows: "Builds of a container box's cached home that cached fewer " +
				"setup steps than they were given, counted once per build, " +
				"by `reason`: `outside_home`, a step changed the box outside " +
				"its home (a package installed system-wide), so it and every " +
				"later step run in each box; `credential`, the build left a " +
				"value the launch hands the box as a credential, which it " +
				"was never handed, so nothing of the seat's setup is cached. " +
				"Each is kept with its key, so a steady rate is new setups or " +
				"images, not the same one retried. The " +
				"`local_sandbox_home_cut` and `local_sandbox_home_refused` " +
				"lines name the seat, the step and the paths.",
		},
		{
			Name: AuxiliaryDeclined, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"pass", "reason"},
			Shows: "Optional auxiliary passes the token budget's gate declined " +
				"to start, by `pass` (`advisor`, the Advisor's model pass) and " +
				"`reason` (`budget_unknown`: the company's counter could not " +
				"be read, so the pass did not start rather than spend against " +
				"a ceiling nobody could read). A full window is refused by the " +
				"pass's own tool loop instead. The pass runs again at its next " +
				"cycle; any count is the coordination store unreachable from " +
				"this node.",
		},
		{
			Name: UsageSpendDaysFolded, Kind: KindCounter, Unit: UnitCount,
			Shows: "Spend records charged on more budget days than the longest " +
				"window covers, whose oldest days were folded into one: the " +
				"newest days stay exact, and the spend of the folded days " +
				"counts in the newest of them rather than its own (ADR-0020). " +
				"Only a phase charging for over a month can, so expected " +
				"zero; any count names a phase that ran that long.",
		},

		// ---- a turn's prefetch ------------------------------------------
		{
			Name: PrefetchSystemsLate, Kind: KindCounter, Unit: UnitCount,
			Shows: "Turns whose prompt did not list the systems their work " +
				"names because this node's read of the company's atlas missed " +
				"its deadline: the prompt says so in one line and the seat " +
				"reads the atlas with its tools. Each of the read's store " +
				"reads is bounded on its own and a late one is left out, and " +
				"the deadline is the settings' read and every wave of them at " +
				"their bounds, so a rise is a coordination store that stopped " +
				"answering, not one that was slow. The " +
				"`prefetch_systems_late` line names the seat.",
		},
		// ---- the node's answer budget ------------------------------------
		{
			Name: QueueAnswerWait, Kind: KindHistogram, Unit: UnitMilliseconds,
			Attributes: []string{"answer", "outcome"},
			Shows: "How long each payload answer this engine process built " +
				"for a peer waited for its weight of the node's answer budget " +
				"(256 MiB, every payload answer on the node sharing it, in " +
				"arrival order), and every collection of a run's box, by " +
				"`answer` (`box_read`, `history`, `replay`, " +
				"`live_relay`, `bridge`, `tail`, `codesearch`, " +
				"`search_slice`, `mcp_check`, `estate`, `browser_view`) and " +
				"`outcome`: `admitted`, at once or after waiting; `ended`, " +
				"its asker's wait or its own " +
				"ran out first, so it answered that the budget was full (or " +
				"nothing). A p95 climbing beside `held_bytes` near the budget " +
				"is a node answering more payload at once than its memory " +
				"keeps for answers; `ended` above zero is answers refused for it. " +
				"The budget is an engine constant: report it with both readings.",
		},
		{
			Name: FollowStepsPending, Kind: KindGauge, Unit: UnitCount,
			Attributes: nil,
			Shows: "Steps of the last config apply on this node (the tracker's " +
				"roster and projects, the knowledge containers, the unit and " +
				"auto-join rooms, the founder's invitation) whose write the " +
				"state log refused for now, and the clearing of what removed " +
				"seats, models and servers left where the coordination store " +
				"didn't answer: the reconciler's tick runs each " +
				"again until it lands. Above zero through a broker stall is " +
				"expected; above zero for long is a stall that has not " +
				"cleared, which the `follow_step_pending` line names.",
		},
		{
			Name: QueueAnswerHeldBytes, Kind: KindGauge, Unit: UnitBytes,
			Attributes: nil,
			Shows: "Bytes of the node's answer budget (256 MiB) its payload " +
				"answers and box collections hold now, each at its weight " +
				"from before its read until its reply is written. Near the " +
				"budget for long is a node whose answers wait " +
				"(`crewlet.queue.answers.wait`); above zero with nothing " +
				"answered or collected is a hold never given back.",
		},

		// ---- the live feeds ----------------------------------------------
		{
			Name: QueueFeedGaps, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"cause"},
			Shows: "A live feed of this node (a broadcast subscription: the " +
				"dashboard's projection, a seat router's nudge, a config " +
				"activation's) that missed events, by `cause`: `purged`, a " +
				"restart (`crewlet.queue.feed.restarts`) whose resume point the " +
				"stream no longer held, its age bound or a purge having removed " +
				"what the feed had not delivered, logged as " +
				"`jetstream_feed_purged`; `replaced`, a restart that found the " +
				"stream deleted and created again, which begins at the new " +
				"stream's end, logged as `jetstream_feed_replaced`. Each gap " +
				"re-reads what the feed built (the projection's boot seeds); any " +
				"count is a node whose feed was away longer than the stream " +
				"keeps events, or a stream purged or replaced under it.",
		},
		{
			Name: QueueFeedRestarts, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"cause"},
			Shows: "A live feed of this node that began a new consumer after the " +
				"last event it delivered, the stream replaying what it missed, " +
				"by `cause`: `lost`, the broker stopped serving its consumer " +
				"(reaped after a minute without this node, deleted, or on a " +
				"member that went away), logged as `jetstream_feed_lost` then " +
				"`jetstream_feed_resumed`; `missed`, its consumer counted " +
				"deliveries this node never received, logged as " +
				"`jetstream_feed_missed`. A restart loses nothing the stream " +
				"still holds; a steady rise is a node whose connection to the " +
				"broker keeps dropping.",
		},

		// ---- event instants -----------------------------------------------
		{
			Name: EventInstantsUnmeasured, Kind: KindCounter, Unit: UnitCount,
			Shows: "Event instants this node minted on its own clock rather " +
				"than on the fleet's time: an event the queue stamped at " +
				"publish, or an instant a producer sealed to publish again, " +
				"while the node had no measure of the fleet's clock within 10 " +
				"seconds (before its first after a boot, through a register " +
				"outage, or past that error). Each is off by at most the " +
				"node's own skew, which the `clock_skew` alarm judges; a count " +
				"that keeps rising long after a boot is a node that cannot " +
				"measure.",
		},

		// ---- signed requests ----------------------------------------------
		{
			Name: SignedaskIDsHeld, Kind: KindGauge, Unit: UnitCount,
			Attributes: []string{"channel"},
			Shows: "Ids of signed requests this node holds to refuse a replay, by " +
				"`channel` (`estate`, `code.search`, `code.repair`, `mcp.check`, `live.relay`, " +
				"`seat.steer`, `mcpbridge.open`, `mcpbridge.frame`, " +
				"`assistant.replay`, `assistant.stop`, `fleet.broker`, `fleet.node`, " +
				"`browser.view`, `browser.input`, `sandbox.box_read`, `sandbox.box_read_held`, " +
				"`sandbox.box_archive`, `meet.claim`). Each costs " +
				"about 20 bytes until its window ends, and there is no cap, so " +
				"the count is the channel's request rate times its window: a " +
				"climb with flat traffic is ids held past their window, and a " +
				"channel's count rising with its traffic is the memory it needs.",
		},
		{
			Name: EstateDuplicateBoots, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"node"},
			Shows: "Estate requests this node asked whose answers showed two " +
				"live processes running as one data node id, by `node`: the " +
				"boot a `restarted` answer named was asked, and another boot " +
				"answered that it had restarted too. The request may have run, " +
				"so the asker does not believe the answer, and a write that may " +
				"run only once ends unknown. The `estate_duplicate_boots` line " +
				"names both boots, once per pair. Above zero is a " +
				"misconfiguration: stop one of the two processes.",
		},
		{
			Name: BrokerDuplicateBoots, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"member"},
			Shows: "Fleet broker requests this node asked whose answers showed " +
				"two live processes running as one member's node id, by " +
				"`member`, as `crewlet.estate.duplicate_boots` counts them for " +
				"the estate. The `fleet_broker_duplicate_boots` line names both " +
				"boots, once per pair. Above zero is a misconfiguration: stop " +
				"one of the two processes.",
		},
		{
			Name: AssistantDuplicateBoots, Kind: KindCounter, Unit: UnitCount,
			Attributes: []string{"node"},
			Shows: "Ask Crewlet stops this node asked whose answers showed two " +
				"live processes running as one node id, by `node`, as " +
				"`crewlet.estate.duplicate_boots` counts them for the estate. " +
				"Whether the turn stopped is unknown, so the stop is answered " +
				"unavailable. The `assistant_duplicate_boots` line names both " +
				"boots, once per pair. Above zero is a misconfiguration: stop " +
				"one of the two processes.",
		},
	}
}
