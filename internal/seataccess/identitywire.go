package seataccess

import (
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/vendortext"
	"github.com/crewlet/crewlet/internal/words"
)

// IdentityGuide is the sheet that sets up a seat's own identity at a vendor,
// in the vendor's words: the same three steps for every vendor (at the
// vendor, back here, the check), so every integration's box draws one sheet.
type IdentityGuide struct {
	// Vendor is the vendor as its own name ("Meta"), and Noun what the seat's
	// identity is there ("key", "system user").
	Vendor string `json:"vendor"`
	Noun   string `json:"noun"`

	// Records is what the vendor then records under the seat ("its
	// submissions"), and Why the one line on what the identity changes.
	Records string `json:"records"`
	Why     string `json:"why"`

	// Company is the company's identity there ("the company's team keys"),
	// empty where the vendor has none to share.
	Company string `json:"company,omitempty"`

	// Name is the name to give the identity ([seatname.For]), NameRule the
	// vendor's rule under it as the sheet says it, and NameWhat what is
	// named.
	Name     string `json:"name"`
	NameRule string `json:"name_rule"`
	NameWhat string `json:"name_what"`

	// Role is the vendor role the seat's level needs, and Never the role
	// Crewlet refuses for a seat ("Admin").
	Role  string `json:"role"`
	Never string `json:"never,omitempty"`

	// Steps are the person's steps at the vendor, with its exact labels
	// marked and each page linked on the first step that names it.
	Steps []GuideStep `json:"steps"`

	// Link is the vendor's page as a button under the steps, only where no
	// step names it; nil where one does.
	Link *GuideLink `json:"link,omitempty"`

	// Note is one sentence on what the vendor allows that the person should
	// know (who may make it, what it reaches).
	Note vendortext.Text `json:"note,omitempty"`

	// Back is what the person brings back.
	Back GuideBack `json:"back"`

	// Make is where Crewlet can make the identity itself; nil where it cannot.
	Make *GuideMake `json:"make,omitempty"`

	// Checks are the reads the check makes, in order.
	Checks []GuideCheck `json:"checks"`
}

// GuideStep is one numbered step at the vendor; Copy the value it asks for,
// ready to copy.
type GuideStep struct {
	Text vendortext.Text `json:"text"`
	Copy *GuideCopy      `json:"copy,omitempty"`
}

// GuideCopy is a value to copy into the vendor's form, with its rule.
type GuideCopy struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Rule  string `json:"rule,omitempty"`
}

// GuideLink is a vendor page.
type GuideLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// GuideBack is the token the person brings back: Label names the field it is
// pasted in, and Hint says what Crewlet does with it.
type GuideBack struct {
	Label string          `json:"label"`
	Hint  vendortext.Text `json:"hint,omitempty"`
}

// GuideMake is Crewlet making the identity: what it does, or why it cannot now.
type GuideMake struct {
	Label       string          `json:"label"`
	Does        vendortext.Text `json:"does"`
	Unavailable string          `json:"unavailable,omitempty"`
	// Reads are what making it does before the check's reads, as its check lists them.
	Reads []GuideCheck `json:"reads,omitempty"`
}

// GuideCheck is one read the check makes.
type GuideCheck struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// IdentityHolds is whose identity signs a seat's calls, as the box says it.
type IdentityHolds string

// Whose identity signs: the seat's own, the company's, or none.
const (
	HoldsOwn     IdentityHolds = "own"
	HoldsCompany IdentityHolds = "company"
	// HoldsNone is a seat whose calls are refused: its own identity no
	// longer works and the company's is never put in its place.
	HoldsNone IdentityHolds = "none"
)

// IdentityAnswer is a seat's identity at a lane on the access answer: what the
// box draws and Ask Crewlet reads, worded here once.
type IdentityAnswer struct {
	// Offered is whether the vendor offers the seat an identity of its own.
	// Where it does not, the company's is the lane's normal state and there
	// is nothing to set up.
	Offered bool `json:"offered"`

	// Choice is a lane where a company chooses in the agent's own setting
	// ([IdentitySpec.Account]): neither answer needs a person, and what an account of the
	// agent's own still waits for is the lane's status.
	Choice bool `json:"choice,omitempty"` //wiregate:absent-is-false what a lane without the choice is

	// Mode is the document's setting, Holds who signs now.
	Mode  IdentityMode  `json:"mode"`
	Holds IdentityHolds `json:"holds"`

	// Status is the chip, StatusLabel its word.
	Status      IdentityStatus `json:"status"`
	StatusLabel string         `json:"status_label"`

	// Name and ID are the kept identity as the vendor names it; Role and
	// Team what the last check read back; Needs the role the level needs.
	Name  string `json:"name,omitempty"`
	ID    string `json:"id,omitempty"`
	Role  string `json:"role,omitempty"`
	Needs string `json:"needs,omitempty"`
	Team  string `json:"team,omitempty"`

	// CheckedAt is when the identity was last checked.
	CheckedAt time.Time `json:"checked_at,omitzero"`

	// Said is the box's one line: who the vendor sees, and what to do.
	Said string `json:"said"`

	// Problem is what needs a person, a title and a sentence; nil where
	// nothing does.
	Problem *IdentityProblem `json:"problem,omitempty"`

	// Blocked is why the vendor cannot give the seat its own now.
	Blocked string `json:"blocked,omitempty"`

	// SetUp, Replace and UseCompany are the actions the box offers.
	SetUp      bool `json:"set_up"`
	Replace    bool `json:"replace"`
	UseCompany bool `json:"use_company"`

	// Retiring are the identities no longer used, to revoke at the vendor.
	Retiring []RetiringIdentity `json:"retiring,omitempty"`

	// Guide is the sheet, nil where nothing is offered.
	Guide *IdentityGuide `json:"guide,omitempty"`
}

