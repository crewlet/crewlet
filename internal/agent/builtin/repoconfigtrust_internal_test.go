package builtin

import (
	"maps"
	"testing"

	"github.com/crewlet/crewlet/internal/provenance"
)

// A TRUST'S ANSWER DECLARES THE REPOSITORY'S NAMES AS SOMEBODY'S WORDS: its
// name, key and branch are its owner's and pushers', so the answer is refused
// unless it carries the repository's label ([foreignRead.labelsDeclared]).
// Undeclared, a later answer that dropped the label would pass them off as the
// engine's own, and the handover sweep, which finds the words whatever the
// tags say, would not tell.
//
// Mutation: drop the tag on `repo`, `repo_key` or `branch` and this names it.
func TestATrustsAnswerDeclaresTheRepositorysNames(t *testing.T) {
	t.Parallel()
	declared, err := declaredIn(trustRecord{Result: trustTrusted, Repo: "web", RepoKey: "gitlet:web",
		Harness: "antigravity-cli", Digest: "d", Commit: "c", Branch: "main", Note: "n"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range declared {
		got[readablePath(f.path.id())] = f.kind
	}
	want := map[string]string{"repo": provenance.FieldName, "repo_key": provenance.FieldName,
		"branch": provenance.FieldName}
	if !maps.Equal(got, want) {
		t.Fatalf("a trust's answer declares %v, want %v", got, want)
	}
}
