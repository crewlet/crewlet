// Package toolname declares, once, the names of the engine's own tools that a
// package must SPELL without being able to import the package that implements
// the tool.
//
// # Why a leaf
//
// A tool's name is its owner's: the runner implements the phase submissions,
// and a package that can import the runner reads the name off it. But most of
// the packages that must name these tools sit BELOW their owner. The skill
// guard exempts the submissions from every trigger and the runner imports the
// skill guard; the prompts that tell a model to call them import only the org
// model and the provenance fence. Each of them spelled the names again, as a
// literal, with nothing comparing the copies — so a rename would have stopped
// exempting them from the skill guard and told every model to call tools that
// no longer exist, all of it compiling.
//
// So the name lives here, importing nothing, and every package above or below
// the owner reads it from one place. A name EVERY reader can import stays
// with its owner; a name lands here only when some package that must spell it
// cannot import the package that owns it, or when it is a tool a phase surface
// offers of its own that no row of the authority table names, which the walk
// below would otherwise never read (see [AskAndWait]).
//
// The package imports nothing, and a test holds it to that: its readers
// include the prompts (which import only the org model and the provenance
// fence) and the skill guard (only the prompts, the logger, `words` and the
// tool layer's argument leaves), so any import here is a name one of them
// cannot reach.
//
// # Held by a walk
//
// This package's suite walks every non-test Go file in the module for EVERY
// tool name the engine offers a model: every tool-shaped verb of the authority
// table, which internal/agent/builtin holds equal to the tools its registry
// and the operator catalogue register, and every name declared here, among
// them the tools a phase surface offers of its own (the submissions and the
// executor's [AskAndWait]), which no row
// names. A string literal carrying one, as a word of its own, is either that
// name's one declaration (a constant's whole value, in its owner) or a copy
// that fails the build. A prompt, a description or a refusal that names a tool
// builds its text from the constant, so a new copy of a name is caught the day
// it is written rather than the day the name changes.
// Every name is declared exactly once, here; an owner's own constant and the
// authority table's row read the value from here, so the walk covers their
// copies too.
//
// The walk skips test-support packages (names ending in `test`). A word of
// another vocabulary (an estate operation's wire name, an event payload's
// value, the inbox question's name, the Dashboard Assistant's own name for a
// tool), which a tool's rename must not move, is a reviewed exemption in the
// suite, and a stale entry fails. A name with no underscore is also an
// English word, so the walk reads it as the tool only where the text marks it
// as code.
//
// THE SET FAILS CLOSED: the runner's suite holds every tool a phase surface
// offers beyond the seat's registry to the same set
// (internal/toolname/toolnametest), so a tool built outside both sources
// fails there rather than dropping out of the walk unread. A hook's own name
// that no surface lists to a model, the tool bridge's `steer_take`, which a
// harness's hook calls, is no tool of a surface, and stays with its owner.
package toolname

// The phase submissions, which the runner implements. The skill guard exempts
// both (blocking one would brick its phase), and the prompts and the round-cap
// extension tell a model to call them.
const (
	// SubmitWork ends the executor's turn with its account of the work.
	SubmitWork = "submit_work"
	// SubmitReview is the reviewer's verdict on that account.
	SubmitReview = "submit_review"
)

// AskAndWait is the executor's run's other ending beside [SubmitWork]: it asks
// a person and parks on the answer (ADR-0068). The builtins implement it, the
// engine hands it to the runner outside the seat's registry, and the run's
// brief and the bridge that wakes the run's waiter name it.
//
// HERE AND NOT ONLY WITH ITS OWNER, though every reader can import the
// builtins: like a submission, it is the run's own ending and no verb the
// authority table decides, so no row names it, and declared only beside its
// implementation it was a tool name the walk this package's suite runs never
// read: a literal copy of it compiled and passed.
const AskAndWait = "ask_and_wait"

