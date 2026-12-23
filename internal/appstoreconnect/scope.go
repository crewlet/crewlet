package appstoreconnect

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/words"
)

// A seat names its apps; every call is held to them (package doc, "Scope").
// A resource type an app owns is generated from Apple's document
// (topology_gen.go); every owned resource a call names is placed in one of the
// seat's apps, and any other resource it names needs team_resources.

// ErrUnplaced is a resource the engine could not place in any of the seat's
// apps: nothing is sent.
var ErrUnplaced = errors.New("appstoreconnect: the resource is in none of this agent's apps")

// teamOwned is the app of an owned resource in no app (a bundle ID no app
// uses): the team's.
const teamOwned = ""

// owners is a bounded cache of resource to app, per node.
type owners struct {
	mu    sync.Mutex
	max   int
	order *list.List
	byKey map[string]*list.Element
}

type owned struct{ key, app string }

func newOwners(max int) *owners {
	return &owners{max: max, order: list.New(), byKey: map[string]*list.Element{}}
}

// maxOwners bounds the cache: ids of the resources agents read in a day on a
// busy team, at about 100 bytes each, within a few MiB.
const maxOwners = 50_000

func ownerKey(typ, id string) string { return typ + "/" + id }

func (o *owners) put(typ, id, app string) {
	if typ == "" || id == "" || app == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	k := ownerKey(typ, id)
	if e, ok := o.byKey[k]; ok {
		e.Value = owned{key: k, app: app}
		o.order.MoveToFront(e)
		return
	}
	o.byKey[k] = o.order.PushFront(owned{key: k, app: app})
	for o.order.Len() > o.max {
		last := o.order.Back()
		o.order.Remove(last)
		delete(o.byKey, last.Value.(owned).key)
	}
}

func (o *owners) get(typ, id string) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	e, ok := o.byKey[ownerKey(typ, id)]
	if !ok {
		return "", false
	}
	o.order.MoveToFront(e)
	return e.Value.(owned).app, true
}

// remember records the owned resources of an answer to a request rooted at
// app through owned hops as app's; any other resource is never remembered.
func (o *owners) remember(app string, body []byte) {
	if app == "" {
		return
	}
	for _, r := range resourcesOf(body) {
		if topology().owned[r.Type] {
			o.put(r.Type, r.ID, app)
		}
	}
}

type resourceRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// resourcesOf are an answer's resources, its data and included.
func resourcesOf(body []byte) []resourceRef {
	var doc struct {
		Data     json.RawMessage `json:"data"`
		Included []resourceRef   `json:"included"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return nil
	}
	return append(refsOf(doc.Data), doc.Included...)
}

// refsOf reads JSON:API data that is one resource, a list or null.
func refsOf(raw json.RawMessage) []resourceRef {
	var many []resourceRef
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	var one *resourceRef
	if json.Unmarshal(raw, &one) == nil && one != nil && one.Type != "" {
		return []resourceRef{*one}
	}
	return nil
}

// topologyTables are the generated placement tables (topology_gen.go).
type topologyTables struct {
	owned     map[string]bool
	upward    map[string]upLink
	downward  map[string][]hop
	idFilters map[string]map[string]string
}

// upLink is an owned type's instance read and the to-one relationships it
// includes toward its app, nearest first.
type upLink struct {
	path string
	rels []string
}

// hop is one related read below a parent; one answers a resource, not a list,
// and limit is the most a page of the list holds, 0 for listPage.
type hop struct {
	path  string
	one   bool
	limit int
}

// parent is the type of the resource h is read below.
func (h hop) parent() string { return strings.Split(h.path, "/")[2] }

// listPage is the page most of Apple's lists hold at most.
const listPage = 200

// maxUp bounds an upward walk: the deepest owned type is six to-one links
// below its app.
const maxUp = 8

// searchPages bounds the pages one hop of a search reads per parent: twenty
// pages of 200 is 4,000 children, and twenty of the 8,000 price points Apple
// lists a page hold 900 prices in each of its 175 territories. Past it the
// agent is told to read the resource through its app's list first.
const searchPages = 20

// errElsewhere is a resource its team does not hold: another team may.
var errElsewhere = errors.New("appstoreconnect: the team does not hold the resource")

// placer places owned resources with the calling agent's own key; named are
// all the resources the call names, the one being placed among them, and ups
// the reads up already made for it.
type placer struct {
	owners *owners
	key    agentKey
	named  []namedRef
	ups    *ups
}

// placer is a placer of the resources named, by the agent's key.
func (p *Product) placer(key agentKey, named []namedRef) placer {
	return placer{owners: p.owners, key: key, named: named, ups: &ups{by: map[resourceRef]*upRead{}}}
}

// appOf is the app owned resource typ/id is in, [teamOwned] for one in no
// app, or [errElsewhere]: read up its to-one links where Apple's document has
// one, else searched down from apps through owned types alone.
func (pl placer) appOf(ctx context.Context, typ, id string, apps []string) (string, error) {
	way, app, placed, err := pl.climb(ctx, resourceRef{Type: typ, ID: id})
	if err == nil && !placed {
		top := way[len(way)-1]
		app, err = pl.search(ctx, top.Type, top.ID, apps)
	}
	if err != nil {
		return "", err
	}
	for _, r := range way {
		pl.owners.put(r.Type, r.ID, app)
	}
	return app, nil
}

// climb reads up from r by to-one links. way is r and what is above it, as far
// as it isn't placed yet; app is the app they are in, [teamOwned] for none,
// where placed, and else way's last is to be searched for.
func (pl placer) climb(ctx context.Context, r resourceRef) (way []resourceRef, app string, placed bool, err error) {
	for range maxUp {
		if r.Type == "apps" {
			return way, r.ID, true, nil
		}
		if app, placed = pl.owners.get(r.Type, r.ID); placed {
			return way, app, true, nil
		}
		way = append(way, r)
		link, ok := topology().upward[r.Type]
		if !ok {
			return way, "", false, nil
		}
		var parent *resourceRef
		if parent, err = pl.up(ctx, link, r.Type, r.ID); err != nil {
			return nil, "", false, err
		}
		if parent == nil {
			// EVERY LINK TO AN APP IS NULL: the resource is in no app.
			return way, teamOwned, true, nil
		}
		r = *parent
	}
	return nil, "", false, fmt.Errorf("%w: %s %s", ErrUnplaced, r.Type, r.ID)
}

// climbsAtOnce is how many resources of one call are read up from at a time:
// 350 prices at a second a read take 45 s of the five minutes a built-in tool
// has, and one after another six minutes.
const climbsAtOnce = 8

// climbAll makes the reads up that placing each of the call's resources will
// ask for, climbsAtOnce at a time, and starts no more once one is in none of
// apps or can't be read. It decides nothing: the resources are then placed in
// the call's own order, which these reads answer, so a refusal is the same
// one every time. A search down stays there, since one list places many.
func (pl placer) climbAll(ctx context.Context, apps []string) {
	var next atomic.Int64
	var stop atomic.Bool
	var climbs sync.WaitGroup
	for range min(climbsAtOnce, len(pl.named)) {
		climbs.Go(func() {
			for !stop.Load() {
				i := int(next.Add(1)) - 1
				if i >= len(pl.named) {
					return
				}
				_, app, placed, err := pl.climb(ctx, pl.named[i].resourceRef)
				if err != nil || placed && app != teamOwned && !slices.Contains(apps, app) {
					stop.Store(true)
				}
			}
		})
	}
	climbs.Wait()
}

// ups are the reads up made to place one call's resources, each made once
// however many of them lead through it.
type ups struct {
	mu sync.Mutex
	by map[resourceRef]*upRead
}

// upRead is one read up: its answer, once done is closed.
type upRead struct {
	done   chan struct{}
	parent *resourceRef
	err    error
}

// up is typ/id's parent toward its app, read once for a call ([placer.readUp]).
func (pl placer) up(ctx context.Context, link upLink, typ, id string) (*resourceRef, error) {
	r := resourceRef{Type: typ, ID: id}
	pl.ups.mu.Lock()
	read, begun := pl.ups.by[r]
	if !begun {
		read = &upRead{done: make(chan struct{})}
		pl.ups.by[r] = read
	}
	pl.ups.mu.Unlock()
	if !begun {
		defer close(read.done)
		read.parent, read.err = pl.readUp(ctx, link, typ, id)
		return read.parent, read.err
	}
	// THE CALL'S OWN CONTEXT ends the read waited for.
	<-read.done
	return read.parent, read.err
}

// readUp reads typ/id's first to-one link toward its app that names a resource:
// nil where Apple answers null for every one, and a refusal where none names a
// resource and one is left out or can't be read, which says nothing of its app.
func (pl placer) readUp(ctx context.Context, link upLink, typ, id string) (*resourceRef, error) {
	path := strings.Replace(link.path, "{id}", url.PathEscape(id), 1)
	if !mayRead(pl.key.role, path) {
		return nil, fmt.Errorf("%w: placing %s %s", ErrRole, typ, id)
	}
	rels := strings.Join(link.rels, ",")
	resp, err := pl.key.client.Do(ctx, ownSlot, Request{Method: "GET", Path: path, Read: true, Reserved: true,
		Query: url.Values{"include": {rels}, "fields[" + typ + "]": {rels}}})
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil, errElsewhere
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Data struct {
			Relationships map[string]struct {
				Data json.RawMessage `json:"data"`
			} `json:"relationships"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		return nil, fmt.Errorf("appstoreconnect: read %s %s: %w", typ, id, err)
	}
	told := true
	for _, rel := range link.rels {
		var to *resourceRef
		switch err := json.Unmarshal(doc.Data.Relationships[rel].Data, &to); {
		case err == nil && to == nil:
		case err == nil && to.Type != "" && to.ID != "":
			return to, nil
		default:
			told = false
		}
	}
	if !told {
		return nil, growth.Refuse(growth.RefusedUnavailable, fmt.Sprintf("App Store Connect did not say which app "+
			"%s %s is in, so the call can't be held to this agent's apps. Try again, and tell a person if it stays "+
			"so. No call was made.", typ, id))
	}
	return nil, nil
}

