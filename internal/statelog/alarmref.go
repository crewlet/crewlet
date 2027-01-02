package statelog

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/words"
)

// AlarmReference renders the part of docs/reference/alarms.md that changes when
// an alarm does: the table, then which alarms are about a log, a model, an MCP
// server or another node, which a node without `data` judges, which halt work,
// which say all there is to know, and which explain errors. The page commits the
// rest as prose around a marker (internal/reference), so adding an alarm touches
// no file two changes share; TestTheCommittedAlarmProseStatesTheConstants holds
// its cadences.
//
// THE TABLE COMES FIRST, under the page's own "Every alarm" heading, which is
// where the links into the page land.
func AlarmReference() string {
	var b strings.Builder
	b.WriteString("| Alarm | In plain words | What it means | What to do |\n")
	b.WriteString("|---|---|---|---|\n")
	for _, rule := range table {
		// The DETAIL is per-reading and belongs in the log line; what the
		// page carries is what does not change between firings: the
		// owner's words, the condition and the remedy.
		fmt.Fprintf(&b, "| `%s` | **%s.** %s | %s | %s |\n",
			rule.kind, rule.title, rule.person, alarmMeaning[rule.kind], rule.remedy)
	}
	b.WriteString("\n### Alarms about a log, a model or a server\n")
	if perLog := PerLogKinds(); len(perLog) > 0 {
		fmt.Fprintf(&b, perLogNote, saidKinds(perLog))
	}
	if perModel := KindsAbout(AboutModel); len(perModel) > 0 {
		fmt.Fprintf(&b, perModelNote, saidKinds(perModel),
			CredentialNoticeDays, CredentialWarningDays, spoken(LimitWaitingGrace), spoken(UnservedGrace))
	}
	if perServer := KindsAbout(AboutToolServer); len(perServer) > 0 {
		fmt.Fprintf(&b, perServerNote, saidKinds(perServer),
			spoken(MCPOutageGrace), spoken(MCPWaitingGrace), spoken(MCPApprovalGrace))
	}
	if perNode := KindsAbout(AboutNode); len(perNode) > 0 {
		fmt.Fprintf(&b, perNodeNote, saidKinds(perNode),
			spokenDays(coord.OverdueKept), spoken(NodeGoneGrace), NodeStartTries, spokenDays(coord.StoppedKept),
			spoken(NodeRemovalGrace))
	}
	fmt.Fprintf(&b, localNote, saidKinds(LocalKinds()))
	fmt.Fprintf(&b, haltsNote, saidKinds(kindsWhere(func(r rule) bool { return r.halts })))
	fmt.Fprintf(&b, knownNote, saidKinds(kindsWhere(func(r rule) bool { return r.known })))
	fmt.Fprintf(&b, explainsNote, saidKinds(EnvironmentKinds()))
	for _, r := range table {
		if len(r.explains) > 0 {
			fmt.Fprintf(&b, "- `%s`: %s\n", r.kind, saidKinds(r.explains))
		}
	}
	return b.String()
}

// saidKinds is names as the reference lists them: each in backticks, joined.
func saidKinds[K ~string](kinds []K) string {
	named := make([]words.Said, len(kinds))
	for i, kind := range kinds {
		named[i] = words.Said("`" + string(kind) + "`")
	}
	return words.And(named)
}

