package capability

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/textcut"
)

// ChangeKind is what one change to a seat's access is. THE CLOSED LIST: a
// difference between two snapshots that is none of these is no change, which
// is how a credential's rotation, a model, the roster, the mission, a profile,
// a schedule, a budget and an MCP tool's definition stay out of it.
type ChangeKind string

// The change kinds.
const (
	ChangeIntegrationOn     ChangeKind = "integration_on"
	ChangeIntegrationOff    ChangeKind = "integration_off"
	ChangeLevel             ChangeKind = "level_changed"
	ChangePermission        ChangeKind = "permission_changed"
	ChangeScopeAdded        ChangeKind = "scope_added"
	ChangeScopeRemoved      ChangeKind = "scope_removed"
	ChangePendingStarted    ChangeKind = "pending_started"
	ChangePendingCleared    ChangeKind = "pending_cleared"
	ChangeToolState         ChangeKind = "tool_state_changed"
	ChangeServerAdded       ChangeKind = "server_added"
	ChangeServerRemoved     ChangeKind = "server_removed"
	ChangeToolLevel         ChangeKind = "tool_level_changed"
	ChangePolicyAdded       ChangeKind = "policy_added"
	ChangePolicyRemoved     ChangeKind = "policy_removed"
	ChangeSetupStepAdded    ChangeKind = "setup_step_added"
	ChangeSetupStepRemoved  ChangeKind = "setup_step_removed"
	ChangeSetupStepModified ChangeKind = "setup_step_changed"
	ChangeBoxAdded          ChangeKind = "box_added"
	ChangeBoxRemoved        ChangeKind = "box_removed"
	ChangeBoxChanged        ChangeKind = "box_changed"
	ChangeGrantAdded        ChangeKind = "grant_added"
	ChangeGrantRemoved      ChangeKind = "grant_removed"
)

// ChangeKinds is the closed list, in the order a turn is told them.
var ChangeKinds = []ChangeKind{
	ChangeIntegrationOn, ChangeIntegrationOff, ChangeLevel, ChangePermission,
	ChangeScopeAdded, ChangeScopeRemoved, ChangePendingStarted, ChangePendingCleared,
	ChangeToolState, ChangeServerAdded, ChangeServerRemoved, ChangeToolLevel,
	ChangePolicyAdded, ChangePolicyRemoved,
	ChangeSetupStepAdded, ChangeSetupStepRemoved, ChangeSetupStepModified,
	ChangeBoxAdded, ChangeBoxRemoved, ChangeBoxChanged,
	ChangeGrantAdded, ChangeGrantRemoved,
}

// Valid reports whether k is one of [ChangeKinds].
func (k ChangeKind) Valid() bool { return slices.Contains(ChangeKinds, k) }

// MaxLineBytes is the longest change line a turn is told.
const MaxLineBytes = 300

// Change is one change to a seat's access, whole: what it is about, the
// values either side, and the line the seat is told.
type Change struct {
	Kind ChangeKind `json:"kind"`

	// Vendor is who the change is about as a person reads it: the vendor's
	// name for an integration, the server's name for an MCP server.
	Vendor string `json:"vendor"`

	// Lane is the integration lane, empty for every other change.
	Lane string `json:"lane,omitempty"`

	// Items are what the change names: scope entries, a permission's name,
	// tool names, a setup step's name.
	Items []string `json:"items,omitempty" untrusted:"name"`

	// From and To are the values either side, as a person reads them: level
	// names, a permission's grant, a tool state.
	From string `json:"from,omitempty" untrusted:"name"`
	To   string `json:"to,omitempty" untrusted:"name"`

	// Line is what the seat is told, at most [MaxLineBytes].
	Line string `json:"line"`
}

// Access reports a change to what the seat reaches with its own credentials or
// runs in: an integration's, an MCP server's or a box's, which a note it kept
// may contradict.
func (c Change) Access() bool { return c.Lane != "" || c.serverChange() || c.boxChange() }

func (c Change) serverChange() bool {
	return c.Kind == ChangeServerAdded || c.Kind == ChangeServerRemoved || c.Kind == ChangeToolLevel
}

