package duty

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/advisor"
)

// WHAT A RUN'S MODEL SPENT IS SAID WHATEVER BECAME OF THE RUN, since the company was charged for
// it: by a record that stands in for one the log refuses, and by one that closes a run whose
// server stopped.

// spentKeys are the keys a run's record says it by, a pass's, an investigation's and a look's.
var spentKeys = []string{"input_tokens", "output_tokens", "tokens_before", "ceiling", "minutes", "bounds", "spent"}

// SpentOf is what record, a run's of its model, says it spent, by the same keys.
func SpentOf(record any) map[string]any {
	out := map[string]any{}
	raw, err := json.Marshal(record)
	var all map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &all) != nil {
		return out
	}
	for _, key := range spentKeys {
		if v, said := all[key]; said {
			out[key] = v
		}
	}
	return out
}

// SpentBy is what the run that wrote checkpoint had spent by then, as its record would say it.
func SpentBy(checkpoint json.RawMessage) map[string]any {
	var stood struct {
		SoFar json.RawMessage `json:"so_far"`
	}
	if len(checkpoint) == 0 || json.Unmarshal(checkpoint, &stood) != nil {
		return map[string]any{}
	}
	return SpentOf(stood.SoFar)
}

// unfinished is the record of a run that did not come to its end: why, beside what it spent.
func unfinished(why string, spent map[string]any) map[string]any {
	spent["status"], spent["reason"] = string(advisor.PassFailed), why
	return spent
}
