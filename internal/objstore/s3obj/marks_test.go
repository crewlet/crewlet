package s3obj_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
)

// ONLY WHAT IS NAMED AS A MARK IS ONE, under the backend's own prefix and past the first page of a listing: a folder of
// somebody's own by the same name is none of this company's concern, and neither is one that a company with another
// prefix left.
//
// Mutations: hand on whatever is in the corner; look for the marks in the whole bucket.
func TestOnlyWhatIsNamedAsAMarkIsOne(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "files")
	srv.PageSize = 2
	b, another := open(t, srv, "crewlet/"), open(t, srv, "another/")
	want := map[uuid.UUID]bool{}
	for range 5 {
		id := uuid.New()
		want[id] = true
		if err := b.Mark(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if err := another.Mark(t.Context(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"notes.txt", "2026/" + uuid.NewString(), "urn:uuid:" + uuid.NewString(), ""} {
		srv.Put("crewlet/collector/"+name, []byte("somebody's own"))
	}
	if err := b.Marks(t.Context(), func(m objstore.Mark) error {
		if !want[m.ID] {
			t.Errorf("%s is no mark of this place, or was handed on before", m.ID)
		}
		delete(want, m.ID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Errorf("%d marks were not handed on", len(want))
	}
}