// Terms is what a note naming this change contains: the vendor's name, the
// lane, the scope entries, permission names, the level names before and
// after, an MCP server's name, and what a box change names. Nil for a change
// that is not [Change.Access].
func (c Change) Terms() []string {
	if !c.Access() {
		return nil
	}
	terms := []string{c.Vendor}
	if c.boxChange() {
		terms = append(terms, c.boxTerms()...)
	}
	if c.Lane != "" {
		terms = append(terms, c.Lane)
		switch c.Kind {
		case ChangeScopeAdded, ChangeScopeRemoved, ChangePermission,
			ChangePendingStarted, ChangePendingCleared, ChangeGrantAdded, ChangeGrantRemoved:
			terms = append(terms, c.Items...)
		case ChangeLevel:
			terms = append(terms, c.From, c.To)
		}
	}
	out := make([]string, 0, len(terms))
	for _, t := range terms {
		t = strings.TrimSpace(t)
		if t != "" && !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, t) }) {
			out = append(out, t)
		}
	}
	return out
}

// Diff is every change from old to now, in the order a turn is told them:
// integrations by lane, then MCP servers, policies, box setup and the boxes.
//
// AGAINST WHAT THE SEAT WAS LAST TOLD, never the previous revision: a revert
// is a change back, and an unchanged revision applied again is nothing.
func Diff(old, now Snapshot) []Change { return DiffFor(old, now, ForSeat) }

// DiffFor is [Diff] with each line worded for audience: the seat, told its own
// access, or a person reading about the seat's.
func DiffFor(old, now Snapshot, audience Audience) []Change {
	v := voiceOf(audience)
	// AT ONE LEVEL: a snapshot shortened to fit is compared with the other
	// shortened alike, so what one level leaves out is never told as gone.
	level := max(old.Compact, now.Compact)
	old, now = old.at(level), now.at(level)
	var out []Change
	out = append(out, integrationChanges(old, now, v)...)
	out = append(out, serverChanges(old.MCP, now.MCP, v)...)
	out = append(out, foldedChange(ChangeServerAdded, ChangeServerRemoved, "Tool servers",
		old.MCP, now.MCP, old.MCPMore, now.MCPMore, old.MCPDigest, now.MCPDigest,
		"tool servers changed past the ones "+v.told+" by name.")...)
	out = append(out, policyChanges(old.Policies, now.Policies)...)
	out = append(out, foldedChange(ChangePolicyAdded, ChangePolicyRemoved, "Policy",
		old.Policies, now.Policies, old.PoliciesMore, now.PoliciesMore, old.PoliciesDigest, now.PoliciesDigest,
		"the company's policies changed past the ones "+v.told+" here; "+v.your+" system prompt holds them all.")...)
	out = append(out, setupChanges(old.Setup, now.Setup)...)
	out = append(out, foldedChange(ChangeSetupStepModified, ChangeSetupStepModified, "Box setup",
		old.Setup, now.Setup, old.SetupMore, now.SetupMore, old.SetupDigest, now.SetupDigest,
		"steps changed past the ones "+v.told+" by name.")...)
	out = append(out, boxChanges(old, now, v)...)
	for i := range out {
		out[i].Line = textcut.Within(out[i].Line, MaxLineBytes)
	}
	return out
}

func integrationChanges(old, now Snapshot, v voice) []Change {
	before := map[string]Integration{}
	for _, in := range old.Integrations {
		before[in.Lane] = in
	}
	after := map[string]Integration{}
	for _, in := range now.Integrations {
		after[in.Lane] = in
	}
	lanes := slices.Sorted(maps.Keys(before))
	for lane := range after {
		if _, ok := before[lane]; !ok {
			lanes = append(lanes, lane)
		}
	}
	slices.Sort(lanes)
	var out []Change
	for _, lane := range lanes {
		was, had := before[lane]
		is, has := after[lane]
		vendor := now.name(lane)
		if !has {
			vendor = old.name(lane)
		}
		base := Change{Vendor: vendor, Lane: lane}
		switch {
		case has && is.On && (!had || !was.On):
			c := base
			c.Kind, c.To = ChangeIntegrationOn, is.LevelName
			account := " " + v.your + " own account"
			if is.Shared {
				account = " access through the company's account"
			}
			c.Line = vendor + ": " + v.have + account + grantedAt(is) + "."
			out = append(out, c)
			continue
		case had && was.On && (!has || !is.On):
			c := base
			c.Kind, c.From = ChangeIntegrationOff, was.LevelName
			c.Line = vendor + ": no longer in " + v.your + " Crewlet grant."
			if has {
				c.Line = vendor + ": " + v.your + " account is not active now, so its tools are unavailable."
			}
			out = append(out, c)
			continue
		case !had || !was.On || !has || !is.On:
			// NEITHER SIDE CAN ACT: a grant whose account is not made yet,
			// or one turned off at the vendor, changes nothing the seat can
			// use until it is on.
			continue
		}
		out = append(out, laneChanges(base, was, is, v)...)
		// A BASELINE FROM BEFORE GRANTS WERE TOLD told none, so none is a
		// change from it: "Your access" says them.
		if old.V >= grantsFrom {
			out = append(out, grantChanges(base, was, is, v)...)
		}
	}
	return out
}

