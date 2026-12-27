package mailread

import (
	"strings"
	"testing"
)

// TestTheMarksAreSaid holds that a model is told of each remark that a copy can have, but for
// the ones that say themselves what they are.
func TestTheMarksAreSaid(t *testing.T) {
	t.Parallel()
	plain := map[string]bool{
		"subject": true, "another subject": true, "text": true, "message in file": true,
		"which of these words a person sees could not be worked out": true, "the page has no words, this is the text beside it": true,
		"a page in a frame, which was not read": true, "a part in another format, which was not read": true, "footnotes": true,
		"the top and the foot of the pages, and what stands in drawings": true,
	}
	for _, r := range remarks {
		if said := strings.Contains(Marks, markOpen+r.begins); said == plain[r.begins] {
			t.Errorf("that the marks say what %q is, is %t", r.begins, said)
		}
		delete(plain, r.begins)
	}
	if len(plain) > 0 {
		t.Errorf("no copy has a remark that begins with one of %v", plain)
	}
}
