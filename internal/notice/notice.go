// Package notice is how a condition the engine detects reaches a company's
// administrators: a platform notice, keyed by its class and subject, open
// exactly while the condition holds, with nothing to answer.
//
// # Read, never written
//
// A notice is not a record (ADR-0116). Each producer reads it off facts the
// fleet already keeps (every node's heartbeat alarm marks, a finding the
// advisor raises), so a notice cannot outlive its condition, a restart cannot
// raise it again, two nodes reporting one condition give one notice, and
// whoever administers the company when it is read is who it reaches.
//
// # One notice per condition
//
// A condition the advisor also finds is one notice under the finding's class
// and subject, so the dashboard attaches the finding's fix to it: an alarm's is
// advisor.ClassEngineAlarm's of that kind, and the backup alarm the
// no-verified-backup finding, never a second notice beside it.
//
// An alarm about the nodes it stands on is one notice naming them all. One about
// a model, a tool server or a node that isn't there ([statelog.About]) is that
// one's: every data node judges it for the whole company, so the nodes that say
// it are no part of what is wrong, and two servers down are two notices, each
// with its own fix.
//
// # What the nodes meet at the vendors
//
// Two notices are about what the company is connected to, each worded in Title
// and Person: an API version this build calls that its vendor says is deprecated,
// and an app that refuses what a node signs with its time because the node's
// clock is off. Each is met by one node's process, so each node publishes them
// on its status record (internal/growth's Signals, internal/module/call's Clock)
// and every node reads the fleet's: a deprecation closes a day after the vendor
// last said it, a clock once the app takes what the node signs or the two agree.
//
// # What an installed module calls
//
// A module's file says what the module calls that its vendor takes away on a day.
// [FromModules] reads one notice off it from [RetiringWithin] before that day, of the
// same class as a version this build calls. An update of the MODULE ends it, so that
// is what it says, and the file of the next version no longer names it.
//
// # The redirect a person registered
//
// A client a person registered at its vendor (a Google consent product's, an
// MCP server's own) lists the redirect URIs a sign-in may come back to, and
// only a person changes that list. Each grant records the redirect it came
// back through, so [FromRedirects] reads one notice off the clients whose last
// grant came back elsewhere than the answering node's callback now: an address
// moved at a restart. It names each client and closes for it once it signs in
// through the new address; a grant recorded without a redirect proves nothing.
//
// # The email budgets
//
// An email budget that is used up turns emails away without a turn that says so,
// so [FromEmailBudgets] tells it for as long as its window lasts, with the
// setting that raises it.
package notice

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ClassConversationHeld is a conversation the engine holds because it failed the
// same way twice (ADR-0117); its subject is the seat, Name the conversation,
// and Cause how it failed: [CauseContextExhausted], [CauseOutOfMemory] or
// [CauseRequestRefused].
const ClassConversationHeld = "conversation.held"

// The causes of a held conversation ([Notice.Cause]), as its hold names them.
const (
	CauseContextExhausted = "context_exhausted"
	CauseOutOfMemory      = "out_of_memory"
	CauseRequestRefused   = "request_refused"
)

// AlarmAfter is how long an alarm stands before it reaches the administrators:
// the deferral grace, past which the engine itself stops waiting for a
// condition to clear on its own (ADR-0015: the threshold is borrowed).
const AlarmAfter = statelog.DeferralGrace

// Notice is one condition an administrator should know about.
type Notice struct {
	// Class is the class of the finding whose fix ends it, or one this package
	// names for a condition no finding carries.
	Class   string          `json:"class"`
	Subject advisor.Subject `json:"subject"`
	// Since is when the condition began, zero where its producer cannot say.
	Since time.Time `json:"since,omitzero"`
	// Nodes are the nodes an alarm stands on, sorted; empty for one about a model
	// or a tool server, and for a finding.
	Nodes []string `json:"nodes,omitempty"`
	// Cause is how a held conversation failed; empty for every other notice.
	Cause string `json:"cause,omitempty"`
	// Alarm is the kind of the alarm that raised the notice, whatever class and
	// subject it stands under; empty for one that no alarm raised.
	Alarm string `json:"alarm,omitempty"`
	// Title and Person are the notice in words for a company owner: the raising
	// alarm's ([statelog.Alarm.Title]), naming the model or the tool server it is
	// about, or this package's for what a growth product met, a moved redirect and an
	// email budget that is used up.
	// Empty on a finding's notice, which carries its own, a held conversation's,
	// and an alarm of a kind this build does not raise.
	Title  string `json:"title,omitempty"`
	Person string `json:"person,omitempty"`
	// Finding is the Advisor's finding whose fix ends the notice, nil where
	// none stands (a held conversation, an alarm whose own words say all there is
	// to know of it).
	Finding *FindingRef `json:"finding"`
	// Redirect is an [ClassOAuthRedirectMoved] notice's new URI and stale
	// clients; nil on every other notice.
	Redirect *RedirectMoved `json:"redirect,omitempty"`
}