// alarmMeaning is the condition in an operator's words.
//
// Separate from the rule's own closure because the closure is arithmetic and
// this is prose: "apply.lag.seconds > StallGrace" is precise and says nothing
// to somebody who has just been paged.
var alarmMeaning = map[Kind]string{
	KindApplyLag: "This node is more than a minute behind the log. Being " +
		"behind does not take its copy out of service; a position that stops " +
		"moving does. A log `log_stopped` judges is left out, raised or not.",
	KindLogStopped: "This node stopped applying a log at a record or a stream it " +
		"cannot go past, and only somebody can end that. Or its applier has kept " +
		"failing for " + spoken(ApplyRetryBudget) + ", or the node could not open its " +
		"replicated database again after replacing it: both are tried again, and the alarm ends " +
		"with the try that succeeds. It is raised within a " +
		"heartbeat, one alarm naming every such log with why. A shutdown " +
		"and a snapshot install do not raise it, nor does a log a peer re-anchored: " +
		"this node adopts that peer's snapshot by itself. The alarm is raised only " +
		"where that needs somebody: this node's rows hold what nobody gave up and no peer is " +
		"known to hold, the peer is gone, its own snapshots are held " +
		"up or do not fit this node, peers have said for an hour that one is coming " +
		"and offered none, or this node could not install one, or it has failed for " +
		"more than a minute to find out whether one is coming.",
	KindLogTruncated: "A log has ended below rows a data node holds for more than " +
		"a minute, as after a broker restored from an older copy. No rows were " +
		"deleted. A node with such rows refuses the log's reads and writes, every " +
		"other data node its writes, and each raises this, naming the node whose rows " +
		"reach furthest, until somebody chooses which history to keep. On the usage " +
		"days' log, where each node keeps its own copy, only a node with such rows " +
		"does. A node that also stopped " +
		"applying the log raises `log_stopped` instead.",
	KindReadRefusals: "Reads of a log at one level have been refused for something " +
		"other than ordinary lag, the first and the last more than a heartbeat apart, " +
		"and none was served in between. The detail says since when, how many and with " +
		"which code. It clears at the next such read served, or an hour after the last " +
		"refused one, when nobody reads any more: that is not a repair. A read of " +
		"something else does not clear reads refused over a record the node cannot " +
		"decode. A read refused " +
		"over what `log_stopped` or `log_truncated` judges is not counted, whether " +
		"that alarm is raised or holds off.",
	KindBarrierSlow: "The read barrier (the append every linearizable read " +
		"waits on) is spending a quarter of the whole read budget.",
	KindLogHeadroom: "A log is within a tenth of the byte ceiling its " +
		"ordinary writes are held to. One alarm names every such log, " +
		"leading with the one with the least room. A full log refuses writes " +
		"rather than dropping records; on every log that claims identity " +
		"(Worklet's, Doclet's, the identity estate's, the artifacts log's, the " +
		"artifact datastore's, Ask Crewlet's, Chatlet's, the executor log's and " +
		"the code log's) an eviction still lands in the gate reserve above that " +
		"ceiling.",
	KindBackupAge: "The newest verified backup covering a log is older than " +
		"the policy asks for, or the log is and none covers it, or every one " +
		"is from before the log was re-anchored. The trim " +
		"does not advance that log either way. One alarm names every such " +
		"log, leading with the one whose backup is missing or oldest, and a " +
		"log it names whose trim the backup term is holding past its replay " +
		"window raises no `trim_blocked` of its own.",
	KindTrimBlocked: "A log's trim has not run, or has run without removing " +
		"what it may remove, for " + spoken(TrimStuckAfter) + " (five ticks) as far as this node has " +
		"seen, and the line says why this node does not run it. Or the trim " +
		"has been blocked for longer than its " +
		"`min_age` replay window plus one trim tick, and the log is keeping " +
		"records older than that window, so it is holding what a working trim " +
		"would have removed and growing toward its ceiling. One alarm names " +
		"every such log and the term holding each, leading with the one held " +
		"longest; a log the backup term holds while `backup_age` names it is " +
		"named there instead. A young fleet blocked on its first backup or " +
		"snapshot donors does not raise it: nothing in its log is past the " +
		"window yet.",
	KindDeferredOld: "This node has been holding a record it cannot apply on " +
		"a log for longer than the thirty-minute deferral grace. One alarm " +
		"names every log that is, leading with the one held longest. The " +
		"node no longer serves its copy of each log named: what the estate " +
		"routes to that log is answered by the other data nodes, and every " +
		"other log's copy keeps serving here. The identity log is the one " +
		"whose requests are not all routed: what this node answers from its " +
		"own identity rows — the sign-ins, sessions and tokens of anybody the " +
		"held record may be about, and every directory decision — has " +
		"answered 503 here since the record was held, and goes on doing so " +
		"until this node can read it.",
	KindFloorUnknown: "This node has been unable to read a log's trim floor " +
		"for four heartbeats, so every read of that log here refuses. One " +
		"alarm names every such log, which is every log at once when " +
		"coordination is what cannot be reached. A log a peer re-anchored is " +
		"left out while `log_stopped` judges it, raised or not, unless its " +
		"floor cannot be read at all.",
	KindSearchSlow: "Interactive search is over its target. The corpus has " +
		"outgrown what one node's share of it can scan in the budget.",
	KindSearchScoped: "Searches are being answered over part of the corpus " +
		"because a node did not answer its bucket range, or its copy of what it " +
		"scans is out of service.",
	KindHistoryPartial: "Fleet history reads (turns, traces, the event log) " +
		"are being answered without every data node, because one did not " +
		"answer inside the fleet read budget.",
	KindRecordsGated: "An apply gate dropped a record. A gated record is " +
		"recoverable by nothing.",
	KindRecordsMalformed: "A record breaks a rule of its own log, so its writer " +
		"refused it or every node leaves out what it says: a session, a follow-up, " +
		"a part of how a turn ended. A malformed record is recoverable by nothing.",
	KindFeedUnreadable: "A change record no build on this node can read. It is " +
		"handed back for a node that can, with a backoff, and dead-lettered once " +
		"it is an hour old, so its wake waits until a build that reads it runs.",
	KindFeedDeadLettered: "A log's wake feed holds a dead letter: a record no node " +
		"could read in the hour it was handed back — a roll that outlasted the " +
		"hour, a key no node holds, or a record no build translates — kept whole " +
		"in `CREWLET_DLQ`. Each is a wake nobody has had. The first node whose feed " +
		"starts able to read an entry derives its wake and drops it; an operator " +
		"can discard one whose wake they have decided to lose; one nothing replays " +
		"or discards expires after `stream.event_retention_hours`, and its wake " +
		"with it. One alarm names every such log, leading with the one whose " +
		"oldest entry expires soonest.",
	KindInboundDeadLettered: "The notification service's inbound group holds a " +
		"delivery no node handled: a wake whose record a newer build wrote, which " +
		"the older nodes of a roll passed round until its deliveries were spent, or " +
		"one a node that shed or stopped handed back last — kept whole in " +
		"`CREWLET_DLQ`. Each is a wake nobody has had. Every node that reads an entry " +
		"delivers its wake and drops it, one already running within a few seconds of " +
		"its keep; one no node delivers expires after `stream.event_retention_hours`, " +
		"and its wake with it.",
	KindFeedStopped: "A change feed on this node has held no consumer for " +
		"longer than the one-minute stall grace, so this node publishes no " +
		"wake from it. It opens its group again on its own and is handed every " +
		"record the group has not acknowledged, so the wakes are late rather " +
		"than lost; on a single data node nobody in the company is woken until " +
		"it does. One alarm names every feed that is down, with its cause.",
	KindVolumeLow: "A volume holding this node's databases has less free space " +
		"than the next restore, vacuum or snapshot needs for a second copy and for " +
		"the write-ahead log a copy holds back there while it runs, or could not " +
		"be measured at all. The alarm names the volume. Once raised it stands " +
		"until the volume has room for that copy and a quarter of the store " +
		"besides, so free space hovering at the line is one alarm rather than one " +
		"every few minutes.",
	KindWALLarge: "The write-ahead log has grown past a gibibyte, which means " +
		"a checkpoint is not happening: a backup's or a snapshot's copy holds it " +
		"back for the copy's run, which the alarm names, and anything else " +
		"holding it is a reader holding a snapshot open.",
	KindPoolStarved: "Callers are queuing for a database connection before " +
		"their query starts.",
	KindCensusDrift: "A log is taking more than twice the linearizable reads " +
		"its census allows, so every sizing decision under it is stale. The " +
		"census is the rate its domain declares for each agent seat, counting " +
		"at least one seat, plus what the object store's collector reads on " +
		"its own schedule, plus, on the code log whether or not the company " +
		"hosts code now, the git reads its ceiling was sized for: a tenth of " +
		"it in barriers over the trim's min_age. That rate is 125 a day for " +
		"the tracker, the knowledge base, Gitlet, the artifacts and " +
		"their datastore, 120 for chat, 150 for the executor log, and none for " +
		"the identity estate and Ask Crewlet.",
	KindLogCeilingShort: "At the rate this log took in over the last day, " +
		"its byte ceiling holds less than the `min_age` window the trim " +
		"keeps, so it will fill and refuse writes with every trim term " +
		"satisfied.",
	KindObjectsMissing: "Some of the company's files cannot be read: the " +
		"collector's last audit asked the object store for every file's bytes, " +
		"and some were not there, or were there at the wrong size, under the " +
		"wrong digest or as nothing the store can read, or the store failed to " +
		"answer for them twice while it answered for the rest. Those files " +
		"cannot be downloaded or read until they are restored, or the store " +
		"serves them again.",
	KindObjectStoreShared: "The collector of another company works in the object store that this company's " +
		"files are in: one whose settings name the same bucket and prefix, or a copy of this one that was " +
		"started from its disks. Each finds marks there that it didn't leave, so neither deletes anything: " +
		"it would take the other's files for its own leftovers. Raised by the node that holds the object " +
		"collector's duty, and gone a few hours after one of them has left.",
	KindFilesLeftBehind: "The company's files were moved out of the broker's own bucket, and what they left there " +
		"was to be deleted a day later. " + spoken(FilesLeftAlarmAfter) + " past that time it is still there, so what keeps " +
		"it doesn't go by itself. The alarm names it, as `crewlet fleet settings` does. Raised by the node that moves the " +
		"files, and gone once it is deleted or files go there again.",
	KindObjectsBucketNearCeiling: "The fleet's own object bucket on the broker holds " +
		"more than four fifths of the bytes it reserves. A full bucket refuses every " +
		"upload, though nothing else on the broker is affected.",
	KindEmailSpaceNearLimit: "The files of agents' emails take four fifths of the room they " +
		"have, or those of outsiders, or of writers no agent has answered yet, four fifths of the " +
		"part of it that they have. Raised by the node that holds the object collector's duty, " +
		"while the company's agents have email.",
	KindEmailSystemStopped: "A rule or the check stopped an email of a system or a site that the " +
		"company listed, within the last " + spoken(EmailSystemStoppedWindow) + ". Raised by the node " +
		"that holds the object collector's duty, while the settings list a system or a site.",
	KindEmailNotTaken: "The company's agents have email, and for " + spoken(EmailNotTakenAlarm) +
		" none of its servers could take or check one, or had room for a stranger's, or the mail server's name " +
		"has led to none of them, or this mail server has " +
		"turned others away because it can't tell who they are, as behind a load balancer that hides who comes. " +
		"The detail says which tests say no, which networks have the room, or what hides who comes. " +
		"Raised by the mail servers that the name leads to, whatever another one's door does, " +
		"by every one where it leads to none, and by every data node where no live node has the role `mail`. While " +
		"the servers hear different things of where it leads, as DNS servers say it for a while after a change, " +
		"each of them raises it after " + spoken(EmailMovingAlarm) + ". A server whose lock is open raises " +
		"`email_lock_open` instead.",
	KindEmailLockOpen: "A process that opens emails on this mail server got past its lock, as it " +
		"tried before it was given one: it could read a file, start a program or reach the network. " +
		"The detail says which, the Linux it runs on, and in a cluster whose node that is. The server " +
		"takes no email while it stands. " +
		"Raised by the mail server that it is about.",
	KindEmailNotSent: "A mail server of the company sends none of its agents' emails, because a " +
		"test of its DNS servers, its address, its DNS entries or its way out says no, or an email has waited " +
		spoken(EmailLateAlarm) + " for a step that the server could take, or could if its tests let it: " +
		"to be handed to its agent, to be checked, or to be sent. " +
		"One whose step failed here waits until it goes well. " +
		"What waits for a paused agent, for the next try after another mail server said \"later\", " +
		"behind another email to the same domain or for a receiver whose mail server is slow does " +
		"not count, and neither does the time in which email was off. Raised by the mail server " +
		"that it is about, and where none works on emails by each that is meant to. A server for which " +
		"no DNS server says that the mail server's name leads to it says what its tests lack only while " +
		"that leads to no other one that runs, and no server has taken email for " + spoken(EmailNotTakenAlarm) + ".",
	KindHarnessMemoryHeldUp: "What seats' harnesses remembered waits because it cannot be " +
		"applied, and has for a day, or uses four fifths of what may wait: 32 jobs or 8 MiB " +
		"of one seat and harness, or the company's bound, 64 MiB to 251 MiB by its agent " +
		"seats. Past either bound a job's new memory is dropped and its run says so. Or a " +
		"waiting record cannot be read. Raised by the maintenance duty's holder, a data " +
		"node, which reads it every quarter of an hour: with no data node running, nothing " +
		"raises it.",
	KindObjectiveBurn: "A service objective this node measures (publishing, serving a " +
		"document, a frame becoming ready in a viewer's browser, a datastore verdict, " +
		"a committed change reaching the sockets watching it, a wake leaving the " +
		"change feed) is failing fast enough to spend its month's error budget early: " +
		"in both the long and the short window of one of the two burn-rate pairs.",
	KindLLMCredentialExpiring: "A model's credential expires in thirty days or less, " +
		"and more than seven. The expiry is computed from when the credential this node " +
		"resolves was stored and the lifetime its harness declares (a Claude Code " +
		"setup-token lasts a year), because the token itself does not say; " +
		words.ModelsPage + " dates the same value.",
	KindLLMCredentialExpiresSoon: "A model's credential expires in seven days or less. " +
		"It replaces `llm_credential_expiring` for that model.",
	KindLLMSignInRefused: "A model cannot sign in: its latest refusal on any node is " +
		"newer than its latest answer on any node, its credential's computed expiry has " +
		"passed, or nothing signs it in on a node where an agent, Ask Crewlet or the " +
		"Advisor runs on it.",
	KindLLMLimit: "A model sits out a plan limit on at least one node, and no seat has " +
		"waited on it for fifteen minutes. Its seats fall back to the next entry in " +
		"their chain meanwhile.",
	KindLLMLimitWaiting: "A seat has been parked for fifteen minutes or more on a chain " +
		"naming a model that sits out a limit, with nothing to fall back to. It replaces " +
		"`llm_limit` for that model.",
	KindLLMNoServer: "No node can run a model for the agents it names: each that is there and that their " +
		"placement allows is without the program its harness runs as, or without what the box it runs in is " +
		"made with. It names what is missing on which, and clears once one of them has it, or the agents have " +
		"another node to go to. A missing sign-in is `llm_sign_in_refused`, and an agent whose placement " +
		"names no node that is there is said on **Settings › Nodes** alone.",
	KindBoxLineShort: "A harness this node's company runs in boxes on its host resumes its " +
		"largest session at more memory than the node has for those runs, so a session past " +
		"the size that fits starts fresh rather than continuing. It names the harness, that " +
		"size and the memory to add, and clears once the run fits or no seat runs that " +
		"harness on the node's host.",
	KindBoxRoomHeld: "A run on this node has waited more than " + spoken(BoxRoomHeldAlarm) + " to start for " +
		"want of the memory and processors it needs, which the runs at work hold or something else on the " +
		"machine uses. An agent with a run going is not counted, since it is at work. It names how many " +
		"wait, the seat waiting longest and what the first in line is short of, and clears when none has " +
		"waited that long.",
	KindBoxQuotaHeld: "An agent of this node whose boxes are pods has waited more than " + spoken(BoxRoomHeldAlarm) +
		" to start a run, because the quota of the boxes' namespace has no room for another. The company's " +
		"boxes share that quota, whichever node makes them. An agent with a run going is not counted, since it " +
		"is at work. It names how many wait, the seat waiting longest and what the quota is short of, and " +
		"clears when none has waited that long.",
	KindRunHoldTurnedAway: "A run this node launched is held open for work its agent left running, and the engine " +
		"has turned away every report its box made for a whole check interval (two hours unless set otherwise), so " +
		"its agent has not been asked whether to go on. It names how many and the seat longest without a report " +
		"taken, and clears when a report is taken and when the run ends, which it does after three intervals.",
	KindSealedBoxWaits: "A conversation of an agent on this node has waited more than " + spoken(SealedBoxAlarm) +
		" for the box its last turn left, because something its restore needs does not answer, the object store and " +
		"the node that keeps the box among them, or because the node the box is on has yet to keep it. Its messages wait and the agent's other conversations go on. Or a box that " +
		"has to make room, past the node's kept-box budget or on a disk short of space, has waited that long to be sealed. " +
		"It names how many of either wait, the seat of the first and what was found last, and clears when none has " +
		"waited that long.",
	KindIssuerUnconfirmed: "Sessions opened through the OpenID Connect issuer whose sign-in it has not confirmed for " +
		"over an hour, or can't be asked about because no refresh token of its is kept. The node that asks the issuer " +
		"raises it. It names how many of each, what the issuer last refused with and, where no refresh token came, " +
		"the setting that asks for one, and clears when every sign-in is confirmed again or has ended.",
	KindAlarmsUnjudged: "Something that this node's alarms are judged by has not answered for more than " +
		spoken(FloorCacheStale) + " (" + spoken(SourceCodeRefs.patience()) + " for the code refs and the harness memory, which are " +
		"asked for every quarter hour): what the broker keeps, such as the fleet's backups and what the nodes say of themselves, or " +
		"this node's own databases, copies of the logs and files. What is judged by it stands as it stood. " +
		"An unreadable trim floor is `floor_unknown` instead.",
	KindSpendUnread: "A launch this node's event log keeps from the last " + spoken(SpendUnreadWindow) +
		" spent tokens Crewlet could not read whole: none of them (`unknown`, counted as zero) or only " +
		"part (`cut`, counted as a lower bound). " + types.SpendUnreadWords +
		" It names how many of each kind and the newest one's seat, harness release and reason, and clears " +
		spoken(SpendUnreadWindow) + " after the newest.",
	KindFleetSettingWaits: "Some streams don't come to have what a setting of the whole fleet asks for, and no more " +
		"of them have for " + spoken(FleetSettingAlarmAfter) + ". The node that brings those settings about raises it. " +
		"It names the setting, how many of the streams have it, and what the next one waits for, and clears as soon " +
		"as another stream has it. For where the company's files are to be, it is raised once no more of them have come " +
		"there for as long.",
	KindFleetKeyWaits: "The next of the fleet's own encryption keys was made and can't come into use, because a node " +
		"that runs hasn't said that it has it, and hasn't for " + spoken(FleetKeyAlarmAfter) + ". The node that renews the " +
		"keys raises it. It names that node, and the key that its file needs where it can't open the next one, and clears " +
		"as the key comes into use.",
	KindFleetSettingNotSet: "This node's settings file asks for something that the whole fleet has one value of, " +
		"nobody has set it for the fleet, and the streams have another: fewer copies than `stream.replicas` gives, or " +
		"another age than `stream.event_retention_hours`. So does a file whose `store.objects` names another store than " +
		"the one the company's files are in. It names the command that sets it, and clears once it is " +
		"set for the fleet, whatever to, or the node starts with a file that no longer asks for it.",
	KindReadingCountsOver: "The step counts of this node's capped runs, each kept while its run " +
		"works, hold more than the budget the node sizes for its readings of its runs. It names " +
		"how many, what they hold and the budget, and clears once they fit.",
	KindStreamCopyShort: "This node's embedded broker holds fewer messages of a stream than " +
		"another member. A copy whose alarm stood when the node stopped or crashed, or that lost files after a " +
		"clean stop, is named at once, any other once it has been short for a minute, or for half a minute where the " +
		"other member stops writing its own copy then. The member compares its count with the others' " +
		"at every election it wins, when another member is back, and once a minute. The alarm " +
		"names the stream missing the most, how many messages, who holds them, which members hold it whole, " +
		"or which copies are alike where that is not proven yet, and where the refill stands, and stands until this copy, or the new one made in its place, holds " +
		"as much again. Stop or restart no other member meanwhile. An external cluster's copies are " +
		"its operator's, and raise nothing.",
	KindStreamWritesStopped: "This node's embedded broker no longer writes a stream, or its copy of one. After a " +
		"file it could not write or make, the broker refuses every later write to that stream until it " +
		"starts again. What is written already can still be read. The alarm names the stream, says whether other " +
		"members still write it, and also covers a consumer's position, the broker's list of streams, and " +
		"a broker that switched all its streams off. Meanwhile the node gives up the reading it leads on " +
		"such a stream to a member that still writes it. Where the list of streams is what stopped, its " +
		"streams go on, but until its restart every node is refused much of what it asks the broker, such as " +
		"making a stream or a consumer. It clears after the restart. While the broker can't " +
		"say, what it last said stands. An external cluster raises nothing: watch its servers' `/healthz`.",
	KindClockSkew: "A clock stands further from the fleet's than the hour every rule " +
		"comparing two machines' clocks assumes: this node's own, or the clock of the " +
		"broker member leading the coordination store's position register, and the alarm " +
		"says which. " +
		"The fleet's clock is the median of the data nodes' clocks, measured on this " +
		"node's position heartbeat off the register: each node's row carries the instant " +
		"the node stamped on it and the instant the broker stored it. A node whose own " +
		"clock moved raises it about itself; a member whose clock moved is raised about " +
		"by every data node. A node without the `data` role writes a clock row of its own " +
		"in the same register and is measured against that median, which its row never " +
		"joins. Each rule that judges an instant one machine stamped by another " +
		"machine's clock, the object collector's grace and Gitlet's retired-pack sweep " +
		"among them, holds only while every node and that member keep within that hour " +
		"of the fleet's clock.",
	KindCodeMaintenanceRefused: "This node's git cache cannot write the bitmap " +
		"of some repositories, because a bitmap over each (about 600 bytes " +
		"an object, with room for a clone of the repository beside it) needs " +
		"more memory than the node can give its background work: its memory, " +
		"or its cgroup's limit, less what it keeps for its git lanes, the " +
		"store, the broker and the engine. Those repositories are indexed " +
		"without a bitmap and served more slowly: a clone walks their history. " +
		"A repository this node maintains whose next published layer it cannot " +
		"write counts too — its layer's bitmap is 600 bytes an object of the " +
		"repository — since no Gitlet node then publishes it, and every Gitlet node " +
		"serves the packs pushed since its last publication outside every bitmap.",
	KindCodeCompactionBehind: "Repositories this node maintains — the Gitlet node " +
		"that merges their packs and publishes their layers, the first in each " +
		"repository's order whose background budget holds its publication — " +
		"hold the most live packs a repository may, so every push carrying " +
		"objects into them is refused `compaction_behind` until a compaction of " +
		"theirs lands. Raised by their maintainer alone, from the listing it " +
		"polls every minute, for as long as any repository it maintains stays " +
		"at the bound.",
	KindCodeCommitBusy: "This node's committer — the data node a repository's " +
		"pushes are decided on — refused proposals `busy` within the last trim " +
		"tick because it could not hold them or reach them in time: a " +
		"repository taking pushes faster than one committer commits them, its " +
		"queue full or its proposals waiting in it until their asker could wait " +
		"no longer, or this node committing for too many busy repositories at " +
		"once, its whole bound held. Each was decided by nobody and is sent " +
		"again. Raised by the committer's node alone, whichever node received " +
		"the pushes, and only for a backlog: a proposal that arrived with its " +
		"asker's attempt already spent, or one that lost every compare-and-set " +
		"round, is counted and logged and raises nothing.",
	KindCodeChecksBacklog: "Queued attempts of checks have waited for a runner " +
		"longer than their own timeout — each judged at the timeout_seconds of " +
		"the definition it was queued under, the time its author gave the check " +
		"to run — so a change whose head they check waits on them past anything " +
		"its checks file planned for. Measured from the code log's rows by every " +
		"data node, in the order the attempts fell overdue, so it stands even " +
		"where no Gitlet node runs checks at all; past a thousand it says there " +
		"are more rather than how many. A deleted repository's queued attempts " +
		"are not counted: no runner may claim them, and its purge removes them.",
	KindCodeMergeRateOver: "Merge queues this node is home to — " +
		"branches whose merges wait for checks — were asked to land more " +
		"changes in the last hour than they can land in it: their " +
		"enqueues within the hour, live or ended, past depth × batch " +
		"changes a round at the mean round their trains took, the round " +
		"timed by this node from a train's build to its landing (a train " +
		"still testing counts at its age once it outlasts the mean). " +
		"Raised by the repository's home Gitlet node alone, for as long as " +
		"the hour's enqueues stay past the capacity; a node that has timed " +
		"no round of a queue yet — a home new to it — judges it from its " +
		"first train.",
	KindCodeRefsNearLimit: "Active repositories set refs so fast that they reach " +
		"the most live refs a repository may hold (100 000) within the ref " +
		"lifecycle's window (14 days) unless refs are deleted: their live refs " +
		"and the refs of those set within the window together reach the bound. " +
		"The lifecycle deletes only a seat's branch nobody set for the whole " +
		"window, so none of the refs that make the rate, and once the bound is " +
		"reached every push creating a ref there is refused `repo_refs`. " +
		"Measured from the code log's rows by every data node on the trim's " +
		"quarter-hour tick, so every data node raises it for the same " +
		"repositories; an archived repository, which takes no push, and a " +
		"deleted ref are never counted.",
	KindCodeMirrorFailing: "Mirrors of repositories this node is home to " +
		"have not been brought level for longer than their own refresh: " +
		"the 15 minutes a home brings a mirror level at, and 15 more of " +
		"grace for an attempt in flight. A push mirror's target holds what " +
		"the company published that long ago, or less (a protected branch " +
		"there no newer than the last green commit the mirror pushed); a " +
		"pull mirror holds what its source held that long ago. Raised by " +
		"the home Gitlet node alone, from its own memory of its attempts: a " +
		"node that stops being a repository's home stops counting its " +
		"mirrors, and a node that restarts counts from the first pass that " +
		"asks it for each mirror. A mirror whose attempt waits behind " +
		"others for one of the node's two slots, or is still running, is " +
		"not level either, and is counted all the same.",
	KindCodeCopyDamaged: "This Gitlet node's copy of a repository is damaged and no " +
		"repair has ended it: the rebuild that git's failure asked for failed or " +
		"changed nothing, a damaged pack could not be downloaded again, or a check " +
		"left what it found. The line names the first three copies, each with why " +
		"and whether it is being repaired now. Damage that a repair ends raises " +
		"nothing. Raised by the node that holds the copy, from its own memory: one " +
		"that restarts says nothing of it until git fails in the copy again.",
	KindExecutorResumeBlocked: "A seat's executor finished its job, but the " +
		"resume of the turn it belongs to keeps failing on a condition only " +
		"an operator clears: the disk of the node holding the seat full, " +
		"mounted read-only or failing, its limit of open files reached, or " +
		"the fleet's nodes holding different keys or running different " +
		"builds. The resume give-up never ends such a run, since the failure " +
		"is the node's, so the run and its seat wait for the operator, the " +
		"job's completion coming round on each announcement. The node holding " +
		"the seat counts the run from its own memory of its resumes and says " +
		"so in its status record, and every data node raises the alarm from there, " +
		"so a seat a satellite holds is raised too: it clears once a resume " +
		"of the run gets past the condition or fails for anything else, once " +
		"the run ends, and once the seat moves, whose next holder says it " +
		"again from its own attempts. A node that restarts says it again at " +
		"the run's next failed attempt.",
	KindExecutorEndingWaits: "A seat's run is over, and every try to close it has failed " +
		"for ten minutes. Until it is closed it takes up a slot of the seat or keeps messages about its work " +
		"waiting, or both. Where it takes the last slot, or a step of the closing has to be tried again first, " +
		"the seat's whole inbox waits, and the seat reads as stopped with the reason `ending` unless other work " +
		"of its goes on, it asks somebody or another reason stops it. A try counts for a minute " +
		"at most, so time it waits beyond that, for the run's session to be saved or for a call it " +
		"made, isn't counted, and one that ends in a wait, as for a silent host, is no failure. " +
		"The node holding the seat counts the tries and says it in its status record, and every data " +
		"node raises the alarm from there. Where `stream_writes_stopped` or `log_stopped` stands beside it, " +
		"follow that one first. " +
		"It clears once the run is closed, or a try ends in a wait or outlasts every one before it by a minute. " +
		"A seat that moves, or a node that restarts, starts a new count.",
	KindMCPServerFailing: "No instance of an MCP server is serving, and one has been down " +
		"for longer than the restart schedule's ceiling plus a heartbeat. No agent is " +
		"offered the server's tools.",
	KindMCPServerPartial: "Some instances of an MCP server serve, and one that does not has " +
		"been down for longer than the restart schedule's ceiling plus a heartbeat: one " +
		"node, one agent's credentials or one child that keeps dying, rather than the server.",
	KindMCPServerWaitingLong: "An agent's instance of an MCP server has been held back, " +
		"unstarted, for longer than an integration waits between two passes plus a " +
		"heartbeat, for a credential that integration mints. A wait is no failure and the " +
		"server's state does not count it as one, but the agent is offered none of the " +
		"server's tools meanwhile.",
	KindMCPToolsRefused: "An MCP server lists a tool that cannot be offered under its name: " +
		"with the server's `tool_prefix` it is longer than the harnesses take, it holds a " +
		"character a model's tool name cannot, or a built-in has the name.",
	KindMCPOAuthNeedsSignIn: "An MCP server signed in to with OAuth is not started: nobody has " +
		"signed in to it, or its vendor refused to renew the sign-in (the detail quotes the " +
		"vendor). It stands in place of `mcp_server_failing` and `mcp_server_partial` for the " +
		"server. No agent is offered the server's tools until somebody signs in.",
	KindMCPOAuthExpiring: "An MCP server's OAuth sign-in runs out within seven days, where its " +
		"vendor said when. The engine renews the access the sign-in grants, but only a person " +
		"signing in again renews the sign-in itself.",
	KindMCPToolsChanged: "An MCP server changed one of its tools since its level was " +
		"decided (its description, schema, annotations or title), or added one after its " +
		"first listing, and the tool's level would let it run without asking. It asks a " +
		"person before each call until somebody accepts the change.",
	KindMCPApprovalWaiting: "An agent's run called one of an MCP server's tools at Needs " +
		"approval, and the call has waited for a person's answer for longer than a third " +
		"of the default pause TTL. The run is parked and its seat free; its work waits on " +
		"the answer.",
	KindNodeGone: "A node that should run is silent: nothing has come from it since the time " +
		"the detail names. It is off, its machine is, or it reaches neither the broker nor " +
		"the coordination store. Whatever of the company's data it holds, the others hold " +
		"too, but a log that still counts it keeps every change it hasn't applied until it " +
		"comes back or is evicted.",
	KindNodeFailing: "A node is started again and again, or has been starting for longer than " +
		"a start may take, and its engine doesn't get to run. The detail says which: its " +
		"failed starts in a row since the first of them, or how long its starts have taken " +
		"together against the rejoin window. The node takes no work meanwhile, and its copy " +
		"of the company's data falls behind.",
	KindNodeRemovalWaits: "A node that somebody removed can't leave, or one that was taken back can't come back, " +
		"until somebody does what the detail names: another node is away that has to be asked, no other has the room " +
		"for what this one keeps or a role of its that is needed, this one runs and asks about more that it had read " +
		"than a log holds, or it is down and may have something that no other has. Or nobody has taken the removal on, since " +
		"each node that could sees to none for now. It clears as soon as the removal gets further.",
}

