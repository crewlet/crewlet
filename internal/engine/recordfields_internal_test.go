package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fieldsRead is every row of each log's field table ([tableRow]), in order, kept OUTSIDE
// the domains' tables on purpose. A name is written into records for good and says one
// thing: a table that lost a row, or gave its name to another key, cannot tell, since
// every check that walks it passes on what it holds now, while an older build knows the
// name and applies the record without the value. A new field adds its line here. A line
// is never dropped or respelt, and changes once, to `retired`
// ([statelog.VersionedField.Retired]), from which it never comes back.
var fieldsRead = map[string][]string{
	"access": {
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"Subject.Kind growth: subject.k=growth",
		"Subject.Kind verdict: subject.k=verdict",
	},
	"advisor": {
		"AlarmClear.StoodFor: mutation.stood_for",
		"Expiry.AlarmsFor: mutation.alarms_for",
		"Expiry.ClosedFor: mutation.closed_for",
		"Expiry.MachinesFor: mutation.machines_for",
		"Expiry.ReportsFor: mutation.reports_for",
		"Expiry.RunsFor: mutation.runs_for",
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"Hold.For: mutation.hold.for",
		"Hold.ForGood: mutation.hold.for_good",
		"Look.EffectDueAt: (look) mutation.effect_due_at",
		"Look.FixDigest: (look) mutation.fix_digest",
		"Look.Fixes: (look) mutation.fixes",
		"Op act: op=act",
		"Op begin: op=begin",
		"Op look: op=look",
		"Op measure: op=measure",
		"Op progress: op=progress",
		"Run.RunKind: mutation.run_kind",
		"RunKind look: (record) mutation.run_kind=look",
		"RunProgress.Checkpoint: mutation.checkpoint",
		"RunProgress.Detail: mutation.detail",
		"RunProgress.Failed: mutation.failed",
		"RunProgress.Started: mutation.started",
		"RunProgress.Step: mutation.step",
		"RunProgress.Why: mutation.why",
		"RunStatus interrupted: (record) mutation.status=interrupted",
	},
	"artifactdata": {
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
	},
	"artifacts": {
		"CommentAbout.TitleFromOutside: mutation.notify.about.title_from_outside",
		"CommentNotify.WorkingFor.Grants: mutation.notify.working_for.grants",
		"CommentNotify.WorkingFor.WordsOf: mutation.notify.working_for.words_of",
		"CreatePayload.Folder: (create) mutation.folder",
		"CreatePayload.Kind brand: (create) mutation.kind=brand",
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"Head.TitleFromOutside: mutation.title_from_outside",
		"RecordEnvelope.Op inbox_marks: op=inbox_marks",
		"RecordEnvelope.Op move: op=move",
		"Subject.Kind brand: subject.k=brand",
		"Subject.Kind comment: subject.k=comment",
		"Subject.Kind folder: subject.k=folder",
		"Subject.Kind module: subject.k=module",
		"VersionPayload.Brand: mutation.version.brand",
	},
	"assistant": {
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"MessageRecorded.Outside: (message_recorded) mutation.outside",
		"ProposalCreated.Scope browser: mutation.scope=browser",
		"RecordEnvelope.Op conversation_planned: op=conversation_planned",
		"RecordEnvelope.Op conversation_summarized: op=conversation_summarized",
		"TurnOpened.Asked: (turn_opened) mutation.asked",
		"TurnOpened.Browser: (turn_opened) mutation.browser",
		"TurnOpened.Incarnation: (turn_opened) mutation.incarnation",
		"TurnResumed.Incarnation: (turn_resumed) mutation.incarnation",
	},
	"atlas": {
		"Claim.Source agent: (claim) mutation.source.kind=agent",
		"Claim.Source.Tool: mutation.source.tool",
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"Op read: op=read",
		"Read.Claims.Source.Tool: mutation.claims.source.tool",
		"Read.Source code: (read) mutation.source.kind=code",
	},
	"chat": {
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"MessagePost.Asks: (post) mutation.asks",
		"MutationRecord.WorkingFor: working_for",
		"Notify.Answering: notify.answering",
		"Notify.Asked: notify.asked",
		"Notify.Asks: notify.asks",
		"Notify.Held: notify.held",
		"ReceiptTake.As handed_back: (take) mutation.as=handed_back",
		"ReceiptTake.As stopped: (take) mutation.as=stopped",
		"RecordEnvelope.Op take: op=take",
		"WorkingFor.Grants: working_for.grants",
		"WorkingFor.WordsOf: working_for.words_of",
	},
	"code": {
		"ChangeOption.Reverts: (push) mutation.pushes.change.reverts",
		"ChangeOption.TitleFromOutside: (push) mutation.pushes.change.title_from_outside",
		"ChangeRouting.TitleFromOutside: mutation.routing.title_from_outside",
		"ChangeRouting.WorkingFor.Grants: mutation.routing.working_for.grants",
		"ChangeRouting.WorkingFor.WordsOf: mutation.routing.working_for.words_of",
		"ChangeRouting.WorkingFor: mutation.routing.working_for",
		"CheckFinished.LogLines: (check_finished) mutation.log_lines",
		"CheckFinished.Required: (check_finished) mutation.required",
		"CheckFinished.TailCut: (check_finished) mutation.tail_cut",
		"CheckFinished.Tests: (check_finished) mutation.tests",
		"CheckStarted.Required: (check_started) mutation.required",
		"Ejection.Reason checks_undefined: (eject) mutation.entries.reason=checks_undefined",
		"Ejection.TestedIn: (eject) mutation.entries.tested_in",
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"MatchedOwner.Paths: (revise) mutation.requested_owners.paths",
		"Mutation.TitleFromOutside: mutation.title_from_outside",
		"Mutation.WorkingFor.Grants: mutation.working_for.grants",
		"Mutation.WorkingFor.WordsOf: mutation.working_for.words_of",
		"Mutation.WorkingFor: mutation.working_for",
		"OwnerAsk.Paths: (revise) mutation.asked.paths",
		"OwnerAsk.PathsOmitted: (revise) mutation.asked.paths_omitted",
		"PushEntry.Offered: (push) mutation.pushes.offered",
		"PushEntry.Routing.TitleFromOutside: (push) mutation.pushes.routing.title_from_outside",
		"PushEntry.Routing.WorkingFor.Grants: (push) mutation.pushes.routing.working_for.grants",
		"PushEntry.Routing.WorkingFor.WordsOf: (push) mutation.pushes.routing.working_for.words_of",
		"PushEntry.Routing.WorkingFor: (push) mutation.pushes.routing.working_for",
		"PushEntry.WorkingFor.Grants: (push) mutation.pushes.working_for.grants",
		"PushEntry.WorkingFor.WordsOf: (push) mutation.pushes.working_for.words_of",
		"PushEntry.WorkingFor: (push) mutation.pushes.working_for",
		"RecordEnvelope.Op comment_delete: op=comment_delete",
		"RecordEnvelope.Op comment_edit: op=comment_edit",
		"RecordEnvelope.Op viewed: op=viewed",
		"RecordEnvelope.Op viewed_key: op=viewed_key",
		"Revise.MeasuredAt: (revise) mutation.measured_at",
	},
	"email": {
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"Row.Encryption: (change) mutation.rows.encryption",
		"Row.Stray: (change) mutation.rows.stray",
		"Row.WorkingFor.WordsOf: (change) mutation.rows.working_for.words_of",
		"Row.WorkingFor: (change) mutation.rows.working_for",
		"Row.WorkingForAccount: (change) mutation.rows.working_for_account",
		"Step.Encryption: (change) mutation.steps.encryption",
	},
	"executor": {
		"Begin.Emails: (begin) mutation.emails",
		"BoxArchive.Held: (box_archive) mutation.held",
		"BoxArchive.MemoryLaunch: (box_archive) mutation.memory_launch",
		"Capture.ArchiveBytes: (capture) mutation.archive_bytes",
		"Capture.ContextTokens: (capture) mutation.context_tokens",
		"Capture.Emails: (capture) mutation.emails",
		"Capture.Entry: (capture) mutation.entry",
		"Capture.Interrupted: (capture) mutation.interrupted",
		"Capture.Media: (capture) mutation.media",
		"Capture.PlainBytes: (capture) mutation.plain_bytes",
		"Capture.ShedPlans: (capture) mutation.shed_plans",
		"Capture.Trimmed: (capture) mutation.trimmed",
		"End.Emails: (end) mutation.emails",
		"End.Ending.DeliveredAlso: (end) mutation.ending.delivered_also",
		"End.Ending.HandedTo: (end) mutation.ending.handed_to",
		"End.Ending.KeptOn: (end) mutation.ending.kept_on",
		"End.Ending.LastWord: (end) mutation.ending.last_word",
		"End.Ending.NotContinued: (end) mutation.ending.not_continued",
		"End.Ending.SpentSessions: (end) mutation.ending.spent_sessions",
		"End.Ending.Summary.Place: (end) mutation.ending.summary.place",
		"End.Ending.Summary: (end) mutation.ending.summary",
		"End.Ending.Unkept.Loss: (end) mutation.ending.unkept.loss",
		"End.Ending.Unstarted: (end) mutation.ending.unstarted",
		"End.Ending.WentOn: (end) mutation.ending.went_on",
		"End.Served: (end) mutation.served",
		"End.WorkItem: (end) mutation.work_item",
		"End.WorkedFor.WordsOf: (end) mutation.worked_for.words_of",
		"End.WorkedFor: (end) mutation.worked_for",
		"FollowUpSet.Asked.Freed: (followup_set) mutation.asked.freed",
		"FollowUpSet.Asked: (followup_set) mutation.asked",
		"FollowUpSet.Emails: (followup_set) mutation.emails",
		"FollowUpSet.WorkItem: (followup_set) mutation.work_item",
		"FollowUpSet.WorkingFor.WordsOf: (followup_set) mutation.working_for.words_of",
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"HarnessFiles.AsOf: (harness_apply) mutation.as_of",
		"HarnessFiles.ByPerson: mutation.by_person",
		"HarnessFiles.LeftOut.Files.Config: mutation.left_out.files.config",
		"HarnessFiles.LeftOut.Files.Entry: mutation.left_out.files.entry",
		"HarnessFiles.LeftOut.Files.Size: mutation.left_out.files.size",
		"HarnessFiles.Put.Binary: mutation.put.binary",
		"HarnessFiles.Put.Executable: mutation.put.executable",
		"HarnessFiles.Put.Kind config: mutation.put.kind=config",
		"HarnessFiles.Put.Unloaded: mutation.put.unloaded",
		"HarnessFiles.Saved: mutation.saved",
		"HarnessFiles.Unmerged.Kind config: mutation.unmerged.kind=config",
		"HarnessFiles.Unmerged: mutation.unmerged",
		"HarnessFiles.UnmergedAgain: mutation.unmerged_again",
		"HarnessFiles.UnmergedGone: mutation.unmerged_gone",
		"HarnessFiles.UnmergedYielded: mutation.unmerged_yielded",
		"HarnessFiles.Wide: mutation.wide",
		"RecordEnvelope.Op begin: op=begin",
		"RecordEnvelope.Op box_archive: op=box_archive",
		"RecordEnvelope.Op followup_cancel: op=followup_cancel",
		"RecordEnvelope.Op followup_fired: op=followup_fired",
		"RecordEnvelope.Op followup_set: op=followup_set",
		"RecordEnvelope.Op harness_apply: op=harness_apply",
		"RecordEnvelope.Op harness_remove: op=harness_remove",
		"RecordEnvelope.Op harness_remove_entry: op=harness_remove_entry",
		"RecordEnvelope.Op plans_reset: op=plans_reset",
	},
	"iam": {
		"Credential.RevokedAt under person: mutation.person.credentials.revoked_at",
		"Credential.RevokedAt: mutation.credentials.revoked_at",
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"Identifiers.Issuer: (enrol) mutation.holds.issuer",
		"RecordEnvelope.Op link: op=link",
		"Session.IssuerCheck: mutation.issuer_check",
		"Session.IssuerSession: mutation.issuer_session",
		"Sweep.Closed: (sweep) mutation.closed",
	},
	"pages": {
		"CommentPatch.Asks: mutation.comment.asks",
		"CommentPatch.Closes: mutation.comment.closes",
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"MutationRecord.ActorApps: actor_apps",
		"MutationRecord.WorkingFor: working_for",
		"Notify.Asks: notify.asks",
		"Notify.Awaiting: notify.awaiting",
		"Notify.TitleFromOutside: notify.title_from_outside",
		"Page.TitleFromOutside: mutation.title_from_outside",
		"WorkingFor.Grants: working_for.grants",
		"WorkingFor.WordsOf: working_for.words_of",
	},
	"tracker": {
		"ChangeSettlement.Host: mutation.change_settled.host",
		"Comment.Act: mutation.comment.act",
		"Comment.Deferral: mutation.comment.deferral",
		"Comment.Removed: mutation.comment.removed",
		"Comment.Withdrawal: mutation.comment.withdrawal",
		"FlowRecord.Past: (flow) mutation.past",
		"Generation.Gates: (generation) mutation.gates gate",
		"Generation.Rows: (generation) mutation.rows gate",
		"MutationRecord.ActorApps: actor_apps",
		"MutationRecord.WorkingFor: working_for",
		"Project.StuckAfterHours: mutation.stuck_after_hours",
		"Relation.Kind atlas_entry: mutation.relations.kind=atlas_entry",
		"Snapshot.AnswerDeferred: notify.snapshot.answer_deferred",
		"Snapshot.ByOwner: notify.snapshot.by_owner",
		"Snapshot.CommentAsks: notify.snapshot.comment_asks",
		"Snapshot.DepartureLead: notify.snapshot.departure_lead",
		"Snapshot.Flow: notify.snapshot.flow",
		"Snapshot.LeftUnassigned: notify.snapshot.left_unassigned",
		"Snapshot.MentionedAgents: notify.snapshot.mentioned_agents",
		"Snapshot.PrevAssigneeKeepsRoles: notify.snapshot.prev_assignee_keeps_roles",
		"Snapshot.ThreadAwaiting: notify.snapshot.thread_awaiting",
		"Snapshot.ThreadOwing: notify.snapshot.thread_owing",
		"Snapshot.TitleFromOutside: notify.snapshot.title_from_outside",
		"Subject.Kind flow: subject.kind=flow",
		"Subject.Kind watch: subject.kind=watch",
		"TaskPatch.AskWatch: mutation.ask_watch",
		"TaskPatch.ChangeSettled: mutation.change_settled",
		"TaskPatch.ClearDue: mutation.clear_due",
		"TaskPatch.ClearStart: mutation.clear_start",
		"TaskPatch.DeadWait: mutation.dead_wait",
		"TaskPatch.DeadWaitEnded: mutation.dead_wait_ended",
		"TaskPatch.Verified: mutation.verified",
		"TaskPatch.WaitReason: mutation.wait_reason",
		"TurnSpend.Gapped: mutation.spend.gapped",
		"View.DeletedAt: (patch) mutation.deleted_at",
		"WorkingFor.Grants: working_for.grants",
		"WorkingFor.WordsOf: working_for.words_of",
	},
	"usage": {
		"Fire.FireLabel: fires.fire_label",
		"Fire.ScheduledAt: fires.scheduled_at",
		"LedgerRow.Disposition joined: ledger.disposition=joined",
		"LedgerRow.Gapped: ledger.gapped",
		"Meters.Agents: meters.agents",
		"Record.Code.ChecksFailed: code.checks_failed",
		"Record.Code.Ejections: code.ejections",
		"Record.Code: code",
		"Record.FileEdition: file_edition",
		"Record.Ledger: ledger",
		"Record.LedgerElided: ledger_elided",
		"Record.LedgerUntallied: ledger_untallied",
		"Record.Meters: meters",
		"Record.Refusals: refusals",
		"Record.RefusalsElided: refusals_elided",
		"Record.RepoName: repo_name",
		"Record.RepoReadersElided: repo_readers_elided",
		"Record.RepoReads: repo_reads",
		"Record.Superseded: superseded",
		"Record.Tools: tools",
		"Record.ToolsElided: tools_elided",
		"Subject.Kind meters: subject.kind=meters",
		"Subject.Kind repo_read: subject.kind=repo_read",
		"Subject.Repo: subject.repo",
		"Tokens.Gapped: tokens.gapped",
		"Turns.BusyMS: turns.busy_ms",
		"Turns.WorkingMS: turns.working_ms",
	},
}

