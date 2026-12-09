package artifactupload

import (
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactupload/edits"
	"github.com/crewlet/crewlet/internal/iam"
)

// THE ASKED ENCODING IS FIXED: every node of a build derives one keyed
// publish's operation from it, so a digest that moved between two builds of
// one rolling upgrade would make a retry another operation. The digest of one
// request is pinned, computed independently of this package from the encoding
// asked's doc defines.
//
// Mutation: write a form's fields in another order, drop the domain or a NUL,
// or write an inline file's bytes in place of their digest.
func TestTheAskedEncodingIsFixed(t *testing.T) {
	t.Parallel()
	id, err := artifacts.ParseID("0190d1a2-0000-7000-8000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	got, err := askedOfPublish(PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch, Label: "release",
		Files: []FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}})
	if err != nil {
		t.Fatal(err)
	}
	const want = "55e8b2c472e25efb7662da44a7947b5c05cab3e84ab18e6e0746dec095932df3"
	if got != want {
		t.Errorf("the publish's asked digest is %s, want %s", got, want)
	}
}

// EVERY FIELD OF A REQUEST IS IN ITS ASKED FORM: a field a request gains and
// its form does not makes two requests differing in it one operation, the
// second answered with the first's version and nothing of it written.
//
// Mutation: drop a field from askedCreateForm, askedPublishForm or
// askedFileForm.
func TestEveryFieldOfARequestIsInWhatItAsked(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ request, form any }{
		{CreateRequest{}, askedCreateForm{}},
		{PublishRequest{}, askedPublishForm{}},
		{FileSpec{}, askedFileForm{}},
	} {
		have := map[string]bool{}
		form := reflect.TypeOf(c.form)
		for i := range form.NumField() {
			have[form.Field(i).Name] = true
		}
		request := reflect.TypeOf(c.request)
		for i := range request.NumField() {
			if name := request.Field(i).Name; !have[name] {
				t.Errorf("%s.%s is not in %s", request.Name(), name, form.Name())
			}
		}
	}
}

