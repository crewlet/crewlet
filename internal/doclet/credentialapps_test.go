package doclet_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/iam"
)

// A CREDENTIAL'S WRITE THAT WAKES SOMEBODY CARRIES THE APPS IT USED HERE, AND
// NOTHING ELSE DOES (ADR-0109), as on the tracker's store. A token commenting
// on a page records, beside its login, the apps the node resolved for it (a
// turn the notice wakes is bounded by them), and names the field. Its
// eviction of a node wakes nobody and is a gate every build must read, so it
// carries none and is not refused; a person's comment carries none even when
// handed some, and both need nothing of a reader.
//
// Mutation: leave the apps off the record the store builds — the token's
// comment carries none; keep them on a record that wakes nobody — the token's
// eviction is refused for carrying them; keep them for every kind — the
// person's comment carries Doclet.
func TestACredentialsPageCarriesTheAppsItUsedHere(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	doclets := []iam.Grant{iam.GrantDoclet}
	token := doclet.Actor{Handle: "token:ci", Kind: doclet.AuthorOperator, OperatorID: "token:ci",
		Apps: doclets}
	person := author("jane")
	person.Apps = doclets
	page := r.write(author("jane"), doclet.NewPage{Title: "Runbook", Body: "prose"})
	for _, c := range []struct {
		actor doclet.Actor
		want  []iam.Grant
		needs []string
	}{
		{token, doclets, []string{"MutationRecord.ActorApps"}},
		{person, nil, nil},
	} {
		if _, _, err := r.store.Comment(t.Context(), c.actor, page.Page.ID,
			doclet.NewComment{Body: "@bob is this current?", Mentions: []string{"bob"}}); err != nil {
			t.Fatalf("%s comments: %v", c.actor.Handle, err)
		}
		record, err := doclet.Decode(r.lastRecord())
		if err != nil {
			t.Fatalf("decode %s's record: %v", c.actor.Handle, err)
		}
		if record.Notify == nil || !slices.Equal(record.ActorApps, c.want) ||
			!slices.Equal(record.Needs, c.needs) {
			t.Errorf("%s's comment is recorded waking %v carrying %v needing %q, want a "+
				"notice carrying %v needing %q", c.actor.Handle, record.Notify, record.ActorApps,
				record.Needs, c.want, c.needs)
		}
	}

	if _, err := r.store.EvictNode(t.Context(), token, "op-evict", "node-b"); err != nil {
		t.Fatalf("the token's eviction was refused: %v", err)
	}
	record, err := doclet.Decode(r.lastRecord())
	if err != nil {
		t.Fatalf("decode the eviction: %v", err)
	}
	if record.Op != doclet.OpEviction || len(record.ActorApps) != 0 || len(record.Needs) != 0 {
		t.Errorf("the token's eviction is %s carrying %v needing %q, want a gate carrying no "+
			"apps and needing nothing", record.Op, record.ActorApps, record.Needs)
	}
}
