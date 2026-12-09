package artifactupload

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifacts/slideformat"
	"github.com/crewlet/crewlet/internal/artifactupload/edits"
	"github.com/crewlet/crewlet/internal/iam"
)

// THE ASKED ENCODING IS FIXED: every node of a build derives one keyed write's
// operation from it, so a digest that moved between two builds of one rolling
// upgrade would make a retry another operation. One request of each kind is
// pinned to its encoding, written out, and its digest computed apart from
// this package: python3 -c 'import hashlib,sys;print(hashlib.sha256(b"\0".join(
// [b"crewlet.artifactupload.asked.v1",*(a.encode() for a in sys.argv[1:]),b""])).hexdigest())'
// <verb> '<encoded>'
//
// Mutation: write a form's fields in another order, drop the domain or a NUL,
// or write an inline file's bytes in place of their digest.
func TestTheAskedEncodingIsFixed(t *testing.T) {
	t.Parallel()
	parse := func(s string) artifacts.ID {
		t.Helper()
		id, err := artifacts.ParseID(s)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, c := range []struct {
		verb, encoded, want string
		digest              func() (string, error)
	}{
		{askedPublish, `{"artifact":"0190d1a2-0000-7000-8000-000000000001","base":1,"force":false,` +
			`"restore_from":0,"upload":"","mode":"patch","files":[{"path":"notes.txt","upload":false,` +
			`"carry":"","from":0,"remove":false,` +
			`"inline":"ab5aa97074c454a0632057e704220d9a6678fbf773a0a5806fc09b8173b07309",` +
			`"brand":""}],"edits":null,"entry":"","label":"release","contract":"","capabilities":null}`,
			"55e8b2c472e25efb7662da44a7947b5c05cab3e84ab18e6e0746dec095932df3",
			func() (string, error) {
				return askedOfPublish(PublishRequest{Artifact: parse("0190d1a2-0000-7000-8000-000000000001"),
					Base: 1, Mode: manifest.ModePatch, Label: "release",
					Files: []FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}})
			}},
		{askedCreate, `{"kind":"slides","title":"Board review","description":"","icon":"","owner":"ada",` +
			`"owner_kind":"human","source_key":"","shares":[{"audience":{"kind":"seat","id":"bob"},` +
			`"role":"viewer"}],"folder":"","upload":"","files":null,"entry":"","label":"","contract":"",` +
			`"capabilities":null,"starter":true,"doc":null,"deck":{"theme":"brand","slides":[` +
			`{"layout":"cover","title":"Q3"}]},"layout":null}`,
			"972ff092fd193c2a52cd2d50584de8f15978f9b9bd16aebc4fc7bd17e7bb181b",
			func() (string, error) {
				return askedOfCreate(CreateRequest{Kind: artifacts.KindSlides, Title: "Board review",
					Owner: "ada", OwnerKind: iam.ActorHuman, Starter: true,
					Shares: []artifacts.Share{{Audience: artifacts.Audience{Kind: artifacts.AudienceSeat, ID: "bob"},
						Role: artifacts.RoleViewer, GrantedBy: iam.Actor{Name: "ada"}, GrantedAt: time.Unix(1, 0)}},
					Deck: &slideformat.Plan{Theme: slideformat.BrandTheme,
						Slides: []slideformat.PlanSlide{{Layout: "cover", Title: "Q3"}}}})
			}},
		{askedAdopt, `{"kit":"0190d1a2-0000-7000-8000-000000000002","version":3}`,
			"c84ddeb69eba9ca919c04acc889f130e62999e894d22e88f32f4c68fcc9c005e",
			func() (string, error) {
				return askedOfAdoption(parse("0190d1a2-0000-7000-8000-000000000002"), 3)
			}},
	} {
		h := sha256.Sum256([]byte(askedDomain + "\x00" + c.verb + "\x00" + c.encoded + "\x00"))
		if written := hex.EncodeToString(h[:]); written != c.want {
			t.Errorf("%s: the encoding written out digests to %s, not the pinned %s", c.verb, written, c.want)
		}
		got, err := c.digest()
		if err != nil || got != c.want {
			t.Errorf("%s: the asked digest is %s, %v; want %s", c.verb, got, err, c.want)
		}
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

// EVERY FIELD A CALLER SETS MOVES WHAT IT ASKED, at every depth: a field the
// form declares but askedOfCreate or askedOfPublish never copies, or one a
// nested type drops from its encoding, leaves two requests differing in it one
// operation. Each field is set alone, by reflection, into a deck's slides, a
// share's audience and every other type a request carries, so a field added
// anywhere is found too. Who granted a share and when are the domain's.
//
// Mutation: drop a field from what askedOfCreate or askedOfPublish copies, or
// a share's role or audience from askedShareForm.
func TestEveryFieldACallerSetsMovesWhatItAsked(t *testing.T) {
	t.Parallel()
	stamped := []string{"Shares[].GrantedBy", "Shares[].GrantedAt"}
	check := func(request any, digest func(any) (string, error)) {
		t.Helper()
		typ := reflect.TypeOf(request)
		for _, l := range leavesOf(typ, nil, "") {
			if slices.ContainsFunc(stamped, func(p string) bool { return strings.HasPrefix(l.name, p) }) {
				continue
			}
			base, set := reflect.New(typ).Elem(), reflect.New(typ).Elem()
			reach(base, l.path)
			at := reach(set, l.path)
			at.Set(nonZero(t, at.Type()))
			was, err := digest(base.Interface())
			if err != nil {
				t.Fatal(err)
			}
			got, err := digest(set.Interface())
			if err != nil {
				t.Fatal(err)
			}
			if got == was {
				t.Errorf("a %s set in only its %s asked what one without it did", typ.Name(), l.name)
			}
		}
	}
	check(CreateRequest{}, func(r any) (string, error) { return askedOfCreate(r.(CreateRequest)) })
	check(PublishRequest{}, func(r any) (string, error) { return askedOfPublish(r.(PublishRequest)) })
}

// leaf is a field a caller sets: its path from the request (a field's index,
// or -1 for a pointer's, slice's or array's element) and its name.
type leaf struct {
	path []int
	name string
}

// leavesOf is every leaf under typ: a string, a bool, a number or bytes.
func leavesOf(typ reflect.Type, at []int, name string) []leaf {
	here := func() []leaf { return []leaf{{path: slices.Clone(at), name: name}} }
	switch typ.Kind() {
	case reflect.Struct:
		var out []leaf
		for i := range typ.NumField() {
			if f := typ.Field(i); f.IsExported() {
				out = append(out, leavesOf(f.Type, append(slices.Clone(at), i),
					strings.TrimPrefix(name+"."+f.Name, "."))...)
			}
		}
		return out
	case reflect.Slice, reflect.Array:
		if typ.Elem().Kind() == reflect.Uint8 {
			return here()
		}
		return leavesOf(typ.Elem(), append(slices.Clone(at), -1), name+"[]")
	case reflect.Pointer:
		return leavesOf(typ.Elem(), append(slices.Clone(at), -1), name)
	}
	return here()
}

// reach is the value at path under v, making each pointer and slice on the
// way hold one element.
func reach(v reflect.Value, path []int) reflect.Value {
	for _, step := range path {
		switch {
		case step >= 0:
			v = v.Field(step)
		case v.Kind() == reflect.Pointer:
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		case v.Kind() == reflect.Slice:
			if v.Len() == 0 {
				v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			}
			v = v.Index(0)
		default:
			v = v.Index(0)
		}
	}
	return v
}

// EVERY STRING AN ASKED FORM HOLDS IS HELD TO UTF-8: each form's leaves are
// walked, a string leaf holding a stray byte is refused by checkText naming
// its path, and every other leaf is a kind with no text in it (a bool, a
// number, bytes). A form gaining a map or an interface fails here until
// checkText reads it.
//
// Mutation: drop checkText's pointer, slice or struct case.
func TestCheckTextReadsEveryStringAFormHolds(t *testing.T) {
	t.Parallel()
	for _, form := range []any{askedCreateForm{}, askedPublishForm{}, askedAdoptForm{}} {
		typ := reflect.TypeOf(form)
		for _, l := range leavesOf(typ, nil, "") {
			v := reflect.New(typ).Elem()
			at := reach(v, l.path)
			switch k := at.Kind(); {
			case k == reflect.String:
				at.SetString("\xff")
				err := checkText(v, "")
				if err == nil || strings.ReplaceAll(err.Error(), "[0]", "[]") != l.name {
					t.Errorf("%s with a stray byte in only its %s: checkText answered %v", typ.Name(), l.name, err)
				}
			case k == reflect.Bool, k >= reflect.Int && k <= reflect.Float64,
				(k == reflect.Slice || k == reflect.Array) && at.Type().Elem().Kind() == reflect.Uint8:
			default:
				t.Errorf("%s's %s is a %s, which checkText reads no text in", typ.Name(), l.name, k)
			}
		}
	}
}

// A TEXT THAT IS NOT UTF-8 IS REFUSED, at any depth: the encoding asked
// writes each stray byte as U+FFFD, so two requests differing only there
// would be one operation, the second answered with what the first landed.
//
// Mutation: drop asked's checkText.
func TestATextThatIsNotUTF8IsRefused(t *testing.T) {
	t.Parallel()
	for name, digest := range map[string]func() (string, error){
		"a title": func() (string, error) { return askedOfCreate(CreateRequest{Title: "\xff"}) },
		"a slide's title": func() (string, error) {
			return askedOfCreate(CreateRequest{Deck: &slideformat.Plan{Slides: []slideformat.PlanSlide{{Title: "a\xfe"}}}})
		},
		"an edit": func() (string, error) {
			return askedOfPublish(PublishRequest{Edits: []edits.Edit{{Path: "a.txt", Old: "a", New: "\xc3"}}})
		},
	} {
		if _, err := digest(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s that is not UTF-8 answered %v, want it invalid", name, err)
		}
	}
	if _, err := askedOfCreate(CreateRequest{Title: "Grüße", Files: []FileSpec{{Path: "a.bin",
		Inline: []byte{0xff, 0xfe}}}}); err != nil {
		t.Errorf("UTF-8 text beside a file of any bytes answered %v", err)
	}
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