// FindingRef names the finding a notice is ended by, as a row draws it.
type FindingRef struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Fix is the finding's fix in one sentence.
	Fix string `json:"fix"`
}

// Listed is a finding the Advisor keeps, with its id.
type Listed struct {
	ID      string
	Finding advisor.Finding
}

// WithFindings is notices with each one's finding named: the first listed of its
// class, its subject and its alarm.
func WithFindings(notices []Notice, listed []Listed) []Notice {
	for i := range notices {
		notices[i].Finding = findingOf(notices[i], listed)
	}
	return notices
}

// findingOf is n's finding among listed, nil where it has none. The alarm is told
// apart where the finding is one's ([advisor.AlarmOf]): a tool server may have two.
func findingOf(n Notice, listed []Listed) *FindingRef {
	for _, l := range listed {
		f := l.Finding
		of := advisor.AlarmOf(f)
		if string(f.Class) == n.Class && f.Subject == n.Subject && (of == "" || of == n.Alarm) {
			return &FindingRef{ID: l.ID, Title: f.Title, Fix: f.Fix.Sentence}
		}
	}
	return nil
}

// key is what makes two notices one.
type key struct {
	class   string
	subject advisor.Subject
	alarm   string
}

func (n Notice) key() key { return key{n.Class, n.Subject, n.Alarm} }

// Alarms is every alarm that stands, as the answering node hears of it.
type Alarms struct {
	// Nodes is what each live node says of itself.
	Nodes []NodeAlarms
	// Company is each alarm about one thing of the company's ([coord.CompanyAlarmRuns]),
	// one that has only just cleared included.
	Company []coord.AlarmRun
}

// NodeAlarms is one live node's alarm marks, as its last heartbeat carried them.
type NodeAlarms struct {
	Node  string
	Marks []coord.AlarmMark
}

// subjects is what an alarm about neither a node nor a log is about, as the advisor's
// finding of it names it.
var subjects = map[statelog.About]advisor.SubjectKind{
	statelog.AboutModel:      advisor.SubjectModel,
	statelog.AboutToolServer: advisor.SubjectToolServer,
	statelog.AboutNode:       advisor.SubjectNode,
}

// SubjectOf is what r's alarm is about, and the alarm itself for a kind that only a newer
// build raises, whose names this one cannot place.
func SubjectOf(r coord.AlarmRun) advisor.Subject {
	if kind, known := subjects[statelog.AboutOf(statelog.Kind(r.Kind))]; known {
		return advisor.Subject{Kind: kind, Name: r.Entry}
	}
	return advisor.Subject{Kind: advisor.SubjectAlarm, Name: r.Kind}
}

// alarmFindings are the alarms the advisor finds under a class of their own; every
// other is [advisor.ClassEngineAlarm]'s, by its kind.
var alarmFindings = map[string]Notice{
	string(statelog.KindBackupAge): {Class: string(advisor.ClassNoVerifiedBackup),
		Subject: advisor.Subject{Kind: advisor.SubjectCompany}},
}

// FromAlarms is one notice per alarm raised at least [AlarmAfter] before now: of
// one about the nodes that say it, its kind, since the earliest raise on any and
// naming every one; of one about a thing of the company's, its kind and that one.
// A mark that says no raise instant has no known age, so alone it is not past the
// threshold. One that halts work ([statelog.Halts]) waits for nothing: no time
// ends it.
func FromAlarms(alarms Alarms, now time.Time) []Notice {
	var raised []Notice
	raise := func(kind statelog.Kind, of advisor.Subject, since time.Time, nodes ...string) {
		n, elsewhere := alarmFindings[string(kind)]
		if !elsewhere {
			n = Notice{Class: string(advisor.ClassEngineAlarm), Subject: of}
		}
		n.Alarm, n.Since, n.Nodes = string(kind), since, nodes
		n.Title, n.Person, _ = statelog.PersonWords(kind)
		if of.Kind != advisor.SubjectAlarm {
			n.Title += ": " + of.Name
		}
		raised = append(raised, n)
	}
	for _, n := range alarms.Nodes {
		for _, m := range n.Marks {
			raise(statelog.Kind(m.Kind), advisor.Subject{Kind: advisor.SubjectAlarm, Name: m.Kind}, m.Since, n.Node)
		}
	}
	for _, r := range alarms.Company {
		if r.Stands {
			raise(statelog.Kind(r.Kind), SubjectOf(r), r.Since)
		}
	}
	return slices.DeleteFunc(Merge(raised), func(n Notice) bool {
		return !statelog.Halts(statelog.Kind(n.Alarm)) &&
			(n.Since.IsZero() || now.Sub(n.Since) < AlarmAfter)
	})
}

