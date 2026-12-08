package advisor

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// A VENDOR PAGE ASK CREWLET KEEPS NAMING WITH NO LINK IS LISTED, once per
// integration, from the turns' records alone; two in a week is not a pattern.
// Mutation: count every miss.
func TestAVendorAskCrewletKeepsSendingPeopleToUnlinkedIsListed(t *testing.T) {
	t.Parallel()
	ev := Evidence{Until: time.Now(), Unlinked: []OutsideUnlinked{{"github"}, {"google_play"},
		{"github"}, {"github"}, {"google_play"}}}
	got := outsideUnlinked(ev, nil)
	if len(got) != 1 || got[0].Subject.Name != "github" || len(got[0].Records) != 0 {
		t.Fatalf("findings = %+v, want github's alone, naming no person's turn", got)
	}
	if got[0].Actor != ActorEngine || got[0].Fix.Kind != FixNone {
		t.Errorf("finding = %+v, want the engine's note", got[0])
	}
	doc, err := os.ReadFile("testdata/live-shape.company.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.ParseCompanyDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	in := Inputs{Company: c, Integrations: []integration.State{}}
	i := slices.IndexFunc(ReadWithEvidence(in, ev).Findings, func(f Finding) bool { return f.Class == ClassOutsideUnlinked })
	if i < 0 || !strings.Contains(ReadWithEvidence(in, ev).Findings[i].Headline, "3 times in 7 days") {
		t.Errorf("the answer lists no such finding with its count")
	}
	ev.UnlinkedUnread = true
	answer := ReadWithEvidence(in, ev)
	if slices.ContainsFunc(answer.Findings, func(f Finding) bool { return f.Class == ClassOutsideUnlinked }) ||
		!slices.Contains(answer.Unread, UnreadUnlinked) {
		t.Errorf("an unread source raised its class or went unnamed: %v", answer.Unread)
	}
}
