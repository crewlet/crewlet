package move

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/crewlet/crewlet/internal/objstore"
)

// pastOurs is the end of the range that every object's name is in: "0" is the character after "/".
var pastOurs = strings.TrimSuffix(objstore.Namespace, "/") + "0"

// side is one store of a pass.
type side struct {
	objstore.Backend
	store *objstore.Store

	// unordered is whether it was found to keep no order, so that it isn't asked for a range again.
	unordered bool

	// givenUp is whether it is one of [Options.GivenUp]. Of such a one leftOpen is how many questions in a row it has left open,
	// and silent why it isn't asked any more, nil while it is ([pass.ask]), which [pass.mu] guards.
	givenUp  bool
	leftOpen int
	silent   error
}

func newSide(b objstore.Backend) (*side, error) {
	store, err := objstore.NewStore(b)
	if err != nil {
		return nil, err
	}
	return &side{Backend: b, store: store}, nil
}

// list hands visit each object that the store holds after after and at or before through. It may end once visit answers
// that it takes no larger name.
func (s *side) list(ctx context.Context, after, through string, visit func(objstore.Info) (more bool)) error {
	ours := func(i objstore.Info) bool {
		return i.Name > after && i.Name <= through && strings.HasPrefix(i.Name, objstore.Namespace)
	}
	if ranged, ok := s.Backend.(objstore.Ranged); ok && !s.unordered {
		last := after
		err := ranged.ListRange(ctx, after, through, func(i objstore.Info) error {
			// THE ORDER IS CHECKED: a listing that ends early would hide each name that came too late in it.
			if i.Name <= last || i.Name > through {
				return fmt.Errorf("%w: %q came after %q, in a listing through %q", objstore.ErrUnordered, i.Name, last, through)
			}
			last = i.Name
			if ours(i) && !visit(i) {
				return objstore.ErrEnough
			}
			return nil
		})
		if !errors.Is(err, objstore.ErrUnordered) {
			return err
		}
		s.unordered = true
	}
	return s.List(ctx, func(i objstore.Info) error {
		if ours(i) {
			visit(i)
		}
		return nil
	})
}

// open answers o's bytes, and what they have to be: what its row says, or the store where no row names it.
func (s *side) open(ctx context.Context, o object) (io.ReadCloser, objstore.Object, error) {
	if o.owed != nil {
		body, err := s.store.Open(ctx, o.owed.Object)
		return body, o.owed.Object, err
	}
	info, err := s.Stat(ctx, o.name)
	if err != nil {
		return nil, objstore.Object{}, err
	}
	body, err := s.store.OpenListed(ctx, info)
	return body, objstore.Object{Size: info.Size, Hash: info.Digest}, err
}