// FinishRun says how an executor's run ends while work it started still runs,
// offered on the run's surface beside [AskAndWait] and named by no authority
// row. The builtins implement it, and the engine's question to the run names it.
const FinishRun = "finish_run"

// HandBack hands a message an executor's run was given while it works back to
// its writer, to run as a turn of its own: offered on every seat executor
// run's surface beside [AskAndWait] and named by no authority row.
const HandBack = "hand_back_message"

// The executor run's tools for the runs around it (ADR-0176): offered on the
// run's surface of its own, beside [AskAndWait], while its seat holds other
// runs, and named by no authority row. The engine hands them to the runner,
// the run's brief names them, and [WaitForRun] ends the run's job as
// [AskAndWait] does.
const (
	// ListRuns lists the other runs in flight around the caller's.
	ListRuns = "list_runs"
	// WaitForRun parks the caller's run until one of them leaves its seat.
	WaitForRun = "wait_for_run"
)

// The executor run's tools for meeting colleagues live (docs/concepts/meets.md):
// offered on the run's surface of its own, beside [AskAndWait], and named by
// no authority row. The engine hands them to the runner, and the executor's
// contract and the engine's messages in a meet name them.
const (
	// CallMeet calls a meet with colleagues, answered at once for each.
	CallMeet = "call_meet"
	// SpeakInMeet sends a message to the meet, optionally holding for the next.
	SpeakInMeet = "speak_in_meet"
	// WaitInMeet holds, or parks, the run for the meet's next message.
	WaitInMeet = "wait_in_meet"
	// LeaveMeet takes the caller's seat out of a meet.
	LeaveMeet = "leave_meet"
	// CloseMeet puts a meet's outcome to everyone in it, or closes the meet on it.
	CloseMeet = "close_meet"
	// AnswerMeetOutcome says whether the caller is done with a meet's outcome.
	AnswerMeetOutcome = "answer_meet_outcome"
	// ReadMeet reads a meet's messages in order.
	ReadMeet = "read_meet"
)

// WaitForBrowser waits, within one call, for a person who took a browser
// seat's browser to hand it back (internal/browser/control's Wait): offered on
// the executor run's surface of a browser seat alone, beside [AskAndWait], and
// named by no authority row. The builtins implement it, the engine hands it to
// the runner, and the words a person's hold refuses a browser call with name
// it.
const WaitForBrowser = "wait_for_browser"

// TrustRepositoryConfig records that a seat trusts a checkout's own harness
// config at one digest, or withdraws that trust (internal/repoconfig): offered
// on the executor run's surface beside [AskAndWait], and named by no authority
// row, since a seat decides only its own trust. The builtins implement it, and
// the engine hands it to the runner.
const TrustRepositoryConfig = "trust_repository_config"

// ListSessions lists the calling seat's own turns. The builtins implement it,
// and a carried-on run's brief names it for the turns it only counts.
const ListSessions = "list_sessions"

// ReadSession reads a page of one of the calling seat's own kept executor
// sessions. The builtins implement it; the authority table names its row, and
// the executor's brief names it to a launch that does not continue the kept
// session it could read, where the run's surface carries it.
const ReadSession = "read_session"

// LoadToolSkill unlocks a tool skill. The skill guard watches for it, and the
// executor's bridge lists it to a harness with no skill tool of its own.
const LoadToolSkill = "load_tool_skill"

// The tracker's tools the escalation guidance and the work pickup's brief
// name. The tracker owns its vocabulary; these are here because the prompts,
// which import only the org model and the provenance fence, render the
// guidance only when the seat holds the first.
const (
	// CommentOnWorkItem comments on a work item, an ask among them.
	CommentOnWorkItem = "comment_on_work_item"
	// CreateWorkItem files a work item, an ask among them.
	CreateWorkItem = "create_work_item"
	// GetWorkItem reads one work item whole. Here because the work
	// pickup's brief (internal/events/types) names it, and the tracker
	// imports that package.
	GetWorkItem = "get_work_item"
	// UpdateWorkItem changes a work item; the work pickup's brief names it
	// for a wait.
	UpdateWorkItem = "update_work_item"
)

