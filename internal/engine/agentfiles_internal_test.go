package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// artifactWorld is one artifact owned by the seat `designer`, holding a version
// file and an asset, and whatever shares a case gives it.
type artifactWorld struct {
	estate.ArtifactsReader // every other read, which nothing here makes

	head    artifactsdomain.Head
	version artifactsdomain.Version
	assets  []artifactsdomain.Asset
	bytes   map[objstore.Hash][]byte
	opened  int
}

func (w *artifactWorld) Artifact(_ context.Context, id artifacts.ID, _ statelog.Freshness) (artifactsdomain.Head,
	statelog.Position, error) {
	if id != w.head.ID {
		return artifactsdomain.Head{}, statelog.Position{}, artifactsdomain.ErrNotFound
	}
	return w.head, statelog.Position{}, nil
}

func (w *artifactWorld) Version(_ context.Context, _ artifacts.ID, number int) (artifactsdomain.Version, error) {
	if number != w.head.HeadNumber {
		return artifactsdomain.Version{}, artifactsdomain.ErrNotFound
	}
	return w.version, nil
}

func (w *artifactWorld) Assets(context.Context, artifacts.ID) ([]artifactsdomain.Asset, error) {
	return w.assets, nil
}

func (w *artifactWorld) Open(_ context.Context, o objstore.Object) (io.ReadCloser, error) {
	w.opened++
	b, ok := w.bytes[o.Hash]
	if !ok {
		return nil, errors.New("no such object")
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// object stores b and answers its row.
func (w *artifactWorld) object(b []byte) objstore.Object {
	h := objstore.HashOf(b)
	w.bytes[h] = b
	return objstore.Object{Hash: h, Size: int64(len(b))}
}

// noLeads is a chart where nobody leads anybody: an artifact is read by its
// owner and its shares alone.
type noLeads struct{}

func (noLeads) Leads(context.Context, string, string) (bool, error)          { return false, nil }
func (noLeads) LeadsProject(context.Context, string, string) (bool, error)   { return false, nil }
func (noLeads) LeadsUnit(context.Context, string, string) (bool, error)      { return false, nil }
func (noLeads) LeadsContainer(context.Context, string, string) (bool, error) { return false, nil }
func (noLeads) LeadsAnyone(context.Context, string) (bool, error)            { return false, nil }
func (noLeads) MemberOf(context.Context, string, string) (bool, error)       { return false, nil }
func (noLeads) SeatGranted(context.Context, string, authz.SeatGrant) (bool, error) {
	return false, nil
}

func newAgentFiles(t *testing.T) (agentFiles, *artifactWorld) {
	t.Helper()
	company, err := config.ParseCompanyDocument([]byte(`
name: Acme
roles:
  - name: Designer
    handle: designer
  - name: Mobile lead
    handle: mobile-lead
`))
	if err != nil {
		t.Fatal(err)
	}
	o, err := company.Organization()
	if err != nil {
		t.Fatal(err)
	}
	w := &artifactWorld{bytes: map[objstore.Hash][]byte{}}
	w.head = artifactsdomain.Head{ID: artifacts.ID(uuid.New()), Owner: "designer", OwnerKind: iam.ActorAgent,
		HeadNumber: 1, Status: artifactsdomain.StatusLive}
	w.version = artifactsdomain.Version{Manifest: artifacts.Manifest{Files: []artifacts.Entry{
		{Path: "shots/phone-1.png", ContentType: "image/png", Object: w.object([]byte("\x89PNG phone one"))},
	}}}
	w.assets = []artifactsdomain.Asset{{Name: "icon.png", ContentType: "image/png",
		Object: w.object([]byte("\x89PNG icon"))}}
	return agentFiles{artifacts: w, objects: w, chart: noLeads{}, org: o, clock: fleettime.New(nil, nil)}, w
}

// shareWith shares the artifact with seat at viewer.
func (w *artifactWorld) shareWith(seat string) {
	w.head.Shares = []artifacts.Share{{Audience: artifacts.Audience{Kind: artifacts.AudienceSeat, ID: seat},
		Role: artifacts.RoleViewer}}
}

// phoneShot names the version's file.
func (w *artifactWorld) phoneShot() string {
	return "artifact:" + w.head.ID.String() + "/shots/phone-1.png"
}

func refusedAs(err error, kind growth.RefusalKind) bool {
	var r *growth.Refusal
	return errors.As(err, &r) && r.Kind == kind
}

// A FILE IS FOUND WHERE ITS ARTIFACT HAS IT, by its name there, and none of its bytes is
// read: what a call is allowed for is its digest, which its row has.
//
// Mutation: say an asset is the live version's, and the card opens a version without it.
func TestAnAgentsFileIsFoundByItsRow(t *testing.T) {
	t.Parallel()
	r, w := newAgentFiles(t)
	w.shareWith("mobile-lead")
	w.head.HeadNumber = 7
	w.assets = append(w.assets, artifactsdomain.Asset{Name: "blob", Object: w.object([]byte("?"))},
		artifactsdomain.Asset{Name: "shots/phone-1.png", Object: w.object([]byte("another"))})
	for file, want := range map[string]struct {
		kind, bytes string
		version     int
	}{
		"shots/phone-1.png": {"image/png", "\x89PNG phone one", 7}, // The version's own, and not the asset called so.
		"icon.png":          {"image/png", "\x89PNG icon", 0},
		"blob":              {"application/octet-stream", "?", 0},
	} {
		f, err := r.find(t.Context(), "mobile-lead", "artifact:"+w.head.ID.String()+"/"+file, 1<<20)
		if err != nil || f.Path != file || f.ContentType != want.kind || f.version != want.version || f.artifact != w.head.ID ||
			f.Object.Hash != objstore.HashOf([]byte(want.bytes)) {
			t.Errorf("%s is found as %+v, %v", file, f, err)
		}
	}
	if w.opened != 0 {
		t.Errorf("%d files were read to find them", w.opened)
	}
}

// AN AGENT SENDS ONLY WHAT IT MAY READ: an artifact not shared with the seat is refused in
// the words of one nothing holds.
//
// Mutation: skip mayRead, and the seat sends another agent's artifact.
func TestAnAgentsFileIsNoneItMayNotRead(t *testing.T) {
	t.Parallel()
	r, w := newAgentFiles(t)
	ref := w.phoneShot()
	_, err := r.find(t.Context(), "mobile-lead", ref, 1<<20)
	if !refusedAs(err, growth.RefusedNotFound) {
		t.Fatalf("an artifact not shared with the seat answered %v", err)
	}
	other := "artifact:" + artifacts.ID(uuid.New()).String() + "/shots/phone-1.png"
	_, unknown := r.find(t.Context(), "mobile-lead", other, 1<<20)
	if err.Error() != noArtifact(ref).Error() || unknown.Error() != noArtifact(other).Error() {
		t.Errorf("a hidden artifact (%v) is told apart from a missing one (%v)", err, unknown)
	}
	if _, err := r.find(t.Context(), "nobody", ref, 1<<20); !refusedAs(err, growth.RefusedNotFound) {
		t.Errorf("a handle that is no agent seat answered %v", err)
	}
}

// A FILE THE ARTIFACT DOES NOT HOLD, A MALFORMED REFERENCE, A FILE OVER THE LIMIT AND ONE OF
// A TRASHED ARTIFACT ARE REFUSED, each saying what to do.
//
// Mutation: drop the size check, and a file over the limit is sent.
func TestAnAgentsFileIsRefusedForWhatItIs(t *testing.T) {
	t.Parallel()
	r, w := newAgentFiles(t)
	w.shareWith("mobile-lead")
	id := w.head.ID.String()
	for _, tc := range []struct {
		ref   string
		limit int64
		kind  growth.RefusalKind
		says  string
	}{
		{"artifact:" + id + "/shots/missing.png", 1 << 20, growth.RefusedNotFound, "holds no file \"shots/missing.png\""},
		{"artifact:" + id, 1 << 20, growth.RefusedInvalid, "write artifact:<artifact id>/<path in it>"},
		{"shots/phone-1.png", 1 << 20, growth.RefusedInvalid, "write artifact:<artifact id>/<path in it>"},
		{"artifact:" + id + "/../secret", 1 << 20, growth.RefusedInvalid, "write artifact:<artifact id>/<path in it>"},
		{w.phoneShot(), 4, growth.RefusedInvalid, "is 14 bytes, more than the 4 that are sent"},
	} {
		if _, err := r.find(t.Context(), "mobile-lead", tc.ref, tc.limit); !refusedAs(err, tc.kind) || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s (limit %d) answered %v, want a %s refusal that says %s", tc.ref, tc.limit, err, tc.kind, tc.says)
		}
	}
	w.head.Status = artifactsdomain.StatusTrashed
	if _, err := r.find(t.Context(), "mobile-lead", w.phoneShot(), 1<<20); !refusedAs(err, growth.RefusedConflict) {
		t.Errorf("a trashed artifact answered %v", err)
	}
}

// WHAT IS SENT IS HELD TO WHOEVER THE TURN WORKS FOR: a ceiling bound to the
// call that may not open the artifact refuses it, though the seat may; one
// that may passes; a ceiling that cannot be read refuses; and the gate's
// "outside any turn" is the seat alone.
//
// Mutation: decide with CeilingNone whatever is bound, and the stranger's
// turn sends the artifact.
func TestAnAgentsFileIsHeldToWhoeverTheTurnWorksFor(t *testing.T) {
	t.Parallel()
	r, w := newAgentFiles(t)
	w.shareWith("mobile-lead")
	bind := func(c authz.Ceiling, err error) agentFiles {
		out := r
		out.ceiling = func(context.Context) (authz.Ceiling, bool, error) { return c, true, err }
		return out
	}
	stranger := bind(authz.Ceiling{Kind: authz.CeilingStranger}, nil)
	if _, err := stranger.find(t.Context(), "mobile-lead", w.phoneShot(), 1<<20); !refusedAs(err, growth.RefusedNotFound) {
		t.Fatalf("a stranger's turn answered %v", err)
	}
	colleague := bind(authz.Ceiling{Kind: authz.CeilingRequester, Principal: iam.Principal{Kind: iam.KindSeat,
		Seat: "mobile-lead", Stage: iam.StageActive, Grants: iam.Apps}}, nil)
	if _, err := colleague.find(t.Context(), "mobile-lead", w.phoneShot(), 1<<20); err != nil {
		t.Fatalf("a requester who may open the artifact answered %v", err)
	}
	unreadable := bind(authz.Ceiling{}, errors.New("directory down"))
	if _, err := unreadable.find(t.Context(), "mobile-lead", w.phoneShot(), 1<<20); !refusedAs(err, growth.RefusedUnavailable) {
		t.Fatalf("an unreadable ceiling answered %v", err)
	}
	gated := r
	gated.ceiling = builtin.CallCeiling
	if _, err := gated.find(builtin.OutsideAnyTurn(t.Context()), "mobile-lead", w.phoneShot(), 1<<20); err != nil {
		t.Fatalf("a call outside any turn answered %v", err)
	}
}
