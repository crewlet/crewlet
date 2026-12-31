// Package delegated is delegated decisions: what a request that waits on a person is FOR, and how
// an agent seat a company names decides it in that person's place, within
// rules the engine enforces (ADR-0125).
//
// # A typed act, never prose
//
// A held call and an ask carry their act ([Kind]), set by the engine from the
// structured data that made the request: the held ssh_operate, ask_to_merge or
// ask_to_deploy call, or a decision a tool composed for one exact call. Nothing reads an act out of a
// model's words, and an act the engine did not set is [KindOther], which is
// never delegated.
//
// # A delegate decides, the engine bounds
//
// A rule of the company document's `delegated_decisions` block names the kinds it
// delegates, one delegate seat (or two for a panel), and the people an
// escalation is put to. A delegate answers allow, escalate or deny with a
// confidence; [Combine] is what a request's answers come to, and every limit
// that turns an allow into an escalation is the engine's, checked before the
// verdict acts: a request the delegate made, asked for, handed on or leads; a
// cap per kind and delegate per hour ([Limits.AllowsPerHour]); a request that
// touches access, budgets or spend, data deletion, secrets or the company
// document, or one on an item labelled security, privacy or legal; and each
// kind's own conditions, read from the server or the code host when the
// verdict is given ([Unmet]), with what the kind's rule adds to them
// ([Release]): its own paths, and the checks it requires on a repository's
// branch where the code host requires none ([RequiredChecks]). A request no
// delegate answered in [Limits.Deadline], and every request once delegated
// decisions are turned off, goes to people. The company document may move each
// of [Limits] within a range and never switch one off ([DefaultLimits]).
//
// # One open request per subject
//
// A request is identified by who asks, its act and what it decides
// ([Subject]), never by its wording. A seat's repeat of a request that has not
// come to its end joins that request: nothing new is held, put to a delegate or
// shown to people. That is while it waits on a delegate or a person, and while
// its answer is on its way to the turn that asked and, allowed, is being made
// (a second request raised then reached its delegate after the first was
// carried out). A request whose denial its turn read, or whose call was made,
// is over, so the same ask after it is a new request. And a request whose act
// already happened before anybody decided it (a merge of a pull request that
// merged meanwhile) is answered by the engine, never put to a delegate
// ([OverruledAlreadyMerged]).
//
// # Values only
//
// The package holds the vocabulary and no behavior that reads a server: it is
// a leaf over gitref and words. Config, the run record, the tracker, the access
// log, the delegate's verdict tool (agent/builtin) and the engine's sweep all
// read these values, so none can mean something different by a panel, a low
// confidence or an unmet condition. [EscalatingPaths] is matched by
// [gitref.PathGlob] beside a rule's own globs, and [DeclaredFor] picks the
// checks a repository's branch requires, which the GitHub reads judge as check
// runs that succeeded on the commit decided.
//
// # What a person still sees
//
// Escalations, with the delegate's findings first; a daily digest of what was
// decided for them; a spot-check of one decision in N after the fact
// ([Sampled]); and every verdict in the access log.
package delegated

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// Kind is what a request is for: its act.
type Kind string

// The acts this build knows.
const (
	// KindSSHOperate is an agent's command on a server as its operate user.
	KindSSHOperate Kind = "ssh_operate"
	// KindPRMerge is merging one change, a Gitlet change or a GitHub pull
	// request, at exactly the head it was asked about.
	KindPRMerge Kind = "pr_merge"
	// KindDeploy is deploying one commit that holds a set of merged changes
	// to an environment.
	KindDeploy Kind = "deploy"
	// KindSpend is an integration's call that spends money or raises what may
	// be spent, such as an ad campaign's budget or a refund (internal/growth's
	// spend class): never delegated.
	KindSpend Kind = "spend"
	// KindPublicPost is a module's call that publishes to
	// customers, or retracts what it published: never delegated.
	KindPublicPost Kind = "public_post"
	// KindAccountAdmin is a module's call that manages a vendor
	// account's users, access, keys, billing or policies, or changes it
	// irreversibly: never delegated.
	KindAccountAdmin Kind = "account_admin"
	// KindOther is every request whose act the engine did not set: never
	// delegated.
	KindOther Kind = "other"
)

// Kinds is every act, the delegable first.
func Kinds() []Kind {
	return []Kind{KindSSHOperate, KindPRMerge, KindDeploy, KindSpend, KindPublicPost, KindAccountAdmin, KindOther}
}

// Valid reports whether k is an act this build knows.
func (k Kind) Valid() bool { return slices.Contains(Kinds(), k) }

