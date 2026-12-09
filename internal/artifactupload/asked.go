package artifactupload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/brandformat"
	"github.com/crewlet/crewlet/internal/artifacts/canvasformat"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifacts/slideformat"
	"github.com/crewlet/crewlet/internal/artifactupload/edits"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
)

// askedDomain separates the asked digest from every other digest of a request.
const askedDomain = "crewlet.artifactupload.asked.v1"

// The verbs an asked digest is taken under, one per request type.
const (
	askedCreate  = "create"
	askedPublish = "publish"
	askedAdopt   = "adopt_brand"
)

// asked is the digest of what a create, publish or brand adoption ASKED for,
// which the domain names a keyed write's operation by (CreateInput.Asked): the
// request only, never a key a run mints, a row it reads or the node's.
//
// THE ENCODING, which every node of a build agrees on byte for byte: SHA-256 in
// lowercase hex over askedDomain, the verb and encoding/json's encoding of the
// request's asked form, each followed by a NUL. A form writes every field, zero
// included, in declaration order; a slice in the order asked, nil apart from
// empty; an inline file as its bytes' SHA-256, null for none; a type the
// request carries whole (an edit, a deck plan, a layout) as its own JSON.
func asked(verb string, form any) (string, error) {
	said, err := json.Marshal(form)
	if err != nil {
		return "", fmt.Errorf("artifactupload: encode what a %s asked: %w", verb, err)
	}
	h := sha256.New()
	for _, part := range [][]byte{[]byte(askedDomain), []byte(verb), said} {
		_, _ = h.Write(part)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// askedFileForm is a [FileSpec] as asked.
type askedFileForm struct {
	Path   string           `json:"path"`
	Upload bool             `json:"upload"`
	Carry  objstore.Hash    `json:"carry"`
	From   int              `json:"from"`
	Remove bool             `json:"remove"`
	Inline *string          `json:"inline"`
	Brand  brandformat.Slot `json:"brand"`
}

func askedFiles(files []FileSpec) []askedFileForm {
	if files == nil {
		return nil
	}
	out := make([]askedFileForm, len(files))
	for i, f := range files {
		out[i] = askedFileForm{Path: f.Path, Upload: f.Upload, Carry: f.Carry, From: f.From,
			Remove: f.Remove, Brand: f.Brand}
		if f.Inline != nil {
			sum := sha256.Sum256(f.Inline)
			digest := hex.EncodeToString(sum[:])
			out[i].Inline = &digest
		}
	}
	return out
}

// askedShareForm is a share as asked: its audience and role. Who granted it
// and when are the domain's to stamp.
type askedShareForm struct {
	Audience artifacts.Audience `json:"audience"`
	Role     artifacts.Role     `json:"role"`
}

// askedPublishForm is a [PublishRequest] as asked.
type askedPublishForm struct {
	Artifact     artifacts.ID           `json:"artifact"`
	Base         int                    `json:"base"`
	Force        bool                   `json:"force"`
	RestoreFrom  int                    `json:"restore_from"`
	Upload       string                 `json:"upload"`
	Mode         manifest.Mode          `json:"mode"`
	Files        []askedFileForm        `json:"files"`
	Edits        []edits.Edit           `json:"edits"`
	Entry        string                 `json:"entry"`
	Label        string                 `json:"label"`
	Contract     string                 `json:"contract"`
	Capabilities []artifacts.Capability `json:"capabilities"`
}

// askedOfPublish is the asked digest of a publish.
func askedOfPublish(req PublishRequest) (string, error) {
	return asked(askedPublish, askedPublishForm{
		Artifact: req.Artifact, Base: req.Base, Force: req.Force, RestoreFrom: req.RestoreFrom,
		Upload: req.Upload, Mode: req.Mode, Files: askedFiles(req.Files), Edits: req.Edits,
		Entry: req.Entry, Label: req.Label, Contract: req.Contract, Capabilities: req.Capabilities,
	})
}

// askedCreateForm is a [CreateRequest] as asked.
type askedCreateForm struct {
	Kind         artifacts.Kind         `json:"kind"`
	Title        string                 `json:"title"`
	Description  string                 `json:"description"`
	Icon         string                 `json:"icon"`
	Owner        string                 `json:"owner"`
	OwnerKind    iam.ActorKind          `json:"owner_kind"`
	SourceKey    string                 `json:"source_key"`
	Shares       []askedShareForm       `json:"shares"`
	Folder       string                 `json:"folder"`
	Upload       string                 `json:"upload"`
	Files        []askedFileForm        `json:"files"`
	Entry        string                 `json:"entry"`
	Label        string                 `json:"label"`
	Contract     string                 `json:"contract"`
	Capabilities []artifacts.Capability `json:"capabilities"`
	Starter      bool                   `json:"starter"`
	Doc          *DocStarter            `json:"doc"`
	Deck         *slideformat.Plan      `json:"deck"`
	Layout       *canvasformat.Layout   `json:"layout"`
}

// askedOfCreate is the asked digest of a create.
func askedOfCreate(req CreateRequest) (string, error) {
	var shares []askedShareForm
	if req.Shares != nil {
		shares = make([]askedShareForm, len(req.Shares))
		for i, s := range req.Shares {
			shares[i] = askedShareForm{Audience: s.Audience, Role: s.Role}
		}
	}
	return asked(askedCreate, askedCreateForm{
		Kind: req.Kind, Title: req.Title, Description: req.Description, Icon: req.Icon,
		Owner: req.Owner, OwnerKind: req.OwnerKind, SourceKey: req.SourceKey, Shares: shares,
		Folder: req.Folder, Upload: req.Upload, Files: askedFiles(req.Files), Entry: req.Entry,
		Label: req.Label, Contract: req.Contract, Capabilities: req.Capabilities,
		Starter: req.Starter, Doc: req.Doc, Deck: req.Deck, Layout: req.Layout,
	})
}

// askedAdoptForm is a brand adoption as asked: the kit and its version.
type askedAdoptForm struct {
	Kit     artifacts.ID `json:"kit"`
	Version int          `json:"version"`
}

// askedOfAdoption is the asked digest of a brand adoption.
func askedOfAdoption(kit artifacts.ID, version int) (string, error) {
	return asked(askedAdopt, askedAdoptForm{Kit: kit, Version: version})
}
