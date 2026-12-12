package artifactupload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifacts/mediatype"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload/lint"
	"github.com/crewlet/crewlet/internal/artifactupload/vendor"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/words"
)

// stageProduced stores every file the run produced (an edit's result, a linted
// page, a copy of a CDN file, inline content) under its reservation.
//
// THE SAME RULE AS AN UPLOAD'S: the bytes are reserved before they move. A
// file whose bytes the artifact already holds is carried instead (a page linted
// to what its last version held, a CDN file it copied before); one a retry of
// this very operation stored already is named again; the rest are minted a
// key, held in the ledger and recorded, and only then put.
func (r *run) stageProduced(ctx context.Context) error {
	var produced []*pending
	for _, p := range r.sortedPaths() {
		if f := r.files[p]; f.produced && !f.hasObj {
			produced = append(produced, f)
		}
	}
	if len(produced) == 0 {
		return nil
	}
	// THE VERSION'S COUNT before a byte moves, as the manifest will hold it:
	// what bounds the generated files one attempt records.
	if len(r.files) > artifacts.MaxFilesPerVersion {
		return fmt.Errorf("%w: the version names %d files and the maximum is %d", ErrInvalid,
			len(r.files), artifacts.MaxFilesPerVersion)
	}
	now := r.s.now()
	hashes := make([]objstore.Hash, len(produced))
	for i, f := range produced {
		hashes[i] = objstore.HashOf(f.text)
		// THE FILE'S BOUNDS before a byte moves, through the one entry
		// constructor the version is validated by.
		probe := objstore.Object{Key: objstore.KeyAt(now), Hash: hashes[i], Size: int64(len(f.text))}
		if _, err := manifest.NewEntry(f.path, f.typ.Served, probe, false); err != nil {
			return classify(err)
		}
	}
	held := map[objstore.Hash]objstore.Object{}
	if !r.id.IsZero() {
		found, err := r.s.reads.HeldObjects(ctx, r.id, hashes)
		if err != nil {
			return fmt.Errorf("artifactupload: read what artifact %s holds: %w", r.id, err)
		}
		held = found
	}
	var fresh []file
	var total, largest int64
	for i, f := range produced {
		size := int64(len(f.text))
		if obj, ok := held[hashes[i]]; ok && obj.Size == size {
			if err := f.name(obj, true); err != nil {
				return err
			}
			continue
		}
		if r.stage != nil && !r.stageNew {
			if j := slices.IndexFunc(r.stage.Files, func(g file) bool {
				return g.Transport == transportGenerated && g.Path == f.path &&
					g.SHA256 == hashes[i] && g.State == fileStored
			}); j >= 0 {
				if err := f.name(r.stage.Files[j].object(), false); err != nil {
					return err
				}
				continue
			}
		}
		fresh = append(fresh, file{Path: f.path, ContentType: f.typ.Served, SHA256: hashes[i],
			Size: size, Key: r.s.objects.Mint(), Transport: transportGenerated, State: filePending})
		total += size
		largest = max(largest, size)
	}
	if len(fresh) == 0 {
		return nil
	}
	if r.stage == nil {
		// A PUBLISH WITH NO OPERATION KEY AND NO UPLOAD is never retried as
		// itself, so its reservation is its own, minted fresh.
		r.stage = &record{ID: uuid.NewString(), Principal: r.principal, Purpose: purposeStage,
			Artifact: artifactString(r.id), TurnID: r.c.TurnID, Created: now,
			State: stateFinalizing, FinalizeKey: r.op, Claim: r.claim}
		r.stageNew, r.first = true, true
	}
	giveBack, err := r.s.turns.spend(r.c.TurnID, total)
	if err != nil {
		return err
	}
	usage, err := r.s.reads.Usage(ctx)
	if err != nil {
		giveBack()
		return fmt.Errorf("artifactupload: read the company's usage: %w", err)
	}
	// THE HOLD LAPSES ON THE FLEET'S TIME; the record's next ask, at the same
	// end on this node's clock, only times the ledger's early release.
	last := objstore.PaceFor(largest)
	until := now.Add(last + holdTail)
	if err := r.s.grow(ctx, r.stage.ID, r.principal, total, r.s.holdIn(last), until, usage.Bytes); err != nil { //nolint:govet // shadow: scoped to this block; see .golangci.yml
		giveBack()
		return err
	}
	if err := r.recordFresh(ctx, fresh, until); err != nil { //nolint:govet // shadow: scoped to this block; see .golangci.yml
		giveBack()
		r.s.shrink(ctx, r.stage.ID, total)
		return err
	}
	for _, g := range fresh {
		r.staged = append(r.staged, g.Key)
	}
	for _, g := range fresh {
		f := r.files[g.Path]
		stored, err := r.s.held.PutMinted(ctx, g.Key, bytes.NewReader(f.text), g.Size, //nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
			objstore.PutMeta{ContentType: g.ContentType})
		if err != nil {
			if full, ok := errors.AsType[*objstore.Full](err); ok {
				// A REFUSAL ([StoreFull]): the publish gives back what it
				// staged and its reservation ([run.fail]).
				return &StoreFull{Path: g.Path, Remedy: full.Remedy, Err: err}
			}
			return fmt.Errorf("artifactupload: store %q: %w", g.Path, err)
		}
		if stored != g.object() {
			return fmt.Errorf("artifactupload: the store answered %+v for %q and the pipeline wrote %+v",
				stored, g.Path, g.object())
		}
		r.s.countBytes(g.Size, "engine")
		if err := f.name(stored, false); err != nil {
			return err
		}
	}
	return r.markStored(ctx, fresh)
}

