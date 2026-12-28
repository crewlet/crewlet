package manifest

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifacts"
)

// A FILE IS NAMED IN ONE FORM, the one an agent is told, by its artifact's id or label.
//
// Mutation: take the path as it was written, and one that leaves the artifact is read.
func TestAFileOfAnArtifactIsNamedInOneForm(t *testing.T) {
	t.Parallel()
	id := artifacts.ID(uuid.New())
	for ref, want := range map[string]string{
		"artifact:" + id.String() + "/shots/phone 1.png":                                               "shots/phone 1.png",
		" artifact:" + string(id.Label()) + "/icon.png\n":                                              "icon.png",
		strings.NewReplacer("<artifact id>", id.String(), "<path in it>", "icon.png").Replace(FileRef): "icon.png",
	} {
		if got, path, err := ParseFileRef(ref); err != nil || got != id || path != want {
			t.Errorf("%q is read as %q of %s, %v", ref, path, got, err)
		}
	}
	for _, ref := range []string{"", "icon.png", id.String() + "/icon.png", "artifact:" + id.String(), "artifact:" + id.String() + "/",
		"artifact:nobody/icon.png", "artifact:" + id.String() + "/../secret", "artifact:" + id.String() + "/_crewlet/x.js"} {
		if _, path, err := ParseFileRef(ref); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrReserved) || path != "" {
			t.Errorf("%q names %q, %v", ref, path, err)
		}
	}
}