// grantChanges is each grant the credential gained or lost beside its level,
// told once. A grant whose lapse moved is the same grant. WHERE EITHER SIDE IS FOLDED,
// one that may only have moved past the fold is not told by name, and the digest of
// them all says whether any came or went, which one more line tells.
func grantChanges(base Change, was, is Integration, v voice) []Change {
	had, has := grantNames(was.Grants), grantNames(is.Grants)
	added := within(minus(has, had), had, was.GrantsMore)
	var out []Change
	for _, line := range is.Grants {
		if !slices.Contains(added, grantNamed(line)) {
			continue
		}
		c := base
		c.Kind, c.Items = ChangeGrantAdded, []string{grantNamed(line)}
		c.Line = fmt.Sprintf("%s: %s Crewlet grant now adds %s beside %s level.", base.Vendor, v.your, line, v.your)
		out = append(out, c)
	}
	for _, name := range within(minus(had, has), has, is.GrantsMore) {
		c := base
		c.Kind, c.Items = ChangeGrantRemoved, []string{name}
		c.Line = fmt.Sprintf("%s: %s is no longer in %s Crewlet grant.", base.Vendor, name, v.your)
		out = append(out, c)
	}
	if was.GrantsDigest != is.GrantsDigest {
		before, now := len(was.Grants)+was.GrantsMore, len(is.Grants)+is.GrantsMore
		c := base
		c.Kind = ChangeGrantAdded
		if now < before {
			c.Kind = ChangeGrantRemoved
		}
		c.Line = fmt.Sprintf("%s: what %s Crewlet grant adds beside %s level changed, and not all of it is "+
			"told by name; %s %s there.", base.Vendor, v.your, v.your, v.hold, count(now, "permission"))
		out = append(out, c)
	}
	return out
}

// within is what of moved the sorted list shown settles: all of it, or, where more
// entries are folded behind shown, only what would stand among the shown ones.
func within(moved, shown []string, more int) []string {
	if more == 0 {
		return moved
	}
	return slices.DeleteFunc(moved, func(e string) bool {
		return len(shown) == 0 || e > shown[len(shown)-1]
	})
}

// grantNames is the grants lines name, sorted.
func grantNames(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, grantNamed(line))
	}
	return sortedSet(out)
}

// grantNamed is a grant's line ([Integration.Grants]) up to when it lapses: which
// permission, and where. A name that holds " until " is in quotes, which are passed over.
func grantNamed(line string) string {
	for i := 0; i < len(line); i++ {
		if strings.HasPrefix(line[i:], " until ") {
			return line[:i]
		}
		if quoted, err := strconv.QuotedPrefix(line[i:]); err == nil && line[i] == '"' {
			i += len(quoted) - 1
		}
	}
	return line
}

// grantedAt is " at <level>, in <scope>" for a lane just granted.
func grantedAt(in Integration) string {
	var b strings.Builder
	if in.LevelName != "" {
		b.WriteString(" at " + in.levelSaid())
	}
	if len(in.Scope) > 0 {
		if b.Len() > 0 {
			b.WriteString(",")
		}
		b.WriteString(" in " + scopeList(in.Scope, in.ScopeLabels))
	}
	return b.String()
}

