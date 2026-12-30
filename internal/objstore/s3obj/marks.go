package s3obj

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/objstore"
)

// marksNamespace is where the marks are under the prefix: beside `files/` and never inside it, as the probe's object is
// ([probeNamespace]), so that no collector takes one for a file.
const marksNamespace = "collector/"

// markSays is what a mark holds, for whoever comes across it in the bucket.
const markSays = "Left by the clean-up of a Crewlet company that keeps its files here, for that of any other to find.\n"

// Mark implements [objstore.Marked].
func (b *Backend) Mark(ctx context.Context, id uuid.UUID) error {
	return b.putObject(ctx, marksNamespace+id.String(), []byte(markSays),
		objstore.PutMeta{ContentType: "text/plain"})
}

// Marks implements [objstore.Marked], by a listing of their corner alone. What is named there as no mark is, is somebody
// else's, and not handed on.
func (b *Backend) Marks(ctx context.Context, visit func(objstore.Mark) error) error {
	return b.listUnder(ctx, marksNamespace, func(i objstore.Info) error {
		name := strings.TrimPrefix(i.Name, marksNamespace)
		if id, err := uuid.Parse(name); err == nil && id.String() == name {
			return visit(objstore.Mark{ID: id, Left: i.Written})
		}
		return nil
	})
}

// Unmark implements [objstore.Marked].
func (b *Backend) Unmark(ctx context.Context, id uuid.UUID) error {
	return b.Delete(ctx, marksNamespace+id.String())
}
