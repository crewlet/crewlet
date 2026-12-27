package config

import (
	"bytes"
	"reflect"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/secrets"
)

// What a write raises of an agent's access at an integration.
//
// The seat's block is the one setting two doors write: the integration's Agents
// tab, an administrator's, and the seat itself, which its unit's lead writes. So
// a lead may turn an integration off for an agent, remove the block or lower it,
// and a write that leaves the block saying MORE than it did is an
// administrator's ([OrgDiff.Raised]).
//
// WHAT CANNOT BE SHOWN TO BE LESS IS MORE: a level the document knows no order
// for, a field this comparison has no rule for, a list with no stated absence.
// So a lane or a field added tomorrow is an administrator's until it is taught.

// OrgRaiseKind is what about an agent's access a write raises.
type OrgRaiseKind string

const (
	// RaiseOn turns the integration on; what the block says beside it is part
	// of that and is not listed apart.
	RaiseOn OrgRaiseKind = "on"
	// RaiseLevel is a higher level, or one that cannot be told to be lower.
	RaiseLevel OrgRaiseKind = "level"
	// RaiseScope is a wider reach: another entry, or the list emptied where an
	// empty one is everything.
	RaiseScope OrgRaiseKind = "scope"
	// RaisePermission is one of an app's permissions added or raised to write.
	RaisePermission OrgRaiseKind = "permission"
	// RaiseGrant is a grant beside the level, added or altered.
	RaiseGrant OrgRaiseKind = "grant"
	// RaiseSetting is any other field of the block, set or changed.
	RaiseSetting OrgRaiseKind = "setting"
)

// OrgRaise is one thing a write raises of one agent seat's access at one lane.
type OrgRaise struct {
	// Seat is the agent seat's handle, and Lane the block's key under
	// `roles[].integrations`.
	Seat, Lane string
	Kind       OrgRaiseKind
	// Name is the block's field, by JSON name.
	Name string
	// New is a seat the document before does not hold as an agent: one added,
	// one under another handle, or a person's seat made an agent's.
	New bool
}

// Field is where the setting is, as a refusal names it:
// `integrations.<lane>.<field>`.
func (r OrgRaise) Field() string { return "integrations." + r.Lane + "." + r.Name }

// seatLevelFields is every field of a seat block that says its level. A lane's
// are read together: GitLab holds a default role or a custom one, Confluence a
// space role or space permissions, Google Analytics narrows operate by `role`.
var seatLevelFields = []string{
	"level", "role", "access_level", "member_role_id", "project_role", "space_role", "operations",
}

// absence is what an empty list of a seat block reaches.
type absence int

const (
	// reachesNothing: another entry widens, and emptying it narrows.
	reachesNothing absence = iota + 1
	// reachesEverything: the first entry narrows, and emptying it widens.
	reachesEverything
)

// seatListAbsence is every list of a seat's blocks, by lane and field, with
// what its absence reaches. A list missing here is a raise whatever changes in
// it, and TestEveryListOfASeatBlockSaysWhatItsAbsenceReaches fails.
var seatListAbsence = map[string]absence{
	"github.permissions": reachesNothing,
	"github.repos":       reachesEverything,
	"gitlab.projects":    reachesEverything,
	// Every project or space the company names, once a role is held there.
	"jira.projects":     reachesEverything,
	"confluence.spaces": reachesEverything,
	// Product access only, the least the lane gives.
	"confluence.operations": reachesNothing,

	"aws.grants":            reachesNothing,
	"google_cloud.projects": reachesNothing,
	"google_cloud.grants":   reachesNothing,
	"ssh.hosts":             reachesNothing,

	// A growth product's engine refuses a call outside the seat's list, so an
	// empty one reaches nothing. The COMPANY's list of the same name is the one
	// whose absence is everything, and no lead writes it.
	"meta_ads.ad_accounts":        reachesNothing,
	"app_store_connect.apps":      reachesNothing,
	"apple_ads.ad_accounts":       reachesNothing,
	"google_analytics.properties": reachesNothing,
	"admob.accounts":              reachesNothing,
	"adsense.accounts":            reachesNothing,
	"google_ads.customers":        reachesNothing,
	"search_console.sites":        reachesNothing,
	"google_play.apps":            reachesNothing,
}