// laneChanges is what moved on a lane the seat could act on before and can
// now.
func laneChanges(base Change, was, is Integration, v voice) []Change {
	var out []Change
	vendor := base.Vendor
	if was.Level != is.Level {
		c := base
		c.Kind, c.From, c.To = ChangeLevel, nameOr(was.LevelName, was.Level), nameOr(is.LevelName, is.Level)
		c.Line = fmt.Sprintf("%s: %s Crewlet grant now sets %s level to %s (was %s).",
			vendor, v.your, v.your, is.levelSaid(), was.levelSaid())
		c.Line += is.noteSaid(vendor)
		out = append(out, c)
	}
	names := maps.Clone(is.PermissionNames)
	if names == nil {
		names = map[string]string{}
	}
	for key, name := range was.PermissionNames {
		if _, ok := names[key]; !ok {
			names[key] = name
		}
	}
	wasPending, isPending := pendingOf(was.Pending), pendingOf(is.Pending)
	// A REQUEST THAT CAME INTO EFFECT is told once, as that, rather than
	// again as the permission it moved.
	arrived := map[string]bool{}
	for _, entry := range minus(wasPending, isPending) {
		key, access := pendingEntry(entry)
		arrived[key] = config.PermissionLevel(is.Permissions[key]).Rank() >= access.Rank()
	}
	// A PERMISSION HELD BACK AT THE VENDOR moved for the app's sake, not the
	// grant's, so its line does not credit the grant.
	heldBack := map[string]bool{}
	for _, entry := range append(slices.Clone(wasPending), isPending...) {
		key, _ := pendingEntry(entry)
		heldBack[key] = true
	}
	keys := slices.Sorted(maps.Keys(unionKeys(was.Permissions, is.Permissions)))
	for _, key := range keys {
		from, to := config.PermissionLevel(was.Permissions[key]), config.PermissionLevel(is.Permissions[key])
		if from == to || arrived[key] {
			continue
		}
		name := nameOr(names[key], key)
		c := base
		c.Kind, c.Items, c.From, c.To = ChangePermission, []string{name}, from.Label(), to.Label()
		switch {
		case heldBack[key]:
			c.Line = fmt.Sprintf("%s: %s is now %s (was %s).", vendor, name, c.To, c.From)
		case to == "":
			c.Line = fmt.Sprintf("%s: %s Crewlet grant no longer gives %s (was %s).",
				vendor, v.your, name, c.From)
		default:
			c.Line = fmt.Sprintf("%s: %s Crewlet grant now gives %s %s (was %s).",
				vendor, v.your, name, c.To, c.From)
		}
		out = append(out, c)
	}
	if added := minus(is.Scope, was.Scope); len(added) > 0 {
		c := base
		c.Kind, c.Items = ChangeScopeAdded, added
		c.Line = vendor + ": " + v.your + " Crewlet grant now lets " + v.you + " work in " +
			scopeList(added, is.ScopeLabels) + "."
		out = append(out, c)
	}
	if removed := minus(was.Scope, is.Scope); len(removed) > 0 {
		c := base
		c.Kind, c.Items = ChangeScopeRemoved, removed
		c.Line = vendor + ": " + v.your + " Crewlet grant no longer lets " + v.you + " work in " +
			scopeList(removed, was.ScopeLabels) + "."
		out = append(out, c)
	}
	for _, entry := range minus(isPending, wasPending) {
		key, access := pendingEntry(entry)
		name := nameOr(names[key], key)
		c := base
		c.Kind, c.Items, c.To = ChangePendingStarted, []string{name}, access.Label()
		c.Line = fmt.Sprintf("%s: %s %s is in %s Crewlet grant and not in effect yet: an "+
			"owner has to accept the app's new permissions at %s.",
			vendor, name, access.Label(), v.your, vendor)
		out = append(out, c)
	}
	for _, entry := range minus(wasPending, isPending) {
		key, access := pendingEntry(entry)
		name := nameOr(names[key], key)
		c := base
		c.Kind, c.Items, c.From = ChangePendingCleared, []string{name}, access.Label()
		if arrived[key] {
			c.Line = fmt.Sprintf("%s: %s %s is now in effect.", vendor, name, access.Label())
		} else {
			c.Line = fmt.Sprintf("%s: %s %s is no longer in %s Crewlet grant.", vendor, name,
				access.Label(), v.your)
		}
		out = append(out, c)
	}
	if slices.Equal(was.Scope, is.Scope) && (was.ScopeMore != is.ScopeMore || was.ScopeDigest != is.ScopeDigest) {
		c := base
		c.Kind = ChangeScopeAdded
		if is.ScopeMore < was.ScopeMore {
			c.Kind = ChangeScopeRemoved
		}
		c.Line = fmt.Sprintf("%s: %s Crewlet grant's scope changed past the %d entries %s by "+
			"name; %s %d.", vendor, v.your, len(is.Scope), v.told, v.hold, len(is.Scope)+is.ScopeMore)
		out = append(out, c)
	}
	if was.Tool != is.Tool {
		c := base
		c.Kind, c.From, c.To = ChangeToolState, was.Tool, is.Tool
		c.Line = vendor + ": " + toolSentence(seataccess.ToolState(is.Tool), true, v)
		out = append(out, c)
	}
	return out
}

