package seataccess

import (
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/words"
)

// LaneView is one agent's lane at one integration as a person reads its
// Agents tab row, every value worded from the access answer by the vendor's own
// names. It is what `GET /setup/integrations/{kind}/access/seats/{handle}/{lane}`
// answers, so a reader that shows one agent's access words it the engine's way.
//
// THE GRANT AND WHAT THE VENDOR HOLDS, SIDE BY SIDE. A credential is narrowed
// to the grant in Crewlet, so "In sync" compares the grant's own permissions
// only; what the seat's app holds past the grant is Unused, never drift.
type LaneView struct {
	Kind        integration.Kind `json:"kind"`
	Lane        Lane             `json:"lane"`
	Integration string           `json:"integration"`
	Handle      string           `json:"handle"`
	Name        string           `json:"name"`

	// Status is the row's word ([StatusOf]), and StatusLabel it in the tab's
	// words.
	Status      LaneStatus `json:"status"`
	StatusLabel string     `json:"status_label"`

	// Grant is the seat's grant in Crewlet; Holds what its credential holds
	// at the vendor now (for an app, what its tokens carry). AppHolds is the
	// permissions the seat's app is registered with, and Unused those of them
	// the grant leaves out or holds at a lower level.
	Grant    string `json:"grant"`
	Holds    string `json:"holds,omitempty"`
	AppHolds string `json:"app_holds,omitempty"`
	Unused   string `json:"unused,omitempty"`

	Scope   string    `json:"scope,omitempty"`
	Account string    `json:"account,omitempty"`
	Tool    ToolState `json:"tool"`

	// Grants is each grant the seat holds beside its level, one sentence each.
	Grants string `json:"grants,omitempty"`

	// Requests is each open request on the lane (ADR-0118) with its two grant options.
	Requests string `json:"requests,omitempty"`

	// Grantable counts the catalogue beside the seat's level and what the connection
	// lacks; CatalogueReadAt is when it was read.
	Grantable       string    `json:"grantable,omitempty"`
	CatalogueReadAt time.Time `json:"catalogue_read_at,omitzero"`

	// Permissions words each entry the grants and requests name, with what a person
	// adds at the vendor and where.
	Permissions string `json:"permissions,omitempty"`

	// Lookup is the entries [ViewQuery.Lookup] matched, at most [MaxLookup];
	// LookupNote says why none did.
	Lookup     []LookupEntry `json:"lookup,omitempty"`
	LookupMore bool          `json:"lookup_more,omitempty"`
	LookupNote string        `json:"lookup_note,omitempty"`

	// AtVendor is what a person adds to the company's connection at the vendor
	// before a permission named here can be granted; nil where nothing is missing.
	AtVendor *VendorStep `json:"at_vendor,omitempty"`

	// CheckedAt is when a pass last read the vendor for this lane, a dry run
	// included; AppliedAt when a sync last wrote it, Outcome how that ended
	// and Refusal the vendor's reason with its remedy where it failed.
	CheckedAt time.Time `json:"checked_at,omitzero"`
	AppliedAt time.Time `json:"applied_at,omitzero"`
	Outcome   string    `json:"outcome,omitempty"`
	Refusal   string    `json:"refusal,omitempty"`

	// Reason is why a lane that is on is not in sync, in the engine's own
	// words ([reasonOf]), never the vendor's, which are Refusal's; "" for a
	// lane in sync, off or syncing.
	Reason string `json:"reason,omitempty"`

	// Plan is what the next sync does for this lane as the document stands.
	Plan []Step `json:"plan"`
}

// ViewQuery is what [ViewOf] words beside the answer.
type ViewQuery struct {
	// Company is the document the answer is of, whose connections say what they
	// grant. Without it only the engine's own integrations are known.
	Company *config.Company

	// Requests are the store's open requests, oldest first
	// ([CoordRequests.Open]); the view keeps the seat's own, in that order.
	Requests []GrantRequest

	// Lookup is part of a permission's name to find ("Origin Rules"), or empty.
	Lookup string

	// Fleet is the fleet's time a grant is read live or lapsed on (the
	// engine's FleetTime). Required: a zero Clock panics on a seat's grant.
	Fleet fleettime.Clock
}

