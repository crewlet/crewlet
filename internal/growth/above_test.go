package growth_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/toolname"
)

// asking is the tools a seat of a company running Worklet asks a person with.
var asking = []string{toolname.CommentOnWorkItem, toolname.RequestAccess}

// classCatalog is a catalog of one class tool per class, each naming its
// methods by ID.
func classCatalog() growth.Catalog {
	byID := map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string"}}}
	tool := func(name string, class growth.Class, covers string, ops ...string) growth.Tool {
		return growth.Tool{Name: "class_ads_" + name, Class: class, Operations: ops, Description: "A tool.",
			Parameters: byID, Covers: covers}
	}
	return growth.Catalog{Kind: "class_ads", API: "Class Ads", Version: "v1",
		Operations: []growth.Operation{
			{ID: "ads.list", Method: "GET", Path: "/ads", Class: growth.ClassRead},
			{ID: "ads.pause", Method: "POST", Path: "/ads:pause", Class: growth.ClassOperate},
			{ID: "ads.enable", Method: "POST", Path: "/ads:enable", Class: growth.ClassSpend},
			{ID: "retention.update", Method: "PATCH", Path: "/retention", Class: growth.ClassAdmin},
			{ID: "orphan.delete", Method: "DELETE", Path: "/orphans", Class: growth.ClassAdmin},
			{ID: "billing.charge", Method: "POST", Path: "/charge", Class: growth.ClassNever,
				Reason: "The vendor's terms reserve payments to its own console."},
		},
		Tools: []growth.Tool{
			tool("read", growth.ClassRead, "", "ads.list"),
			tool("operate", growth.ClassOperate, "pauses", "ads.pause"),
			tool("spend", growth.ClassSpend, "enabling", "ads.enable"),
			tool("admin", growth.ClassAdmin, "data retention", "retention.update"),
		},
	}
}

// said is err's refusal words, failing unless it is a refusal of kind.
func said(t *testing.T, err error, kind growth.RefusalKind) string {
	t.Helper()
	var r *growth.Refusal
	if !errors.As(err, &r) || r.Kind != kind {
		t.Fatalf("answered %v, want a %s refusal", err, kind)
	}
	return r.Said
}

// A METHOD OUTSIDE A TOOL IS TOLD APART BY WHERE IT IS: one above the seat's
// level names its class, its level, its approval and the way to the level,
// and the tool that makes it only to a seat offered that tool (ADR-0214),
// which one below its level never is; one the seat's level reaches names its
// tool alone, where the seat is offered it; a lane that is off is turned on; a
// never method gives its reason; one no tool lists, and one the catalog does
// not list, say that no level reaches them.
//
// Mutation: answer every method outside a tool alike, name the raise to a seat
// that holds the level, or name the tool that makes it whatever the offer, and
// one of these reads wrong.
func TestAMethodOutsideAToolIsToldApartByWhereItIs(t *testing.T) {
	t.Parallel()
	c := classCatalog()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	above := said(t, c.Outside("class_ads_operate", "retention.update", growth.LevelOperate, asking),
		growth.RefusedForbidden)
	for _, want := range []string{"retention.update is admin-class", "An agent at Administer makes it",
		"administrator's approval", "at Manage (operate)", "raise it to Administer", "comment_on_work_item",
		"Settings, Integrations, then the integration's Agents tab", "request_access asks for no level"} {
		if !strings.Contains(above, want) {
			t.Errorf("a method above the seat answered %q, want %q", above, want)
		}
	}
	if strings.Contains(above, "class_ads_admin") {
		t.Errorf("a seat below the admin tool's level is told of it: %q", above)
	}
	named := said(t, c.Outside("class_ads_operate", "retention.update", growth.LevelOperate,
		append([]string{"class_ads_admin"}, asking...)), growth.RefusedForbidden)
	if !strings.Contains(named, "class_ads_admin makes it, offered to an agent at Administer") {
		t.Errorf("a seat offered the admin tool answered %q, want it named", named)
	}
	spends := append([]string{"class_ads_spend"}, asking...)
	held := said(t, c.Outside("class_ads_operate", "ads.enable", growth.LevelOperate, spends), growth.RefusedInvalid)
	if !strings.Contains(held, "Call class_ads_spend instead") || strings.Contains(held, "raise") {
		t.Errorf("a method the seat's level reaches answered %q", held)
	}
	if unnamed := said(t, c.Outside("class_ads_operate", "ads.enable", growth.LevelOperate, asking),
		growth.RefusedInvalid); !strings.Contains(unnamed, "Your level offers the tool that makes it") ||
		strings.Contains(unnamed, "class_ads_spend") {
		t.Errorf("a caller that names no offer answered %q", unnamed)
	}
	off := said(t, c.Outside("class_ads_read", "ads.pause", "", asking), growth.RefusedForbidden)
	if !strings.Contains(off, "is off, so ask an administrator to turn it on at Manage") {
		t.Errorf("a seat whose lane is off answered %q", off)
	}
	never := said(t, c.Outside("class_ads_admin", "billing.charge", growth.LevelAdminister, asking),
		growth.RefusedForbidden)
	if !strings.Contains(never, "not offered at any level: The vendor's terms") {
		t.Errorf("a never method answered %q", never)
	}
	for _, id := range []string{"orphan.delete", "ads.nothing"} {
		if got := c.Outside("class_ads_read", id, growth.LevelRead, asking).Error(); !strings.Contains(got, "at any level") ||
			strings.Contains(got, "raise") {
			t.Errorf("%s answered %q, want no level to reach it", id, got)
		}
	}
}