// raised is every raise turning before into after makes, by seat, then in the
// order of the lanes and of their fields ([OrgDiff.Raised]).
func raised(before, after *Company) []OrgRaise {
	held := map[string]*Role{}
	for role := range before.EachRole() {
		if _, seen := held[role.IdentityKey()]; !seen && role.Kind != org.KindHuman {
			held[role.IdentityKey()] = role
		}
	}
	var out []OrgRaise
	for role := range after.EachRole() {
		if role.Kind == org.KindHuman {
			continue
		}
		was, had := held[role.IdentityKey()]
		if !had {
			was = &Role{}
		}
		for _, lane := range role.seatLanes() {
			for _, r := range raisedAt(after, was, role, lane) {
				r.Seat, r.Lane, r.New = role.IdentityKey(), lane, !had
				out = append(out, r)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b OrgRaise) int { return strings.Compare(a.Seat, b.Seat) })
	return out
}

// RaisesSeatAccess reports whether the seat is holds more at lane than the seat
// was, which is nil for one that held nothing ([OrgDiff.Raised]). c is the
// document is stands in, whose modules say the order of their own levels.
func RaisesSeatAccess(c *Company, was, is *Role, lane string) bool {
	if was == nil {
		was = &Role{}
	}
	return len(raisedAt(c, was, is, lane)) > 0
}

// raisedAt is what is raises over was at one lane.
//
// A BLOCK THAT IS OFF IS COMPARED TOO: a level raised or a scope emptied while
// the integration is off is handed to the agent by whoever turns it on next,
// who may only have meant to turn it on. One that is off and says nothing else
// is a block removed.
func raisedAt(c *Company, was, is *Role, lane string) []OrgRaise {
	if part, ok := is.Integrations.Connections[lane]; ok {
		d, _ := c.Connected(lane)
		return raisedPart(d, was.Integrations.Connections[lane], part)
	}
	now := is.seatBlock(lane)
	if !now.IsValid() {
		return nil
	}
	on := is.SeatAccessEnabled(lane)
	if on && !was.SeatAccessEnabled(lane) {
		return []OrgRaise{{Kind: RaiseOn, Name: "enabled"}}
	}
	if !on && saysNothing(now) {
		return nil
	}
	then := was.seatBlock(lane)
	if !then.IsValid() {
		then = reflect.Zero(now.Type())
	}
	var out []OrgRaise
	level := false
	for i := range now.NumField() {
		field := now.Type().Field(i)
		name := jsonName(field)
		if !accessField(field) || emptyField(now.Field(i)) && emptyField(then.Field(i)) ||
			bytes.Equal(encodeFields(then.Field(i).Interface()), encodeFields(now.Field(i).Interface())) {
			continue
		}
		kind, more := raisedField(was, is, lane, name, then.Field(i), now.Field(i))
		if !more || kind == RaiseLevel && level {
			continue
		}
		level = level || kind == RaiseLevel
		out = append(out, OrgRaise{Kind: kind, Name: name})
	}
	return out
}

// raisedPart is [raisedAt] for a seat's part in a connection to d, which is nil where
// this node has not read the module. Its settings are its author's: the engine knows
// no order among their answers, nor what an empty one reaches, so an answer that
// differs is a raise. So is another level, where the module's program lists them.
func raisedPart(d *module.Definition, was, is RoleConnection) []OrgRaise {
	var levels []module.Level
	empty := reachesEverything
	if d != nil {
		levels = d.Levels()
		if reach := d.Reach(); reach != nil && reach.Required {
			empty = reachesNothing
		}
	}
	on := SeatAccessOn(is.Enabled)
	if on && !SeatAccessOn(was.Enabled) {
		return []OrgRaise{{Kind: RaiseOn, Name: "enabled"}}
	}
	if !on && len(is.Settings) == 0 && is.Level == "" && len(is.Permissions) == 0 && len(is.Scope) == 0 && len(is.Grants) == 0 {
		return nil
	}
	var out []OrgRaise
	if was.Level != is.Level {
		place := func(level string) int {
			return slices.IndexFunc(levels, func(l module.Level) bool { return l.Value == level || level == "" })
		}
		if held, now := place(was.Level), place(is.Level); held < 0 || now < 0 || now > held {
			out = append(out, OrgRaise{Kind: RaiseLevel, Name: "level"})
		}
	}
	if permissionsMore(was.Permissions, is.Permissions) {
		out = append(out, OrgRaise{Kind: RaisePermission, Name: "permissions"})
	}
	// WHAT AN EMPTY SCOPE REACHES is the module's to say, so of one that was not read
	// every other scope is more.
	if !slices.Equal(was.Scope, is.Scope) && (d == nil || widens("", empty, was.Scope, is.Scope)) {
		out = append(out, OrgRaise{Kind: RaiseScope, Name: "scope"})
	}
	if grantsMore(was.Grants, is.Grants) {
		out = append(out, OrgRaise{Kind: RaiseGrant, Name: "grants"})
	}
	for _, name := range fieldsChanged(encodeFields(was.Settings), encodeFields(is.Settings)) {
		out = append(out, OrgRaise{Kind: RaiseSetting, Name: "settings." + name})
	}
	return out
}

// accessField reports a field of a seat's block that says what the agent may do
// there: any but `enabled`, which is judged first, and a credential, which is
// judged as one ([OrgChange.Credentials]).
func accessField(field reflect.StructField) bool {
	return field.IsExported() && !secrets.Field(field) && jsonName(field) != "enabled"
}

// saysNothing reports a block with every [accessField] empty.
func saysNothing(block reflect.Value) bool {
	for i := range block.NumField() {
		if accessField(block.Type().Field(i)) && !emptyField(block.Field(i)) {
			return false
		}
	}
	return true
}

// raisedField is what kind of setting the field name is, and whether then
// becoming now, which differ, raises it.
func raisedField(was, is *Role, lane, name string, then, now reflect.Value) (OrgRaiseKind, bool) {
	if slices.Contains(seatLevelFields, name) {
		return RaiseLevel, levelRaised(was, is, lane)
	}
	if key, scope := is.SeatScope(lane); key == name {
		_, held := was.SeatScope(lane)
		// NO ROLE IS HELD ANYWHERE, so an empty list there reaches nothing: a
		// Jira or Confluence seat lowered to product access only.
		if len(scope) == 0 && is.productAccessOnly(lane) {
			return RaiseScope, false
		}
		return RaiseScope, scopeRaised(lane, name, held, scope)
	}
	switch now := now.Interface().(type) {
	case map[string]PermissionLevel:
		held, _ := then.Interface().(map[string]PermissionLevel)
		return RaisePermission, permissionsMore(held, now)
	case []SeatGrant:
		held, _ := then.Interface().([]SeatGrant)
		return RaiseGrant, grantsMore(held, now)
	case bool:
		// WHAT A SEAT REACHES BESIDE ITS LIST, given when true.
		if name == "business_resources" || name == "team_resources" {
			return RaiseScope, now
		}
	}
	return RaiseSetting, true
}

// permissionsMore reports whether now has a permission that held has not, or has at a
// lower level. One this build has no level of is a raise wherever it changed.
func permissionsMore(held, now map[string]PermissionLevel) bool {
	for permission, level := range now {
		if level.Rank() > held[permission].Rank() || !level.Valid() && level != held[permission] {
			return true
		}
	}
	return false
}

// grantsMore reports whether now has a grant that held has not.
//
// WHOLE: a grant is added or removed, never edited, so one altered in its scope or
// its expiry is another grant.
func grantsMore(held, now []SeatGrant) bool {
	return slices.ContainsFunc(now, func(g SeatGrant) bool {
		return !slices.ContainsFunc(held, func(h SeatGrant) bool {
			return bytes.Equal(encodeFields(h), encodeFields(g))
		})
	})
}

// scopeRaised reports whether a scope of held becoming now reaches more, each
// entry spelled as the lane's vendor matches it.
func scopeRaised(lane, name string, held, now []string) bool {
	return widens(lane, seatListAbsence[lane+"."+name], held, now)
}

// widens is [scopeRaised] for a list whose absence reaches what empty says.
func widens(lane string, empty absence, held, now []string) bool {
	switch empty {
	case reachesNothing:
	case reachesEverything:
		if len(held) == 0 {
			return false
		}
		if len(now) == 0 {
			return true
		}
	default:
		return true
	}
	return slices.ContainsFunc(now, func(entry string) bool {
		return !slices.ContainsFunc(held, func(h string) bool {
			return SeatScopeKey(lane, h) == SeatScopeKey(lane, entry)
		})
	})
}

// levelRaised reports whether the level is holds at lane, which differs from
// the one was holds, cannot be shown to be lower.
func levelRaised(was, is *Role, lane string) bool {
	switch lane {
	case "gitlab":
		w, i := orZero(was.Integrations.GitLab), orZero(is.Integrations.GitLab)
		// A CUSTOM ROLE HAS NO PLACE among the default ones, and no level at
		// all is not a lower one while the agent is on.
		if w.MemberRoleID != 0 || i.MemberRoleID != 0 || i.AccessLevel == 0 {
			return true
		}
		// PLANNER IS NUMBERED BELOW REPORTER AND HOLDS WHAT IT DOES NOT:
		// creating, editing and deleting wiki pages
		// (https://docs.gitlab.com/user/permissions/).
		return i.AccessLevel > w.AccessLevel ||
			w.AccessLevel == GitLabRoleReporter && i.AccessLevel == GitLabRolePlanner
	case "jira":
		// A PROJECT ROLE is what each project's permission scheme makes of it,
		// so only holding none is less than holding another.
		return !is.productAccessOnly(lane)
	case "confluence":
		w, i := orZero(was.Integrations.Confluence), orZero(is.Integrations.Confluence)
		if role := strings.TrimSpace(i.SpaceRole); role != "" {
			return role != strings.TrimSpace(w.SpaceRole)
		}
		return slices.ContainsFunc(i.Operations, func(op string) bool {
			return !slices.Contains(w.Operations, op)
		})
	}
	order := seatLevels(lane)
	held, now := slices.Index(order, was.seatLevel(lane)), slices.Index(order, is.seatLevel(lane))
	return held < 0 || now < 0 || now > held
}

// seatLevels is lane's levels, least access first, as [Role.seatLevel] spells
// them; nil for a lane whose levels the document knows no order for.
func seatLevels(lane string) []string {
	switch lane {
	case "aws":
		return AWSLevels()
	case "google_cloud":
		return GoogleCloudLevels()
	case "ssh":
		return SSHLevels()
	}
	if !isGrowthSeat(lane) {
		return nil
	}
	return []string{
		string(growth.LevelRead),
		// Operate narrowed to one product role ([GoogleAnalyticsMarketer]).
		string(growth.LevelOperate) + ":" + GoogleAnalyticsMarketer,
		string(growth.LevelOperate),
		string(growth.LevelAdminister),
	}
}

// seatLevel is the level r holds at a lane [seatLevels] orders: its block's
// `level`, the lane's least where it names none, with the product role a growth
// block narrows it to.
func (r *Role) seatLevel(lane string) string {
	if a, ok := r.GrowthSeatAccess(lane); ok {
		if role := strings.TrimSpace(a.Role); role != "" {
			return a.Level + ":" + role
		}
		return a.Level
	}
	level := ""
	if block := r.seatBlock(lane); block.IsValid() {
		if field := block.FieldByName("Level"); field.IsValid() {
			level = strings.TrimSpace(field.String())
		}
	}
	if order := seatLevels(lane); level == "" && len(order) > 0 {
		return order[0]
	}
	return level
}

// productAccessOnly reports a Jira or Confluence seat that holds no role and no
// permission of its own, the least either lane gives.
func (r *Role) productAccessOnly(lane string) bool {
	switch lane {
	case "jira":
		return strings.TrimSpace(orZero(r.Integrations.Jira).ProjectRole) == ""
	case "confluence":
		b := orZero(r.Integrations.Confluence)
		return strings.TrimSpace(b.SpaceRole) == "" && len(b.Operations) == 0
	}
	return false
}

// seatBlock is r's block for lane, found by its key so a lane adds no row here,
// and the zero Value where r holds none.
func (r *Role) seatBlock(lane string) reflect.Value {
	v := reflect.ValueOf(&r.Integrations).Elem()
	for i := range v.NumField() {
		if jsonName(v.Type().Field(i)) == lane && !v.Field(i).IsNil() {
			return v.Field(i).Elem()
		}
	}
	return reflect.Value{}
}

// emptyField reports a field that says nothing: its zero value, or a list or
// map with no entry.
func emptyField(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Slice, reflect.Map:
		return v.Len() == 0
	default:
		return v.IsZero()
	}
}

// orZero is what p points at, or nothing said where it is nil.
func orZero[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