// search walks typ's related reads below each of apps looking for typ/id,
// remembering the owned resources it reads as their app's. A price point is
// looked for below its own product alone, and refused where the call names no
// product, since each of an app's products has thousands.
func (pl placer) search(ctx context.Context, typ, id string, apps []string) (string, error) {
	chain, ok := topology().downward[typ]
	if !ok {
		return "", fmt.Errorf("%w: %s %s cannot be placed in an app", ErrUnplaced, typ, id)
	}
	last := chain[len(chain)-1]
	if last.limit <= listPage {
		for _, app := range apps {
			if found, err := pl.below(ctx, chain, app, app, typ, id, ""); found || err != nil {
				return app, err
			}
		}
		return "", errElsewhere
	}
	product, err := pl.product(ctx, last.parent())
	if err != nil {
		return "", err
	}
	if product == nil {
		return "", invalid("%s %s is found through its product, which this call does not name. Read the price points "+
			"of the one it is of, among the app's %s, first (operation %s, with filter[territory]) until they show "+
			"it, then call again.", typ, id, last.parent(), readByTemplate()[last.path].ID)
	}
	app, err := pl.appOf(ctx, product.Type, product.ID, apps)
	if err != nil {
		return "", err
	}
	for _, territories := range pl.territories() {
		if found, err := pl.below(ctx, []hop{last}, product.ID, app, typ, id, territories); found || err != nil {
			return app, err
		}
	}
	return "", errElsewhere
}

// product is the resource of type typ the call names, or the one a resource it
// names is directly below (an offer's subscription); nil for neither.
func (pl placer) product(ctx context.Context, typ string) (*resourceRef, error) {
	for _, r := range pl.named {
		if r.Type == typ {
			return &r.resourceRef, nil
		}
	}
	for _, r := range pl.named {
		link, ok := topology().upward[r.Type]
		if !ok {
			continue
		}
		if parent, err := pl.up(ctx, link, r.Type, r.ID); err != nil || parent != nil && parent.Type == typ {
			return parent, err
		}
	}
	return nil, nil
}