// THE WAY UP NAMES A TOOL TO ASK WITH ONLY WHERE THE SEAT IS OFFERED IT: a seat
// of a company on another tracker or none holds neither the comment tool nor
// request_access, so it is told to ask in words and of neither, and one
// offered the comment tool alone is told of that one, through every way the
// catalog words it.
//
// Mutation: name either tool whatever the seat is offered, and this goes red.
func TestTheWayUpNamesAToolToAskWithOnlyWhereTheSeatIsOfferedIt(t *testing.T) {
	t.Parallel()
	c := classCatalog()
	for name, way := range map[string]func(offered []string) string{
		"outside": func(offered []string) string {
			return said(t, c.Outside("class_ads_operate", "retention.update", growth.LevelOperate, offered),
				growth.RefusedForbidden)
		},
		"to":      func(offered []string) string { return c.WayTo(growth.ClassAdmin, growth.LevelOperate, offered) },
		"through": func(offered []string) string { return c.WayThrough("class_ads_admin", growth.LevelOperate, offered) },
	} {
		const ask = "so ask an administrator to raise it to Administer, in words"
		const set = ": they set it under Settings, Integrations, then the integration's Agents tab"
		for _, tc := range []struct {
			offered []string
			want    string
		}{
			{nil, ask + set + "."},
			{[]string{toolname.LookupColleague}, ask + set + "."},
			{[]string{toolname.CommentOnWorkItem}, ask + " with " + toolname.CommentOnWorkItem + set + "."},
			{asking, ask + " with " + toolname.CommentOnWorkItem + set + " (" + toolname.RequestAccess +
				" asks for no level)."},
		} {
			got := way(tc.offered)
			if !strings.Contains(got, tc.want) {
				t.Errorf("%s, offered %v, says %q, want %q", name, tc.offered, got, tc.want)
			}
			for _, tool := range asking {
				if strings.Contains(got, tool) && !slices.Contains(tc.offered, tool) {
					t.Errorf("%s names %s to a seat offered %v: %q", name, tool, tc.offered, got)
				}
			}
		}
	}
}

// A CLASS TOOL SAYS WHAT LIES ABOVE IT: every tool of a higher class, with
// what it changes, its level and its approval, named to a reader offered it
// and given by its level to any other (ADR-0214), and nothing above the top.
//
// Mutation: skip a class, or a tool's Covers, and the operate tool omits the
// admin tool or what it changes; name a tool whatever the offer, and a reader
// below it is told of it.
func TestAClassToolSaysWhatLiesAboveIt(t *testing.T) {
	t.Parallel()
	c := classCatalog()
	all := []string{"class_ads_read", "class_ads_operate", "class_ads_spend", "class_ads_admin"}
	operate := c.Above("class_ads_operate", all)
	for _, want := range []string{"class_ads_spend (spend: enabling, at Manage (operate), each call held",
		"class_ads_admin (admin: data retention, at Administer, each call held for an administrator's approval"} {
		if !strings.Contains(operate, want) {
			t.Errorf("the operate tool says %q, want %q", operate, want)
		}
	}
	below := c.Above("class_ads_operate", []string{"class_ads_operate"})
	for _, want := range []string{"an agent at Manage (operate) makes spend-class ones (enabling), each call held",
		"an agent at Administer makes admin-class ones (data retention), each call held for an administrator's"} {
		if !strings.Contains(below, want) || strings.Contains(below, "class_ads_spend") ||
			strings.Contains(below, "class_ads_admin") {
			t.Errorf("the operate tool, to a reader offered no tool above it, says %q, want %q", below, want)
		}
	}
	if strings.Contains(operate, "class_ads_operate (") || c.Above("class_ads_admin", all) != "" ||
		c.Above("class_ads_nothing", all) != "" {
		t.Errorf("a tool named itself or the top tool named something above it: %q", operate)
	}
}

// A TOOL'S OWN DESCRIPTION NAMES NO TOOL ABOVE ITS CLASS: every reader of the
// tool reads it, and what lies above is named among the reader's tools
// instead ([growth.Catalog.Above], ADR-0214); a tool at or below its class,
// which every seat offered the tool holds, it may name. A name beside a hyphen
// is the name.
//
// Mutation: drop the rule, or read a name and a hyphen as one word, and a read
// tool telling of the admin tool registers.
func TestAToolsDescriptionNamesNoToolAboveItsClass(t *testing.T) {
	t.Parallel()
	c := classCatalog()
	c.Tools[1].Description = "Pauses an ad; class_ads_read lists them."
	if err := c.Validate(); err != nil {
		t.Fatalf("an operate tool naming the read tool answered %v", err)
	}
	for _, said := range []string{"Lists ads; class_ads_admin changes retention.",
		"Lists ads; retention is class_ads_admin-made."} {
		c.Tools[0].Description = said
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "names class_ads_admin") {
			t.Errorf("a read tool saying %q answered %v", said, err)
		}
	}
}

