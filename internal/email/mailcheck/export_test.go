package mailcheck

// The questions as they are written, for tests that have to know the token of their fences.
var (
	QuestionIn  = questionIn
	QuestionOut = questionOut
)

// RowsKept is how many rows of words are kept to compare some texts with what the other side
// wrote.
func RowsKept(texts, theirs []string) int { return len(shared(texts, theirs)) }
