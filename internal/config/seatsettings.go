package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// SettingHolds is whom a setting outside the chart names.
type SettingHolds string

const (
	// HoldsAgent is an agent's seat, by its handle.
	HoldsAgent SettingHolds = "agent"
	// HoldsHuman is a person's seat, by its handle.
	HoldsHuman SettingHolds = "human"
	// HoldsSeat is a seat of either kind.
	HoldsSeat SettingHolds = "seat"
	// HoldsUnit is a unit, by its key or by its name.
	HoldsUnit SettingHolds = "unit"
)

// SettingHoldings is the closed set.
func SettingHoldings() []SettingHolds {
	return []SettingHolds{HoldsAgent, HoldsHuman, HoldsSeat, HoldsUnit}
}

// Valid reports whether h is one of [SettingHoldings].
func (h SettingHolds) Valid() bool { return slices.Contains(SettingHoldings(), h) }

// SeatSetting is one setting outside the chart that names a seat or a unit, which
// the engine refuses once the company has no such seat or unit. It says where the
// answer is written and never what it is, which the document does.
type SeatSetting struct {
	// Path is the segments down to the answer: from the company, or from each seat
	// where PerSeat says every one has its own.
	Path    Path `json:"path"`
	PerSeat bool `json:"per_seat"`
	// Subject and Label are how a person reads which one it is.
	Subject string       `json:"subject"`
	Label   string       `json:"label"`
	Holds   SettingHolds `json:"holds"`
	// List is an answer of several names.
	List bool `json:"list"`
	// Needs is how many names the setting is left with for a name to go from it with
	// nobody asked who takes over: 0 for one that may be without an answer. 2 for a
	// rule's delegates, since a panel of two decides less strictly as one.
	Needs int `json:"needs"`
	// None is the words for the answer [module.NoAgent], where it takes that.
	None string `json:"none,omitempty"`
}

// seatSettings is every setting outside the chart that names a seat or a unit. A
// new check that refuses an unknown one needs its row here
// (TestEverySettingThatNamesASeatHasARow).
//
// A ROW IS A PLACE, NEVER WHAT IT HOLDS: a list has one while it is empty, and a
// row says the same after an edit of what is there. The org builder replays its
// edits over the rows of the last check, so a row that went with the last name of
// a list would put that name back.
func (c *Company) seatSettings() []SeatSetting {
	var out seatSettingRows
	c.moduleSeatSettings(&out)
	for _, name := range c.Connections() {
		title := name
		if d, ok := c.Connected(name); ok {
			title = module.ConnectionName(d.Title, c.ConnectionOf(name), name)
		}
		out.list(at(entry(field("integrations"), name), "approvers"),
			title, "Who is asked first", HoldsHuman, 0)
	}
	for _, b := range c.Integrations.growthBlocks() {
		out.list(at(b.path, "approvers"), kindInWords(b.block.GrowthKind()), "Who is asked first",
			HoldsHuman, 0)
	}
	if c.Integrations.SSH != nil {
		out.list(field("integrations.ssh.approvers"), "SSH", "Who may approve a command", HoldsHuman, 0)
	}
	for i := range c.DelegatedDecisions.Rules {
		path := idx(field("delegated_decisions.rules"), i)
		subject := fmt.Sprintf("Delegated decisions, rule %d", i+1)
		out.list(at(path, "delegates"), subject, "Who decides", HoldsAgent, 2)
		out.list(at(path, "escalate_to"), subject, "Who gets an escalation", HoldsHuman, 1)
	}
	for i := range c.MCPServers {
		s := &c.MCPServers[i]
		if s.Access == nil {
			continue
		}
		path, subject := at(idx(field("mcp_servers"), i), "access"), "Tool server "+s.Name
		out.list(at(path, "units"), subject, "Units that have it", HoldsUnit, 0)
		out.list(at(path, "seats"), subject, "Agents that have it", HoldsAgent, 0)
		out.list(at(path, "except"), subject, "Agents left out", HoldsAgent, 0)
	}
	c.emailSeatSettings(&out)
	c.codeSeatSettings(&out)
	return out
}

// seatSettingRows gathers the rows.
type seatSettingRows []SeatSetting

func (r *seatSettingRows) one(path Path, subject, label string, holds SettingHolds, needs int) {
	*r = append(*r, SeatSetting{Path: path, Subject: subject, Label: label, Holds: holds, Needs: needs})
}

func (r *seatSettingRows) list(path Path, subject, label string, holds SettingHolds, needs int) {
	*r = append(*r, SeatSetting{Path: path, Subject: subject, Label: label, Holds: holds, Needs: needs, List: true})
}

// moduleSeatSettings is what each connected module asks for an agent, answered or
// not. That is read off the definition attached to c ([Company.AttachModules]), so
// a module nobody read has none here.
func (c *Company) moduleSeatSettings(out *seatSettingRows) {
	for _, name := range c.Connections() {
		d, ok := c.Connected(name)
		if !ok {
			continue
		}
		title := module.ConnectionName(d.Title, c.ConnectionOf(name), name)
		asks := func(p module.Party, perSeat bool) {
			for _, s := range p.Settings {
				if s.Kind != module.SettingAgent {
					continue
				}
				needs := 1
				if s.Optional {
					needs = 0
				}
				*out = append(*out, SeatSetting{Path: entry(at(entry(field("integrations"), name), "settings"), s.Name),
					PerSeat: perSeat, Subject: title, Label: s.Label, Holds: HoldsAgent, Needs: needs, None: s.None})
			}
		}
		asks(d.Company, false)
		if d.Agent != nil {
			asks(d.Agent.Party, true)
		}
	}
}

func (c *Company) emailSeatSettings(out *seatSettingRows) {
	needs := 0
	if c.Email.Enabled {
		needs = 1
	}
	out.one(field("email.postmaster"), "Email", "Who reads mail to postmaster and abuse", HoldsAgent, needs)
	for i, s := range c.Email.Systems {
		out.one(at(idx(field("email.systems"), i), "agent"), "Email from "+s.Name, "Which agent it wakes",
			HoldsAgent, 1)
	}
}

func (c *Company) codeSeatSettings(out *seatSettingRows) {
	// An owner is a seat or a unit, and which of the two is never edited here.
	owner := func(path Path, subject, label, seat string) {
		if strings.TrimSpace(seat) != "" {
			out.one(at(path, "seat"), subject, label, HoldsSeat, 1)
		} else {
			out.one(at(path, "unit"), subject, label, HoldsUnit, 1)
		}
	}
	for i, r := range c.Code.Repos {
		path, subject := idx(field("code.repos"), i), "Repository "+r.Name
		owner(at(path, "owner"), subject, "Owner", r.Owner.Seat)
		for j, po := range r.PathOwners {
			owner(idx(at(path, "path_owners"), j), subject, "Owner of "+words.AndMore(po.Paths, 2), po.Seat)
		}
		if r.MirrorTo != nil {
			out.one(at(path, "mirror_to.as"), subject, "Whose identity its push mirror uses", HoldsSeat, 1)
		}
	}
}

// kindInWords is an integration's kind as a person reads it: `meta_ads` as Meta Ads.
func kindInWords(kind string) string {
	parts := strings.Split(kind, "_")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}
