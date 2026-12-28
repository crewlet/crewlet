package manifest

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/artifacts"
)

const fileRefPrefix = "artifact:"

// FileRef is how an agent names a file of an artifact in a call, as [ParseFileRef] reads it.
const FileRef = fileRefPrefix + "<artifact id>/<path in it>"

// ParseFileRef is the artifact that ref names, and the path in it ([CleanPath]). Whether
// there is such a file, and who may read it, is for whoever has the artifact.
func ParseFileRef(ref string) (artifacts.ID, string, error) {
	raw, named := strings.CutPrefix(strings.TrimSpace(ref), fileRefPrefix)
	of, file, split := strings.Cut(raw, "/")
	id, err := artifacts.ParseRef(of)
	if !named || !split || err != nil {
		return artifacts.ID{}, "", fmt.Errorf("%w: %q names no file of an artifact: write %s", ErrInvalid, ref, FileRef)
	}
	path, err := CleanPath(file)
	return id, path, err
}
