# ADR-0209: A feature a host withholds is written on the limits record, and refused where it is used

- **Status:** accepted
- **Authority:** `docs/guides/operate.md`
- **Enforced-by:**
  - `internal/api.TestOperateWithheldFeaturesAreKeptByAWriteThatLeavesThemOut`
  - `internal/coord.TestAWithheldFeaturesRefusalLinksToThePlanPageWithWhatWasAsked`
  - `internal/engine.TestEveryNodeLearnsWhatTheCompanyIsWithheldAndDelegatesNothingWhileApprovalsAre`
  - `internal/engine.TestANodeThatHasNotReadTheRecordDelegatesNothing`
  - `internal/api/configapi.TestAWriteTurningDelegationOnIsRefusedWhileApprovalsAreWithheld`
  - `internal/api/configapi.TestAWriteAddingOrChangingASeatsCeilingIsRefusedWhileTeamBudgetsAreWithheld`
  - `internal/api/configapi.TestAWriteTakingUpAFeatureThisNodeCannotReadIsRefused`
  - `internal/api/iamapi.TestTheIdentityTrailIsRefusedWhileTheAuditLogIsWithheld`
  - `internal/api/queries.TestTheRuntimeAuditIsRefusedWhileTheAuditLogIsWithheld`
  - `internal/api/queries.TestTheArtifactTrailIsRefusedWhileTheAuditLogIsWithheld`
  - `internal/api/stream.TestAWithheldFeaturesFrameNamesTheFeatureAndThePlanPage`
- **Tag-status:** unreleased

## The decision

**Whatever runs the engine withholds features from the company by writing
`withheld` and `plan_page` on the operator limits record, and every use of a
withheld feature is refused `409 feature_withheld`, naming the feature and
linking to the plan page with what was asked (`want`).** The features are a
closed set (`coord.Feature`: `approvals`, `team_budgets`, `audit_log`,
`audit_export`), named as a host's plans sell them, so the link finds the plan
that includes one. Both are written only through `PUT /operate/v1/limits`, at
the record's version; a write that leaves them out keeps them.

Every node reads them off the record's watch, the one the hold rides
(ADR-0205), and refuses on that copy: the config write path (a write turning
delegated decisions on or changing them while on; one adding or changing a
seat's or a person's token ceiling), the live delegation rules, which delegate
nothing, and the audit trail's reads (`GET /iam/audit`, the runtime audit, the
company trail of every artifact). A node that has not read the record refuses
a use as unavailable and delegates nothing. The dashboard reads what is
withheld beside the notices and shows the refusal as a notice with the link,
the audit export's included, which is its own download.

Withholding deletes nothing and never loosens a protection the company set:
delegated decisions are kept and not enforced, so people decide as with
delegation off; a ceiling already set is kept and enforced; the audit trail is
kept and still written, and only its reads are refused.

## Why the obvious alternative is wrong

**Refusing at the host** (a proxy in front of the engine) cannot see a config
write's contents, a delegate's verdict or a socket question, and would answer
in another envelope. **Rewriting the company document** to drop a withheld
setting loses what the company configured, which giving the feature back
should restore. **Stopping a ceiling's enforcement** lets a seat spend what its
company chose to stop, and **stopping the audit trail's writes** leaves a gap
nobody can fill once the feature is back. **A record of its own** would be a
second write kept in step with the limits and the notices it is written beside.

## What this does not decide

What a host's plans include, or what its plan page shows: the engine links to
the page it is given. Which other engine features a host may withhold: the set
grows by a new constant and its refusal points. The event log, each
integration's own access log and the configuration's revisions are not the
audit log, and stay readable.
