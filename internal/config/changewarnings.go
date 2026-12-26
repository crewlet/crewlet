package config

// CheckedWarning is a [Warning] about a document as a change of it was judged.
type CheckedWarning struct {
	Warning
	// Introduced is whether the change brings it, and the document before it didn't carry it already. What shows a person
	// what THIS change means shows these: what was so before it is no news about it.
	Introduced bool `json:"introduced"`
}

// CheckedWarnings are the warnings a document carries now, those told apart that aren't among held, which it carried before.
func CheckedWarnings(now, held []Warning) []CheckedWarning {
	before := make(map[warningKey]bool, len(held))
	for _, w := range held {
		before[keyOf(w)] = true
	}
	out := make([]CheckedWarning, 0, len(now))
	for _, w := range now {
		out = append(out, CheckedWarning{Warning: w, Introduced: !before[keyOf(w)]})
	}
	return out
}

// warningKey is what one warning is, wherever it sits: its kind, the seat, unit and reference it is about, and its words. NOT
// ITS PATH, which is a list index (`units[0].roles[2]`) that a change moves by adding or removing a seat before it, so the
// same advisory about the same seat would read as new.
type warningKey struct{ kind, ref, seat, unit, from, to, message string }

func keyOf(w Warning) warningKey {
	return warningKey{kind: w.Kind, ref: w.Ref, seat: w.Seat, unit: w.Unit, from: w.From, to: w.To, message: w.Message}
}
