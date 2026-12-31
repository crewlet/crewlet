package capability

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/toolname"
)

// MaxLines is the most bullet lines either section renders.
const MaxLines = 20

// MaxNotGranted is the most integrations a seat is told it is not granted: all
// of the engine's own, and ten more. Which ones there are, an administrator
// knows, and every name stands in every prompt.
const MaxNotGranted = 32

// The two sections' headings and the parts of their opening sentences.
const (
	YourAccessHeading = "## Your access"
	yourAccessIntro   = "What you can reach with your own credentials now. Crewlet holds each to the grant " +
		"an administrator sets for you, whatever a vendor's own settings say%s. This is " +
		"current on every turn, and wins over anything you remember or read earlier."

	ChangesHeading = "## What changed since your last turn"
	changesIntro   = "Your access changed. These lines replace anything you remember, or read earlier, about " +
		"the same access."
)

// asking is how a seat's section says that more access is asked for: with
// request_access where it is offered the tool, in a message where it is not, so a
// seat never reads of a tool it lacks (ADR-0214), and not at all in a turn that asks
// nobody, which names what it lacks in its report instead.
type asking int

const (
	asksInMessage asking = iota
	asksWithTool
	asksNobody
)

// YourAccess renders the "## Your access" section for a seat offered the
// builtins named in offered: one line per granted integration, one per box the
// seat's runs use, and one naming the integrations not granted, at most
// [MaxLines], asking for more as [asking] says. Empty for a company that
// connects no integration and runs no box. A function of the snapshot and the
// offer alone, so it is byte-stable while both are.
func YourAccess(s Snapshot, offered []string) string {
	if slices.Contains(offered, toolname.RequestAccess) {
		return yourAccess(s, asksWithTool)
	}
	return yourAccess(s, asksInMessage)
}

// YourAccessAskingNobody is [YourAccess] for a turn that asks nobody
// (internal/agent/turnctx's Turn.AsksNobody), whatever its seat is offered: every
// request for access is refused there.
func YourAccessAskingNobody(s Snapshot) string { return yourAccess(s, asksNobody) }

func yourAccess(s Snapshot, how asking) string {
	s = s.normal()
	if len(s.Integrations) == 0 && len(s.NotGranted) == 0 && len(s.Boxes) == 0 {
		return ""
	}
	var lines []string
	for _, in := range s.Integrations {
		lines = append(lines, "- "+integrationLine(in, s.name(in.Lane), how))
	}
	room := MaxLines - len(s.Boxes)
	if len(s.NotGranted) > 0 {
		room--
	}
	if len(lines) > room {
		rest := len(lines) - (room - 1)
		lines = append(lines[:room-1], fmt.Sprintf("- (and %d more integrations)", rest))
	}
	for _, b := range s.Boxes {
		lines = append(lines, "- "+boxLine(b, len(s.Boxes) > 1, voiceOf(ForSeat)))
	}
	if len(s.NotGranted) > 0 {
		names := make([]string, 0, len(s.NotGranted))
		for _, lane := range s.NotGranted[:min(len(s.NotGranted), MaxNotGranted)] {
			names = append(names, s.name(lane))
		}
		if more := len(s.NotGranted) - len(names); more > 0 {
			names = append(names, fmt.Sprintf("and %d more", more))
		}
		lines = append(lines, "- Not in your Crewlet grant: "+strings.Join(names, ", ")+
			". An administrator grants an integration under "+seataccess.AnyGrantPlace+".")
	}
	intro := fmt.Sprintf(yourAccessIntro, moreAccess(how))
	return strings.Join(append([]string{YourAccessHeading, intro}, lines...), "\n")
}

// moreAccess is what the section's opening says of asking for more.
func moreAccess(how asking) string {
	switch how {
	case asksWithTool:
		return ": ask one for more with `" + toolname.RequestAccess + "`"
	case asksNobody:
		return ". Nobody is asked for more in this work: name what you lack in `" + toolname.SubmitWork + "`"
	}
	return ": ask one for more in a message"
}

