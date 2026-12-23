package engine

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// fieldsRead is every name each log's records may state, in order, kept OUTSIDE
// the domains' tables on purpose. A name is written into records for good, and a
// table that lost or renamed a row cannot tell: every check that walks it walks
// what is left and passes, while the records already on the log state a name no
// build reads. A new field adds its line here; a line is never dropped or respelt,
// a retired field's either ([statelog.VersionedField.Retired]).
var fieldsRead = map[string][]string{
	"access": {
		"Subject.Kind growth",
		"Subject.Kind verdict",
	},
	"advisor": {
		"AlarmClear.StoodFor",
		"Expiry.AlarmsFor",
		"Expiry.ClosedFor",
		"Expiry.MachinesFor",
		"Expiry.ReportsFor",
		"Expiry.RunsFor",
		"Hold.For",
		"Hold.ForGood",
		"Op begin",
		"Op look",
		"Op measure",
		"Op progress",
		"Run.RunKind",
		"RunKind look",
		"RunProgress.Checkpoint",
		"RunProgress.Detail",
		"RunProgress.Failed",
		"RunProgress.Started",
		"RunProgress.Step",
		"RunProgress.Why",
		"RunStatus interrupted",
	},
	"artifactdata": {},
	"artifacts": {
		"CommentNotify.WorkingFor.Grants",
		"CreatePayload.Folder",
		"CreatePayload.Kind brand",
		"RecordEnvelope.Op inbox_marks",
		"RecordEnvelope.Op move",
		"Subject.Kind brand",
		"Subject.Kind comment",
		"Subject.Kind folder",
		"VersionPayload.Brand",
	},
	"assistant": {
		"MessageRecorded.Outside",
		"ProposalCreated.Scope browser",
		"RecordEnvelope.Op conversation_planned",
		"RecordEnvelope.Op conversation_summarized",
		"TurnOpened.Asked",
		"TurnOpened.Browser",
		"TurnOpened.Incarnation",
		"TurnResumed.Incarnation",
	},
	"atlas": {
		"Claim.Source agent",
		"Claim.Source.Tool",
		"Op read",
		"Read.Claims.Source.Tool",
		"Read.Source code",
	},
	"chat": {
		"MessagePost.Asks",
		"MutationRecord.WorkingFor",
		"Notify.Answering",
		"Notify.Asked",
		"Notify.Asks",
		"Notify.Held",
		"ReceiptTake.As handed_back",
		"ReceiptTake.As stopped",
		"RecordEnvelope.Op take",
		"WorkingFor.Grants",
	},
	"code": {
		"ChangeOption.Reverts",
		"ChangeRouting.WorkingFor",
		"ChangeRouting.WorkingFor.Grants",
		"CheckFinished.LogLines",
		"CheckFinished.Required",
		"CheckFinished.TailCut",
		"CheckFinished.Tests",
		"CheckStarted.Required",
		"Ejection.Reason checks_undefined",
		"Ejection.TestedIn",
		"MatchedOwner.Paths",
		"Mutation.WorkingFor",
		"Mutation.WorkingFor.Grants",
		"OwnerAsk.Paths",
		"OwnerAsk.PathsOmitted",
		"PushEntry.Offered",
		"PushEntry.Routing.WorkingFor",
		"PushEntry.Routing.WorkingFor.Grants",
		"PushEntry.WorkingFor",
		"PushEntry.WorkingFor.Grants",
		"RecordEnvelope.Op comment_delete",
		"RecordEnvelope.Op comment_edit",
		"RecordEnvelope.Op viewed",
		"RecordEnvelope.Op viewed_key",
		"Revise.MeasuredAt",
	},
	"executor": {
		"BoxArchive.MemoryLaunch",
		"Capture.ArchiveBytes",
		"Capture.ContextTokens",
		"Capture.Entry",
		"Capture.Interrupted",
		"Capture.Media",
		"Capture.PlainBytes",
		"Capture.ShedPlans",
		"Capture.Trimmed",
		"End.Ending.DeliveredAlso",
		"End.Ending.KeptOn",
		"End.Ending.LastWord",
		"End.Ending.NotContinued",
		"End.Ending.SpentSessions",
		"End.Ending.Summary",
		"End.Ending.Summary.Place",
		"End.Ending.Unkept.Loss",
		"End.Ending.Unstarted",
		"End.Ending.WentOn",
		"End.Served",
		"End.WorkItem",
		"End.WorkedFor",
		"FollowUpSet.WorkItem",
		"HarnessFiles.AsOf",
		"HarnessFiles.ByPerson",
		"HarnessFiles.LeftOut.Files.Size",
		"HarnessFiles.Put.Binary",
		"HarnessFiles.Put.Executable",
		"HarnessFiles.Put.Unloaded",
		"HarnessFiles.Saved",
		"HarnessFiles.Unmerged",
		"HarnessFiles.UnmergedAgain",
		"HarnessFiles.UnmergedGone",
		"HarnessFiles.UnmergedYielded",
		"HarnessFiles.Wide",
		"RecordEnvelope.Op begin",
		"RecordEnvelope.Op box_archive",
		"RecordEnvelope.Op followup_cancel",
		"RecordEnvelope.Op followup_fired",
		"RecordEnvelope.Op followup_set",
		"RecordEnvelope.Op harness_apply",
		"RecordEnvelope.Op harness_remove",
		"RecordEnvelope.Op harness_remove_entry",
		"RecordEnvelope.Op plans_reset",
	},
	"iam": {
		"Credential.RevokedAt",
		"Credential.RevokedAt under person",
		"Identifiers.Issuer",
		"RecordEnvelope.Op link",
		"Session.IssuerSession",
		"Sweep.Closed",
	},
	"pages": {
		"CommentPatch.Asks",
		"CommentPatch.Closes",
		"MutationRecord.ActorApps",
		"MutationRecord.WorkingFor",
		"Notify.Asks",
		"Notify.Awaiting",
		"WorkingFor.Grants",
	},
	"tracker": {
		"Comment.Act",
		"Comment.Deferral",
		"Comment.Removed",
		"Comment.Withdrawal",
		"FlowRecord.Past",
		"MutationRecord.ActorApps",
		"MutationRecord.WorkingFor",
		"Project.StuckAfterHours",
		"Relation.Kind atlas_entry",
		"Snapshot.AnswerDeferred",
		"Snapshot.ByOwner",
		"Snapshot.CommentAsks",
		"Snapshot.DepartureLead",
		"Snapshot.Flow",
		"Snapshot.LeftUnassigned",
		"Snapshot.MentionedAgents",
		"Snapshot.ThreadAwaiting",
		"Snapshot.ThreadOwing",
		"Subject.Kind flow",
		"Subject.Kind watch",
		"TaskPatch.AskWatch",
		"TaskPatch.ChangeSettled",
		"TaskPatch.ClearDue",
		"TaskPatch.ClearStart",
		"TaskPatch.DeadWait",
		"TaskPatch.DeadWaitEnded",
		"TaskPatch.Verified",
		"TaskPatch.WaitReason",
		"TurnSpend.Gapped",
		"View.DeletedAt",
		"WorkingFor.Grants",
	},
	"usage": {
		"Fire.FireLabel",
		"Fire.ScheduledAt",
		"LedgerRow.Disposition joined",
		"LedgerRow.Gapped",
		"Meters.Agents",
		"Record.Code",
		"Record.Code.ChecksFailed",
		"Record.Code.Ejections",
		"Record.Ledger",
		"Record.LedgerElided",
		"Record.LedgerUntallied",
		"Record.Meters",
		"Record.Refusals",
		"Record.RefusalsElided",
		"Record.RepoName",
		"Record.RepoReadersElided",
		"Record.RepoReads",
		"Record.Superseded",
		"Record.Tools",
		"Record.ToolsElided",
		"Subject.Kind meters",
		"Subject.Kind repo_read",
		"Subject.Repo",
		"Tokens.Gapped",
		"Turns.BusyMS",
		"Turns.WorkingMS",
	},
	"vectors": {
		"MeasureRecord.Name",
		"ReassignRecord.Name",
	},
}