// perLogNote says which alarms are evaluated once per log, rendered from the
// table's own flag so the sentence cannot name a different set from the one
// the report lists logs under and the tracker writes per-log lines for.
const perLogNote = `
Each kind is one alarm, however many logs it stands on. These are about a log
rather than the node:

%s.

Each of those names every log it stands on in its ` + "`domains`" + ` list, each
entry a measurement and the logs it was taken on — one log where a trim term
holds it, and every log measured in the same words otherwise, so a fleet with
no backup yet is one entry naming every log — and leads with the most pressing
log's, so the health count and the gauge (one series per kind, reading 1 while
any log's stands) agree about how many problems there are. Their log lines are
written per log:
each log the alarm comes to stand on writes its own ` + "`alarm_raised`" + `, and each
log it stops standing on its own ` + "`alarm_cleared`" + `, carrying the log as
` + "`domain`" + `, so a second log joining an alarm that is already up, and the first
one leaving it, are each said.
`

// perModelNote says which alarms are about one model entry, rendered from the
// table's own rows, with the owner's fixed thresholds.
const perModelNote = `
These are about one model entry rather than the node:

%s.

Each names every entry it stands on in its ` + "`entries`" + ` list, with that
entry's own measurement, and writes its log lines per entry, carrying it as
` + "`entry`" + `. Every data node evaluates them from the fleet's own records
(each live node's heartbeat and the secret store), so they read the same on
every node. Their thresholds are fixed, with no setting: a credential's expiry
is said at %d days and again at %d, a limit turns into
` + "`llm_limit_waiting`" + ` once a seat has waited %s on it, and
` + "`llm_no_server`" + ` is raised once its agents have waited %s for a node.
`

