package builtin

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/toolname"
)

// rowShape is what an authority row asks, as far as a gate names it,
// including the role grant that decides an agent seat in place of the class:
// gaining or losing one changes the shape.
type rowShape struct {
	class     authz.Class
	app       iam.Grant
	role      artifacts.Role
	seatGrant authz.SeatGrant
}

// gateRows is the row shape each gate stands for: [Gate]'s constants' words
// as data, so the walk below can hold a declared gate to its row.
var gateRows = map[Gate]rowShape{
	GateEverybody:         {class: authz.ClassEverybody},
	GateSelf:              {class: authz.ClassSelf},
	GateWorklet:           {class: authz.ClassApp, app: iam.GrantWorklet},
	GateWorkletAsked:      {class: authz.ClassAppOrAsked, app: iam.GrantWorklet},
	GateProjectLead:       {class: authz.ClassDestructive, app: iam.GrantWorklet},
	GateDoclet:            {class: authz.ClassApp, app: iam.GrantDoclet},
	GateChatlet:           {class: authz.ClassApp, app: iam.GrantChatlet},
	GateArtifacts:         {class: authz.ClassApp, app: iam.GrantArtifacts},
	GateGitlet:            {class: authz.ClassApp, app: iam.GrantGitlet},
	GateAtlas:             {class: authz.ClassApp, app: iam.GrantAtlas},
	GateArtifactViewer:    {class: authz.ClassShared, role: artifacts.RoleViewer},
	GateArtifactEditor:    {class: authz.ClassShared, role: artifacts.RoleEditor, app: iam.GrantArtifacts},
	GateArtifactOwner:     {class: authz.ClassShared, role: artifacts.RoleOwner},
	GateArtifactCommenter: {class: authz.ClassShared, role: artifacts.RoleCommenter},
	GateHealthTools:       {class: authz.ClassAdmin, seatGrant: authz.SeatGrantHealth},
	GateSSHRead:           {class: authz.ClassAdmin, seatGrant: authz.SeatGrantSSHRead},
	GateSSHOperate:        {class: authz.ClassAdmin, seatGrant: authz.SeatGrantSSHOperate},
	GateDelegate:          {class: authz.ClassAdmin, seatGrant: authz.SeatGrantDelegate},
}

// growthGateRow is the row shape a growth gate stands for on one product:
// the product's grant at the gate's level, as no static row can name.
func growthGateRow(g Gate, kind string) (rowShape, bool) {
	for level, gate := range growthGates {
		if gate == g {
			return rowShape{class: authz.ClassAdmin, seatGrant: authz.GrowthSeatGrant(kind, level)}, true
		}
	}
	return rowShape{}, false
}

// shapeOf is a tool's authority row as a gate would name it, and false for a
// tool no row decides.
//
// A personal verb that takes no name (`my_work`) is an app verb to its
// caller: its object is always the caller's own record ([subject.objectFor]),
// so only the row's app is left to ask.
// [TestAnAppGateAdmitsAnAgentHoldingTheAppAndNoOther] checks this reading.
func shapeOf(tool string) (rowShape, bool) {
	action := authz.Action(tool)
	class, ok := authz.ClassOf(action)
	if !ok {
		return rowShape{}, false
	}
	app, _ := authz.AppOf(action)
	role, _ := authz.MinRoleOf(action)
	grant, _ := authz.SeatGrantOf(action)
	shape := rowShape{class: class, app: app, role: role, seatGrant: grant}
	if class == authz.ClassOwnRecord || class == authz.ClassOwnOrLead {
		if s, governed := subjectOf[tool]; governed && aboutTheCaller(s) {
			shape.class = authz.ClassApp
		}
	}
	return shape, true
}

// aboutTheCaller reports whether a tool's subject can only ever be its
// caller's own record: a person it names nobody in.
func aboutTheCaller(s subject) bool {
	return s.kind == authz.KindPerson && s.owner == "" && s.personal == "" &&
		s.container == "" && !s.inTool
}

// EVERY BUILT-IN'S GATE IS WHAT ITS AUTHORITY ROW ASKS: the catalogue
// declares who may call each tool and internal/authz decides it, so each
// filed tool's row (class, app, least artifact role) must be exactly its
// gate's. A tool no row decides may only be the discovery pair, under
// [GateEverybody]: any other gate would claim a check nobody makes.
func TestEveryBuiltinsGateIsWhatItsAuthorityRowAsks(t *testing.T) {
	t.Parallel()
	if len(filed) == 0 {
		t.Fatal("the catalogue files nothing, so this walk certifies nothing")
	}
	for _, f := range filed {
		shape, governed := shapeOf(f.tool)
		if !governed {
			if !slices.Contains(toolname.Discovery(), f.tool) {
				t.Errorf("%s is filed and has no authority row; only the discovery "+
					"pair is offered with no row deciding it", f.tool)
			} else if f.gate != GateEverybody {
				t.Errorf("%s is filed as %q; no row decides it, so nothing is asked "+
					"and its gate is %q", f.tool, f.gate, GateEverybody)
			}
			continue
		}
		if humanOnly, _ := authz.HumanOnlyOf(authz.Action(f.tool)); humanOnly {
			t.Errorf("%s is filed in a catalogue of what agents hold and its row "+
				"bars every agent", f.tool)
		}
		want, named := gateRows[f.gate]
		if !named {
			t.Errorf("%s is filed as %q, which names no row shape", f.tool, f.gate)
			continue
		}
		if shape != want {
			t.Errorf("%s is filed as %q, which names %+v; its authority row asks %+v",
				f.tool, f.gate, want, shape)
		}
	}
}

