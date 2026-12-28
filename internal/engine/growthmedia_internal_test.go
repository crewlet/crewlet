package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
)

// AN UPLOAD READS EXACTLY THE ARTIFACT'S FILE: a version file and an asset an
// agent may read come back byte for byte with their digest, which an
// approval binds to.
//
// Mutation: take its whole path for its name, and the store is told of the artifact's folders.
func TestGrowthMediaReadsTheArtifactsFileExactly(t *testing.T) {
	t.Parallel()
	r, w := newAgentFiles(t)
	w.shareWith("mobile-lead")
	for file, want := range map[string]string{"shots/phone-1.png": "\x89PNG phone one", "icon.png": "\x89PNG icon"} {
		ref := "artifact:" + w.head.ID.String() + "/" + file
		f, err := r.media(t.Context(), "mobile-lead", ref, 1<<20)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		sum := sha256.Sum256([]byte(want))
		if string(f.Data) != want || f.SHA256 != hex.EncodeToString(sum[:]) || f.ContentType != "image/png" ||
			f.Ref != ref || !strings.HasSuffix(file, f.Name) || strings.Contains(f.Name, "/") {
			t.Errorf("%s read as %+v", file, f)
		}
	}
}

// AN UPLOAD THAT IS REFUSED SAYS THAT NO VENDOR WAS REACHED, and reads nothing.
//
// Mutation: answer the reader's own refusal, and an agent can't tell whether the store has it.
func TestGrowthMediaSaysThatNoVendorWasReached(t *testing.T) {
	t.Parallel()
	r, w := newAgentFiles(t)
	_, err := r.media(t.Context(), "mobile-lead", w.phoneShot(), 1<<20)
	if !refusedAs(err, growth.RefusedNotFound) || err.Error() != noArtifact(w.phoneShot()).Error()+" No vendor was reached." || w.opened != 0 {
		t.Errorf("an artifact that the seat may not read answered %v, with %d files read", err, w.opened)
	}
	w.shareWith("mobile-lead")
	if _, err = r.media(t.Context(), "mobile-lead", w.phoneShot(), 4); !refusedAs(err, growth.RefusedInvalid) || w.opened != 0 {
		t.Errorf("a file over the limit answered %v, with %d files read", err, w.opened)
	}
}