// markStored records the fresh files' bytes as stored on the stage.
func (r *run) markStored(ctx context.Context, fresh []file) error {
	updated, err := r.s.updateRecord(ctx, r.stage.ID, func(rec *record) error {
		if !r.holds(rec) {
			return claimTaken(rec.ID)
		}
		for i := range rec.Files {
			if slices.ContainsFunc(fresh, func(g file) bool { return g.Key == rec.Files[i].Key }) {
				rec.Files[i].State = fileStored
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.stage = updated
	return nil
}

// recordFresh writes the files about to be stored into the stage's record,
// creating it on first use: claimed as [run.succeeds] allows, a missing
// record being tenure 0, so a run past its lease creates nothing. One another
// attempt of the operation created first is taken over in the same round
// that records the files ([run.takeOver], the tenure ordering the two), and
// one that attempt already closed with its outcome is the retry's to answer.
func (r *run) recordFresh(ctx context.Context, fresh []file, until time.Time) error {
	lost := false
	if r.stageNew {
		if err := r.succeeds(&record{ID: r.stage.ID}); err != nil {
			return err
		}
		r.stage.Files = append(r.stage.Files, fresh...)
		if until.After(r.stage.Expires) {
			r.stage.Expires = until
		}
		wrote, err := r.s.writeRecord(ctx, r.stage, 0)
		if err != nil {
			return err
		}
		r.stageNew = false
		if wrote != 0 {
			return nil
		}
		lost = true
	}
	updated, err := r.s.updateRecord(ctx, r.stage.ID, func(rec *record) error {
		switch {
		case !lost:
			if !r.holds(rec) {
				return claimTaken(rec.ID)
			}
		case rec.State == stateClosed && rec.Outcome != nil:
			return claimTaken(rec.ID)
		default:
			if terr := r.takeOver(rec); terr != nil {
				return terr
			}
			rec.State = stateFinalizing
			if until.After(rec.Expires) {
				rec.Expires = until
			}
			// TAKEN UP, NOT CLAIMED FRESH: the attempt that made it may
			// still land on it, so a refusal of this run never gives it back.
			r.first = false
		}
		rec.Files = append(rec.Files, fresh...)
		return nil
	})
	if err != nil {
		return err
	}
	r.stage = updated
	return nil
}

// name makes a file's entry the object holding its bytes.
func (f *pending) name(obj objstore.Object, carried bool) error {
	e, err := manifest.NewEntry(f.path, f.typ.Served, obj, carried)
	if err != nil {
		return classify(err)
	}
	f.entry, f.hasObj, f.carried = e, true, carried
	return nil
}

// manifest composes the next version and the keys it names that this publish
// uploaded.
func (r *run) manifest(mode manifest.Mode, entry string) (artifacts.Manifest, []objstore.Key, error) {
	changes := make([]manifest.Change, 0, len(r.files)+len(r.removes))
	for _, p := range r.sortedPaths() {
		f := r.files[p]
		if !f.hasObj {
			return artifacts.Manifest{}, nil, fmt.Errorf("artifactupload: %q reached the manifest with "+
				"no object", p)
		}
		e := f.entry
		e.Script = nil
		if f.typ.Essence() == "text/html" {
			e.Script = f.script
		}
		changes = append(changes, manifest.Change{Path: p, Entry: e})
	}
	if mode == manifest.ModePatch {
		for p := range r.removes {
			if _, held := manifest.EntryAt(r.base.Manifest, p); held {
				changes = append(changes, manifest.Change{Path: p, Remove: true})
			}
		}
	}
	var base artifacts.Manifest
	if r.hasBase {
		base = r.base.Manifest
	}
	m, err := manifest.Next(mode, base, entry, changes)
	if err != nil {
		return artifacts.Manifest{}, nil, classify(err)
	}
	if err := manifest.Validate(r.kind, m); err != nil {
		return artifacts.Manifest{}, nil, classify(err)
	}
	var uploaded []objstore.Key
	for _, e := range m.Files {
		if !e.Carried && !slices.Contains(uploaded, e.Object.Key) {
			uploaded = append(uploaded, e.Object.Key)
		}
	}
	return m, uploaded, nil
}

// searchText is the text the gallery indexes the version by, as the kind's
// search rule extracts it, at most [artifacts.MaxSearchTextBytes].
func (r *run) searchText(ctx context.Context, m artifacts.Manifest) (string, error) {
	spec, _ := r.kind.Spec()
	switch {
	case spec.Search == artifacts.SearchEntry:
		return r.entryText(ctx, m)
	case spec.Search == artifacts.SearchFormat && r.formatted != nil:
		return truncateText(r.formatted.Text(), int(artifacts.MaxSearchTextBytes)), nil
	case spec.Search == artifacts.SearchFormat && r.canvas != nil:
		return r.canvasText(ctx, m)
	}
	return "", fmt.Errorf("artifactupload: a %s artifact's search rule %q is not one this "+
		"pipeline extracts", r.kind, spec.Search)
}

// entryText is the entry's readable text: a page's text without its markup,
// any other text file as it is, and nothing for a binary entry or none.
func (r *run) entryText(ctx context.Context, m artifacts.Manifest) (string, error) {
	if m.Entry == "" {
		return "", nil
	}
	e, _ := manifest.EntryAt(m, m.Entry)
	typ, err := typeOf(e.Path, e.ContentType)
	if err != nil {
		return "", err
	}
	if !typ.Text {
		return "", nil
	}
	var text []byte
	if f := r.files[e.Path]; f != nil && f.text != nil && !f.carried {
		text = f.text
	} else {
		if text, err = readObject(ctx, r.s.objects, e.Object, true); err != nil {
			return "", fmt.Errorf("artifactupload: read the entry %q: %w", e.Path, err)
		}
	}
	limit := int(artifacts.MaxSearchTextBytes)
	if typ.Essence() == "text/html" {
		return lint.Text(lint.Source(text), limit), nil
	}
	return truncateText(string(text), limit), nil
}

// truncateText cuts s to at most n bytes at a character boundary.
func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// fileTheme is what one page or stylesheet of the version does about the
// reader's appearance, and whether this publish brought its bytes.
type fileTheme struct {
	path string

	// fresh is a file this publish brings new bytes for; a carried one was
	// judged when it was published.
	fresh bool

	lint.Theme
}

// themeWarnings warns a version that ignores its reader's appearance, and every
// link a fresh file makes to a kit release this build does not serve or to a
// file the release it names does not ship.
//
// THE VERSION IS THE UNIT: pages and their theming rules are often different
// files. It follows the reader when any file carries a dark-mode rule, or its
// pages link BOTH of the kit's theming files at a release the build serves
// (the kit's stylesheet alone follows the device; only the bootstrap writes
// the reader's chosen mode). The kit's rules are not in the version, so its
// links are read, not its text. A link to a file its release never shipped
// ([Releases.Ships]) is a silent 404 on the bare base. EVERY FRAMED KIND IS
// HELD TO IT: a design's findings name the first board (its entry, the canvas).
func (r *run) themeWarnings(m artifacts.Manifest) {
	if !r.kind.Framed() || m.Entry == "" {
		return
	}
	page := m.Entry
	if r.canvas != nil && len(r.canvas.Order) > 0 {
		page = r.canvas.Order[0]
	}
	rules, sheet, bootstrap := false, "", ""
	for _, f := range r.themes {
		rules = rules || f.Rules
		for _, k := range f.Kit {
			if !r.s.kits.Serves(k.Version) {
				if f.fresh {
					r.warnings = append(r.warnings, lint.Finding{Path: f.path, Line: k.Line,
						Code: lint.CodeKitUnserved, Message: fmt.Sprintf("%s is a kit release "+
							"this engine does not serve, so the page loads no kit; %s",
							kitFile(k.Version, k.File), r.kitHint(k.File))})
				}
				continue
			}
			if !r.s.kits.Ships(k.Version, k.File) {
				if f.fresh {
					r.warnings = append(r.warnings, lint.Finding{Path: f.path, Line: k.Line,
						Code: lint.CodeKitFileUnserved, Message: fmt.Sprintf("%s is not a file "+
							"kit %s ships, so the origin answers it with a 404 and the page loads "+
							"nothing from it; %s", kitFile(k.Version, k.File), k.Version,
							r.kitHint(k.File))})
				}
				continue
			}
			switch {
			case k.ThemesStylesheet():
				sheet = k.Version
			case k.ThemesBootstrap():
				bootstrap = k.Version
			}
		}
	}
	switch {
	case rules || sheet != "" && bootstrap != "":
	case sheet != "":
		r.warnings = append(r.warnings, lint.Finding{Path: page, Code: lint.CodeNoDarkMode,
			Message: fmt.Sprintf("the version links the kit's %s without its %s, so it follows "+
				"the device's appearance rather than the reader's; add <script src=\"%s\"> "+
				"to the page's head", artifacts.KitStylesheet, artifacts.KitTheme,
				kitFile(sheet, artifacts.KitTheme))})
	case bootstrap != "":
		r.warnings = append(r.warnings, lint.Finding{Path: page, Code: lint.CodeNoDarkMode,
			Message: fmt.Sprintf("the version links the kit's %s without its %s, so nothing "+
				"styles the mode it applies; add <link rel=\"stylesheet\" href=\"%s\"> to the "+
				"page's head", artifacts.KitTheme, artifacts.KitStylesheet,
				kitFile(bootstrap, artifacts.KitStylesheet))})
	default:
		r.warnings = append(r.warnings, lint.Finding{Path: page, Code: lint.CodeNoDarkMode,
			Message: fmt.Sprintf("no page or stylesheet of the version carries a "+
				"prefers-color-scheme rule or links the kit's %s and %s, so it ignores the "+
				"reader's theme", artifacts.KitStylesheet, artifacts.KitTheme)})
	}
}

// kitHint is what to link instead of a kit file the build does not serve: the
// same file at the newest release, when that release ships it.
func (r *run) kitHint(file string) string {
	latest := r.s.kits.Latest()
	switch {
	case latest == "":
		return "this engine serves no kit, so style the page with rules of its own"
	case !r.s.kits.Ships(latest, file):
		return "no kit release this engine serves ships " + file + "; link one of the kit's " +
			"own files (" + artifacts.KitStylesheet + ", " + artifacts.KitTheme + ")"
	}
	return "link " + kitFile(latest, file) + ", the newest it serves"
}

// kitFile is the path a page links one file of a kit release at.
func kitFile(version, file string) string { return artifacts.KitPrefix + version + "/" + file }

// owns reports whether this run may delete f's object once no version of its
// own names it: the run wrote it (a generated file it staged), or it is the
// caller's upload's own streamed file. Never one offered to a write of unknown
// outcome, nor a direct put that may still land; and never another attempt's
// generated file, whose version may name it. What a run does not own stays
// reserved until its hold lapses, and only the collector judges it.
func (r *run) owns(f file) bool {
	switch {
	case f.offered() || f.Transport == transportDirect:
		return false
	case f.Transport == transportGenerated:
		return slices.Contains(r.staged, f.Key)
	}
	return f.Transport == transportEngine
}

// fail answers a publish the domain or the pipeline refused, undoing what the
// run wrote, and only while the record is still its claim ([run.holds]):
// every generated object it owns ([run.owns]) is dropped from the record,
// deleted and its reservation released. A run that claimed the record fresh
// gives it back: the caller's upload open again for another try, its own
// files still held on it, or its stage closed. A run that took the claim up
// from an earlier attempt keeps it: that attempt may still land, and a retry
// is answered with what it did. A generated file the run does not own is
// dropped from a record given back and never deleted: its bytes stay
// reserved as the record's Kept. An outcome nobody could establish leaves
// everything for the retry of the same operation.
func (r *run) fail(ctx context.Context, cause error) error {
	return r.undo(ctx, cause, refused(cause), r.first)
}

// undo is [run.fail] told whether cause settled the run's outcome and whether
// it settled its operation's: settled, what the run staged is undone, and the
// record given back only where no other attempt can still land on it
// (giveBack); not, all of it is kept for a retry.
func (r *run) undo(ctx context.Context, cause error, settled, giveBack bool) error {
	if r.stage == nil || r.stageNew {
		return cause
	}
	ctx = context.WithoutCancel(ctx)
	if !settled {
		// AN OUTCOME NOBODY COULD ESTABLISH keeps everything for the retry,
		// which takes the record up once this run's lease is given back.
		return cause
	}
	// DROPPED BEFORE THEY ARE DELETED, in the round that finds the record
	// still this run's: a retry that took it since may name them. Their
	// bytes stay reserved as Kept until each delete lands. No lease check
	// first: a lapsed lease with no retry on the record leaves the undo this
	// run's, and one a retry took is refused by the record itself.
	var doomed []file
	updated, err := r.s.updateRecord(ctx, r.stage.ID, func(rec *record) error {
		if !r.holds(rec) {
			return claimTaken(rec.ID)
		}
		doomed = nil
		rec.Files = slices.DeleteFunc(rec.Files, func(f file) bool {
			switch {
			case f.Transport != transportGenerated:
				return false
			case f.held() && r.owns(f):
				doomed = append(doomed, f)
				rec.Kept += f.Size
				return true
			case !giveBack:
				return false
			}
			// DROPPED, NOT MARKED: the record is given back for another
			// publish, whose files would pile onto these past its bound.
			if f.held() {
				rec.Kept += f.Size
			}
			return true
		})
		switch {
		case !giveBack:
		case rec.Purpose == purposeStage:
			rec.State = stateClosed
		default:
			rec.State, rec.FinalizeKey, rec.Claim = stateOpen, "", claimant{Epoch: rec.Claim.Epoch}
		}
		return nil
	})
	switch {
	case errors.Is(err, ErrFinalizeLapsed):
		// THE REFUSAL IS TOLD, NOT WRAPPED: whether the publish landed is the
		// retry's to answer.
		return fmt.Errorf("%w (the refusal it met: %s)", err, cause.Error())
	case err != nil:
		return errors.Join(cause, fmt.Errorf("artifactupload: give the upload back after the "+
			"refusal: %w", err))
	}
	var freed int64
	for _, f := range doomed {
		if derr := r.s.objects.Delete(ctx, f.Key); derr != nil {
			log.WarnContext(ctx, "artifact_upload_delete_failed", "key", f.Key.String(), "error", derr.Error())
			continue
		}
		freed += f.Size
	}
	if freed > 0 {
		if updated, err = r.s.updateRecord(ctx, updated.ID, func(rec *record) error {
			rec.Kept = max(rec.Kept-freed, 0)
			return nil
		}); err != nil {
			log.WarnContext(ctx, "artifact_upload_record_failed", "upload", r.stage.ID, "error", err.Error())
			return cause
		}
	}
	r.s.release(ctx, updated.ID, 0)
	return cause
}

// close records a publish that landed, while the record is still the run's
// claim ([run.holds]): the files the version names are named, the outcome
// kept for a retry of the same operation, and then every object the run owns
// ([run.owns]) that the version does not name is deleted, its reservation
// released. Whatever else the record holds stays held until the hold lapses: a
// direct put may still be in flight on a URL the engine cannot recall, and an
// earlier attempt's version may name the rest. A run whose claim a retry took
// writes nothing and is told so (ErrFinalizeLapsed): the retry is answered
// with this version by the domain.
func (r *run) close(ctx context.Context, published artifactsdomain.Published, m artifacts.Manifest) error {
	if r.stage == nil || r.stageNew {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	named := map[objstore.Key]bool{}
	for _, e := range m.Files {
		if !e.Carried {
			named[e.Object.Key] = true
		}
	}
	var newly int64
	closed, err := r.s.updateRecord(ctx, r.stage.ID, func(rec *record) error {
		if !r.holds(rec) {
			return claimTaken(rec.ID)
		}
		newly = 0
		for i := range rec.Files {
			if named[rec.Files[i].Key] {
				if rec.Files[i].held() {
					newly += rec.Files[i].Size
				}
				rec.Files[i].State = fileNamed
			}
		}
		rec.State = stateClosed
		rec.Outcome = &outcome{Published: published, Report: r.report()}
		return nil
	})
	switch {
	case errors.Is(err, ErrFinalizeLapsed):
		return err
	case err != nil:
		// THE VERSION IS RECORDED; only the account of it is not. Its bytes
		// stay held until the hold lapses, and a retry of the operation is
		// answered by the domain from its own record.
		log.WarnContext(ctx, "artifact_upload_record_failed", "upload", r.stage.ID, "error", err.Error())
		return nil
	}
	var deleted []objstore.Key
	for _, f := range closed.Files {
		if !f.held() || !r.owns(f) {
			continue
		}
		if err := r.s.objects.Delete(ctx, f.Key); err != nil {
			log.WarnContext(ctx, "artifact_upload_delete_failed", "key", f.Key.String(), "error", err.Error())
			continue
		}
		deleted = append(deleted, f.Key)
	}
	if len(deleted) > 0 {
		if updated, err := r.s.updateRecord(ctx, closed.ID, func(rec *record) error {
			for i := range rec.Files {
				if slices.Contains(deleted, rec.Files[i].Key) {
					rec.Files[i].State = fileDeleted
				}
			}
			return nil
		}); err == nil {
			closed = updated
		} else {
			log.WarnContext(ctx, "artifact_upload_record_failed", "upload", closed.ID, "error", err.Error())
		}
	}
	r.s.release(ctx, closed.ID, newly)
	return nil
}

// typeOf is the media table's type for a path, refused as [ErrMediaType].
func typeOf(p, declared string) (mediatype.Type, error) {
	typ, err := mediatype.Resolve(p, declared)
	if err != nil {
		return mediatype.Type{}, fmt.Errorf("%w: %w", ErrMediaType, err)
	}
	return typ, nil
}

// readObject reads an object through the store's verifying reader: all of it
// where keep is set, and otherwise its first [sniffBytes], the rest read and
// verified all the same. A damaged object is an error, never short bytes.
func readObject(ctx context.Context, objects *objstore.Store, o objstore.Object, keep bool) ([]byte, error) {
	rc, err := objects.Open(ctx, o)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	if keep {
		return io.ReadAll(rc)
	}
	head := make([]byte, sniffBytes)
	n, err := io.ReadFull(rc, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if _, err := io.Copy(io.Discard, rc); err != nil {
		return nil, err
	}
	return head[:n], nil
}

// headOf is what a file's format is judged from: all of a text file, the
// first bytes of a binary one.
func headOf(b []byte, text bool) []byte {
	if text || len(b) <= sniffBytes {
		return b
	}
	return b[:sniffBytes]
}

// vendorPath is where the version holds its copy of a CDN file: under
// [VendorPrefix], by host and path, so a copied stylesheet's relative
// references land on the copies of what they name. A query becomes a digest
// in the name, and a name the media table does not serve as the reference's
// kind gains the extension that kind is served as.
func vendorPath(ref lint.Ref) (string, error) {
	local := VendorPrefix + strings.ToLower(ref.URL.Hostname()) + path.Clean("/"+ref.URL.Path)
	if ref.URL.RawQuery != "" {
		sum := sha256.Sum256([]byte(ref.URL.RawQuery))
		ext := path.Ext(local)
		local = strings.TrimSuffix(local, ext) + "-" + hex.EncodeToString(sum[:4]) + ext
	}
	want := map[lint.RefKind]mediatype.Class{
		lint.RefScript: mediatype.ClassScript, lint.RefModule: mediatype.ClassScript,
		lint.RefStylesheet: mediatype.ClassStyle, lint.RefFont: mediatype.ClassFont,
	}[ref.Kind]
	typ, known := mediatype.For(local)
	switch {
	case known && (want == "" || typ.Class == want):
	case want == mediatype.ClassScript:
		local += ".js"
	case want == mediatype.ClassStyle:
		local += ".css"
	case want != "":
		return "", fmt.Errorf("%s names no file type an artifact serves as a %s, which is %s",
			ref.URL.Redacted(), want, words.Or(mediatype.ExtensionsOf(want)))
	default:
		return "", fmt.Errorf("%s names no file type an artifact serves", ref.URL.Redacted())
	}
	p, err := manifest.CleanPath(local)
	if err != nil {
		return "", fmt.Errorf("%s cannot be held as a file of the version: %w", ref.URL.Redacted(), err)
	}
	return p, nil
}

// relativePath is target as a URL reference from a file in dir, both paths of
// the version, each segment escaped.
func relativePath(dir, target string) string {
	var from []string
	if dir != "." && dir != "" {
		from = strings.Split(dir, "/")
	}
	to := strings.Split(target, "/")
	common := 0
	for common < len(from) && common < len(to)-1 && from[common] == to[common] {
		common++
	}
	segments := make([]string, 0, len(from)-common+len(to)-common)
	for range len(from) - common {
		segments = append(segments, "..")
	}
	for _, seg := range to[common:] {
		segments = append(segments, url.PathEscape(seg))
	}
	return strings.Join(segments, "/")
}

// vendorRequest is the fetch a reference asks for.
func vendorRequest(ref lint.Ref, immutable bool) vendor.Request {
	kind := map[lint.RefKind]vendor.Kind{
		lint.RefScript: vendor.KindScript, lint.RefModule: vendor.KindModule,
		lint.RefStylesheet: vendor.KindStylesheet, lint.RefFont: vendor.KindFont,
		lint.RefAsset: vendor.KindAsset,
	}[ref.Kind]
	return vendor.Request{URL: ref.URL, Kind: kind, Integrity: ref.Integrity, Immutable: immutable}
}