// ViewOf is the lane of the agent seat with handle in answer, worded, or false
// where the answer lists no such seat or the seat has left the document.
func ViewOf(answer Answer, handle string, lane Lane, q ViewQuery) (LaneView, bool) {
	out, offer, la, ok := rowOf(answer, handle, lane)
	if ok {
		wordGrants(&out, offer, la, q)
	}
	return out, ok
}

// RowOf is [ViewOf] without the words for the seat's grants, its requests and
// the lane's catalogue: its row as a reader that judges no grant reads it, the
// status and why, with no fleet's time to read a grant on.
func RowOf(answer Answer, handle string, lane Lane) (LaneView, bool) {
	out, _, _, ok := rowOf(answer, handle, lane)
	return out, ok
}

// rowOf is [RowOf], with the lane's offer and answer its grant words read.
func rowOf(answer Answer, handle string, lane Lane) (LaneView, Options, LaneAnswer, bool) {
	var seat *SeatAnswer
	for i := range answer.Seats {
		if s := &answer.Seats[i]; s.Handle == handle && !s.Departed {
			seat = s
		}
	}
	if seat == nil || !slices.Contains(LanesOf(answer.Kind), lane) {
		return LaneView{}, Options{}, LaneAnswer{}, false
	}
	var offer Options
	for _, o := range answer.Options {
		if o.Lane == lane {
			offer = o
		}
	}
	la := seat.Lanes[lane]
	title := answer.LaneName(lane)
	want, have := la.Desired, la.Observed
	out := LaneView{Kind: answer.Kind, Lane: lane, Integration: title, Handle: seat.Handle,
		Name:   SeatRef{Handle: seat.Handle, Name: seat.Name}.Label(),
		Status: StatusOf(answer, la, false), Account: have.Account, Tool: la.Tool,
		CheckedAt: la.ObservedAt, Plan: append([]Step{}, la.Plan...)}
	out.StatusLabel = out.Status.Label(title)
	switch {
	case !want.Enabled:
		out.Grant = "Off"
	case len(offer.Permissions) > 0:
		out.Grant = permissionWords(offer, want.Permissions)
	case want.Level != "":
		out.Grant = offer.LevelName(want.Level)
	default:
		out.Grant = "On"
	}
	switch {
	case la.Identity != nil && la.Identity.Choice && la.Identity.Mode == IdentityCompany && want.Enabled:
		out.Holds = "The company's account"
	case !have.Exists:
		out.Holds = "No account yet"
	case len(offer.Permissions) > 0:
		out.Holds = permissionWords(offer, have.Permissions)
		if len(have.Ceiling) > 0 {
			out.AppHolds = permissionWords(offer, have.Ceiling)
			out.Unused = unusedWords(offer, want.Permissions, have.Ceiling)
		}
	case have.Level != "":
		out.Holds = offer.LevelName(have.Level)
	}
	if want.Enabled && (offer.Scoped || len(want.Scope) > 0) {
		out.Scope = scopeWords(offer, want.Scope)
	}
	if s := la.Sync; s != nil {
		out.AppliedAt, out.Outcome = s.At, outcomeWords(*s)
		if s.Error != nil {
			out.Refusal = s.Error.Said
			if s.Error.Remedy != "" {
				out.Refusal += " (" + s.Error.Remedy + ")"
			}
		}
	}
	out.Reason = reasonOf(la, offer, out)
	return out, offer, la, true
}

