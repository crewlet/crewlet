package artifactupload_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts/mediatype"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/words"
)

// A COLLISION AND A FULL SET ARE COUNTED APART, each under the answer the
// artifacts API gives it, because the refusals counter exists so a dashboard
// can tell one cause from another: a label another version holds is
// `label_taken`, every kept label in use is `labels_full`, and a source address
// another artifact holds is `source_taken` — it was counted `invalid`, beside
// the requests a client sent wrong. Each reason is one the closed set declares.
//
// Mutation: count ErrLabelsFull as `label_taken`, or ErrSourceTaken as
// `invalid` again, and this goes red.
func TestACollisionIsCountedUnderItsOwnReason(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]string{
		fmt.Errorf("%w: version 3 is labelled \"v1\"", artifactsdomain.ErrLabelTaken): "label_taken",
		fmt.Errorf("%w: it keeps 100", artifactsdomain.ErrLabelsFull):                 "labels_full",
		artifactsdomain.ErrSourceTaken:                                                "source_taken",
		artifactsdomain.ErrExists:                                                     "exists",
	} {
		got := artifactupload.ReasonOf(err)
		if got != want {
			t.Errorf("%v is counted %q, want %q", err, got, want)
		}
		if !slices.Contains(artifactupload.Refusals, got) {
			t.Errorf("%q is a reason the closed set does not declare", got)
		}
	}
}

// A PUBLISH STILL RUNNING IS NO REFUSAL: an earlier attempt of it, or a
// publish claiming its upload, has yet to answer, and may still publish. Like
// a lapsed claim it is an outcome not yet known, so it is never counted as a
// refusal for the client's own reason, never judged answered, and undoes
// nothing.
//
// Mutation: count it as upload_consumed, or as any reason the closed set
// declares, and it is a refusal.
func TestAPublishStillRunningIsNoRefusal(t *testing.T) {
	t.Parallel()
	running := fmt.Errorf("artifactupload: claim upload u-1 for this publish: %w",
		&artifactupload.StillRunning{Record: "u-1", RetryAfter: time.Second})
	for _, err := range []error{running, artifactupload.ErrFinalizeLapsed} {
		if artifactupload.Refused(err) || artifactupload.ReasonOf(err) != "other" {
			t.Errorf("%v is counted %q, refused %t; want an outcome not yet known", err,
				artifactupload.ReasonOf(err), artifactupload.Refused(err))
		}
	}
}

// A REFUSED FILE TYPE IS TOLD ONCE. The refusal is two classes deep, this
// package's over the media table's, each saying the type isn't one an artifact
// may publish, above the table's own sentence naming the file and the
// extensions to use, and every surface read all three. The whole sentence is
// held here, not a suffix of it. Mutation: drop either class from the cuts and
// this fails.
func TestARefusedFileTypeIsToldOnce(t *testing.T) {
	t.Parallel()
	_, refused := mediatype.Resolve("run.exe", "")
	said := artifactupload.Sentence(fmt.Errorf("%w: %w", artifactupload.ErrMediaType, refused))
	var served []string
	for _, row := range mediatype.Table() {
		served = append(served, row.Extension)
	}
	want := `"run.exe" has no extension an artifact can publish. Use ` + words.Or(served)
	if said != want {
		t.Errorf("a refused file type is told as\n%s\nwant\n%s", said, want)
	}
}