// integrationLine is one granted integration by its name, in its vendor's words,
// asked for more as [asking] says.
func integrationLine(in Integration, name string, how asking) string {
	head := name
	switch {
	case len(in.Scope) > 0 && in.ScopeMore > 0:
		head += fmt.Sprintf(" (%s, and %d more)", scopeList(in.Scope, in.ScopeLabels), in.ScopeMore)
	case len(in.Scope) > 0:
		head += " (" + scopeList(in.Scope, in.ScopeLabels) + ")"
	case in.ScopeMore > 0:
		head += fmt.Sprintf(" (%d scope entries)", in.ScopeMore)
	}
	if !in.On {
		return head + ": granted, and your account is not active yet, so its tools are unavailable."
	}
	var parts []string
	if in.Level != "" {
		parts = append(parts, in.levelSaid()+"."+in.noteSaid(name))
	}
	if len(in.PermissionNames) > 0 || len(in.Permissions) > 0 {
		parts = append(parts, permissionWords(in, name)...)
	}
	if len(parts) == 0 {
		whose := "your own account."
		if in.Shared {
			whose = "the company's account."
		}
		parts = append(parts, whose)
	}
	switch {
	case len(in.Grants) > 0 && in.GrantsMore > 0:
		parts = append(parts, fmt.Sprintf("Beside it: %s; and %d more.", strings.Join(in.Grants, "; "), in.GrantsMore))
	case len(in.Grants) > 0:
		parts = append(parts, "Beside it: "+strings.Join(in.Grants, "; ")+".")
	case in.GrantsMore > 0:
		parts = append(parts, "Beside it: "+count(in.GrantsMore, "more permission")+".")
	}
	parts = append(parts, grantSentence(in, name, how))
	if tool := toolSentence(seataccess.ToolState(in.Tool), false, voiceOf(ForSeat)); tool != "" {
		parts = append(parts, capitalized(tool))
	}
	for _, hc := range in.Commands {
		parts = append(parts, commandsSentence(hc))
	}
	return head + ": " + strings.Join(parts, " ")
}

// levelSaid is the lane's level as a line says it. A NAME THE VENDOR'S SIDE CHOSE IS
// QUOTED, since whoever may name a role there writes into every line that says it.
func (in Integration) levelSaid() string {
	if in.LevelFixed {
		return nameOr(in.LevelName, in.Level)
	}
	return seataccess.SaidLevel(in.Level, in.LevelName)
}

// noteSaid is what the level means, ready to follow the line that names it, and ""
// where nothing says. The vendor's own sentence is told as the vendor's, called name.
func (in Integration) noteSaid(name string) string {
	switch {
	case in.LevelNote == "":
		return ""
	case in.LevelFixed:
		return " " + in.LevelNote
	}
	return " " + name + " says of it: " + seataccess.SaidName(in.LevelNote) + "."
}

// grantSentence is where a lane's level, permissions and scope are decided (the
// seat's Crewlet grant, and the screen an administrator changes it on) and, on
// a lane that gives permissions one by one or takes grants, how the seat asks for the one permission it was
// refused, or, in a turn that asks nobody, where it names that one. What the
// vendor calls a permission and a scope is said here and not by request_access,
// whose text every seat reads whatever it is connected to.
func grantSentence(in Integration, name string, how asking) string {
	lane := seataccess.Lane(in.Lane)
	place := seataccess.GrantPlace(lane)
	if !lane.Valid() {
		place = seataccess.GrantPlaceAt(name)
	}
	out := "Your Crewlet grant sets this; an administrator changes it under " + place + "."
	terms := seataccess.GrantTermsOf(nil, lane)
	if in.GrantTerms != nil {
		terms = *in.GrantTerms
	}
	if terms == (seataccess.GrantTerms{}) {
		if how == asksWithTool && len(in.PermissionNames) > 0 {
			out += " Ask for one with " + toolname.RequestAccess + ": `integration` is `" + in.Lane +
				"`, `permission` its name here, and `level` `" + string(config.PermissionRead) + "` or `" +
				string(config.PermissionWrite) + "`."
		}
		return out
	}
	out += " When " + name + " refuses a call for a permission you lack (" + terms.Refusal + "), "
	switch how {
	case asksInMessage:
		// A person editing the token at the vendor is drift the next sync
		// undoes, which request_access says for a seat offered it.
		return out + "ask an administrator for that one permission in a message; never ask a person to change " +
			"your credential at " + name + " by hand."
	case asksNobody:
		return out + "name that one permission in `" + toolname.SubmitWork + "`."
	}
	out += "ask for that one permission with " + toolname.RequestAccess + ": `integration` is `" + in.Lane +
		"`, `permission` is " + terms.Permission
	if terms.Scope != "" {
		out += ", and `scope` " + terms.Scope
	}
	return out + "."
}

