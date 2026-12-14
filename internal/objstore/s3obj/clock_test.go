package s3obj_test

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
)

// THE BUCKET'S CLOCK IS THE DATE IT ANSWERS, FLOORED TO THE SECOND: never
// later than the bucket's own clock, so an age the collector judges from it
// comes late rather than early. A gateway that stamps the fraction of its
// second has it dropped.
func TestTheBucketsClockIsItsDateFlooredToTheSecond(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "files")
	b := open(t, srv, "crewlet/")
	srv.DateAnswers("Mon, 14 Dec 2026 10:20:30.750 GMT")

	got, err := b.Clock(t.Context())
	if want := time.Date(2026, 12, 14, 10, 20, 30, 0, time.UTC); err != nil || !got.Equal(want) ||
		got.Location() != time.UTC {
		t.Fatalf("Clock = %v, %v; want %v, the Date floored to its second, in UTC", got, err, want)
	}
}

// AN ANSWER WITH NO DATE IS NO CLOCK, never one read off the bucket's objects:
// the newest LastModified stands still on a quiet bucket, so nothing would
// ever age past it. The bucket holds an object here, so a fallback to its date
// would have something to read.
func TestABucketThatAnswersNoDateHasNoClock(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "files")
	b := open(t, srv, "crewlet/")
	srv.Put("crewlet/files/dated", []byte("an object with a LastModified"))
	srv.DateAnswers("")

	if got, err := b.Clock(t.Context()); !errors.Is(err, objstore.ErrNoClock) {
		t.Fatalf("Clock over answers with no Date = %v, %v; want ErrNoClock", got, err)
	}
}