// nearMaxReadFieldsBytes is where a table is near its bound: past it there is still
// room for the fields of a few changes while somebody makes more.
const nearMaxReadFieldsBytes = coord.MaxReadFieldsBytes / 4 * 3

// tableRow is a row of a field table as fieldsRead lists it: its name, then the op it is
// narrowed to, the keys, the value, and whether a gate may carry it or it is retired.
func tableRow(field statelog.VersionedField) string {
	out := field.Name + ":"
	if field.Op != "" {
		out += " (" + field.Op + ")"
	}
	if len(field.Path) > 0 {
		out += " " + strings.Join(field.Path, ".")
	}
	if field.Equals != "" {
		out += "=" + field.Equals
	}
	if field.Gate {
		out += " gate"
	}
	if field.Retired {
		out += " retired"
	}
	return out
}

// EVERY LOG READS EVERY FIELD ITS RECORDS MAY NAME, by the name they name it with and
// at the key that name has always meant. The conformance suite walks the table a domain
// declares, so a row deleted from it is one no case visits, and a renamed or moved one
// passes as it now stands.
//
// Mutation: drop a row of any domain's table, rename one, move its name to another key,
// op or value, or give a retired name a path again, and this is red.
func TestEveryLogReadsEveryFieldItsRecordsMayName(t *testing.T) {
	t.Parallel()
	registered := map[string]bool{}
	for _, domain := range registeredDomains() {
		name := domain.Name()
		registered[name] = true
		if got := coord.ReadFieldsBytes(domain.RecordFields().Names()); got > nearMaxReadFieldsBytes {
			t.Errorf("the names of the %s log's versioned fields take %d bytes, past %d of the %d a "+
				"node's record holds, and no row may go, a retired one either: raise "+
				"coord.MaxReadFieldsBytes with the room its readers have measured again, or bring what "+
				"the records gain together under one new field, which is one row, before a change that "+
				"adds one is refused", name, got, nearMaxReadFieldsBytes, coord.MaxReadFieldsBytes)
		}
		want, listed := fieldsRead[name]
		if !listed {
			t.Errorf("the %s log is not in fieldsRead: add the rows of its field table", name)
			continue
		}
		var got []string
		for _, field := range domain.RecordFields() {
			got = append(got, tableRow(field))
		}
		for _, row := range slices.Sorted(slices.Values(got)) {
			if !slices.Contains(want, row) {
				t.Errorf("the %s log's table has the row %q and fieldsRead does not: add the line where the "+
					"field is new. A name already listed keeps its row, and another field takes another name", name, row)
			}
		}
		for _, row := range want {
			if !slices.Contains(got, row) {
				t.Errorf("fieldsRead lists the %s log's row %q and its table does not: put the row back, or "+
					"retire it where no record is given the field any more", name, row)
			}
		}
		if !slices.IsSorted(want) || len(slices.Compact(slices.Clone(want))) != len(want) {
			t.Errorf("fieldsRead's %s rows are not sorted, each once", name)
		}
	}
	for name := range fieldsRead {
		if !registered[name] {
			t.Errorf("fieldsRead lists the %s log, which no domain registers", name)
		}
	}
}