// curated is c with a curated operate tool whose change goes on at class:
// pausing, which enabling undoes, through then.
func curated(c growth.Catalog, class growth.Class, then string) growth.Catalog {
	c.Tools = append(c.Tools, growth.Tool{Name: "class_ads_pause", Class: growth.ClassOperate,
		Operations: []string{"ads.pause"}, Parameters: map[string]any{"type": "object"}, Then: then,
		Description: "Pause ads. Enabling again is a " + string(class) + "-class call, held for an " +
			"administrator's approval."})
	return c
}

// A CURATED TOOL NAMES THE TOOL THAT MAKES WHAT LIES PAST IT ONLY TO A READER
// OFFERED IT, as a class tool names what lies above it (ADR-0214): a seat
// holding that tool, as every seat at its level does, reads its name, and any
// other the level that makes it.
//
// Mutation: say the Then whatever the offer, or not at all, and this goes red.
func TestACuratedToolNamesTheToolThatMakesWhatLiesPastItOnlyToAReaderOfferedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		class   growth.Class
		then    string
		offered []string
		want    string
	}{
		{growth.ClassSpend, "class_ads_spend", []string{"class_ads_pause", "class_ads_spend"}, "class_ads_spend makes it."},
		{growth.ClassSpend, "class_ads_spend", []string{"class_ads_pause"}, "An agent at Manage (operate) makes it."},
		{growth.ClassAdmin, "class_ads_admin", []string{"class_ads_pause", "class_ads_admin"}, "class_ads_admin makes it."},
		{growth.ClassAdmin, "class_ads_admin", []string{"class_ads_pause", "class_ads_spend"}, "An agent at Administer makes it."},
	} {
		c := curated(classCatalog(), tc.class, tc.then)
		if err := c.Validate(); err != nil {
			t.Fatalf("the premise: a curated tool whose Then is %s answered %v", tc.then, err)
		}
		if got := c.Above("class_ads_pause", tc.offered); got != tc.want {
			t.Errorf("pausing, its Then %s, read by a seat offered %v says %q, want %q", tc.then, tc.offered, got,
				tc.want)
		}
	}
}

// A CURATED TOOL'S THEN IS WHAT ITS WORDS SAY LIES PAST IT: a tool of its
// catalog above its class, of the class its description says the call past it
// is, so a seat holding that tool is never told the class alone.
//
// Mutation: drop any rule, and a curated tool with no Then, a Then of the
// wrong class or of no tool, or a class tool with a Then, registers.
func TestACuratedToolsThenIsWhatItsWordsSayLiesPastIt(t *testing.T) {
	t.Parallel()
	classTool := classCatalog()
	classTool.Tools[1].Then = "class_ads_spend"
	for name, tc := range map[string]struct {
		c    growth.Catalog
		want string
	}{
		"no Then":                  {curated(classCatalog(), growth.ClassSpend, ""), "name the spend tool"},
		"a Then of another class":  {curated(classCatalog(), growth.ClassSpend, "class_ads_admin"), "name the spend tool"},
		"a Then below its class":   {curated(classCatalog(), growth.ClassSpend, "class_ads_read"), "above its class"},
		"a Then no tool is":        {curated(classCatalog(), growth.ClassSpend, "class_ads_nothing"), "above its class"},
		"a class tool with a Then": {classTool, "a curated tool's Then"},
	} {
		if err := tc.c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s answered %v, want %q", name, err, tc.want)
		}
	}
}

// A CLASS TOOL ABOVE READ SAYS WHAT ITS METHODS CHANGE, so every tool below it
// can name them.
//
// Mutation: drop the rule, and an admin tool with no Covers registers.
func TestAClassToolAboveReadSaysWhatItChanges(t *testing.T) {
	t.Parallel()
	c := classCatalog()
	c.Tools[3].Covers = ""
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "Covers") {
		t.Errorf("an admin class tool with no Covers answered %v", err)
	}
}

// A LEVEL IS NAMED SO EVERY AGENTS TAB FINDS IT: its label, and its written
// name where that differs.
func TestALevelIsNamedByItsLabelAndItsWrittenName(t *testing.T) {
	t.Parallel()
	for level, want := range map[growth.Level]string{growth.LevelRead: "View (read)",
		growth.LevelOperate: "Manage (operate)", growth.LevelAdminister: "Administer"} {
		if got := level.Named(); got != want {
			t.Errorf("%s is named %q, want %q", level, got, want)
		}
	}
}