func serverChanges(old, now []ToolServer, v voice) []Change {
	before := map[string]ToolServer{}
	for _, s := range old {
		before[s.Server] = s
	}
	var out []Change
	for _, s := range now {
		was, had := before[s.Server]
		delete(before, s.Server)
		if !had {
			out = append(out, Change{Kind: ChangeServerAdded, Vendor: s.Server,
				Line: "New tool server: " + s.Server + "."})
			continue
		}
		if c, ok := toolLevelChange(was, s, v); ok {
			out = append(out, c)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(before)) {
		out = append(out, Change{Kind: ChangeServerRemoved, Vendor: name,
			Line: "Tool server removed: " + name + "."})
	}
	slices.SortStableFunc(out, func(a, b Change) int { return strings.Compare(a.Vendor, b.Vendor) })
	return out
}

// toolLevelChange is what moved among one server's tools: the tools that now
// need an approval, those now offered no more, and those that now run without
// one.
func toolLevelChange(was, is ToolServer, v voice) (Change, bool) {
	var parts, items []string
	add := func(tools []string, one, many string) {
		if len(tools) == 0 {
			return
		}
		items = append(items, tools...)
		what := many
		if len(tools) == 1 {
			what = one
		}
		parts = append(parts, fmt.Sprintf("%s %s (%s)", count(len(tools), "tool"), what, listSome(tools)))
	}
	add(minus(is.Approve, was.Approve), "now needs a person's approval before each call",
		"now need a person's approval before each call")
	gone := minus(union(was.Allow, was.Approve), union(is.Allow, is.Approve))
	add(gone, "is no longer offered to "+v.you, "are no longer offered to "+v.you)
	add(minus(is.Allow, was.Allow), "now runs without an approval", "now run without an approval")
	if was.Default != is.Default {
		parts = append(parts, "every other tool "+defaultWords(is.Default, v))
	}
	if len(parts) == 0 && (was.More != is.More || was.ToolsDigest != is.ToolsDigest) {
		parts = append(parts, "tools past the ones "+v.told+" by name changed level")
	}
	if len(parts) == 0 {
		return Change{}, false
	}
	return Change{Kind: ChangeToolLevel, Vendor: is.Server, Items: sortedSet(items),
		Line: is.Server + ": " + strings.Join(parts, "; ") + "."}, true
}

// foldedChange is one general change line for a list whose shown entries are
// the same and whose folded rest moved: the kind grown where it holds more,
// shrunk where fewer.
func foldedChange[T any](grown, shrunk ChangeKind, vendor string, was, is []T,
	wasMore, isMore int, wasDigest, isDigest string, words string) []Change {

	if len(was) != len(is) || (wasMore == isMore && wasDigest == isDigest) {
		return nil
	}
	kind := grown
	if isMore < wasMore {
		kind = shrunk
	}
	return []Change{{Kind: kind, Vendor: vendor, Line: vendor + ": " + words}}
}

// defaultWords is what a server's default level means for its unnamed tools.
func defaultWords(level string, v voice) string {
	switch config.MCPToolLevel(level) {
	case config.MCPToolAllow:
		return "now runs without an approval"
	case config.MCPToolApprove:
		return "now needs a person's approval before each call"
	case config.MCPToolBlocked:
		return "is no longer offered to " + v.you
	}
	return "now runs at the level its server marks it with"
}

func policyChanges(old, now []Policy) []Change {
	var out []Change
	had := map[string]bool{}
	for _, p := range old {
		had[p.Digest] = true
	}
	has := map[string]bool{}
	for _, p := range now {
		has[p.Digest] = true
		if !had[p.Digest] {
			out = append(out, Change{Kind: ChangePolicyAdded, Vendor: "Policy",
				Line: quoted("Policy added: ", p.Text)})
		}
	}
	for _, p := range old {
		if !has[p.Digest] {
			out = append(out, Change{Kind: ChangePolicyRemoved, Vendor: "Policy",
				Line: quoted("Policy removed: ", p.Text)})
		}
	}
	return out
}

// quoted is prefix and the text in quotes, the text cut so the whole line
// fits [MaxLineBytes].
func quoted(prefix, text string) string {
	room := MaxLineBytes - len(prefix) - len(`""`)
	return prefix + `"` + textcut.Within(strings.Join(strings.Fields(text), " "), room) + `"`
}

func setupChanges(old, now []SetupStep) []Change {
	key := func(s SetupStep) string { return s.From + "\x00" + s.Name }
	before := map[string]SetupStep{}
	for _, s := range old {
		before[key(s)] = s
	}
	var out []Change
	for _, s := range now {
		was, had := before[key(s)]
		delete(before, key(s))
		switch {
		case !had:
			out = append(out, Change{Kind: ChangeSetupStepAdded, Vendor: "Box setup",
				Items: []string{s.Name}, Line: "Box setup added: " + s.Name + "."})
		case was.Brief != s.Brief:
			out = append(out, Change{Kind: ChangeSetupStepModified, Vendor: "Box setup",
				Items: []string{s.Name}, Line: "Box setup changed: " + s.Name + "."})
		}
	}
	for _, s := range old {
		if _, gone := before[key(s)]; gone {
			out = append(out, Change{Kind: ChangeSetupStepRemoved, Vendor: "Box setup",
				Items: []string{s.Name}, Line: "Box setup removed: " + s.Name + "."})
		}
	}
	return out
}

// toolSentence says what a tool state means for the seat, as a clause; first
// is whether it opens a change line, which a state the seat can use says too.
func toolSentence(state seataccess.ToolState, first bool, v voice) string {
	if state == seataccess.ToolOff {
		return "its tools are unavailable."
	}
	if first {
		return v.your + " tools for it are available."
	}
	return ""
}

func pendingOf(pending string) []string {
	var out []string
	for _, entry := range strings.Split(pending, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			out = append(out, entry)
		}
	}
	return sortedSet(out)
}