// FromFindings is one notice per finding that blocks the company and is the
// owner's to fix. A finding of an alarm is the alarm's notice, which says since when
// and on which nodes, so it is left to [FromAlarms].
func FromFindings(findings []advisor.Finding) []Notice {
	alarmed := map[key]bool{}
	for _, n := range alarmFindings {
		alarmed[n.key()] = true
	}
	var out []Notice
	for _, f := range findings {
		n := Notice{Class: string(f.Class), Subject: f.Subject}
		if f.Severity != advisor.SeverityBlocks || f.Actor != advisor.ActorOwner ||
			f.Class == advisor.ClassEngineAlarm || alarmed[n.key()] {
			continue
		}
		out = append(out, n)
	}
	return Merge(out)
}

// FromConversationHolds is one notice per held conversation of a seat handleOf
// names; a hold of a seat the company no longer has is left to its removal.
func FromConversationHolds(holds []coord.ConversationHold, handleOf func(uuid.UUID) (string, bool)) []Notice {
	var out []Notice
	for _, h := range holds {
		handle, known := handleOf(h.Seat)
		if !known {
			continue
		}
		out = append(out, Notice{Class: ClassConversationHeld, Since: h.At, Cause: h.Kind,
			Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: handle, Name: h.Conversation}})
	}
	return Merge(out)
}

// ClassAPIVersionRetiring is a vendor API version this build calls that its
// vendor says is deprecated; its subject is the integration, Name its kind and
// the version ("meta_ads/v23.0"). For what an installed module calls and its
// vendor takes away, Name is the connection ([FromModules]).
const ClassAPIVersionRetiring = "api_version_retiring"

// RetiringWithin is how far ahead of a vendor's retirement of an API version
// its notice opens: 90 days, the span vendors announce a retirement over
// (Meta's version deprecations, Apple's API versions) and room for an upgrade.
const RetiringWithin = 90 * 24 * time.Hour

// NodeGrowth is one live node's growth signals, as its status record carries
// them.
type NodeGrowth struct {
	Node    string
	Signals coord.GrowthSignals
}

// FromDeprecations is one notice per API version this build calls that a node
// heard its vendor call deprecated, keyed by the product and the version, and
// worded with the name catalogs has for the product's API.
func FromDeprecations(catalogs []growth.Catalog, nodes []NodeGrowth, now time.Time) []Notice {
	api := map[string]string{}
	var out []Notice
	for _, c := range catalogs {
		api[c.Kind] = c.API
	}
	for _, n := range nodes {
		for _, d := range n.Signals.Deprecations {
			name := cmp.Or(api[d.Product], d.Product)
			out = append(out, retiring(d.Product, name, d.Version, d.Retires, d.Since, n.Node, now))
		}
	}
	return Merge(out)
}

// retiring is one retirement's notice, in the words a company owner reads.
func retiring(kind, api, version string, retires, since time.Time, node string, now time.Time) Notice {
	n := Notice{Class: ClassAPIVersionRetiring, Since: since,
		Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: kind + "/" + version},
		Nodes:   []string{node}, Title: fmt.Sprintf("%s %s is retiring", api, version)}
	switch {
	case retires.IsZero():
		n.Person = fmt.Sprintf("This Crewlet build calls %s %s, which the vendor has deprecated. Update "+
			"Crewlet before the vendor retires it.", api, version)
	case !retires.After(now):
		n.Person = fmt.Sprintf("This Crewlet build calls %s %s, which the vendor retired on %s. Update "+
			"Crewlet now.", api, version, retires.UTC().Format("2 January 2006"))
	default:
		n.Person = fmt.Sprintf("This Crewlet build calls %s %s, which the vendor retires on %s. Update "+
			"Crewlet before then.", api, version, retires.UTC().Format("2 January 2006"))
	}
	return n
}

// ModuleRetirement is something an installed module calls that its vendor takes away.
type ModuleRetirement struct {
	// Connection is the company's connection whose page updates the module, and Module
	// what the module is called.
	Connection, Module string

	// What goes, in the vendor's words, and Day when.
	What string
	Day  time.Time
}

