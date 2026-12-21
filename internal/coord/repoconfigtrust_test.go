package coord_test

import (
	"maps"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A TRUST DECLARES THE WORDS IT HOLDS THAT ITS SEAT AND THE ENGINE DID NOT
// CHOOSE: the repository's name, a remote's key (its host and path) and the
// branch are its owner's and pushers', and the reason is the seat's own at
// length. Every reader of the record (the
// REST listing, a future read tool) finds them by the tag, so an undeclared
// one would reach a model or a screen as the engine's words.
//
// Mutation: drop the tag on Repo, RepoKey, Branch or Reason and this names it.
func TestATrustDeclaresTheWordsSomebodyElseWrote(t *testing.T) {
	t.Parallel()
	got := map[string]string{}
	typ := reflect.TypeFor[coord.RepoConfigTrust]()
	for i := range typ.NumField() {
		if kind, ok := typ.Field(i).Tag.Lookup(provenance.FieldTag); ok {
			got[typ.Field(i).Name] = kind
		}
	}
	want := map[string]string{"Repo": provenance.FieldName, "RepoKey": provenance.FieldName,
		"Branch": provenance.FieldName, "Reason": provenance.FieldFence}
	if !maps.Equal(got, want) {
		t.Fatalf("a trust declares %v, want %v", got, want)
	}
}