// IdentityProblem is what needs a person in an agent's box.
type IdentityProblem struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// IdentityOf is the seat's identity at lane for the access answer, or nil
// where the lane says nothing of one.
func IdentityOf(v Vendor, c *config.Company, seat SeatRef, lane Lane, want Desired, have Observed,
	rec *IdentityRecord) *IdentityAnswer {

	spec, ok := v.Catalog().Lane(lane)
	if !ok || !spec.Identity.Declared() {
		return nil
	}
	is := spec.Identity
	if is.Account {
		return accountIdentity(is.ModeOf(want), KindNameIn(c, lane.Kind()), seat.Label(), have)
	}
	out := &IdentityAnswer{Offered: is.Offered(), Mode: is.ModeOf(want)}
	var g IdentityGuide
	if guider, ok := v.(IdentityGuider); ok && is.Offered() && c != nil {
		g = guider.IdentityGuide(c, seat, lane, want)
		out.Guide = &g
	}
	out.Needs = g.Role
	agent := seat.Label()
	vendor := firstNonEmpty(g.Vendor, KindNameIn(c, lane.Kind()))
	noun := firstNonEmpty(g.Noun, "identity")
	company := firstNonEmpty(g.Company, "the company's identity")
	switch {
	case !is.Offered():
		out.Holds, out.Status = HoldsCompany, IdentityCompanys
		out.Said = vendor + " sees " + company + " for every agent."
	case out.Mode == IdentityCompany:
		out.Holds, out.Status = HoldsCompany, IdentityCompanys
		out.SetUp = true
		if rec != nil && len(rec.Retiring) > 0 {
			out.Retiring = rec.Retiring
			out.Problem = retiringProblem(rec.Retiring, vendor, noun)
		}
		out.Said = "Needs you: set up " + agent + "'s own " + noun + " so " + vendor + " records " +
			firstNonEmpty(g.Records, "its actions") + ". Until then " + vendor + " sees " + company + "."
	default:
		identityOwn(out, rec, agent, vendor, noun, company)
	}
	if out.Blocked != "" {
		out.SetUp = false
	}
	out.StatusLabel = out.Status.Label()
	return out
}

// accountIdentity words who a seat works as where its own identity is the account the lane's
// changes make, which have is.
func accountIdentity(mode IdentityMode, app, agent string, have Observed) *IdentityAnswer {
	out := &IdentityAnswer{Offered: true, Choice: true, Mode: mode, Holds: HoldsCompany, Status: IdentityCompanys}
	if have.Exists {
		out.Name, out.ID = have.Account, have.AccountID
	}
	switch {
	case mode == IdentityCompany:
		out.Said = app + " sees the company's account."
		if have.Exists {
			out.Said += " " + agent + "'s own is kept there, turned off."
		}
	case have.Exists && have.Enabled:
		out.Holds, out.Status = HoldsOwn, IdentityReady
		out.Said = app + " sees " + agent + "'s own account."
	default:
		out.Holds, out.Status = HoldsNone, IdentityNone
		out.Said = agent + "'s own account isn't ready at " + app + ", so its calls are refused until it is."
	}
	out.StatusLabel = out.Status.Label()
	return out
}