// ONE REQUEST IS ONE DIGEST AND ANY CHANGE TO IT ANOTHER: every field a caller
// sets moves the digest, an empty inline file and empty capabilities are not
// their absence, and who granted a share and when, which the domain stamps,
// move nothing.
//
// Mutation: write an inline file's absence as its empty digest, drop a field
// from what askedOfPublish copies into its form, or write a share's grant into
// its form.
func TestOneRequestIsOneDigestAndAnyChangeAnother(t *testing.T) {
	t.Parallel()
	id := artifacts.IDFor("asked")
	publish := func(change func(*PublishRequest)) string {
		t.Helper()
		req := PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
			Files: []FileSpec{{Path: "a.txt", Upload: true}}}
		change(&req)
		got, err := askedOfPublish(req)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := publish(func(*PublishRequest) {})
	if again := publish(func(*PublishRequest) {}); again != base {
		t.Fatalf("one publish asked %s and then %s", base, again)
	}
	for name, change := range map[string]func(*PublishRequest){
		"artifact":       func(r *PublishRequest) { r.Artifact = artifacts.IDFor("other") },
		"base":           func(r *PublishRequest) { r.Base = 2 },
		"force":          func(r *PublishRequest) { r.Force = true },
		"restore from":   func(r *PublishRequest) { r.RestoreFrom = 1 },
		"upload":         func(r *PublishRequest) { r.Upload = "u" },
		"mode":           func(r *PublishRequest) { r.Mode = manifest.ModeWhole },
		"edits":          func(r *PublishRequest) { r.Edits = []edits.Edit{{Path: "a.txt", Old: "a", New: "b"}} },
		"entry":          func(r *PublishRequest) { r.Entry = "a.txt" },
		"label":          func(r *PublishRequest) { r.Label = "l" },
		"contract":       func(r *PublishRequest) { r.Contract = "c" },
		"capabilities":   func(r *PublishRequest) { r.Capabilities = []artifacts.Capability{"x"} },
		"no capability":  func(r *PublishRequest) { r.Capabilities = []artifacts.Capability{} },
		"a file's path":  func(r *PublishRequest) { r.Files[0].Path = "b.txt" },
		"an empty file":  func(r *PublishRequest) { r.Files[0] = FileSpec{Path: "a.txt", Inline: []byte{}} },
		"a carried file": func(r *PublishRequest) { r.Files[0] = FileSpec{Path: "a.txt", Carry: "h"} },
		"a kept file":    func(r *PublishRequest) { r.Files[0] = FileSpec{Path: "a.txt", From: 1} },
		"a removed file": func(r *PublishRequest) { r.Files[0] = FileSpec{Path: "a.txt", Remove: true} },
		"a brand file":   func(r *PublishRequest) { r.Files[0] = FileSpec{Path: "a.txt", Brand: "logo"} },
		"no file":        func(r *PublishRequest) { r.Files = nil },
	} {
		if publish(change) == base {
			t.Errorf("a publish changed in its %s asked what it did before", name)
		}
	}
	if publish(func(r *PublishRequest) { r.Files[0] = FileSpec{Path: "a.txt"} }) ==
		publish(func(r *PublishRequest) { r.Files[0] = FileSpec{Path: "a.txt", Inline: []byte{}} }) {
		t.Error("an empty inline file asked what a file of no source did")
	}
	create := func(at time.Time) string {
		t.Helper()
		got, err := askedOfCreate(CreateRequest{Kind: artifacts.KindHTML, Title: "t", Owner: "ada",
			OwnerKind: iam.ActorHuman, Shares: []artifacts.Share{{
				Audience: artifacts.Audience{Kind: artifacts.AudienceSeat, ID: "bob"}, Role: artifacts.RoleViewer,
				GrantedBy: iam.Actor{Name: "ada"}, GrantedAt: at}}})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if create(time.Unix(1, 0)) != create(time.Unix(2, 0)) {
		t.Error("a create's digest moved with a share's grant instant, which the domain stamps")
	}
}

// EVERY FIELD A CALLER SETS MOVES WHAT IT ASKED: a field the form declares but
// askedOfCreate or askedOfPublish never copies leaves two requests differing in
// it one operation. Each field is set alone, by reflection, so a field added
// to a request and its form but not to the copy is found too.
//
// Mutation: drop a field from what askedOfCreate or askedOfPublish copies
// into its form.
func TestEveryFieldACallerSetsMovesWhatItAsked(t *testing.T) {
	t.Parallel()
	check := func(request any, digest func(any) (string, error)) {
		t.Helper()
		typ := reflect.TypeOf(request)
		base, err := digest(reflect.New(typ).Elem().Interface())
		if err != nil {
			t.Fatal(err)
		}
		for i := range typ.NumField() {
			req := reflect.New(typ).Elem()
			req.Field(i).Set(nonZero(t, typ.Field(i).Type))
			got, err := digest(req.Interface())
			if err != nil {
				t.Fatal(err)
			}
			if got == base {
				t.Errorf("a %s set in only its %s asked what an empty one did", typ.Name(), typ.Field(i).Name)
			}
		}
	}
	check(CreateRequest{}, func(r any) (string, error) { return askedOfCreate(r.(CreateRequest)) })
	check(PublishRequest{}, func(r any) (string, error) { return askedOfPublish(r.(PublishRequest)) })
}

// nonZero is a value of t its zero value is not: one element for a slice, a
// pointer to a zero value, the first byte set for an array.
func nonZero(t *testing.T, typ reflect.Type) reflect.Value {
	t.Helper()
	v := reflect.New(typ).Elem()
	switch typ.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint8:
		v.SetUint(1)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(typ, 1, 1))
	case reflect.Pointer:
		v.Set(reflect.New(typ.Elem()))
	case reflect.Array:
		v.Index(0).Set(nonZero(t, typ.Elem()))
	default:
		t.Fatalf("no non-zero %s: give nonZero its kind", typ)
	}
	return v
}
