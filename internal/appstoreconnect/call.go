package appstoreconnect

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/words"
)

// The bounds of a generic call's arguments.
const (
	maxQueryValueBytes = 1000
	// maxBodyBytes holds a subscription's price in each of Apple's 175
	// territories, about 75 KiB, with room for longer texts beside them. Sealed
	// for an approval, a body of it stays within sandbox.MaxHeldArgsBytes.
	maxBodyBytes = 128 << 10
	// maxRefs bounds the resources of one call that a read places in an app: an
	// app's price point takes one each, and two prices in each of Apple's 175
	// territories are 350. The refusal past it never says to split the call,
	// since Apple doesn't say whether a second price schedule replaces the first.
	maxRefs      = 400
	maxListLimit = 200
)

var (
	pathValue = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._~:-]{1,128}$`) })
	typeName  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9]{1,128}$`) })
	// localID is how a body names a resource it creates itself, in its included
	// items: Apple's `${new-price}`.
	localID  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\$\{[^{}]{1,128}\}$`) })
	queryKey = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,40}(\[[A-Za-z0-9_.]{1,60}\])?$`)
	})
	placeholder = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\{([A-Za-z]+)\}`) })
)

// isID reports whether v has the shape of a resource's ID, never dots alone.
func isID(v string) bool { return !growth.DotsOnly(v) && pathValue().MatchString(v) }

// made is one call made concrete.
type made struct {
	op    growth.Operation
	class growth.Class
	path  string
	query url.Values
	body  map[string]any
	// removes is what body lists, for a delete that takes a list ([Removes]).
	removes []resourceRef
	// app is the app the call acts on, "" for a team call.
	app string
	// team is the team of key, the calling agent's own key, which signs the
	// call and every read the engine makes for it.
	team *team
	key  agentKey
	// level is the calling seat's level, which a refusal names the way up from,
	// and offered the tools it is offered ([growth.Call.Offered]), which that
	// refusal names a tool to ask with from.
	level   growth.Level
	offered []string
}

// toolClass is the class each generic tool calls with.
var toolClass = map[string]growth.Class{ToolRead: growth.ClassRead, ToolOperate: growth.ClassOperate,
	ToolPublish: growth.ClassPublic, ToolAdmin: growth.ClassAdmin}

// toolFor is the generic tool a class is called through.
func toolFor(c growth.Class) string {
	for t, tc := range toolClass {
		if tc == c {
			return t
		}
	}
	return ToolAdmin
}

func invalid(format string, args ...any) error {
	return growth.Refuse(growth.RefusedInvalid, fmt.Sprintf(format, args...)+" No call was made.")
}

// concrete makes call concrete: its operation in its tool's class, its path
// and query held to their shapes, its app among the seat's, its team and key,
// and the state its class needs.
func (p *Product) concrete(ctx context.Context, call growth.Call) (made, error) {
	handle, tool, args := call.Handle, call.Tool, call.Args
	seat, err := p.seat(handle)
	if err != nil {
		return made{}, err
	}
	class := toolClass[tool]
	id, _ := args["operation"].(string)
	op, _ := Catalog().Operation(id)
	if def, _ := Catalog().Tool(tool); !slices.Contains(def.Operations, id) {
		return made{}, Catalog().Outside(tool, id, growth.LevelOf(seat.Level), call.Offered)
	}
	m := made{op: op, class: class, query: url.Values{}, level: growth.LevelOf(seat.Level),
		offered: call.Offered}
	if m.path, err = fillPath(op.Path, args["path"]); err != nil {
		return made{}, err
	}
	if m.query, err = queryOf(args["query"]); err != nil {
		return made{}, err
	}
	if m.body, m.removes, err = bodyOf(op, args["body"]); err != nil {
		return made{}, err
	}
	if m.key, err = p.keyOf(ctx, handle); err != nil {
		return made{}, err
	}
	m.team = m.key.team
	if err := sign(&m, growth.LevelOf(seat.Level)); err != nil {
		return made{}, err
	}
	if err := p.place(ctx, seat, &m); err != nil {
		return made{}, err
	}
	if class != op.Class {
		if err := p.needState(ctx, &m); err != nil {
			return made{}, err
		}
	}
	return m, nil
}

// rolesNames are roles as setup names them, the Account Holder aside.
func rolesNames(ids []string) []string {
	var out []string
	for _, r := range roles() {
		if slices.Contains(ids, r.ID) {
			out = append(out, r.Name)
		}
	}
	return out
}

// fillPath is template with each {name} replaced by its value.
func fillPath(template string, raw any) (string, error) {
	vals, _ := raw.(map[string]any)
	used := 0
	var bad error
	out := placeholder().ReplaceAllStringFunc(template, func(ph string) string {
		name := strings.Trim(ph, "{}")
		v, _ := vals[name].(string)
		if !isID(v) {
			bad = invalid("`path.%s` is the resource's ID: letters, digits and . _ ~ : - only, and never dots alone.", name)
			return ph
		}
		used++
		return url.PathEscape(v)
	})
	if bad != nil {
		return "", bad
	}
	if used != len(vals) {
		return "", invalid("`path` names a parameter %s does not have.", template)
	}
	return out, nil
}

// queryOf reads the query, held to Apple's parameter shapes.
func queryOf(raw any) (url.Values, error) {
	vals, _ := raw.(map[string]any)
	q := url.Values{}
	for k, rv := range vals {
		v, ok := rv.(string)
		switch {
		case !queryKey().MatchString(k):
			return nil, invalid("`query.%s` is not a parameter's shape (filter[name], fields[type], include, sort, limit, cursor).", k)
		case !ok || len(v) > maxQueryValueBytes || strings.ContainsFunc(v, unicode.IsControl):
			return nil, invalid("`query.%s` is text of at most %d bytes.", k, maxQueryValueBytes)
		}
		q.Set(k, v)
	}
	if l := q.Get("limit"); l != "" {
		var n int
		if _, err := fmt.Sscan(l, &n); err != nil || n < 1 || n > maxListLimit {
			return nil, invalid("`query.limit` is 1 to %d.", maxListLimit)
		}
	}
	return q, nil
}

// bodyOf reads the body of a call of op: none for a read and for a delete that
// takes none, the list of what it removes for any other delete, and a document
// for every other write.
func bodyOf(op growth.Operation, raw any) (map[string]any, []resourceRef, error) {
	body, object := raw.(map[string]any)
	typ := Removes(op.ID)
	if op.Method == "GET" || op.Method == "DELETE" && typ == "" {
		if raw != nil && (!object || len(body) > 0) {
			return nil, nil, invalid("%s takes no `body`.", op.ID)
		}
		return nil, nil, nil
	}
	var removes []resourceRef
	if typ != "" {
		var err error
		if removes, err = listOf(op.ID, typ, body); err != nil {
			return nil, nil, err
		}
	}
	if data, _ := json.Marshal(body); len(data) > maxBodyBytes || body == nil {
		return nil, nil, invalid("`body` is the JSON:API document of at most %d KiB the operation takes.", maxBodyBytes>>10)
	}
	return body, removes, nil
}

// listOf reads the list of resources of type typ that the delete named id
// removes: body's data alone, each a type and an ID and nothing else, so what an
// approval shows is all that is sent.
func listOf(id, typ string, body map[string]any) ([]resourceRef, error) {
	list, _ := body["data"].([]any)
	if len(list) == 0 || len(body) != 1 {
		return nil, invalid("`body.data` lists what %s removes, at least one and with nothing beside it: "+
			"{\"data\": [{\"type\": %q, \"id\": \"...\"}]}.", id, typ)
	}
	out := make([]resourceRef, len(list))
	for i, v := range list {
		r, _ := v.(map[string]any)
		out[i].Type, _ = r["type"].(string)
		out[i].ID, _ = r["id"].(string)
		if out[i].Type != typ || !isID(out[i].ID) || len(r) != 2 {
			return nil, standing(fmt.Sprintf("data[%d]", i), invalid("%s removes %s, each named by its `type` and "+
				"its own `id` alone.", id, typ))
		}
	}
	return out, nil
}

// typeAndID are a path's resource type and ID, "" for a collection.
func typeAndID(path string) (typ, id string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 2 {
		typ = parts[1]
	}
	if len(parts) >= 3 {
		id, _ = url.PathUnescape(parts[2])
	}
	return typ, id
}

// referenceTypes are Apple's own reference data, the same for every team: a
// price or availability naming a territory names nothing of the team's.
var referenceTypes = map[string]bool{"territories": true, "appCategories": true}

// place decides the app m acts on, or that it is a team call, in the team of
// the agent's key: every owned resource the call names is placed in one of
// the seat's apps, and any other resource it names needs team_resources.
func (p *Product) place(ctx context.Context, seat *config.RoleAppStoreConnect, m *made) error {
	named, err := namedBy(m)
	if err != nil {
		return err
	}
	pl := p.placer(m.key, named)
	pl.climbAll(ctx, seat.Apps)
	teamWide, teamAt := false, ""
	for _, r := range named {
		app := r.ID
		switch {
		case r.Type == "apps":
		case r.Type == appBundle:
			// HELD, NEVER PLACED BY: the call may still be the team's.
			if err = p.holdBundle(ctx, seat, m, r.ID); err != nil {
				return standing(r.at, err)
			}
			continue
		case topology().owned[r.Type]:
			if app, err = pl.placeOwned(ctx, seat, r.resourceRef); err != nil {
				return standing(r.at, err)
			}
		case referenceTypes[r.Type]:
			continue
		default:
			app = teamOwned
		}
		if app == teamOwned {
			if !teamWide {
				teamWide, teamAt = true, r.at
			}
			continue
		}
		if m.app == "" {
			if err := p.placeApp(ctx, seat, m, app); err != nil {
				return standing(r.at, err)
			}
			continue
		}
		// A SECOND APP of the seat's is in the key's team too, or refused.
		if err := p.placeApp(ctx, seat, &made{team: m.team, key: m.key}, app); err != nil {
			return standing(r.at, err)
		}
	}
	typ, id := typeAndID(m.path)
	switch {
	case teamWide && !seat.TeamResources:
		return standing(teamAt, growth.Refuse(growth.RefusedForbidden, fmt.Sprintf("%s names the team's resources "+
			"no app owns, and this agent's access does not include them (team_resources). No call was made.", m.op.ID)))
	case m.app != "" || teamWide:
		return nil
	case typ == "apps" && id == "":
		// THE TEAM'S APP LIST, cut to the seat's apps when answered.
		return nil
	case topology().owned[typ] && id == "":
		return invalid("a list of %s names its app: add query filter[app] with one of this agent's apps, or read it "+
			"through the app (operation apps_..._getToManyRelated).", typ)
	case !seat.TeamResources:
		return growth.Refuse(growth.RefusedForbidden, fmt.Sprintf("%s reaches the team's resources no app owns, "+
			"and this agent's access does not include them (team_resources). No call was made.", m.op.ID))
	}
	return nil
}

// namedRef is a resource a call names, and where in the call's body it stands:
// "" for one its path or its query names.
type namedRef struct {
	resourceRef
	at string
}

// standing is err, a refusal of the resource the body names at, saying so.
func standing(at string, err error) error {
	var r *growth.Refusal
	if at == "" || !errors.As(err, &r) {
		return err
	}
	return growth.Refuse(r.Kind, fmt.Sprintf("`body.%s`: %s", at, r.Said))
}

// namedBy is every resource m names: its path's, its query's ID filters' and
// its body's.
func namedBy(m *made) ([]namedRef, error) {
	var out []namedRef
	add := func(r namedRef) error {
		if r.Type == "" || r.ID == "" {
			return nil
		}
		// A TYPE IS ONE WORD of letters and digits, as every one of Apple's is.
		if !typeName().MatchString(r.Type) || misspelt(r.Type) {
			return standing(r.at, invalid("%q is not an App Store Connect resource type.", r.Type))
		}
		// A LOCAL ID names a resource the body itself creates.
		if r.at != "" && localID().MatchString(r.ID) {
			return nil
		}
		if !isID(r.ID) {
			return standing(r.at, invalid("%s ID %q is not an App Store Connect ID.", r.Type, r.ID))
		}
		if !slices.ContainsFunc(out, func(o namedRef) bool { return o.resourceRef == r.resourceRef }) {
			out = append(out, r)
		}
		return nil
	}
	typ, id := typeAndID(m.path)
	if err := add(namedRef{resourceRef: resourceRef{Type: typ, ID: id}}); err != nil {
		return nil, err
	}
	filters := topology().idFilters[m.op.Path]
	names := slices.Sorted(maps.Keys(m.query))
	for _, k := range names {
		f, ok := strings.CutPrefix(k, "filter[")
		f = strings.TrimSuffix(f, "]")
		if typ := cmp.Or(filters[f], filterRefs[f]); ok && typ != "" {
			for _, id := range strings.Split(m.query.Get(k), ",") {
				if err := add(namedRef{resourceRef: resourceRef{Type: typ, ID: strings.TrimSpace(id)}}); err != nil {
					return nil, err
				}
			}
		}
	}
	refs, err := bodyRefs(m.op.Path, m.body)
	if err != nil {
		return nil, err
	}
	for _, r := range refs {
		if err := add(r); err != nil {
			return nil, err
		}
	}
	placed := 0
	for _, r := range out {
		if topology().owned[r.Type] {
			placed++
		}
	}
	if placed > maxRefs {
		return nil, invalid("the call names %d resources whose app has to be found before it is made, and it may "+
			"name at most %d: name fewer.", placed, maxRefs)
	}
	return out, nil
}

// misspelt reports whether typ is a type an app owns but for its case, which
// would otherwise be taken for one of the team's.
func misspelt(typ string) bool {
	if typ == "apps" || topology().owned[typ] {
		return false
	}
	for t := range topology().owned {
		if strings.EqualFold(t, typ) {
			return true
		}
	}
	return strings.EqualFold("apps", typ)
}

// appBundle is the type of a namedRef naming an app by its bundle ID.
const appBundle = "bundleId"

// attributeRefs are the attributes of Apple's write bodies that name a
// resource, and its type. An app's own bundleId is one it is given instead.
var attributeRefs = map[string]string{
	"basePricePointId":            "subscriptionPricePoints",
	"subscriptionPricePointId":    "subscriptionPricePoints",
	"territoryId":                 "territories",
	"bundleId":                    appBundle,
	"classicMatchmakingBundleIds": appBundle,
}

// filterRefs are the filters of Apple's reads that name a resource without
// being called after its type, as the topology's idFilters are, and its type.
var filterRefs = map[string]string{"upfrontPricePointId": "subscriptionPricePoints"}

// HoldsID reports whether a call's attribute or filter called name is held as
// the resource it names, which specgen checks Apple's document against.
func HoldsID(name string) bool { return attributeRefs[name] != "" || filterRefs[name] != "" }

// bodyRefs are the resources the body of a write to path names, WHEREVER ONE
// STANDS: its data, an included item, the relationships of either, to-one and
// to-many alike, and the attributes attributeRefs lists. Any other object with
// an ID is a resource in Apple's document, never an attribute. One whose type,
// ID or attribute is not text can't be placed, and is refused.
func bodyRefs(path string, body map[string]any) ([]namedRef, error) {
	var out []namedRef
	var walk func(at string, v any) error
	walk = func(at string, v any) error {
		switch x := v.(type) {
		case []any:
			for i, item := range x {
				if err := walk(fmt.Sprintf("%s[%d]", at, i), item); err != nil {
					return err
				}
			}
		case map[string]any:
			if x["id"] != nil {
				typ, _ := x["type"].(string)
				id, _ := x["id"].(string)
				if typ == "" || id == "" {
					return standing(at, invalid("a resource is named by its `type` and its `id`, each as text."))
				}
				out = append(out, namedRef{resourceRef: resourceRef{Type: typ, ID: id}, at: at})
			}
			for _, k := range slices.Sorted(maps.Keys(x)) {
				in := strings.TrimPrefix(at+"."+k, ".")
				// A RELATIONSHIP MAY SHARE AN ATTRIBUTE'S NAME: a profile's bundleId.
				_, related := x[k].(map[string]any)
				related = related && strings.HasSuffix(at, ".relationships")
				if typ := attributeRefs[k]; typ != "" && !related && (typ != appBundle || path != "/v1/apps/{id}") {
					ids, ok := textsOf(x[k])
					if !ok {
						return standing(in, invalid("a resource's ID is text, or a list of texts."))
					}
					for _, id := range ids {
						out = append(out, namedRef{resourceRef: resourceRef{Type: typ, ID: id}, at: in})
					}
				}
				if err := walk(in, x[k]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if body == nil {
		return nil, nil
	}
	return out, walk("", body)
}

// textsOf is v as its texts, one or a list of them and none for null, and
// whether it is that: an empty text, or a list holding anything else, is not.
func textsOf(v any) ([]string, bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case string:
		return []string{x}, x != ""
	case []any:
		out := make([]string, len(x))
		for i, item := range x {
			if out[i], _ = item.(string); out[i] == "" {
				return nil, false
			}
		}
		return out, true
	}
	return nil, false
}

// bodyTarget is the first resource a POST body's relationships name.
func bodyTarget(body map[string]any) (resourceRef, bool) {
	data, _ := body["data"].(map[string]any)
	rels, _ := data["relationships"].(map[string]any)
	names := make([]string, 0, len(rels))
	for n := range rels {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		r, _ := rels[n].(map[string]any)
		d, _ := r["data"].(map[string]any)
		t, _ := d["type"].(string)
		i, _ := d["id"].(string)
		if t != "" && i != "" {
			return resourceRef{Type: t, ID: i}, true
		}
	}
	return resourceRef{}, false
}

// holdBundle refuses a bundle ID that is not one of the seat's apps'.
func (p *Product) holdBundle(ctx context.Context, seat *config.RoleAppStoreConnect, m *made, bundle string) error {
	apps, err := p.appsOf(ctx, m.team, m.key.client)
	if err != nil {
		return uncalled(err)
	}
	if !slices.ContainsFunc(apps, func(a appInfo) bool {
		return a.BundleID == bundle && slices.Contains(seat.Apps, a.ID)
	}) {
		return growth.Refuse(growth.RefusedForbidden, fmt.Sprintf("bundle ID %s is not one of this agent's apps' (%s). "+
			"A person adds an app on the integration's Agents tab. No call was made.", bundle, words.And(seat.Apps)))
	}
	return nil
}

// placeApp places m in app: one of the seat's apps, in the team of its key.
func (p *Product) placeApp(ctx context.Context, seat *config.RoleAppStoreConnect, m *made, app string) error {
	if !slices.Contains(seat.Apps, app) {
		return growth.Refuse(growth.RefusedForbidden, fmt.Sprintf("app %s is not one of this agent's apps (%s). A "+
			"person adds it on the integration's Agents tab. No call was made.", app, words.And(seat.Apps)))
	}
	apps, err := p.appsOf(ctx, m.team, m.key.client)
	if err != nil {
		return uncalled(err)
	}
	if !slices.ContainsFunc(apps, func(a appInfo) bool { return a.ID == app }) {
		return growth.Refuse(growth.RefusedNotFound, fmt.Sprintf("app %s is not in the %s team, whose key this "+
			"agent holds. No call was made.", app, m.team.id))
	}
	m.app = app
	return nil
}

// readByTemplate is every read operation by its path template.
var readByTemplate = sync.OnceValue(func() map[string]growth.Operation {
	out := map[string]growth.Operation{}
	for _, op := range operations() {
		if op.Method == "GET" {
			out[op.Path] = op
		}
	}
	return out
})

// mayRead reports whether role may make the read of path: a placement
// search or a target's state, made with the agent's own key. A read the table
// does not hold goes to Apple, which answers for the key itself.
func mayRead(role, path string) bool {
	parts := strings.Split(path, "/")
	if len(parts) >= 4 {
		parts[3] = "{id}"
	}
	op, ok := readByTemplate()[strings.Join(parts, "/")]
	return !ok || growth.Permits(op, []string{role})
}