// AND EVERY GATE NAMES ONE ROW SHAPE AND IS NAMED BY A TOOL: a gate with no
// shape cannot be walked, and one no tool is filed under is a word the
// dashboard carries for nothing.
func TestEveryGateNamesARowAToolHas(t *testing.T) {
	t.Parallel()
	for _, g := range Gates {
		if _, growthGate := growthGateRow(g, ""); growthGate {
			// A GROWTH GATE'S SHAPE IS PER PRODUCT, held by
			// TestEveryGrowthToolsGateIsWhatItsAuthorityRowAsks.
			continue
		}
		if !g.Valid() {
			t.Errorf("gate %q is listed and not valid", g)
		}
		if _, ok := gateRows[g]; !ok {
			t.Errorf("gate %q names no row shape", g)
		}
		if !slices.ContainsFunc(filed, func(f struct {
			tool   string
			group  Group
			gate   Gate
			vendor VendorNeed
		}) bool {
			return f.gate == g
		}) {
			t.Errorf("no built-in is filed as %q", g)
		}
	}
	if len(gateRows)+len(growthGates) != len(Gates) {
		t.Errorf("%d row shapes and %d growth gates for %d gates", len(gateRows), len(growthGates), len(Gates))
	}
	seen := map[rowShape]Gate{}
	for g, shape := range gateRows {
		if other, dup := seen[shape]; dup {
			t.Errorf("%q and %q name one row shape %+v", g, other, shape)
		}
		seen[shape] = g
	}
}

// AN APP GATE ADMITS AN AGENT HOLDING THE APP, AND NO OTHER, asked of
// internal/authz on the object the call forms, which is what proves
// [shapeOf]'s reading of a personal verb. The control is the same agent
// holding every other app.
func TestAnAppGateAdmitsAnAgentHoldingTheAppAndNoOther(t *testing.T) {
	t.Parallel()
	apps := map[Gate]iam.Grant{
		GateWorklet: iam.GrantWorklet, GateDoclet: iam.GrantDoclet,
		GateChatlet: iam.GrantChatlet, GateArtifacts: iam.GrantArtifacts,
		GateGitlet: iam.GrantGitlet, GateAtlas: iam.GrantAtlas,
	}
	agent := func(grants ...iam.Grant) iam.Principal {
		return iam.Principal{Kind: iam.KindSeat, Login: "ana", Seat: "ana",
			Stage: iam.StageActive, Grants: grants}
	}
	decided := 0
	for _, f := range filed {
		app, ok := apps[f.gate]
		if !ok {
			continue
		}
		others := slices.DeleteFunc(slices.Clone(iam.Apps),
			func(g iam.Grant) bool { return g == app })
		for _, c := range []struct {
			caller iam.Principal
			admit  bool
		}{
			{agent(app), true},
			{agent(others...), false},
		} {
			object := authz.Object{}
			if s, governed := subjectOf[f.tool]; governed {
				object = s.objectFor(c.caller, nil)
			}
			d := authz.Decide(t.Context(), c.caller, authz.Action(f.tool), object,
				authz.NoChart{}, fleettime.New(func() time.Time { return time.Now() }, nil))
			if d.Unknown() {
				t.Fatalf("%s could not be decided: %v", f.tool, d.Err)
			}
			if d.Allowed != c.admit {
				t.Errorf("%s, filed as %q, decided %v (%s) for an agent holding %v",
					f.tool, f.gate, d.Allowed, d.Reason, c.caller.Grants)
			}
		}
		decided++
	}
	if decided == 0 {
		t.Fatal("no tool is filed under an app gate, so this decided nothing")
	}
}

// grantChart is a chart whose roles carry the health grant for the seats it
// names and for nobody else; it relates nothing else.
type grantChart struct {
	authz.NoChart
	granted map[string]bool
}

// SeatGranted answers from the seats the chart names.
func (c grantChart) SeatGranted(_ context.Context, actor string, grant authz.SeatGrant) (bool, error) {
	return grant == authz.SeatGrantHealth && c.granted[actor], nil
}

