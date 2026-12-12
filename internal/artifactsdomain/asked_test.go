package artifactsdomain_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A KEYED WRITE IS NAMED BY WHAT IT ASKED, NEVER BY WHAT IT COMPOSED: two runs
// of one request compose two inputs (each around keys of its own) and are one
// operation, the second collapsed into the first's version; another request
// under the key is another operation; a keyed write naming no request is
// refused as one from an older build, the state log's unavailability, with
// nothing written; a digest in any spelling but lowercase hex, or a malformed
// key whatever the digest, is invalid; a write under no key names none and is
// its own.
//
// Mutation: derive askedOperation's id from the input or from no digest, let
// a keyed write without Asked through, take an uppercase digest, or ask for
// Asked before the key's form.
func TestAKeyedWriteIsNamedByWhatItAsked(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	jane := person("jane", artifacts.RoleOwner)
	id := n.create(jane, "A page", upload(t, "index.html", "<p>one</p>")).Artifact
	keyed := jane
	keyed.OpKey = statelog.NewOpID(monday, "")
	run := func(c artifactsdomain.Call, key, asked string, base int) (artifactsdomain.Published, error) {
		t.Helper()
		in := page(entryOf(t, "index.html", "<p>two</p>", keyOf(key)))
		in.Artifact, in.Base, in.Asked = id, base, asked
		return n.writer.Publish(t.Context(), c, in)
	}
	asked := strings.Repeat("a", 64)
	first, err := run(keyed, "the first run's key", asked, 1)
	if err != nil || first.Number != 2 {
		t.Fatalf("the first run answered version %d, %v", first.Number, err)
	}
	retry, err := run(keyed, "the retry's own key", asked, 1)
	if err != nil || retry.Number != 2 || !retry.Result.Collapsed || retry.Result.OpID != first.Result.OpID {
		t.Fatalf("the retry of one request answered version %d (collapsed %t, operation %s), %v; want the "+
			"first's version 2 under its operation %s", retry.Number, retry.Result.Collapsed,
			retry.Result.OpID, err, first.Result.OpID)
	}
	other, err := run(keyed, "another request's key", strings.Repeat("b", 64), 2)
	if err != nil || other.Number != 3 || other.Result.Collapsed || other.Result.OpID == first.Result.OpID {
		t.Fatalf("another request under the key answered version %d (collapsed %t), %v; want version 3",
			other.Number, other.Result.Collapsed, err)
	}
	if _, err := run(keyed, "an older build's key", "", 3); !errors.Is(err, artifactsdomain.ErrUnasked) ||
		!errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("a keyed write naming no request answered %v, want it refused as an older build's", err)
	}
	for _, digest := range []string{"zz", strings.Repeat("B", 64)} {
		if _, err := run(keyed, "a malformed digest's key", digest, 3); !errors.Is(err, artifactsdomain.ErrInvalid) {
			t.Errorf("a keyed write naming the digest %q answered %v, want it invalid", digest, err)
		}
	}
	malformed := jane
	malformed.OpKey = "not a key"
	if _, err := run(malformed, "a malformed key's key", "", 3); !errors.Is(err, artifactsdomain.ErrInvalid) ||
		errors.Is(err, artifactsdomain.ErrUnasked) {
		t.Errorf("a write under a malformed key naming no request answered %v, want the key invalid", err)
	}
	if head := n.head(id); head.HeadNumber != 3 {
		t.Errorf("the refused writes moved the head to %d", head.HeadNumber)
	}
	if keyless, err := run(jane, "a keyless write's key", "", 3); err != nil || keyless.Number != 4 {
		t.Errorf("a write under no key answered version %d, %v; want version 4", keyless.Number, err)
	}
}

