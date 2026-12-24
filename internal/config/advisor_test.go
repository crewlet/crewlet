package config

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// THE ADVISOR RUNS ON ONE MODEL: absent is its model off and its rules on, a
// named entry is handed out, one the document does not hold is refused at
// admission and where it is handed out alike, and no key under `advisor:` that
// is not a setting is read (the analyst's cadence, hour and ceiling are
// constants now).
func TestTheAdvisorIsConfiguredByOneModel(t *testing.T) {
	t.Parallel()
	doc := func(block string) string {
		return "name: Acme\nproviders:\n  llm:\n" + assistantEntry + "advisor:\n" + block
	}
	off := mustCompany(t, "name: Acme\n")
	if _, err := off.AdvisorModel(); !errors.Is(err, ErrAdvisorModelOff) {
		t.Errorf("an unassigned model answered %v, want off", err)
	}
	on := mustCompany(t, doc("  model: assistant\n"))
	if key, err := on.AdvisorModel(); err != nil || key != "assistant" {
		t.Errorf("an assigned model = %q (%v)", key, err)
	}
	gone, err := ParseCompanyDocument([]byte(doc("  model: gone\n")))
	if err != nil {
		t.Fatal(err)
	}
	if err := gone.ValidateAdmission(); err == nil || !strings.Contains(err.Error(), "advisor.model") {
		t.Errorf("admission answered %v, want a problem at advisor.model", err)
	}
	if _, err := gone.AdvisorModel(); err == nil {
		t.Error("AdvisorModel handed out an entry the document does not hold")
	}
	for _, old := range []string{"  analyst:\n    llm: [assistant]\n", "  cadence: daily\n", "  max_tokens: 200000\n"} {
		if _, err := ParseCompanyDocument([]byte(doc(old))); err == nil {
			t.Errorf("a document with advisor:\n%s parsed, and it is no setting", old)
		}
	}
}

// THE ADVISOR ACTS ALONE UNLESS THE DOCUMENT SAYS NO: absent, it may, because a
// company that never read about it still wants a server that came back tried
// again, and nothing it may do can leave anything worse. A written answer is
// kept as written, so a no survives the round trip an export makes.
//
// Mutation: make the zero a no, or drop the pointer, and this goes red.
func TestTheAdvisorActsAloneUnlessTheDocumentSaysNo(t *testing.T) {
	t.Parallel()
	for block, want := range map[string]bool{"": true, "advisor:\n  acts_alone: true\n": true,
		"advisor:\n  acts_alone: false\n": false} {
		c := mustCompany(t, "name: Acme\n"+block)
		if got := c.Advisor.MayActAlone(); got != want {
			t.Errorf("a company with %q may act alone %v, want %v", block, got, want)
		}
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		again, err := ParseCompanyDocument(raw)
		if err != nil || again.Advisor.MayActAlone() != want || strings.Contains(string(raw), "acts_alone") != (block != "") {
			t.Errorf("a company with %q came back as %s (%v)", block, raw, err)
		}
	}
}