// A HEALTH GATE ADMITS A SEAT WHOSE ROLE CARRIES THE GRANT, AND NO OTHER,
// asked of internal/authz: a seat holding every app and no grant is refused,
// and the same seat once its role carries the grant is admitted. This holds
// [GateHealthTools]'s words to the decision, as the walk holds its shape.
func TestAHealthGateAdmitsASeatWhoseRoleCarriesTheGrantAndNoOther(t *testing.T) {
	t.Parallel()
	agent := iam.Principal{Kind: iam.KindSeat, Login: "ana", Seat: "ana",
		Stage: iam.StageActive, Grants: iam.Apps}
	decided := 0
	for _, f := range filed {
		if f.gate != GateHealthTools {
			continue
		}
		for _, c := range []struct {
			chart grantChart
			admit bool
		}{
			{grantChart{granted: map[string]bool{"ana": true}}, true},
			{grantChart{granted: map[string]bool{"bo": true}}, false},
		} {
			d := authz.Decide(t.Context(), agent, authz.Action(f.tool), authz.Object{},
				c.chart, fleettime.New(func() time.Time { return time.Now() }, nil))
			if d.Unknown() {
				t.Fatalf("%s could not be decided: %v", f.tool, d.Err)
			}
			if d.Allowed != c.admit {
				t.Errorf("%s, filed as %q, decided %v (%s) for a seat whose role "+
					"carries the grant: %v", f.tool, f.gate, d.Allowed, d.Reason, c.admit)
			}
		}
		decided++
	}
	if decided == 0 {
		t.Fatal("no tool is filed under the health gate, so this decided nothing")
	}
}

// EVERY BUILT-IN DECLARES THE VENDOR PERMISSION IT NEEDS: a closed table,
// one declaration per catalogued tool, and one that reaches a vendor says
// which, on which backend, at which level. A row cannot omit it and compile,
// and a growth tool, on a credential the engine alone holds, reaches none.
//
// Mutation: file a growth tool as needing its product's permission, and the
// reaching set grows.
func TestEveryBuiltInDeclaresTheVendorPermissionItNeeds(t *testing.T) {
	t.Parallel()
	reaching := map[string]VendorNeed{}
	for _, tool := range Catalogued() {
		f, _ := FilingOf(tool)
		if !f.Vendor.Reaches() {
			continue
		}
		if f.Vendor.Backend == "" || f.Vendor.Lane == "" || f.Vendor.Permission == "" || f.Vendor.Level == "" {
			t.Errorf("%s reaches %s and does not say on which backend and lane, for what, at which level",
				tool, f.Vendor.Vendor)
		}
		reaching[tool] = f.Vendor
	}
	if want := map[string]VendorNeed{SearchKnowledgeTool: searchesConfluence}; !maps.Equal(reaching, want) {
		t.Errorf("the built-ins reaching a vendor are %v, want %v", reaching, want)
	}
}

// EVERY GROWTH TOOL'S GATE IS WHAT ITS AUTHORITY ROW ASKS: its product's grant
// at its class's level, decided by internal/authz from the same catalog, so
// the gate the dashboard draws is the check the call meets.
//
// Mutation: file a growth tool one level off, and its row disagrees.
func TestEveryGrowthToolsGateIsWhatItsAuthorityRowAsks(t *testing.T) {
	t.Parallel()
	seen := map[Gate]bool{}
	for _, c := range growth.Catalogs() {
		for _, tool := range c.Tools {
			f, ok := FilingOf(tool.Name)
			if !ok {
				t.Errorf("%s is in a catalog and filed nowhere", tool.Name)
				continue
			}
			want, _ := growthGateRow(f.Gate, c.Kind)
			if shape, governed := shapeOf(tool.Name); !governed || shape != want {
				t.Errorf("%s is filed as %q, which names %+v; its authority row asks %+v", tool.Name, f.Gate,
					want, shape)
			}
			seen[f.Gate] = true
		}
	}
	for _, g := range growthGates {
		if !seen[g] {
			t.Errorf("no growth tool is filed as %q", g)
		}
	}
}

// GROWTH TOOLS ARE RANKED BY THEIR PLACE IN THE ONE GROWTH GROUP, catalog
// after catalog, so two products' tools never share a rank and the dashboard
// draws each product's together, in [Catalogued]'s order.
//
// Mutation: rank a tool by its index in its own catalog, and the second
// product's first tool ties the first product's.
func TestGrowthToolsAreRankedByTheirPlaceInTheGroup(t *testing.T) {
	t.Parallel()
	catalogs := []growth.Catalog{
		{Kind: "ads", Tools: []growth.Tool{{Name: "ads_list", Class: growth.ClassRead},
			{Name: "ads_pause", Class: growth.ClassOperate}}},
		{Kind: "shop", Tools: []growth.Tool{{Name: "shop_list", Class: growth.ClassRead},
			{Name: "shop_add_user", Class: growth.ClassAdmin}}},
	}
	for want, c := range []struct {
		tool string
		gate Gate
	}{
		{"ads_list", GateGrowthRead}, {"ads_pause", GateGrowthOperate},
		{"shop_list", GateGrowthRead}, {"shop_add_user", GateGrowthAdminister},
	} {
		f, ok := growthFilingIn(catalogs, c.tool)
		if !ok || f.Rank != want || f.Gate != c.gate || f.Group != GroupGrowth {
			t.Errorf("%s filed %+v (%v), want rank %d under %s", c.tool, f, ok, want, c.gate)
		}
	}
	if _, ok := growthFilingIn(catalogs, "shop_nothing"); ok {
		t.Error("a tool no catalog lists was filed")
	}
}
