package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"

	"github.com/crewlet/crewlet/internal/googleplay"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/objstore"
)

// growthMedia is this node's [googleplay.Media]: a file an agent names from
// an artifact, read whole for an upload ([agentFiles]).
type growthMedia struct{ engine *Engine }

var _ googleplay.Media = growthMedia{}

// Open reads ref for handle's upload, at most limit bytes.
func (m growthMedia) Open(ctx context.Context, handle, ref string, limit int64) (googleplay.File, error) {
	files, err := m.engine.agentFiles()
	if err != nil {
		return googleplay.File{}, noVendor(err)
	}
	return files.media(ctx, handle, ref, limit)
}

// media is the file that ref names, read whole.
func (r agentFiles) media(ctx context.Context, handle, ref string, limit int64) (googleplay.File, error) {
	f, err := r.find(ctx, handle, ref, limit)
	if err != nil {
		return googleplay.File{}, noVendor(err)
	}
	rc, err := r.objects.Open(ctx, f.Object)
	if err != nil {
		return googleplay.File{}, fmt.Errorf("engine: open %s for an upload: %w", ref, err)
	}
	defer func() { _ = rc.Close() }()
	data := make([]byte, f.Object.Size)
	if _, err = io.ReadFull(rc, data); err != nil {
		return googleplay.File{}, fmt.Errorf("engine: read %s for an upload: %w", ref, err)
	}
	return googleplay.File{Ref: ref, Name: path.Base(f.Path), ContentType: f.ContentType, Data: data,
		SHA256: string(objstore.HashOf(data))}, nil
}

// noVendor is a refusal in a growth tool's words, which end in what was reached.
func noVendor(err error) error {
	if no, ok := errors.AsType[*growth.Refusal](err); ok {
		return growth.Refuse(no.Kind, no.Said+" No vendor was reached.")
	}
	return err
}