// territories are the filters a product's price points are read with: the
// territories the call names, a page or two, then "" for every one, up to
// twenty pages.
func (pl placer) territories() []string {
	var ids []string
	for _, r := range pl.named {
		if r.Type == "territories" {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return []string{""}
	}
	return []string{strings.Join(ids, ","), ""}
}

// below walks chain down from parent, a resource of app's or app itself, and
// reports whether it reaches typ/id, remembering the owned resources it reads
// as app's: of a list past listPage only those the call names, since one
// product's price points alone would fill the cache.
func (pl placer) below(ctx context.Context, chain []hop, parent, app, typ, id, territories string) (bool, error) {
	parents := []string{parent}
	for depth, h := range chain {
		q := url.Values{}
		if h.limit > listPage {
			q.Set("fields["+typ+"]", "territory")
			if territories != "" {
				q.Set("filter[territory]", territories)
			}
		}
		var next []string
		for _, parent := range parents {
			refs, err := pl.children(ctx, h, parent, q)
			if err != nil {
				return false, err
			}
			found := false
			for _, r := range refs {
				if h.limit <= listPage || pl.names(r) {
					pl.owners.put(r.Type, r.ID, app)
				}
				found = found || depth == len(chain)-1 && r.Type == typ && r.ID == id
				next = append(next, r.ID)
			}
			if found {
				return true, nil
			}
		}
		parents = next
	}
	return false, nil
}

// names reports whether the call names r.
func (pl placer) names(r resourceRef) bool {
	return slices.ContainsFunc(pl.named, func(n namedRef) bool { return n.resourceRef == r })
}

// children are the resources hop reads below parent with query: one, or a list
// paged.
func (pl placer) children(ctx context.Context, h hop, parent string, query url.Values) ([]resourceRef, error) {
	path := strings.Replace(h.path, "{id}", url.PathEscape(parent), 1)
	if !mayRead(pl.key.role, path) {
		return nil, fmt.Errorf("%w: reading %s", ErrRole, path)
	}
	var out []resourceRef
	cursor := ""
	for range searchPages {
		q := maps.Clone(query)
		if !h.one {
			q.Set("limit", strconv.Itoa(max(h.limit, listPage)))
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		resp, err := pl.key.client.Do(ctx, ownSlot, Request{Method: "GET", Path: path, Query: q, Read: true, Reserved: true})
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		var doc struct {
			Data  json.RawMessage `json:"data"`
			Links struct {
				Next string `json:"next"`
			} `json:"links"`
		}
		if err := json.Unmarshal(resp.Body, &doc); err != nil {
			return nil, fmt.Errorf("appstoreconnect: read %s: %w", path, err)
		}
		// A TO-ONE HOP ANSWERS ONE RESOURCE, or null; a list hop a page.
		out = append(out, refsOf(doc.Data)...)
		if cursor = cursorOf(doc.Links.Next); cursor == "" || h.one {
			break
		}
	}
	return out, nil
}

// placeOwned is the app among the seat's that owned resource r is in:
// [teamOwned] for one in no app, a refusal for one elsewhere.
func (pl placer) placeOwned(ctx context.Context, seat *config.RoleAppStoreConnect, r resourceRef) (string, error) {
	app, err := pl.appOf(ctx, r.Type, r.ID, seat.Apps)
	switch {
	case err != nil && !errors.Is(err, errElsewhere):
		return "", pl.unplaced(r, err)
	case err == nil && (app == teamOwned || slices.Contains(seat.Apps, app)):
		return app, nil
	}
	return "", growth.Refuse(growth.RefusedForbidden, fmt.Sprintf("%s %s is in none of this agent's apps (%s), "+
		"as far as the engine can find: read it through its app's list first. No call was made.", r.Type, r.ID,
		words.And(seat.Apps)))
}

// unplaced is err, a read that failed while r's app was looked for, as the
// agent is told it.
func (pl placer) unplaced(r resourceRef, err error) error {
	if errors.Is(err, ErrRole) {
		return growth.Refuse(growth.RefusedForbidden, fmt.Sprintf("this agent's key holds the %s role, which "+
			"may not read %s %s to find its app. No call was made.", roleName(pl.key.role), r.Type, r.ID))
	}
	return uncalled(err)
}

// cutApps removes from an answer every apps resource, and every link to one,
// outside allowed.
func cutApps(body []byte, allowed []string) ([]byte, error) {
	var doc map[string]any
	// NUMBERS KEPT AS WRITTEN: a float would round an ID or a size past 2^53.
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("appstoreconnect: read the answer: %w", err)
	}
	outside := func(v any) bool {
		r, _ := v.(map[string]any)
		t, _ := r["type"].(string)
		id, _ := r["id"].(string)
		return t == "apps" && !slices.Contains(allowed, id)
	}
	cutLinks := func(v any) {
		r, _ := v.(map[string]any)
		rels, _ := r["relationships"].(map[string]any)
		for _, rel := range rels {
			m, _ := rel.(map[string]any)
			switch d := m["data"].(type) {
			case []any:
				m["data"] = slices.DeleteFunc(d, outside)
			case map[string]any:
				if outside(d) {
					m["data"] = nil
				}
			}
		}
	}
	for _, key := range []string{"data", "included"} {
		switch d := doc[key].(type) {
		case []any:
			d = slices.DeleteFunc(d, outside)
			for _, r := range d {
				cutLinks(r)
			}
			doc[key] = d
		case map[string]any:
			if outside(d) {
				return nil, growth.Refuse(growth.RefusedForbidden, "the answer is an app outside this agent's "+
					"apps. Nothing is shown.")
			}
			cutLinks(d)
		}
	}
	return json.Marshal(doc)
}

// namesOwned reports whether an answer holds or links to an owned resource.
func namesOwned(body []byte) bool {
	var doc struct {
		Data     json.RawMessage   `json:"data"`
		Included []json.RawMessage `json:"included"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return true
	}
	var all []json.RawMessage
	if json.Unmarshal(doc.Data, &all) != nil {
		all = []json.RawMessage{doc.Data}
	}
	for _, raw := range append(all, doc.Included...) {
		var r struct {
			Type          string `json:"type"`
			Relationships map[string]struct {
				Data json.RawMessage `json:"data"`
			} `json:"relationships"`
		}
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		if topology().owned[r.Type] {
			return true
		}
		for _, rel := range r.Relationships {
			if slices.ContainsFunc(refsOf(rel.Data), func(x resourceRef) bool { return topology().owned[x.Type] }) {
				return true
			}
		}
	}
	return false
}

// covers reports whether the seat's apps are every app of m's team.
func (p *Product) covers(ctx context.Context, seat *config.RoleAppStoreConnect, m made) (bool, error) {
	apps, err := p.appsOf(ctx, m.team, m.key.client)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(apps, func(a appInfo) bool { return !slices.Contains(seat.Apps, a.ID) }), nil
}