// A CREATE AND AN ADOPTION ARE NAMED BY WHAT THEY ASKED TOO: two runs of one
// request, each around objects of its own, are one operation, the second
// collapsed into the first's artifact or adoption, never a second.
//
// Mutation: derive Create's or AdoptBrand's keyed operation from its input.
func TestAKeyedCreateOrAdoptionIsNamedByWhatItAsked(t *testing.T) {
	t.Parallel()
	asked := strings.Repeat("c", 64)
	t.Run("a create", func(t *testing.T) {
		t.Parallel()
		n := newHarness(t)
		jane := person("jane", artifacts.RoleOwner)
		jane.OpKey = statelog.NewOpID(monday, "")
		run := func(key string) artifactsdomain.Published {
			t.Helper()
			got, err := n.writer.Create(t.Context(), jane, artifactsdomain.CreateInput{
				Kind: artifacts.KindHTML, Title: "Once", Owner: "jane", OwnerKind: jane.Authority.Actor.Kind,
				First: page(entryOf(t, "index.html", "<p>once</p>", keyOf(key))), Asked: asked,
			})
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			return got
		}
		first, retry := run("the first run's key"), run("the retry's own key")
		if retry.Artifact != first.Artifact || !retry.Result.Collapsed {
			t.Errorf("the retry made %s (collapsed %t), want the first's %s", retry.Artifact,
				retry.Result.Collapsed, first.Artifact)
		}
		if u, _ := n.reader.Usage(t.Context()); u.Artifacts != 1 {
			t.Errorf("one request made %d artifacts", u.Artifacts)
		}
	})
	t.Run("an adoption", func(t *testing.T) {
		t.Parallel()
		n := newHarness(t)
		index := kitIndex(t, "Acme", "#111111")
		kit := n.createKit(person("jane", artifacts.RoleOwner), "Acme brand", index)
		maya := admin()
		maya.OpKey = statelog.NewOpID(monday, "")
		run := func(tag string) artifactsdomain.Written {
			t.Helper()
			in := adoption(t, kit, 1, index, tag)
			in.Asked = asked
			got, err := n.writer.AdoptBrand(t.Context(), maya, in)
			if err != nil {
				t.Fatalf("adopt: %v", err)
			}
			return got
		}
		first, retry := run("first"), run("retry")
		if retry.Result.OpID != first.Result.OpID || !retry.Result.Collapsed {
			t.Errorf("the retry was operation %s (collapsed %t), want the first's %s", retry.Result.OpID,
				retry.Result.Collapsed, first.Result.OpID)
		}
	})
}

// WHAT A PUBLISH LANDED IS FOUND BY ITS OPERATION: the id PublishOpID names a
// keyed publish by is the one the writer wrote it under, so Landed answers the
// version it made, and nothing for another request under the key; a version
// retention retired since is answered found, with its number and version id
// and an empty manifest.
//
// Mutation: derive Writer.Publish's operation other than through PublishOpID,
// or answer a retired version as not landed.
func TestALandedReadFindsWhatAPublishOperationMade(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	jane := person("jane", artifacts.RoleOwner)
	id := n.create(jane, "Lands once", upload(t, "index.html", "<p>1</p>")).Artifact
	keyed := jane
	keyed.OpKey = statelog.NewOpID(monday, "")
	in := page(upload(t, "index.html", "<p>2</p>"))
	in.Artifact, in.Base, in.Asked = id, 1, strings.Repeat("a", 64)
	published, err := n.writer.Publish(t.Context(), keyed, in)
	if err != nil || published.Number != 2 {
		t.Fatalf("the publish answered version %d, %v", published.Number, err)
	}
	opID, err := artifactsdomain.PublishOpID(keyed, artifactsdomain.PublishInput{Artifact: id, Asked: in.Asked})
	if err != nil || opID != published.Result.OpID {
		t.Fatalf("PublishOpID named %q, %v; the writer wrote under %q", opID, err, published.Result.OpID)
	}
	landed := func(op string) artifactsdomain.Landed {
		t.Helper()
		got, err := n.reader.Landed(t.Context(), id, op, statelog.Freshness{Level: statelog.ReadSession})
		if err != nil {
			t.Fatalf("Landed: %v", err)
		}
		return got
	}
	if got := landed(opID); !got.Found || got.Version.Number != 2 || got.Version.VersionID != published.VersionID ||
		len(got.Version.Manifest.Files) != 1 || got.Position != published.Result.Position {
		t.Fatalf("the publish's operation answered %+v, want version 2 whole at %s", got, published.Result.Position)
	}
	other, err := artifactsdomain.PublishOpID(keyed, artifactsdomain.PublishInput{Artifact: id,
		Asked: strings.Repeat("b", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if got := landed(other); got.Found {
		t.Fatalf("another request under the key, never sent, answered %+v as landed", got)
	}
	for number := 3; number <= artifacts.VersionsKeptUnlabelled+2; number++ {
		next := page(upload(t, "index.html", fmt.Sprintf("<p>%d</p>", number)))
		next.Artifact, next.Base = id, number-1
		if _, err := n.writer.Publish(t.Context(), jane, next); err != nil {
			t.Fatalf("publish %d: %v", number, err)
		}
	}
	if slices.Contains(n.versionNumbers(id), 2) {
		t.Fatal("premise: version 2 was not retired")
	}
	if got := landed(opID); !got.Found || got.Version.Number != 2 || got.Version.VersionID != published.VersionID ||
		len(got.Version.Manifest.Files) != 0 || got.Version.Artifact != id {
		t.Errorf("the retired version's operation answered %+v, want version 2's number and id, no files", got)
	}
}