// FromModules is one notice per retirement that is within [RetiringWithin] of now, or past.
func FromModules(all []ModuleRetirement, now time.Time) []Notice {
	var out []Notice
	for _, r := range all {
		if r.Day.Sub(now) > RetiringWithin {
			continue
		}
		title, ends, update := r.What+" is retiring", "ends", "before then"
		if !r.Day.After(now) {
			title, ends, update = r.What+" has retired", "ended", "now"
		}
		out = append(out, Notice{Class: ClassAPIVersionRetiring, Since: r.Day.Add(-RetiringWithin),
			Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: r.Connection},
			Title:   title,
			Person: fmt.Sprintf("The module %s calls %s, which %s on %s. Update the module %s.",
				r.Module, r.What, ends, r.Day.UTC().Format("2 January 2006"), update)})
	}
	return Merge(out)
}

// ClassClockSkew is an app refusing what a node signs with its time while the clocks of the
// two stand more than a minute apart; its subject is the integration, Name the connection,
// and Nodes the nodes whose clocks are off.
const ClassClockSkew = "clock_skew"

// RefusedClock is one live node's clock that an app refuses.
type RefusedClock struct {
	// Node is the node, and App what the app is called.
	Node, App string
	coord.RefusedClock
}

// FromClocks is one notice per connection whose app refuses what a node signs for that
// node's clock, naming every such node, in the words of the one furthest off.
func FromClocks(all []RefusedClock) []Notice {
	by := map[string][]RefusedClock{}
	for _, c := range all {
		by[c.Connection] = append(by[c.Connection], c)
	}
	var out []Notice
	for _, connection := range slices.Sorted(maps.Keys(by)) {
		off := by[connection]
		n := Notice{Class: ClassClockSkew, Title: off[0].App + " refuses what Crewlet signs",
			Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: connection}}
		most := off[0].Ahead
		for _, c := range off {
			n.Nodes = append(n.Nodes, c.Node)
			if c.Ahead.Abs() > most.Abs() {
				most = c.Ahead
			}
			if n.Since.IsZero() || !c.Since.IsZero() && c.Since.Before(n.Since) {
				n.Since = c.Since
			}
		}
		way := "ahead of"
		if most < 0 {
			way = "behind"
		}
		who, set := "The clock of the server "+off[0].Node+" is about", "it"
		if len(off) > 1 {
			who, set = fmt.Sprintf("The clocks of %d servers are up to", len(off)), "their clocks"
		}
		n.Person = fmt.Sprintf("%s %s %s %s's, so it refuses what Crewlet signs there. Have %s set by a "+
			"time server (NTP).", who, statelog.Spoken(most.Abs()), way, off[0].App, set)
		out = append(out, n)
	}
	return Merge(out)
}

// Read is every notice the advisor's findings, the alarms that stand, the
// engine's held conversations, what the growth products meet ([FromDeprecations]), the
// clocks that apps refuse ([FromClocks]), the OAuth clients a moved address left behind
// ([FromRedirects]) and the email budgets that are used up ([FromEmailBudgets]) raise at now.
func Read(findings []advisor.Finding, alarms Alarms, held, vendors, redirects, emails []Notice, now time.Time) []Notice {
	return Merge(FromFindings(findings), FromAlarms(alarms, now), held, vendors, redirects, emails)
}

// Merge is lists as one notice per class, subject and alarm: the earliest instant
// any of them began, and every node any stands on. Ordered oldest first, then by
// class, subject and alarm, so two reads of one fleet list them alike.
func Merge(lists ...[]Notice) []Notice {
	at := map[key]int{}
	out := []Notice{}
	for _, list := range lists {
		for _, n := range list {
			i, seen := at[n.key()]
			if !seen {
				at[n.key()] = len(out)
				n.Nodes = slices.Clone(n.Nodes)
				out = append(out, n)
				continue
			}
			m := &out[i]
			if !n.Since.IsZero() && (m.Since.IsZero() || n.Since.Before(m.Since)) {
				m.Since = n.Since
			}
			m.Nodes = append(m.Nodes, n.Nodes...)
		}
	}
	for i := range out {
		slices.Sort(out[i].Nodes)
		out[i].Nodes = slices.Compact(out[i].Nodes)
	}
	slices.SortFunc(out, func(a, b Notice) int {
		return cmp.Or(compareSince(a.Since, b.Since), cmp.Compare(a.Class, b.Class),
			cmp.Compare(string(a.Subject.Kind), string(b.Subject.Kind)), cmp.Compare(a.Subject.Name, b.Subject.Name),
			cmp.Compare(a.Subject.Seat, b.Subject.Seat), cmp.Compare(a.Subject.Unit, b.Subject.Unit),
			cmp.Compare(a.Subject.Schedule, b.Subject.Schedule), cmp.Compare(a.Alarm, b.Alarm))
	})
	return out
}

// compareSince orders known instants oldest first, and an unknown one last.
func compareSince(a, b time.Time) int {
	switch {
	case a.IsZero() || b.IsZero():
		return cmp.Compare(boolInt(a.IsZero()), boolInt(b.IsZero()))
	default:
		return a.Compare(b)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
