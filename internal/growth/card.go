package growth

import (
	"time"

	"github.com/crewlet/crewlet/internal/delegated"
)

// Card is what an administrator reads before answering a held growth act:
// read live when the held call is opened (`GET /mcp-approvals/{id}`), so it
// shows the target as it is now and says whether it moved since the ask.
type Card struct {
	// Act is the decision's kind: spend, public_post or account_admin.
	Act delegated.Kind `json:"act"`
	// Product is the integration's name in the company's settings, App what a
	// person calls it, and Tool the tool the agent called.
	Product string `json:"product"`
	App     string `json:"app"`
	Tool    string `json:"tool"`
	// Does is the whole call in one line, for a module's tool, whose acts may each do
	// something else. A growth product has none: its acts are alike.
	Does string `json:"does"`
	// Account is the vendor account the act changes.
	Account Account `json:"account"`
	// Acts are the changes, one for spend and admin, 1 to 10 for public and for a
	// module's tool, allowed or denied whole.
	Acts []CardAct `json:"acts"`
	// Money is the spend guard's figures, nil for an act that spends nothing.
	Money *CardMoney `json:"money"`
	// Findings are the vendor's own findings from validating the act.
	Findings []string `json:"findings"`
	// Reason is the agent's reason, as it gave it.
	Reason string `json:"reason"`
	// LapsesAt is when the ask lapses unanswered.
	LapsesAt time.Time `json:"lapses_at"`
	// Moved is true when the target changed since the ask: Allow once would
	// run nothing, and the agent is told to ask again.
	Moved bool `json:"moved"`
	// OtherOpenAsks counts other open asks that change the same target.
	OtherOpenAsks int `json:"other_open_asks"`
	// Sends are the exact requests Allow once sends, for a module's tool. A
	// growth product has none: its acts say what it sends.
	Sends []CardRequest `json:"sends"`
	// Files are those that the requests of a module's tool have in them.
	Files []CardFile `json:"files"`
}

// CardFile is one of an artifact's files that a call sends, for a person to open before
// they allow it.
type CardFile struct {
	// Label is what the tool takes it as ("App icon").
	Label  string `json:"label"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Artifact and Path are where it is kept, and Version is which of the artifact's
	// versions has it, 0 for an asset.
	Artifact string `json:"artifact"`
	Path     string `json:"path"`
	Version  int    `json:"version"`
}

// CardRequest is one request as the vendor gets it, without what signs it.
type CardRequest struct {
	Method  string `json:"method"`
	Address string `json:"address"`
	// As names the way it is signed, and Own is that it goes out in the agent's own name.
	As  string `json:"as"`
	Own bool   `json:"own"`
	// Where are the words it is signed for, by name, such as whose project it is for.
	Where  map[string]string `json:"where"`
	Header map[string]string `json:"header"`
	Body   string            `json:"body"`
	// Undo is that it is no part of what is done: it goes out only where the others stop
	// before the last, and throws away what they began.
	Undo bool `json:"undo"`
}

// CardAct is one change of a held act, shown whole: a person sees exactly
// what is sent.
type CardAct struct {
	// Target names what the act changes, as its vendor names it.
	Target string `json:"target"`
	// Summary is the change in one line, empty where a module's Does says it.
	Summary string `json:"summary"`
	// Changes are the target's changed fields, before and after.
	Changes []CardChange `json:"changes"`
	// Danger marks an act that cannot be undone (a delete, a revoke), which
	// the card asks to be confirmed.
	Danger bool `json:"danger"`
	// Text is what somebody will read, in full, never cut; TextLimit is the
	// vendor's limit in characters, 0 for none.
	Text      string `json:"text,omitempty"`
	TextLimit int    `json:"text_limit"`
	// TargetExcerpt, TargetRating and TargetAuthor describe what a reply
	// answers: an excerpt of the review, its stars and its author's name,
	// shown on the card alone.
	TargetExcerpt string `json:"target_excerpt,omitempty"`
	TargetRating  int    `json:"target_rating"`
	TargetAuthor  string `json:"target_author,omitempty"`
}

// CardChange is one field an act changes. Money values are integer micros of
// the account's currency, written as a decimal string; every other value is
// the vendor's own text.
type CardChange struct {
	Field string `json:"field"`
	// Label is the field in the product's words ("Daily budget").
	Label string `json:"label"`
	// Before is "" for a field the target does not hold yet.
	Before string `json:"before"`
	After  string `json:"after"`
	Money  bool   `json:"money"`
}

// CardMoney is a spend act's figures in micros of Currency, as JSON strings
// so an int64 stays exact in a browser.
type CardMoney struct {
	Currency           string `json:"currency"`
	DeltaMicros        int64  `json:"delta_micros,string"`
	DailyMicros        int64  `json:"daily_micros,string"`
	DailyAfterMicros   int64  `json:"daily_after_micros,string"`
	PerChangeCapMicros int64  `json:"per_change_cap_micros,string"`
	DailyCapMicros     int64  `json:"daily_cap_micros,string"`
	// Overdelivery is the vendor's own rule on spending past a daily budget,
	// in one sentence.
	Overdelivery string `json:"overdelivery,omitempty"`
}

// MaxPublicActs is the most acts one public ask carries: each ask costs a
// fresh step-up, and a busy app gets dozens of reviews a day.
const MaxPublicActs = 10
