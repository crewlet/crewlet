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
		"an administrator sets for you, whatever a vendor's own settings say: ask one for more %s. This is " +
		"current on every turn, and wins over anything you remember or read earlier."

	ChangesHeading = "## What changed since your last turn"
	changesIntro   = "Your access changed. These lines replace anything you remember, or read earlier, about " +
		"the same access."
)

// YourAccess renders the "## Your access" section for a seat offered the
// builtins named in offered: one line per granted integration, one per box the
// seat's runs use, and one naming the integrations not granted, at most
// [MaxLines], asking for more as [askedWith] says. Empty for a company that
// connects no integration and runs no box. A function of the snapshot and the
// offer alone, so it is byte-stable while both are.
func YourAccess(s Snapshot, offered []string) string {
	s = s.normal()
	if len(s.Integrations) == 0 && len(s.NotGranted) == 0 && len(s.Boxes) == 0 {
		return ""
	}
	requestAccess := slices.Contains(offered, toolname.RequestAccess)
	var lines []string
	for _, in := range s.Integrations {
		lines = append(lines, "- "+integrationLine(in, s.name(in.Lane), requestAccess))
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
			". An administrator grants an integration under Settings, Integrations, then "+
			"its Agents tab.")
	}
	intro := fmt.Sprintf(yourAccessIntro, askedWith(requestAccess))
	return strings.Join(append([]string{YourAccessHeading, intro}, lines...), "\n")
}

// askedWith is how the seat asks an administrator for access: with
// request_access where it is offered the tool, and in a message where it is
// not, so a seat never reads of a tool it lacks (ADR-0214).
func askedWith(requestAccess bool) string {
	if requestAccess {
		return "with `" + toolname.RequestAccess + "`"
	}
	return "in a message"
}

// integrationLine is one granted integration by its name, in its vendor's words,
// asked for more as [askedWith] says.
func integrationLine(in Integration, name string, requestAccess bool) string {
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
		level := nameOr(in.LevelName, in.Level) + "."
		if in.LevelNote != "" {
			level += " " + in.LevelNote
		}
		parts = append(parts, level)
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
	if len(in.Grants) > 0 {
		parts = append(parts, "Beside it: "+strings.Join(in.Grants, "; ")+".")
	}
	parts = append(parts, grantSentence(in, name, requestAccess))
	if tool := toolSentence(seataccess.ToolState(in.Tool), false, voiceOf(ForSeat)); tool != "" {
		parts = append(parts, capitalized(tool))
	}
	for _, hc := range in.Commands {
		parts = append(parts, commandsSentence(hc))
	}
	return head + ": " + strings.Join(parts, " ")
}

// grantSentence is where a lane's level, permissions and scope are decided (the
// seat's Crewlet grant, and the screen an administrator changes it on) and, on
// a lane that takes grants, how the seat asks for the one permission it was
// refused. What the vendor calls a permission and a scope is said here and not
// by request_access, whose text every seat reads whatever it is connected to.
func grantSentence(in Integration, name string, requestAccess bool) string {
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
		return out
	}
	out += " When " + name + " refuses a call for a permission you lack (" + terms.Refusal + "), "
	if !requestAccess {
		// A person editing the token at the vendor is drift the next sync
		// undoes, which request_access says for a seat offered it.
		return out + "ask an administrator for that one permission " + askedWith(false) +
			"; never ask a person to change your credential at " + name + " by hand."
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