// perServerNote says which alarms are about one MCP server, rendered from the
// table's own rows, with the thresholds the restart schedule and the
// provisioning pass set.
const perServerNote = `
These are about one MCP server rather than the node:

%s.

Each lists the servers it stands on in ` + "`entries`" + `, carrying the server's
name as ` + "`key`" + ` and as each log line's ` + "`entry`" + `, and an entry about one
agent's instance names that agent's seat as ` + "`seat`" + `. Every data node
evaluates them from every live node's heartbeat, so they read the same on every
node, and a server the configuration turns off raises none. An instance down for
%s (the restart schedule's ceiling, past which every further attempt waits that
long, plus one heartbeat) raises ` + "`mcp_server_failing`" + ` when no instance of
the server serves and ` + "`mcp_server_partial`" + ` when some do; an agent's
instance held back %s (the longest an integration waits between two passes it
still owes, plus one heartbeat) raises ` + "`mcp_server_waiting_long`" + `; and a
tool no agent can be handed under its name raises ` + "`mcp_tools_refused`" + ` as
soon as a node lists it. A call an agent's run holds for a person's approval
raises ` + "`mcp_approval_waiting`" + ` once it has waited %s (a third of the default
pause TTL a parked run's box is kept for), read off the runs' own records rather
than the heartbeat, its entry naming the seat whose run waits. A tool a server
changed since its level was decided, or added after its first listing, that its
level would let run unasked raises ` + "`mcp_tools_changed`" + ` as soon as the fleet's
listings name it, read off the listings and what was accepted of them rather than
the heartbeat; a removal, a change to a tool that asks anyway, or a change its
server's ` + "`tools.auto_accept_changes`" + ` accepts at the next beat, raises nothing.
The MCP servers answer (` + "`GET /mcp-servers`" + `) carries each of them with the
gesture that fixes it.
`