// identityOwn words a seat set to its own identity.
func identityOwn(out *IdentityAnswer, rec *IdentityRecord, agent, vendor, noun, company string) {
	status := rec.Status()
	out.Status = status
	if rec != nil {
		out.Retiring = rec.Retiring
		out.Name, out.ID = rec.Name, rec.ID
		if check := rec.Check; rec.Kept() && check != nil {
			out.Role, out.Team, out.CheckedAt = check.Role, check.Team, check.At
			out.Needs = firstNonEmpty(check.Needs, out.Needs)
		}
		if a := rec.Attempt; a != nil {
			out.Blocked = a.Blocked
			if !rec.Kept() {
				out.Role, out.Team, out.CheckedAt = a.Role, a.Team, a.At
				out.Name = firstNonEmpty(out.Name, a.Name)
			}
		}
	}
	switch {
	case status.Works():
		out.Holds, out.Replace = HoldsOwn, true
		out.Said = vendor + " sees " + agent + "'s own " + noun
		if out.Name != "" {
			out.Said += ", " + out.Name
		}
		out.Said += "."
		if status == IdentityReplacing && len(out.Retiring) > 0 {
			out.Problem = retiringProblem(out.Retiring, vendor, noun)
		}
	case rec.Kept():
		// THE KEPT IDENTITY STOPPED WORKING: calls stop, never the company's.
		out.Holds, out.SetUp, out.UseCompany = HoldsNone, true, true
		out.Said = "Refused: " + vendor + " no longer accepts " + agent + "'s own " + noun +
			", so its calls stop until it has a working one."
		out.Problem = problemOf(rec.Check, vendor)
	default:
		out.Holds, out.SetUp = HoldsCompany, true
		out.Said = "Needs you: set up " + agent + "'s own " + noun + " so " + vendor + " records its actions. " +
			"Until then " + vendor + " sees " + company + "."
		if rec != nil && rec.Attempt != nil && (status != IdentityNone || rec.Attempt.Said != "") {
			out.Problem = problemOf(rec.Attempt, vendor)
		}
		if out.Blocked != "" {
			out.Said = out.Blocked + " " + vendor + " sees " + company + "."
		}
	}
}

// retiringProblem asks a person to revoke the identities Crewlet no longer
// uses.
func retiringProblem(rs []RetiringIdentity, vendor, noun string) *IdentityProblem {
	names := make([]string, 0, len(rs))
	for _, r := range rs {
		names = append(names, firstNonEmpty(r.ID, r.Name))
	}
	if len(names) == 1 {
		return &IdentityProblem{Title: "Revoke the old " + noun + " at " + vendor,
			Body: names[0] + " is no longer used. Revoke it at " + vendor + "; Crewlet clears this once " +
				vendor + " refuses it."}
	}
	return &IdentityProblem{Title: "Revoke the old " + noun + "s at " + vendor,
		Body: words.And(names) + " are no longer used. Revoke them at " + vendor + "; Crewlet clears each once " +
			vendor + " refuses it."}
}

// problemOf is a failed check as the box's callout.
func problemOf(check *IdentityCheck, vendor string) *IdentityProblem {
	if check == nil {
		return &IdentityProblem{Title: vendor + " refused it", Body: "Set up the identity again."}
	}
	body := check.Said
	if check.Remedy != "" {
		body += " " + check.Remedy
	}
	return &IdentityProblem{Title: check.Status.Label(), Body: firstNonEmpty(body, "Set up the identity again.")}
}

// identityRowStatus is the row status a lane's identity sets, where it sets
// one: a lane whose vendor offers an identity per seat reads Needs you until
// the seat's own works, and Refused where the vendor refused it; "" leaves
// the row's own status.
func identityRowStatus(la LaneAnswer) LaneStatus {
	id := la.Identity
	if id == nil || !id.Offered || id.Choice || !la.Desired.Enabled {
		return ""
	}
	switch {
	case id.Status == IdentityRefused || id.Holds == HoldsNone:
		return StatusRefused
	case !id.Status.Works():
		return StatusNeedsYou
	}
	return ""
}

// Check reports what in g breaks the sheet's rules: every text in the one
// vendortext form, and the vendor's page linked on the step that names it,
// with a button under the steps only where no step links a page.
func (g IdentityGuide) Check() error {
	var errs []error
	linked := false
	for i, s := range g.Steps {
		if err := s.Text.Check(); err != nil {
			errs = append(errs, fmt.Errorf("step %d: %w", i+1, err))
		}
		linked = linked || len(s.Text.URLs()) > 0
	}
	for what, text := range map[string]vendortext.Text{"note": g.Note, "back hint": g.Back.Hint} {
		if err := text.Check(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, err))
		}
	}
	if g.Make != nil {
		if err := g.Make.Does.Check(); err != nil {
			errs = append(errs, fmt.Errorf("make: %w", err))
		}
	}
	switch {
	case linked && g.Link != nil:
		errs = append(errs, fmt.Errorf("a step links the vendor's page, so the %q button repeats it", g.Link.Label))
	case !linked && g.Link == nil:
		errs = append(errs, errors.New("no step links the vendor's page and no button opens it"))
	}
	return errors.Join(errs...)
}