// nearMaxReadFields is where a table is near its bound: past it there is still
// room for the fields of a few changes while somebody makes more.
const nearMaxReadFields = 48

// EVERY LOG READS EVERY FIELD ITS RECORDS MAY NAME, by the name they name it
// with. The conformance suite walks the table a domain declares, so a row
// deleted from it is one no case visits, and a renamed one passes under its new
// name.
//
// Mutation: drop a row of any domain's table, or rename one, and this is red.
func TestEveryLogReadsEveryFieldItsRecordsMayName(t *testing.T) {
	t.Parallel()
	registered := map[string]bool{}
	for _, domain := range registeredDomains() {
		name := domain.Name()
		registered[name] = true
		if got := len(domain.RecordFields()); got > nearMaxReadFields {
			t.Errorf("the %s log's table holds %d versioned fields, past %d of the %d a node's "+
				"record holds, and no row may go, a retired one either: raise coord.MaxReadFields "+
				"with the room its readers have measured again, or bring what the records gain "+
				"together under one new field, which is one row, before a change that adds one is "+
				"refused", name, got, nearMaxReadFields, coord.MaxReadFields)
		}
		want, listed := fieldsRead[name]
		if !listed {
			t.Errorf("the %s log is not in fieldsRead: add the names its records may state", name)
			continue
		}
		if got := domain.RecordFields().Names(); !slices.Equal(got, want) {
			t.Errorf("the %s log reads %q, want %q", name, got, want)
		}
	}
	for name := range fieldsRead {
		if !registered[name] {
			t.Errorf("fieldsRead lists the %s log, which no domain registers", name)
		}
	}
}
