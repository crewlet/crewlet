package emaildomain_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// storedFiles are files whose bytes lie in an object store, on a clock of the case's.
type storedFiles struct {
	memFiles
	objects *objstore.Store
	backend *memobj.Backend
}

func (s *storedFiles) Keep(ctx context.Context, f emaildomain.File) (objstore.Object, error) {
	return s.objects.Put(ctx, strings.NewReader(f.Body.Text), int64(len(f.Body.Text)), objstore.PutMeta{})
}

// THE COLLECTOR KEEPS EVERY FILE THAT AN EMAIL HAS, and deletes one a day after its email
// went. A server that holds a record it can't read deletes nothing: that record may be the
// email that a file belongs to, and its text would be gone from the whole company.
//
// Mutation: have ObjectEstate.Read say that the rows are complete whatever they are.
func TestTheCollectorDeletesTheFilesOfEmailsThatAreGoneAlone(t *testing.T) {
	t.Parallel()
	now := monday
	clock := func() time.Time { return now }
	files := &storedFiles{backend: memobj.NewAt(clock)}
	var err error
	if files.objects, err = objstore.NewStoreAt(files.backend, clock); err != nil {
		t.Fatal(err)
	}
	n := newNode(t, broker(t), "node-a", files, atMonday)
	sources, err := collect.Sources([]objstore.ReferenceTable{emaildomain.ObjectReferences}, emaildomain.ObjectEstate{Log: n.reader})
	if err != nil {
		t.Fatal(err)
	}
	collector, err := collect.New(collect.Options{Store: files.objects, References: sources, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	// after is which of the emails still have a file once the collector has gone over all of
	// them at a time.
	of := map[uuid.UUID]string{}
	after := func(d time.Duration) map[uuid.UUID]bool {
		t.Helper()
		now = monday.Add(d)
		_, _ = collector.Collect(t.Context()) // what it can't say it says by leaving the files
		has := map[uuid.UUID]bool{}
		if err := files.backend.List(t.Context(), func(info objstore.Info) error {
			for id, object := range of {
				has[id] = has[id] || strings.HasSuffix(info.Name, object)
			}
			return nil
		}); err != nil {
			t.Fatalf("list the files: %v", err)
		}
		return has
	}
	stays, goes, last := n.accepted(t, 1), n.accepted(t, 2), n.accepted(t, 3)
	for id, object := range n.named(t) {
		of[uuid.MustParse(id)] = object
	}
	deletes := func(id uuid.UUID) {
		t.Helper()
		if gone, err := n.Delete(t.Context(), email.Filter{ID: id}); err != nil || gone != 1 {
			t.Fatalf("delete an email: %d, %v", gone, err)
		}
	}
	deletes(goes)
	if has := after(time.Hour); !has[stays] || !has[goes] || !has[last] {
		t.Errorf("an hour later the files that are left are %v", has)
	}
	if has := after(72 * time.Hour); !has[stays] || has[goes] || !has[last] {
		t.Errorf("three days later the files that are left are %v, want all but the deleted email's", has)
	}
	deletes(last)
	n.newer(t)
	if has := after(144 * time.Hour); !has[stays] || !has[last] {
		t.Errorf("with a record that it can't read the files that are left are %v, want both", has)
	}
}
