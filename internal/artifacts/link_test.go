package artifacts

import (
	"strings"
	"testing"
)

// AN ARTIFACT'S LINK NAMES IT BY ITS LABEL UNDER THE ONE PREFIX, and reads back
// to the same artifact. Mutation: build the link on the uuid, or under the
// plural `/artifacts/`, and the first check fails.
func TestAnArtifactsLinkIsItsLabelUnderTheLinkPrefix(t *testing.T) {
	t.Parallel()
	id := IDFor("op-link")
	if got, want := id.Link("https://acme.example.com"),
		"https://acme.example.com/artifact/"+string(id.Label()); got != want {
		t.Fatalf("Link = %q, want %q", got, want)
	}
	for _, path := range []string{LinkPrefix + string(id.Label()), LinkPrefix + id.String(),
		LinkPrefix + strings.ToUpper(string(id.Label()))} {
		got, ok := LinkedAt(path)
		if !ok || got != id {
			t.Errorf("LinkedAt(%q) = %s, %v; want %s", path, got, ok, id)
		}
	}
}

// ONLY ONE ARTIFACT'S LINK PATH NAMES ONE: the API's plural path, a path with
// more after the artifact, and a reference neither spelling reads are not links.
func TestOnlyAnArtifactsOwnLinkPathNamesIt(t *testing.T) {
	t.Parallel()
	id := IDFor("op-not-a-link")
	for _, path := range []string{
		"/artifacts/" + id.String(),
		LinkPrefix + string(id.Label()) + "/standalone",
		LinkPrefix,
		LinkPrefix + "not-an-artifact",
		LinkPrefix + strings.Repeat("0", LabelLen),
		LinkPrefix + strings.ToUpper(id.String()),
	} {
		if got, ok := LinkedAt(path); ok {
			t.Errorf("LinkedAt(%q) named %s, want no artifact", path, got)
		}
	}
}