func pendingEntry(entry string) (string, config.PermissionLevel) {
	key, access, _ := strings.Cut(entry, ":")
	return key, config.PermissionLevel(access)
}

// scopeList is entries by their ids, each with its label where it has one, which
// somebody at the vendor wrote.
func scopeList(entries []string, labels map[string]string) string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		said := seataccess.SaidID(e)
		if label := seataccess.SaidName(labels[e]); label != "" {
			said += " " + label
		}
		out = append(out, said)
	}
	return strings.Join(out, ", ")
}

// listSome is up to three names, and "..." for the rest.
func listSome(names []string) string {
	if len(names) <= 3 {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:3], ", ") + ", ..."
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func nameOr(name, id string) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	return id
}

// minus is what a holds that b does not, sorted.
func minus(a, b []string) []string {
	var out []string
	for _, x := range sortedSet(a) {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

func union(a, b []string) []string { return sortedSet(append(slices.Clone(a), b...)) }

func unionKeys(a, b map[string]string) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// Audience is who a change line is written for.
type Audience string

// The two audiences.
const (
	// ForSeat is the seat, told its own access ("your Crewlet grant now sets
	// your level to Read").
	ForSeat Audience = "seat"
	// ForPerson is a person reading about the seat ("its Crewlet grant now
	// sets its level to Read").
	ForPerson Audience = "person"
)

// voice is one audience's words for the seat a line is about.
type voice struct{ you, your, have, can, hold, told string }

// voices are each audience's words.
var voices = map[Audience]voice{
	ForSeat: {you: "you", your: "your", have: "you now have", can: "you can",
		hold: "you now hold", told: "you are told"},
	ForPerson: {you: "it", your: "its", have: "it now has", can: "it can",
		hold: "it now holds", told: "it is told"},
}

// Valid reports whether a is an audience this build words lines for.
func (a Audience) Valid() bool {
	_, ok := voices[a]
	return ok
}

// voiceOf is audience's voice. Every audience is a constant of this package, so
// one that is not Valid is a programming error, refused rather than misworded.
func voiceOf(audience Audience) voice {
	v, ok := voices[audience]
	if !ok {
		panic(fmt.Sprintf("capability: no words for audience %q", audience))
	}
	return v
}