// perNodeNote says which alarms are about another node, rendered from the table's own
// rows, with how long such a node is given.
const perNodeNote = `
These are about another node rather than the one that raises them:

%s.

Each lists the nodes it stands on in ` + "`entries`" + `, a node's id as ` + "`key`" + ` and
as each log line's ` + "`entry`" + `. A node that is down can't say so, so every other
data node judges it, from what the company's stores keep of it: its row in the
positions register, its presence, and what it last said of itself among the nodes
away (` + "`GET /fleet`" + `'s ` + "`away`" + `). None goes by what it saw itself, so each
reads the same on every data node, one that has just started included. A node
should run while a log still counts it, and for %s after it was to be back from a
restart. ` + "`node_gone`" + ` stands once nothing has come from it for %s in which
another was heard, and ` + "`node_failing`" + ` where it goes on trying: once %d of its
starts in a row have failed, or they have taken the rejoin window together. A
drained node raises neither, nor does one that starts for the first time, one that
somebody removed, or one that every log has evicted. Nor does one that somebody
stopped, unless nothing there has answered for %s, or a node without ` + "`data`" + `
that stops at work without a word: nothing waits for it.
` + "`node_removal_waits`" + ` stands once a removal, or a return after one, has waited for
the same thing for %s, by the fleet's record of its removals. One that only waits for
another node's removal to end raises none.
`

// localNote says which alarms a node without `data` judges, from the table's own
// rows.
const localNote = `
### Alarms a node without ` + "`data`" + ` judges

%s.

The data nodes judge every other alarm, and the model, MCP server, node and
` + "`executor_resume_blocked`" + ` alarms for every node of the fleet.
`

// haltsNote says which alarms halt work, from the table's own rows.
const haltsNote = `
### Alarms that halt work

%s.

Work stands still under each until a person ends what holds it, so none waits to
be told.
`

// knownNote says which alarms leave nothing to find out, from the table's own rows.
const knownNote = `
### Alarms whose own words say it all

%s.

Each names the one step that ends it, which only a person takes, or needs none. So
it is told as it is, and the Advisor lists no finding of it. Any other alarm that
stays has a cause somebody has to look for, and is found.
`

// explainsNote says which errors an alarm accounts for, from the table's own rows;
// the alarms made of one named error follow it as a list.
const explainsNote = `
### Alarms that explain errors

%s.

Each is about the machine or what the nodes share, so any error its node logs is
put down to it. These are made of errors of their own, put down to them on every
node:

`
