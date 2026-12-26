package mcpbridge

import (
	"cmp"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/tools"
)

// citing is a [Surface] that says which of a call's arguments name tools its caller
// called ([tools.Citing]). A seat's *tools.Surface is one.
type citing interface {
	Cites(tool string) []string
}

// A seat's surface must stay one, or what its run cites would name no call of its record.
var _ citing = (*tools.Surface)(nil)

// ownNames is args with every tool they cite (submit_work's deliveries, an atlas
// record's seen_in) under the tool's own name. A run cites a tool as its harness shows
// it, a name no record of the run holds, and only the two that make that name can say
// whose it is: the bridge, which lists each tool on a server, and the harness, which
// joins the two ([Session.NamesTool]).
//
// BEFORE THE CALL IS DIGESTED, RUN AND RECORDED, so its tool, the run's log and every
// reader of either hold one name.
func (o *binding) ownNames(tool string, args map[string]any) map[string]any {
	surface, ok := o.session.Surface.(citing)
	if !ok {
		return args
	}
	cites := surface.Cites(tool)
	if len(cites) == 0 {
		return args
	}
	listed, out := o.listedTools(), maps.Clone(args)
	for _, key := range cites {
		switch cited := args[key].(type) {
		case string:
			out[key] = o.citedTool(listed, cited)
		case []any:
			own := slices.Clone(cited)
			for i, one := range own {
				if name, ok := one.(string); ok {
					own[i] = o.citedTool(listed, name)
				}
			}
			out[key] = own
		}
	}
	return out
}

// listedTool is a tool as the opening lists it: the server it is on, the name it is
// under there, an alias included ([aliased]), and its own name.
type listedTool struct{ server, name, own string }

// listedTools is every tool the opening lists the run's harness now, by its servers' own
// lists ([endpoint.Offered]).
func (o *binding) listedTools() []listedTool {
	var out []listedTool
	for _, ep := range o.servers {
		for _, tool := range ep.Offered() {
			out = append(out, listedTool{server: ep.listedName(), name: tool.Def.Name, own: ep.ownName(tool.Def.Name)})
		}
	}
	return out
}

// citedTool is the own name of the one of listed a run cites as cited: the tool of that
// name, or else the one listed under it or shown under it by the run's harness. A name no
// tool answers to, or two do, stays as the run wrote it, for the tool it was given to
// refuse.
func (o *binding) citedTool(listed []listedTool, cited string) string {
	meant := ""
	for _, tool := range listed {
		switch shows := o.session.NamesTool; {
		case tool.own == cited:
			return cited
		case tool.name != cited && (shows == nil || !shows(cited, tool.server, tool.name)):
		case meant != "":
			meant = cited
		default:
			meant = tool.own
		}
	}
	return cmp.Or(meant, cited)
}