// reasonOf is why lane la, worded as view, is not in sync, in the engine's
// own words: that its access has to be chosen; that the vendor refused the last
// sync, whose own words stay in view.Refusal (a reader hands them to a model only fenced as the vendor's);
// an entry its scope names that the company's connection does not list (an
// account missing from the business); that the seat's own account isn't ready;
// or that the integration is being disconnected. "" for a lane in sync, off, or
// that a sync is still taking.
func reasonOf(la LaneAnswer, offer Options, view LaneView) string {
	switch view.Status {
	case StatusTurningOff:
		return DisconnectingWords(view.Integration)
	case StatusTryingAgain:
		return "The last sync did not finish, and Crewlet tries again by itself."
	case StatusChangedAtVendor:
		if offByHand(la.Desired, la.Observed) {
			return "Somebody turned its account off at " + view.Integration +
				", and Crewlet leaves it off until a person decides."
		}
	case StatusRefused, StatusNeedsYou:
	default:
		return ""
	}
	if la.Sync != nil && la.Sync.Outcome == OutcomeFailed && la.Sync.Error != nil && la.Sync.Error.Unasked {
		// IN OUR OWN WORDS, with no name the app gave: nobody there was asked.
		return view.Name + "'s access at " + view.Integration + " has to be chosen."
	}
	refused := view.Integration + " refused the last sync."
	if view.Refusal != "" && la.Sync != nil && la.Sync.Outcome == OutcomeFailed {
		return refused
	}
	// AN OPEN REACH ACCEPTS WHAT THE VENDOR DOES, listed or not: only a
	// reach the document narrows says an entry is out of it.
	if listed := offer.Listing(); len(listed) > 0 && offer.ScopeUnlisted == "" && !offer.ScopeOpen {
		var missing []string
		for _, entry := range la.Desired.Scope {
			if !slices.Contains(listed, entry) {
				missing = append(missing, offer.ScopeName(entry))
			}
		}
		if len(missing) > 0 {
			is, it := "is", "it"
			if len(missing) > 1 {
				is, it = "are", "them"
			}
			return words.And(missing) + " " + is + " not among what the company's connection lists at " +
				view.Integration + ", so " + view.Name + " cannot reach " + it + " there."
		}
	}
	if id := la.Identity; id != nil && id.Holds == HoldsNone {
		return id.Said
	}
	if view.Refusal != "" {
		return refused
	}
	return ""
}

// permissionWords is held in the catalogue's order and names
// ("Contents Read and write, Issues Read-only").
func permissionWords(offer Options, held Permissions) string {
	var parts []string
	for _, p := range offer.Permissions {
		if access := held[p.Key]; access != "" {
			parts = append(parts, p.Name+" "+access.Label())
		}
	}
	if len(parts) == 0 {
		return "No permissions"
	}
	return strings.Join(parts, ", ")
}

// unusedWords is each permission the app holds at a higher level than the
// grant does, at the app's level.
func unusedWords(offer Options, grant, ceiling Permissions) string {
	var parts []string
	for _, p := range offer.Permissions {
		if ceiling[p.Key].Rank() > grant[p.Key].Rank() {
			parts = append(parts, p.Name+" "+ceiling[p.Key].Label())
		}
	}
	return strings.Join(parts, ", ")
}

// scopeWords is a scope by the vendor's names, or the vendor's default reach.
func scopeWords(offer Options, scope []string) string {
	if len(scope) == 0 {
		return "Default reach"
	}
	named := make([]string, 0, len(scope))
	for _, entry := range scope {
		named = append(named, offer.ScopeName(entry))
	}
	return strings.Join(named, ", ")
}

// outcomeWords is how the last writing sync ended.
func outcomeWords(s SyncResult) string {
	switch s.Outcome {
	case OutcomeOK:
		return "Applied"
	case OutcomeFailed:
		if s.Error != nil && s.Error.Actor == ByCrewlet {
			return "Not finished"
		}
		if s.Error != nil && s.Error.Unasked {
			return "Waiting on a person"
		}
		return "Refused"
	case OutcomeWaiting:
		return "Waiting on a person"
	}
	return string(s.Outcome)
}
