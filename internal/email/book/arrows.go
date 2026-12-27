package book

import "github.com/crewlet/crewlet/internal/email"

// Verb is one of the calls that change the book.
type Verb string

// The verbs.
const (
	VerbTake   Verb = "take"
	VerbWrite  Verb = "write"
	VerbClose  Verb = "close"
	VerbClaim  Verb = "claim"
	VerbAhead  Verb = "ahead"
	VerbEnd    Verb = "end"
	VerbDelete Verb = "delete"
)

// Arrow is one step a row may take.
type Arrow struct {
	// From is empty for a row that is new, and To for one that is deleted.
	From, To email.State
	By       Verb
	// Why is when the verb takes it.
	Why string
}