// commandsSentence is one SSH host's read commands, as the seat types them.
func commandsSentence(hc HostCommands) string {
	run := make([]string, 0, len(hc.Run))
	for _, line := range hc.Run {
		run = append(run, "`"+line+"`")
	}
	out := "Read commands on " + hc.Host + ": " + strings.Join(run, ", ")
	if hc.More > 0 {
		out += fmt.Sprintf(", and %d more", hc.More)
	}
	return out + "."
}

// permissionWords is the permissions in effect, what is requested and not in
// effect yet, and what the grant leaves out (noting what the app already
// holds), each in the names of the vendor, which is called vendor.
func permissionWords(in Integration, vendor string) []string {
	keys := slices.Sorted(maps.Keys(in.PermissionNames))
	for key := range in.Permissions {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	pending := map[string]config.PermissionLevel{}
	for _, entry := range pendingOf(in.Pending) {
		key, access := pendingEntry(entry)
		pending[key] = access
	}
	var held, requested, none []string
	for _, key := range keys {
		name := nameOr(in.PermissionNames[key], key)
		access := config.PermissionLevel(in.Permissions[key])
		if access != "" {
			held = append(held, name+" "+access.Label())
		}
		if want, ok := pending[key]; ok {
			requested = append(requested, name+" "+want.Label())
		} else if access == "" {
			none = append(none, name+appHoldsWords(in, key, vendor))
		}
	}
	var out []string
	if len(held) > 0 {
		out = append(out, strings.Join(held, ", ")+".")
	} else {
		out = append(out, "No permissions in effect.")
	}
	if len(requested) > 0 {
		out = append(out, "Requested in your Crewlet grant and not in effect yet, until an "+
			"owner accepts the app's new permissions at "+vendor+": "+
			strings.Join(requested, ", ")+".")
	}
	if len(none) > 0 {
		out = append(out, "Not in your Crewlet grant: "+strings.Join(none, ", ")+".")
	}
	return out
}

// appHoldsWords is what a permission the grant leaves out waits on at the
// vendor, where the seat's app already holds it: nothing up to the level the app
// holds, and an owner there past it. Empty where the app holds none.
func appHoldsWords(in Integration, key, vendor string) string {
	switch held := config.PermissionLevel(in.AppHolds[key]); held {
	case config.PermissionWrite:
		return " (the app already holds it at " + held.Label() + ", so nothing at " + vendor + " waits)"
	case config.PermissionRead:
		return " (the app already holds it at " + held.Label() + ", so that waits on nothing at " +
			vendor + "; " + config.PermissionWrite.Label() + " waits on an owner accepting it there)"
	}
	return ""
}

// ChangesBlock renders the "## What changed since your last turn" section: at
// most [MaxLines] change lines and a line counting the rest. Empty for no
// changes.
func ChangesBlock(changes []Change) string {
	if len(changes) == 0 {
		return ""
	}
	lines := []string{ChangesHeading, changesIntro}
	shown := changes
	if len(shown) > MaxLines {
		shown = shown[:MaxLines]
	}
	for _, c := range shown {
		lines = append(lines, "- "+c.Line)
	}
	if rest := len(changes) - len(shown); rest > 0 {
		noun := "changes"
		if rest == 1 {
			noun = "change"
		}
		lines = append(lines, fmt.Sprintf("- (and %d more %s: the rest is under \"Your access\")",
			rest, noun))
	}
	return strings.Join(lines, "\n")
}

func capitalized(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