// The atlas tools (ADR-0126); here because a turn's prompt block
// (internal/agent/prefetch), below the builtins, names them.
const (
	// AtlasSearch lists the atlas's entries, or those a query names.
	AtlasSearch = "atlas_search"
	// AtlasGet reads one entry in full.
	AtlasGet = "atlas_get"
	// AtlasTrace walks what depends on one entry, or what it depends on.
	AtlasTrace = "atlas_trace"
)

// WithdrawAsk withdraws a seat's own question or held call; here because the
// access review (internal/accessreview), below the builtins, names it.
const WithdrawAsk = "withdraw_ask"

// RequestAccess asks a person for one grant from a closed list (ADR-0118);
// here because authz names it as the verb a seat holds.
const RequestAccess = "request_access"

// ReviewDelegated is a delegate's verdict on a request a delegated-decisions
// rule put to it (ADR-0125); here because the delegated review's brief
// (internal/events/types) names it.
const ReviewDelegated = "review_delegated"

// AskToOperate asks a person to approve one exact SSH operate command on a
// work item (ADR-0125); here because internal/decision reserves its options'
// prefix and names it.
const AskToOperate = "ask_to_operate"

// The two tools that run a command on one of an agent's servers. The authority
// table names a row for each, and they are here because internal/kept, below
// everything that records a call, says what a record keeps of one.
const (
	// SSHRead runs a read command its server's allowlist names.
	SSHRead = "ssh_read"
	// SSHOperate asks to run any command, which a person approves.
	SSHOperate = "ssh_operate"
)

// AskToMerge asks for approval to merge one change at exactly the head it
// names; the company document's delegated-decisions kinds name it.
const AskToMerge = "ask_to_merge"

// AskToDeploy asks for approval to deploy one commit holding merged changes;
// the company document's delegated-decisions kinds name it.
const AskToDeploy = "ask_to_deploy"

// WriteProject is the tracker's one project write a seat holds. The tracker
// owns it, and it is here because internal/caveat, which the tracker imports,
// words what a task filed to triage tells the model when its project's
// default assignee has left the chart: that the project's lead sets another
// with this tool.
const WriteProject = "write_project"

// The two names of the engine's own chat that a package below it spells. Chat
// owns its vocabulary, and these two are here because the prompts offer the
// first as the way to reach a person, and the search index, which the chat
// domain imports, names the second in what it logs.
const (
	// SendDM is a direct message to one colleague.
	SendDM = "send_dm"
	// SearchMessages searches the rooms a seat may read.
	SearchMessages = "search_messages"
)

// The two artifacts tools a format's reference names. The authority table
// declares every other artifacts tool's name, and the builtins read each off
// its row; these two are here because the format packages whose references
// tell a model to call them are pure, and the authority table's package
// reaches the store, which importing it would build into every reader of a
// format. A dashboard's reference points the model at the engine sources a
// board may read, and a deck's at the create that begins one from a starter.
const (
	// CreateArtifact makes an artifact, a deck from a starter among them.
	CreateArtifact = "create_artifact"
	// ListDashboardSources lists the engine sources a dashboard may read.
	ListDashboardSources = "list_dashboard_sources"
	// RenderArtifact renders a page as a viewer sees it, which the render
	// package below the tool's owner names in what it reports.
	RenderArtifact = "render_artifact"
)

// The tools of an agent's own email. They are here because the words an email wakes its
// agent with (internal/emailwake), below the builtins, name them, and the prompt does.
const (
	// SendEmail answers whoever wrote the agent an email, or writes to somebody first.
	SendEmail = "send_email"
	// ReadEmail reads the conversation that email is part of.
	ReadEmail = "read_email"
	// ListEmails lists the agent's conversations by email.
	ListEmails = "list_emails"
	// CloseEmail says that an email needs no answer.
	CloseEmail = "close_email"
	// SignUpEmail gives the agent an address to sign up at a site with, and what the site
	// sends there.
	SignUpEmail = "sign_up_email"
)