// NeverDelegated is every act a person alone decides: the growth acts, which
// an admin answers at a fresh step-up (ADR-0171), and other.
func NeverDelegated() []Kind { return []Kind{KindSpend, KindPublicPost, KindAccountAdmin, KindOther} }

// Delegable reports whether a rule may delegate k: a known act outside
// [NeverDelegated], a closed set so an act added later is never delegable by
// omission.
func (k Kind) Delegable() bool {
	return slices.Contains([]Kind{KindSSHOperate, KindPRMerge, KindDeploy}, k)
}

// conversations begins the conversation of every request put to its delegates: a slash,
// where a message's has a colon (notify.SchedulePrefix's reason).
const conversations = "delegated/"

// Conversation is the conversation the held request id, of kind k, is decided in, its own
// alone. IT NAMES THE KIND: whoever reads a kept session knows which conversation it is of,
// and not what its runs were handed ([DecidesCommand]).
func (k Kind) Conversation(id string) string { return conversations + string(k) + "/" + id }

// DecidesCommand reports whether conversation is one a command for a server is decided in
// ([Kind.Conversation]), so its runs' briefs hold the command.
func DecidesCommand(conversation string) bool {
	return strings.HasPrefix(conversation, KindSSHOperate.Conversation(""))
}

// DelegableKinds is every act a rule may name.
func DelegableKinds() []Kind {
	var out []Kind
	for _, k := range Kinds() {
		if k.Delegable() {
			out = append(out, k)
		}
	}
	return out
}

// Verdict is a delegate's answer, or what a request's answers came to.
type Verdict string

// The three verdicts.
const (
	Allow    Verdict = "allow"
	Escalate Verdict = "escalate"
	Deny     Verdict = "deny"
)

// Verdicts is every verdict, in the order a delegate is offered them.
func Verdicts() []Verdict { return []Verdict{Allow, Escalate, Deny} }

// Valid reports whether v is a verdict.
func (v Verdict) Valid() bool { return slices.Contains(Verdicts(), v) }

// Confidence is how sure a delegate is of its verdict.
type Confidence string

// The two confidences.
const (
	High Confidence = "high"
	Low  Confidence = "low"
)

// Confidences is every confidence, the surer first.
func Confidences() []Confidence { return []Confidence{High, Low} }

// Valid reports whether c is a confidence.
func (c Confidence) Valid() bool { return slices.Contains(Confidences(), c) }

// The engine's closed words for why a request reached people over its
// delegates, how its answers combined, or why the engine answered it itself;
// each kind adds its own (an SSH always-escalate class's name).
const (
	OverruledSelf            = "self"
	OverruledLeads           = "leads"
	OverruledRateLimit       = "rate_limit"
	OverruledServerRateLimit = "server_rate_limit"
	OverruledLowConfidence   = "low_confidence"
	OverruledDisagreement    = "disagreement"
	OverruledDeadline        = "deadline"
	OverruledOff             = "delegation_off"
	OverruledLabel           = "sensitive_label"
	// OverruledAlreadyMerged is the engine's own answer to a merge whose pull
	// request merged before anybody decided it: not carried out, and no
	// delegate woken for it.
	OverruledAlreadyMerged = "already_merged"
)

// Given is one delegate's answer.
type Given struct {
	By         string
	Verdict    Verdict
	Confidence Confidence
}

// Outcome is what a request's answers come to so far.
type Outcome struct {
	// Decided is false while a panel waits on its other delegate.
	Decided bool
	Verdict Verdict
	// Overruled is why the outcome is not the answers' own verdict.
	Overruled []string
}

// Combine is what the answers given so far by delegates come to: an
// escalation or a low confidence from any delegate escalates at once; once
// every delegate answered, all allow allows and all deny denies, and anything
// else is a disagreement, which escalates.
func Combine(delegates []string, given []Given) Outcome {
	for _, g := range given {
		switch {
		case g.Confidence != High:
			return Outcome{Decided: true, Verdict: Escalate, Overruled: []string{OverruledLowConfidence}}
		case g.Verdict == Escalate:
			return Outcome{Decided: true, Verdict: Escalate}
		}
	}
	for _, d := range delegates {
		if !slices.ContainsFunc(given, func(g Given) bool { return g.By == d }) {
			return Outcome{}
		}
	}
	if len(given) == 0 {
		return Outcome{}
	}
	first := given[0].Verdict
	for _, g := range given[1:] {
		if g.Verdict != first {
			return Outcome{Decided: true, Verdict: Escalate, Overruled: []string{OverruledDisagreement}}
		}
	}
	return Outcome{Decided: true, Verdict: first}
}

