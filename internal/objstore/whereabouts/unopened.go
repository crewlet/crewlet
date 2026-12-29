package whereabouts

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// unopened is a store that the node couldn't open: whatever is asked of it is answered with why, so that nobody takes what
// it may have for lost, and what it should take for stored.
type unopened struct{ why error }

func (u unopened) err() error { return fmt.Errorf("this node can't open the object store: %w", u.why) }

func (u unopened) Put(context.Context, string, io.Reader, objstore.PutMeta) error { return u.err() }

func (u unopened) Get(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, u.err()
}

func (u unopened) Stat(context.Context, string) (objstore.Info, error) {
	return objstore.Info{}, u.err()
}

func (u unopened) Delete(context.Context, string) error { return u.err() }

func (u unopened) List(context.Context, func(objstore.Info) error) error { return u.err() }

func (u unopened) Pending(context.Context, func(objstore.Pending) error) error { return u.err() }

func (u unopened) Abandon(context.Context, objstore.Pending) error { return u.err() }

func (u unopened) Clock(context.Context) (time.Time, error) { return time.Time{}, u.err() }

func (u unopened) DirectUpload() (bool, string) { return false, u.err().Error() }

func (u unopened) PresignPut(context.Context, string, objstore.PresignRequest) (objstore.Presigned, error) {
	return objstore.Presigned{}, u.err()
}