// LookupColleague resolves a name to a seat. The roster and the human
// colleagues section of a prompt tell a model to call it.
const LookupColleague = "lookup_colleague"

// Gitlet's tools that the executor prompt's code
// sections, Gitlet's refusals and its wake prompt name. The authority
// table declares every code tool's name as its action and the builtins read
// each off its row; these are here because the prompts and Gitlet
// that send a seat to them cannot import the authority table, whose package
// reaches the store, any more than the format packages above can.
const (
	// CodeResolve resolves a branch, a tag or a commit to a commit id.
	CodeResolve = "code_resolve"
	// CodeRead reads a file, or lists a tree, by commit id.
	CodeRead = "code_read"
	// CodeDiff is what changed between two commits.
	CodeDiff = "code_diff"
	// CodeCompare is how two commits' histories stand to each other.
	CodeCompare = "code_compare"
	// CodeLandedIn is whether a commit reached a branch.
	CodeLandedIn = "code_landed_in"
	// CodeLog is a file's or a branch's history.
	CodeLog = "code_log"
	// CodeBlame is who last changed each line of a file.
	CodeBlame = "code_blame"
	// CodeGetChange reads a change: its diff, its findings, its reviews.
	CodeGetChange = "code_get_change"
	// CodeSearch searches the company's code across its repositories.
	CodeSearch = "code_search"
	// CodeMergeChange merges a change, or enqueues it where its branch
	// lands through the merge queue.
	CodeMergeChange = "code_merge_change"
	// CodeRevertChange opens, and may merge, the change that reverts a
	// merged one.
	CodeRevertChange = "code_revert_change"
	// CodeGetCheckFailures reads what a failed check of a commit reported.
	CodeGetCheckFailures = "code_get_check_failures"
	// CodeRerunChecks runs a commit's errored checks again.
	CodeRerunChecks = "code_rerun_checks"
	// CodeCheckout checks a repository out into an executor's box, which
	// Gitlet's refusals send a run to: offered on the executor run's
	// surface of its own, beside [AskAndWait], and named by no authority row
	// — Gitlet's read verb and each repository's grant decide it.
	CodeCheckout = "code_checkout"
	// CodeCommitFiles commits a small change on the server.
	CodeCommitFiles = "code_commit_files"
	// CodeCreateRepo creates a repository, a seat's scratch one among them.
	CodeCreateRepo = "code_create_repo"
	// CodeDeleteBranch deletes a branch, the remedy the code log's branch
	// alarm names.
	CodeDeleteBranch = "code_delete_branch"
	// CodeUpdateRepo changes a repository's settings, its default branch
	// among them: the remedy Gitlet's refusal of a default branch's deletion
	// names.
	CodeUpdateRepo = "code_update_repo"
	// CodeRepoReaders is who reads a repository, by the route its counter
	// is summed across.
	CodeRepoReaders = "code_repo_readers"
	// CodeRebaseChange rebases a change onto its target, which a merge
	// refused on conflicts is pointed at.
	CodeRebaseChange = "code_rebase_change"
	// CodeReviewChange reviews a change on the revision read.
	CodeReviewChange = "code_review_change"
	// CodeRequestReview asks somebody to review a change.
	CodeRequestReview = "code_request_review"
	// CodeCommentOnChange answers on a change, in a thread of it.
	CodeCommentOnChange = "code_comment_on_change"
	// CodeResolveFinding resolves a finding on a change.
	CodeResolveFinding = "code_resolve_finding"
)

// The administrator's reads of the deployment's health a seat whose role
// carries `health_tools` is offered, which an alarm's wake, the alarm and
// metric catalogues and the role field's schema description name, none of
// which can import the authority table.
const (
	// FleetHealth reads what is firing across the fleet now.
	FleetHealth = "fleet_health"
	// CodeStatus reads Gitlet's own standing.
	CodeStatus = "code_status"
)