// Subject is the identity of what a request of kind decides, over the fields
// its tool names in a fixed order: a merge's change, head and method, a
// deploy's repository, commit, environment and changes, a command's server as
// shown, its text and its stdin. The requester's reason is never a field, so
// the same ask in other words is the same subject.
func Subject(kind Kind, fields ...string) string {
	h := sha256.New()
	// LENGTH-PREFIXED, so no field's text can pass for the next field's start.
	write := func(field string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(field)))
		h.Write(n[:])
		h.Write([]byte(field))
	}
	write("crewlet.delegated.subject/" + string(kind))
	for _, f := range fields {
		write(f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// The categories every kind escalates, whatever its delegate answers; each
// kind says which of its requests touch one.
const (
	CategoryAccess   = "access_grants"
	CategoryBudget   = "budget_or_spend"
	CategoryDeletion = "data_deletion"
	CategorySecrets  = "secrets"
	CategoryCompany  = "company_document"
)

// Categories is every always-escalate category, in the order a reader is told.
func Categories() []string {
	return []string{CategoryAccess, CategoryBudget, CategoryDeletion, CategorySecrets, CategoryCompany}
}

// SensitiveLabels are the work item labels whose requests always escalate.
func SensitiveLabels() []string { return []string{"security", "privacy", "legal"} }

// SensitiveLabel is the first of labels that is sensitive, ignoring case, and
// whether there is one.
func SensitiveLabel(labels []string) (string, bool) {
	for _, l := range labels {
		if slices.Contains(SensitiveLabels(), strings.ToLower(strings.TrimSpace(l))) {
			return l, true
		}
	}
	return "", false
}

// Limits are the bounds the engine holds every delegate to, whatever a
// delegate answers: the company document may move each within the range its
// validator holds it to (config's delegated_decisions), never switch one off.
type Limits struct {
	// Deadline is how long a request waits on its delegates before it goes
	// to people.
	Deadline time.Duration
	// AllowsPerHour bounds one delegate's allows of one kind in one clock
	// hour (UTC), past which its requests go to people.
	AllowsPerHour int
	// ServerAllowsPerHour bounds the allows of ssh_operate commands on one
	// server in one clock hour (UTC), past which a command goes to people.
	ServerAllowsPerHour int
}

// DefaultLimits are the limits of a company document that sets none.
func DefaultLimits() Limits {
	return Limits{Deadline: DefaultDeadline, AllowsPerHour: DefaultAllowsPerHour,
		ServerAllowsPerHour: DefaultServerAllowsPerHour}
}

// DeadlineWords is the deadline as a person reads it: whole minutes as
// minutes, anything else as seconds.
func (l Limits) DeadlineWords() string {
	if l.Deadline%time.Minute == 0 {
		return words.Count(int(l.Deadline/time.Minute), "minute", "minutes")
	}
	return words.Count(int(l.Deadline/time.Second), "second", "seconds")
}

// DefaultAllowsPerHour is [Limits.AllowsPerHour] where the document sets none.
//
// THIRTY: one allow every two minutes, all hour. Requests past that are coming
// faster than any reviewer reads them, which is a loop or an incident.
const DefaultAllowsPerHour = 30

// DefaultServerAllowsPerHour is [Limits.ServerAllowsPerHour] where the
// document sets none.
//
// TEN: a routine operation on one server is a handful of commands an hour (a
// restart, a deploy step, a cleanup); an eleventh in the same hour is an
// incident or a loop, either of which a person should see.
const DefaultServerAllowsPerHour = 10

// DefaultDeadline is [Limits.Deadline] where the document sets none: a
// delegate's turn starts within a minute on an idle seat, and fifteen covers a
// launch retry and a queue of several requests.
const DefaultDeadline = 15 * time.Minute

// DefaultSampleOneIn is the spot-check rate a rule naming none takes: one
// decision in ten shown to people after the fact, a handful a week for a busy
// delegate.
const DefaultSampleOneIn = 10

// Sampled reports whether the decision of request is one of the one in oneIn
// a person spot-checks, by the request's digest: the same request is always
// the same answer, and no counter has to agree across the fleet.
func Sampled(request string, oneIn int) bool {
	if oneIn <= 1 {
		return oneIn == 1
	}
	sum := sha256.Sum256([]byte("crewlet.delegated.sample/" + request))
	return binary.BigEndian.Uint64(sum[:8])%uint64(oneIn) == 0
}
