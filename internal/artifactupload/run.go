package artifactupload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/canvasformat"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifacts/mediatype"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload/edits"
	"github.com/crewlet/crewlet/internal/artifactupload/lint"
	"github.com/crewlet/crewlet/internal/objstore"
)

// run is one finalize in progress: a create's or a publish's way through the
// pipeline, holding what it read and what it wrote so a refusal can undo
// exactly what it did.
type run struct {
	s         *Service
	c         artifactsdomain.Call
	principal string
	// op is the keyed run's operation ([operationOf]), empty under no key.
	op string
	// claim names this run on the records it claims (record.Claim): unique to
	// the run, so two attempts of one operation are told apart, and its
	// finalize lease's tenure once [run.holdRecord] holds it.
	claim claimant
	kind  artifacts.Kind
	id    artifacts.ID

	headContract string
	headCaps     []artifacts.Capability
	base         artifactsdomain.Version
	hasBase      bool

	// upload is the caller's upload, claimed by this run; nil for none.
	upload *record

	// stage is the record the objects this run writes are reserved under:
	// the upload's, or the run's own, created on first use.
	stage    *record
	stageNew bool

	// first reports a run that claimed its record fresh: an upload open, or
	// a stage nobody had made. No other attempt of its operation reached a
	// finalize on it, so only such a run gives it back (package doc, "Who
	// writes a claimed record").
	first bool

	// lease is a keyed run's hold on stage, nil for a run under no key
	// ([finalizeLease]): ended by [run.end], counted on by [run.fence].
	lease *finalizeLease

	// staged are the keys this run minted and recorded on stage for the files
	// it produced: the only objects a refusal of it undoes ([run.fail]).
	staged []objstore.Key

	// files are the new version's files this run names, by path.
	files map[string]*pending

	// removes are the base paths a patch drops.
	removes map[string]bool

	// versions are the retained versions files were carried from, by
	// number.
	versions map[int]artifactsdomain.Version

	// vendored are the copies under [VendorPrefix] the version's pages and
	// stylesheets reference, by path.
	vendored map[string]bool

	// themes are what the version's pages and stylesheets, as this run read
	// them, do about the reader's appearance: the theme warnings' input.
	themes []fileTheme

	// formatted is the version as its kind's format read it, whole, by
	// [run.checkFormat] (a deck, a doc), and nil for a kind with no format:
	// what the gallery's search text is extracted from.
	formatted formatText

	// canvas is the version's canvas where the kind's format is a design's,
	// read by [run.checkFormat]: what its search text is drawn from.
	canvas *canvasformat.Canvas

	warnings []lint.Finding

	// counts are the composed manifest's files by where their bytes came
	// from, nil until it is composed.
	counts *FileCounts

	// dry is a check ([Service.Check]): it judges the files and writes
	// nothing, so a CDN file is named where its copy would be served and
	// never fetched.
	dry bool

	// brand is the adopted brand the run's copies come from, read at the
	// first one ([run.adoption]) so every copy of one version is of one
	// adoption.
	brand *artifactsdomain.Adoption
}

// pending is one file of the new version, as the run assembles it.
type pending struct {
	path string
	typ  mediatype.Type

	// entry is the file's entry where its bytes are an object already: a
	// carried one, or an upload kept as it arrived.
	entry   artifacts.Entry
	hasObj  bool
	carried bool

	// text is the file's bytes where the run holds them; produced reports
	// bytes the run must store, being new (an edit's result, a linted page,
	// inline content, a copy of a CDN file) rather than an upload's object.
	text     []byte
	produced bool

	// script is a page's policy.
	script *artifacts.ScriptPolicy
}

// newRun claims the caller's upload for this run, or finds the run's own
// reservation where a retry of the same operation, op, made one. A keyed run
// holds the record's finalize lease before it claims, so a second run is
// refused while it lives; its caller ends the run ([run.end]). AN UPLOAD IS THE
// CALLER'S OWN before its lease is taken, so another principal naming its id
// never holds its owner's lease.
func (s *Service) newRun(ctx context.Context, c artifactsdomain.Call, op string, kind artifacts.Kind,
	id artifacts.ID, upload string, p purpose) (*run, error) {

	principal, err := principalOf(c)
	if err != nil {
		return nil, err
	}
	r := &run{s: s, c: c, principal: principal, op: op, claim: claimant{Run: uuid.NewString()}, kind: kind,
		id: id, files: map[string]*pending{}, removes: map[string]bool{}, vendored: map[string]bool{},
		versions: map[int]artifactsdomain.Version{}}
	if upload != "" {
		own, err := s.ownRecord(ctx, principal, upload) //nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
		if err != nil {
			return nil, err
		}
		if r.settled(own) {
			r.upload, r.stage = own, own
			return r, nil
		}
		if err := r.holdRecord(ctx, upload, r.busyOn(own)); err != nil { //nolint:govet // shadow: scoped to this block; see .golangci.yml
			return nil, err
		}
		claimed, first, err := r.claimUpload(ctx, upload, p) //nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
		if err != nil {
			r.end(ctx)
			return nil, err
		}
		r.upload, r.stage, r.first = claimed, claimed, first
		return r, nil
	}
	if c.OpKey == "" {
		return r, nil
	}
	if err := r.takeStage(ctx, id.String(), id); err != nil {
		return nil, err
	}
	return r, nil
}

// takeStage holds the keyed run's own reservation ([Service.stageFor]) under
// its finalize lease, ended again where the reservation cannot be read.
func (r *run) takeStage(ctx context.Context, what string, id artifacts.ID) error {
	stage := stageID(r.principal, r.op, what)
	existing, _, err := r.s.readRecord(ctx, stage)
	if err != nil {
		return err
	}
	if existing != nil && existing.Principal == r.principal && r.settled(existing) {
		r.stage = existing
		return nil
	}
	if err = r.holdRecord(ctx, stage, r.s.stillRunning(stage)); err != nil {
		return err
	}
	if r.stage, r.stageNew, err = r.stageFor(ctx, stage, id); err != nil {
		r.end(ctx)
		return err
	}
	r.first = r.stageNew
	return nil
}

// settled reports rec closed by this run's operation with its outcome: what
// answers the run, taking no lease. A CLOSED RECORD IS TERMINAL, its outcome
// never written again, so no lease a finished run still holds (its deletes
// under way, or its node gone) ever stands between a retry and that answer.
func (r *run) settled(rec *record) bool {
	return r.op != "" && rec.State == stateClosed && rec.FinalizeKey == r.op && rec.Outcome != nil
}

// busyOn is how the run is refused while another run holds own's finalize
// lease, read before it asked: its own operation's earlier run, or a publish
// about to claim the open upload, is still running ([ErrStillRunning]);
// another request under its key used it ([ErrKeyReused]); or another publish.
func (r *run) busyOn(own *record) error {
	switch {
	case own.FinalizeKey == r.op || own.State == stateOpen:
		return r.s.stillRunning(own.ID)
	case keyOf(own.FinalizeKey) == keyOf(r.op):
		return fmt.Errorf("%w: upload %s", ErrKeyReused, own.ID)
	}
	return fmt.Errorf("%w: upload %s is claimed by another publish", ErrUploadConsumed, own.ID)
}

// holdRecord takes record's finalize lease for a keyed run, refused as busy
// while another run holds it; a run under no key has no retry to exclude.
func (r *run) holdRecord(ctx context.Context, record string, busy error) error {
	if r.op == "" {
		return nil
	}
	lease, epoch, err := r.s.holdFinalize(ctx, record, busy)
	if err != nil {
		return err
	}
	r.lease, r.claim.Epoch = lease, epoch
	return nil
}

// end gives the run's finalize lease back, however the run ended.
func (r *run) end(ctx context.Context) {
	if r.lease != nil {
		r.lease.stop(ctx)
	}
}

// fence is what a keyed run asks before it writes the version: an outcome
// nobody established ([ErrFinalizeLapsed]) once its lease is no longer its to
// count on, so a run that lost its claim never writes beside the retry that
// took it. The window between the check and the write is the lease's margin;
// a write that outlasts it is the retry's operation, named by what both asked.
func (r *run) fence() error {
	if r.lease == nil {
		return nil
	}
	return r.lease.fence()
}

// stageID is the reservation a keyed operation, op ([operationOf]), keeps for
// the objects it stores itself: op and what, the operation's object, name it,
// so two operations under one key never share one.
func stageID(principal, op, what string) string {
	return uuid.NewSHA1(StageNamespace, []byte(principal+"\n"+op+"\n"+what)).String()
}

// stageFor is the run's reservation, stage, as a retry finds it again: the
// one a first attempt made (taken over by this attempt, or closed with its
// outcome), else a new one, not yet written, which [run.stageProduced] writes
// before its first byte, claimed by claim. One a refusal closed, with no
// outcome, is taken up again like one left finalizing: a refusal settles the
// operation's attempt, never the operation. The caller holds stage's finalize
// lease.
func (r *run) stageFor(ctx context.Context, stage string, id artifacts.ID) (*record, bool, error) {
	s := r.s
	existing, _, err := s.readRecord(ctx, stage)
	if err != nil {
		return nil, false, err
	}
	switch {
	case existing == nil || existing.Principal != r.principal:
		return &record{ID: stage, Principal: r.principal, Purpose: purposeStage,
			Artifact: artifactString(id), TurnID: r.c.TurnID, Created: s.now(),
			Expires: s.now(), State: stateFinalizing, FinalizeKey: r.op, Claim: r.claim}, true, nil
	case existing.State == stateClosed && existing.Outcome != nil:
		return existing, false, nil
	}
	taken, err := s.updateRecord(ctx, stage, func(rec *record) error {
		if rec.State == stateClosed && rec.Outcome != nil {
			return nil
		}
		if terr := r.takeOver(rec); terr != nil {
			return terr
		}
		rec.State = stateFinalizing
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return taken, false, nil
}

// takeOver takes up a record a run of this operation left finalizing, under
// the finalize lease this run holds: that run ended with no outcome anyone
// established (a close or a refusal would have settled the record), or its
// node died, so every stored file it was offered counts that offer: a version
// it landed may name them ([record.offerStored]). The record is this run's
// from here, and the run before writes it no more ([run.holds]); refused as
// [run.succeeds] refuses.
func (r *run) takeOver(rec *record) error {
	if err := r.succeeds(rec); err != nil {
		return err
	}
	rec.offerStored()
	rec.Claim = r.claim
	return nil
}

// succeeds is whether this keyed run may claim rec: while it can still count
// on its lease ([run.fence]), and under a later tenure than rec's claim, so a
// run that stalled past its lease never claims a record its successor holds.
// A run under no key holds no lease and claims only an open record, which no
// retry of it contends.
func (r *run) succeeds(rec *record) error {
	if r.lease == nil {
		return nil
	}
	if err := r.fence(); err != nil {
		return err
	}
	if r.claim.Epoch <= rec.Claim.Epoch {
		return claimTaken(rec.ID)
	}
	return nil
}

// claimUpload takes the caller's upload for one finalize as the run's claim:
// open and in its window, or already claimed by this very operation, r.op
// (its retry). first reports the upload taken open, by the operation's first
// attempt to reach a finalize on it.
func (r *run) claimUpload(ctx context.Context, upload string, p purpose) (claimed *record, first bool,
	err error) {

	s, op := r.s, r.op
	if _, err = s.ownRecord(ctx, r.principal, upload); err != nil {
		return nil, false, err
	}
	claimed, err = s.updateRecord(ctx, upload, func(rec *record) error {
		first = false
		switch {
		case rec.Purpose != p || rec.Artifact != artifactString(r.id):
			return fmt.Errorf("%w: upload %s is not one for this %s", ErrInvalid, upload, p)
		case rec.State == stateClosed && op != "" && rec.FinalizeKey == op:
			return nil
		case rec.State == stateFinalizing && op != "" && rec.FinalizeKey == op:
			return r.takeOver(rec)
		case rec.State != stateOpen && op != "" && keyOf(rec.FinalizeKey) == keyOf(op):
			return fmt.Errorf("%w: upload %s", ErrKeyReused, upload)
		case rec.State != stateOpen:
			return fmt.Errorf("%w: upload %s is claimed by another publish", ErrUploadConsumed, upload)
		}
		if serr := r.succeeds(rec); serr != nil {
			return serr
		}
		if r.lease == nil {
			// A RUN UNDER NO KEY holds no tenure of its own, so it claims
			// under the record's, and a stale keyed run is still judged by
			// the epoch a give-back left.
			r.claim.Epoch = rec.Claim.Epoch
		}
		// THE WINDOW IS THE STORE'S to close, asked by every round that may
		// move the upload from open to finalizing.
		switch open, werr := s.windowOpen(ctx, upload); {
		case werr != nil:
			return werr
		case !open:
			return fmt.Errorf("%w: %s", ErrUploadExpired, upload)
		}
		rec.State, rec.FinalizeKey, rec.Claim = stateFinalizing, op, r.claim
		first = true
		return nil
	})
	return claimed, first, err
}

// holds reports whether rec is still this run's claim: finalizing for its
// operation, by this very run. Every write a run makes to a record it claimed
// asks it inside the record's compare-and-set (package doc, "Who writes a
// claimed record"). A run stamps its epoch once, before it first writes its
// claim (holdRecord; claimUpload's round for a run under no key), so Run alone
// decides today; the whole claimant is compared so a second stamp could not
// pass.
func (r *run) holds(rec *record) bool {
	return rec.State == stateFinalizing && rec.FinalizeKey == r.op && rec.Claim == r.claim
}

// claimTaken is a run's answer once another attempt of its operation took its
// record: an outcome this run cannot establish, the retry's to answer.
func claimTaken(id string) error {
	return fmt.Errorf("%w (another attempt of this publish took record %s)", ErrFinalizeLapsed, id)
}

// answered is the outcome a retry of a publish that already closed its upload
// is answered with.
func (r *run) answered() (*outcome, bool) {
	if r.stage != nil && r.stage.State == stateClosed && r.stage.Outcome != nil {
		return r.stage.Outcome, true
	}
	return nil, false
}

func artifactString(id artifacts.ID) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}

// report is what the run's linter found and where the version's files came
// from, its warnings cut to what a retry is answered from ([cutWarnings]).
func (r *run) report() Report { return Report{Warnings: cutWarnings(r.warnings), Files: r.counts} }

// cutWarnings is the first [MaxReportWarnings] of found, each message cut to
// [MaxWarningBytes], and a last one counting the rest, on the file of the
// first it leaves out (found is in no file order): the upload's record
// keeps them for a retry, so they are held to what it holds
// (coord.MaxUploadRecordBytes), and a first answer says what a retry says.
func cutWarnings(found []lint.Finding) []lint.Finding {
	if len(found) == 0 {
		return found
	}
	n := min(len(found), MaxReportWarnings)
	kept := make([]lint.Finding, n, n+1)
	for i, f := range found[:n] {
		f.Message = truncateText(f.Message, MaxWarningBytes)
		kept[i] = f
	}
	if more := len(found) - n; more > 0 {
		kept = append(kept, lint.Finding{Path: found[n].Path, Code: lint.CodeMoreWarnings,
			Message: fmt.Sprintf("and %d more warnings, the first of them in this file", more)})
	}
	return kept
}

// compose assembles the next version from the request: the contract resolved,
// every file's bytes found, read back and checked, the edits applied, every page
// and stylesheet linted and its CDN references copied in, the objects the run
// wrote stored under its reservation, and the manifest composed.
func (r *run) compose(ctx context.Context, mode manifest.Mode, specs []FileSpec, list []edits.Edit,
	entry, contract string, caps []artifacts.Capability) (artifactsdomain.PublishInput, error) {

	if caps == nil {
		caps = r.headCaps
	}
	if err := checkCapabilities(caps); err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	// BEFORE ANY FILE IS READ: no rewrite of the page helps where this engine
	// can't run it, so its author is told that rather than the linter's findings.
	resolved, err := r.s.resolveContract(r.kind, contract, r.headContract, caps)
	if err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	if err = r.nameFiles(ctx, mode, specs); err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	if err = r.applyEdits(ctx, list, entry); err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	if mode == manifest.ModePatch {
		if err = r.keepBase(); err != nil {
			return artifactsdomain.PublishInput{}, err
		}
	}
	if err = r.checkNewText(); err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	if r.kind == artifacts.KindBrand {
		if err = r.sanitizeBrandAssets(ctx); err != nil {
			return artifactsdomain.PublishInput{}, err
		}
	}
	// ONLY A FRAMED KIND'S FILES ARE PAGES: a native kind serves no document
	// on the artifact origin, so its HTML (a deck's slides) is its format's
	// to judge, never linted, nonce-marked or given CDN copies as a page.
	if r.kind.Framed() {
		if err = r.lintFiles(ctx); err != nil {
			return artifactsdomain.PublishInput{}, err
		}
		if err = r.carryVendored(ctx); err != nil {
			return artifactsdomain.PublishInput{}, err
		}
	}
	if err = r.stageProduced(ctx); err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	m, uploaded, err := r.manifest(mode, entry)
	if err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	if err = r.checkFormat(ctx, m); err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	search, err := r.searchText(ctx, m)
	if err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	r.themeWarnings(m)
	brandOff, err := r.brandOff(ctx, m)
	if err != nil {
		return artifactsdomain.PublishInput{}, err
	}
	r.counts = countsOf(m)
	return artifactsdomain.PublishInput{
		Contract: resolved, Capabilities: caps, Manifest: m, Uploaded: uploaded, SearchText: search,
		BrandOff: brandOff,
	}, nil
}

// nameFiles finds where each named file's bytes are: the upload, an object
// the artifact holds, a retained version, or the request itself.
func (r *run) nameFiles(ctx context.Context, mode manifest.Mode, specs []FileSpec) error {
	var (
		inline  int64
		carries []objstore.Hash
		missing []string
	)
	versions := r.versions
	if r.hasBase {
		versions[r.base.Number] = r.base
	}
	for _, spec := range specs {
		p, err := manifest.CleanPath(spec.Path)
		if err != nil {
			return classify(err)
		}
		if err := authorPath(p); err != nil { //nolint:govet // shadow: scoped to this block; see .golangci.yml
			return err
		}
		if spec.sources() != 1 {
			return fmt.Errorf("%w: %q names %d sources for its bytes and a file names exactly one "+
				"(upload, carry, from, remove, inline or brand)", ErrInvalid, p, spec.sources())
		}
		if r.files[p] != nil || r.removes[p] {
			return fmt.Errorf("%w: %q is named twice in one publish", ErrInvalid, p)
		}
		if spec.Remove {
			if mode != manifest.ModePatch {
				return fmt.Errorf("%w: %q is removed in a whole publish, which states the full set; "+
					"leave it out instead", ErrInvalid, p)
			}
			r.removes[p] = true
			continue
		}
		typ, err := typeOf(p, "")
		if err != nil {
			return err
		}
		f := &pending{path: p, typ: typ}
		switch {
		case spec.Upload:
			if r.upload == nil {
				return fmt.Errorf("%w: %q names an upload and the publish names none", ErrInvalid, p)
			}
			i := r.upload.fileAt(p)
			if i < 0 {
				return fmt.Errorf("%w: upload %s declares no file %q", ErrInvalid, r.upload.ID, p)
			}
			up := r.upload.Files[i]
			if up.Transport == transportEngine && up.State != fileStored ||
				up.State == fileDeleted || up.State == fileStreaming {
				missing = append(missing, p)
				continue
			}
			upType, err := typeOf(p, up.ContentType) //nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
			if err != nil {
				return err
			}
			body, err := r.s.readBack(ctx, up)
			var gone *UploadMissing
			if errors.As(err, &gone) {
				missing = append(missing, p)
				continue
			}
			if err != nil {
				return err
			}
			e, err := manifest.NewEntry(p, upType.Served, up.object(), false)
			if err != nil {
				return classify(err)
			}
			f.typ, f.entry, f.hasObj = upType, e, true
			if upType.Text {
				f.text = body
			}
		case spec.Carry != "":
			carries = append(carries, spec.Carry)
			f.entry.Object.Hash = spec.Carry
			f.carried = true
		case spec.From != 0:
			v, ok := versions[spec.From]
			if !ok {
				if r.id.IsZero() {
					return fmt.Errorf("%w: %q carries from version %d of an artifact that has none",
						ErrInvalid, p, spec.From)
				}
				if v, err = r.s.reads.CarriedVersion(ctx, r.id, spec.From); err != nil {
					return err
				}
				versions[spec.From] = v
			}
			e, held := manifest.EntryAt(v.Manifest, p)
			if !held {
				return fmt.Errorf("%w: version %d holds no file %q to carry", ErrInvalid, spec.From, p)
			}
			e.Carried = true
			f.entry, f.hasObj, f.carried, f.script = e, true, true, e.Script
		case spec.Brand != "":
			if err := r.brandFile(ctx, f, spec.Brand); err != nil { //nolint:govet // shadow: scoped to this block; see .golangci.yml
				return err
			}
		default:
			inline += int64(len(spec.Inline))
			if inline > artifacts.MaxInlineBytes {
				return fmt.Errorf("%w: the call carries more than the %d inline bytes a tool call "+
					"may; write the files into the sandbox and publish them from there", ErrInvalid,
					artifacts.MaxInlineBytes)
			}
			if err := checkContent(p, typ, headOf(spec.Inline, typ.Text), int64(len(spec.Inline))); err != nil {
				return err
			}
			f.text, f.produced = spec.Inline, true
		}
		r.files[p] = f
	}
	if len(missing) > 0 {
		return &UploadMissing{Paths: missing}
	}
	if len(carries) == 0 {
		return nil
	}
	held, err := r.s.reads.HeldObjects(ctx, r.id, carries)
	if err != nil {
		return fmt.Errorf("artifactupload: read what artifact %s holds: %w", r.id, err)
	}
	var gone []string
	for _, f := range r.files {
		if !f.carried || f.hasObj {
			continue
		}
		obj, ok := held[f.entry.Object.Hash]
		if !ok {
			gone = append(gone, f.path)
			continue
		}
		// THE BASE'S OWN ENTRY FOR THE OBJECT, where it names one, keeps the
		// type it was published as (an `.mp4` of audio) and a page's policy.
		served, script := f.typ.Served, (*artifacts.ScriptPolicy)(nil)
		if base, ok := r.baseEntry(obj.Key); ok && base.Path != "" {
			if typ, err := mediatype.Resolve(f.path, base.ContentType); err == nil {
				served, f.typ = typ.Served, typ
			}
			script = base.Script
		}
		e, err := manifest.NewEntry(f.path, served, obj, true)
		if err != nil {
			return classify(err)
		}
		f.entry, f.hasObj, f.script = e, true, script
	}
	if len(gone) > 0 {
		slices.Sort(gone)
		return &artifactsdomain.CarriedObjectGone{Paths: gone}
	}
	return nil
}

// sourceEntry is the entry at p of a version this run carries from: the base,
// or a version a file was carried from by number. A copy of a CDN file a
// carried page references is found in the version the page came from.
func (r *run) sourceEntry(p string) (artifacts.Entry, bool) {
	if r.hasBase {
		if e, ok := manifest.EntryAt(r.base.Manifest, p); ok {
			return e, true
		}
	}
	for _, v := range r.versions {
		if e, ok := manifest.EntryAt(v.Manifest, p); ok {
			return e, true
		}
	}
	return artifacts.Entry{}, false
}

// baseEntry is the base version's entry naming an object, false where none
// does.
func (r *run) baseEntry(k objstore.Key) (artifacts.Entry, bool) {
	for _, e := range r.base.Manifest.Files {
		if e.Object.Key == k {
			return e, true
		}
	}
	return artifacts.Entry{}, false
}

// applyEdits applies the request's edits to the base version's files, read
// back verified and, for a page, in its author's source form.
func (r *run) applyEdits(ctx context.Context, list []edits.Edit, entry string) error {
	if len(list) == 0 {
		return nil
	}
	if !r.hasBase {
		return fmt.Errorf("%w: a new artifact has no base version to edit", ErrInvalid)
	}
	def := entry
	if def == "" {
		def = r.base.Manifest.Entry
	}
	normalized, err := edits.Normalize(list, def)
	if err != nil {
		return err
	}
	texts := map[string][]byte{}
	types := map[string]mediatype.Type{}
	for i, p := range edits.Paths(normalized) {
		clean, err := manifest.CleanPath(p) //nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
		if err != nil {
			return classify(err)
		}
		if clean != p {
			return fmt.Errorf("%w: edit %d names %q, whose stored form is %q", ErrInvalid, i, p, clean)
		}
		if r.files[p] != nil || r.removes[p] {
			return fmt.Errorf("%w: %q is edited and named by a file of the same publish; do one "+
				"or the other", ErrInvalid, p)
		}
		e, held := manifest.EntryAt(r.base.Manifest, p)
		if !held {
			continue // edits.Apply refuses it, naming the edit
		}
		typ, err := typeOf(p, e.ContentType)
		if err != nil {
			return err
		}
		if !typ.Text {
			return fmt.Errorf("%w: %q is a %s file, and only text is edited", ErrInvalid, p, typ.Essence())
		}
		body, err := readObject(ctx, r.s.objects, e.Object, true)
		if err != nil {
			return fmt.Errorf("artifactupload: read %q of version %d: %w", p, r.base.Number, err)
		}
		if typ.Essence() == "text/html" {
			body = lint.Source(body)
		}
		texts[p], types[p] = body, typ
	}
	out, err := edits.Apply(texts, normalized, func(p string) int64 { return textLimit(p, r.base.Manifest) })
	if err != nil {
		return err
	}
	for p, text := range out {
		r.files[p] = &pending{path: p, typ: types[p], text: text, produced: true}
	}
	return nil
}

// textLimit is the bound an edited file is held to: the entry's, or any text
// file's.
func textLimit(p string, m artifacts.Manifest) int64 {
	if p == m.Entry {
		return artifacts.MaxEntryBytes
	}
	return artifacts.MaxTextFileBytes
}

// keepBase adds, in patch mode, every base file the request neither names nor
// removes, carried: the pages among them are linted already, but their copies
// of CDN files are recomputed with the rest ([run.carryVendored]).
func (r *run) keepBase() error {
	for _, e := range r.base.Manifest.Files {
		if r.files[e.Path] != nil || r.removes[e.Path] || strings.HasPrefix(e.Path, VendorPrefix) {
			continue
		}
		typ, err := typeOf(e.Path, e.ContentType)
		if err != nil {
			return err
		}
		e.Carried = true
		r.files[e.Path] = &pending{path: e.Path, typ: typ, entry: e, hasObj: true, carried: true, script: e.Script}
	}
	return nil
}

// checkNewText refuses, for an agent, a credential in any new text the
// publish carries, and in any path it names.
func (r *run) checkNewText() error {
	kind := r.c.Authority.Actor.Kind
	for _, p := range r.sortedPaths() {
		f := r.files[p]
		if err := checkCredentials(kind, "the path "+p, []byte(p)); err != nil {
			return err
		}
		if f.carried || f.text == nil {
			continue
		}
		if err := checkCredentials(kind, p, f.text); err != nil {
			return err
		}
	}
	return nil
}

// sortedPaths is every named path, in bytewise order, so a refusal names the
// same file on every attempt.
func (r *run) sortedPaths() []string {
	out := make([]string, 0, len(r.files))
	for p := range r.files {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// lintFiles lints every page and stylesheet the publish brings new bytes for,
// and holds every new script to the import rule. Every file's refusals are
// gathered into one answer.
func (r *run) lintFiles(ctx context.Context) error {
	var refusals []lint.Finding
	hasWasm := false
	for p := range r.files {
		if strings.HasSuffix(strings.ToLower(p), ".wasm") {
			hasWasm = true
		}
	}
	for _, p := range r.sortedPaths() {
		f := r.files[p]
		if f.carried || f.text == nil {
			continue
		}
		opts := lint.Options{Hosts: r.s.hosts, Resolve: r.resolver(ctx, p, 0), HasWasm: hasWasm}
		var err error
		switch {
		case f.typ.Essence() == "text/html":
			var page lint.Page
			if page, err = lint.HTML(p, f.text, opts); err == nil {
				r.warnings = append(r.warnings, page.Warnings...)
				r.themes = append(r.themes, fileTheme{path: p, fresh: true,
					Theme: lint.ThemeOf(f.text, true)})
				policy := page.Policy
				f.script = &policy
				f.produce(page.Text)
			}
		case f.typ.Class == mediatype.ClassStyle:
			var (
				css      []byte
				warnings []lint.Finding
			)
			if css, warnings, err = lint.CSS(p, f.text, opts, nil); err == nil {
				r.warnings = append(r.warnings, warnings...)
				r.themes = append(r.themes, fileTheme{path: p, fresh: true,
					Theme: lint.ThemeOf(f.text, false)})
				f.produce(css)
			}
		case f.typ.Class == mediatype.ClassScript:
			for _, im := range lint.RemoteImports(lint.Imports(f.text)) {
				refusals = append(refusals, lint.Finding{Path: p, Line: im.Line, Code: lint.CodeRemoteImport,
					Message: fmt.Sprintf("the script imports %s, another origin, which a page loads at "+
						"view time; load it with a classic <script src> from an allowlisted CDN at an "+
						"exact version, or upload the module into the artifact", im.Specifier)})
			}
		}
		var refusal *lint.Refusal
		switch {
		case errors.As(err, &refusal):
			refusals = append(refusals, refusal.Findings...)
		case err != nil:
			return err
		}
	}
	if len(refusals) > 0 {
		return &lint.Refusal{Findings: refusals}
	}
	return nil
}

// produce records the bytes a file will hold: new bytes to store where they
// differ from the object it arrived as.
func (f *pending) produce(out []byte) {
	if f.hasObj && bytes.Equal(out, f.text) {
		return
	}
	f.text, f.produced, f.hasObj = out, true, false
}

// carryVendored completes the version's copies of CDN files: every copy a page
// or stylesheet of the version references (one it brings new bytes for, one it
// carries) is carried from the base version where this publish did not copy it
// again, and a base copy nothing references any more is dropped.
func (r *run) carryVendored(ctx context.Context) error {
	type ref struct {
		path, from string
		// fresh is a reference a file this publish brings new bytes for
		// makes: one the version must hold.
		fresh bool
	}
	queue := []ref{}
	for _, p := range r.sortedPaths() {
		f := r.files[p]
		isHTML := f.typ.Essence() == "text/html"
		isCSS := f.typ.Class == mediatype.ClassStyle
		if (!isHTML && !isCSS) || strings.HasPrefix(p, VendorPrefix) {
			continue
		}
		body, fresh := f.text, !f.carried && f.text != nil
		if !fresh {
			read, err := readObject(ctx, r.s.objects, f.entry.Object, true)
			if err != nil {
				return fmt.Errorf("artifactupload: read carried %q: %w", p, err)
			}
			body = read
			r.themes = append(r.themes, fileTheme{path: p, Theme: lint.ThemeOf(body, isHTML)})
			if isHTML && f.script == nil {
				policy, err := lint.Stored(p, body, lint.Options{Hosts: r.s.hosts})
				if err != nil {
					return fmt.Errorf("artifactupload: carried %q: %w", p, err)
				}
				f.script = &policy
			}
		}
		for _, local := range lint.LocalRefs(p, body, isHTML) {
			if strings.HasPrefix(local, VendorPrefix) {
				queue = append(queue, ref{path: local, from: p, fresh: fresh})
			}
		}
	}
	var missing []lint.Finding
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		p := next.path
		if r.files[p] != nil {
			r.vendored[p] = true
			continue
		}
		e, held := r.sourceEntry(p)
		if !held {
			// A COPY THE VERSION DOES NOT HOLD, named by bytes this publish
			// brings: an author pointing at the engine's folder by hand,
			// or an edit that changed a copy's path. A page carried as it
			// was is not refused for what it already referenced.
			if next.fresh {
				missing = append(missing, lint.Finding{Path: next.from, Code: lint.CodeVendorFailed,
					Message: fmt.Sprintf("the file references %s, a copy of a CDN file this version "+
						"does not hold; reference the CDN file's own URL and the engine copies it in", p)})
			}
			continue
		}
		if r.vendored[p] {
			continue
		}
		r.vendored[p] = true
		typ, err := typeOf(p, e.ContentType)
		if err != nil {
			return err
		}
		e.Carried = true
		r.files[p] = &pending{path: p, typ: typ, entry: e, hasObj: true, carried: true}
		if typ.Class == mediatype.ClassStyle {
			body, err := readObject(ctx, r.s.objects, e.Object, true)
			if err != nil {
				return fmt.Errorf("artifactupload: read carried %q: %w", p, err)
			}
			for _, local := range lint.LocalRefs(p, body, false) {
				if strings.HasPrefix(local, VendorPrefix) {
					queue = append(queue, ref{path: local, from: p})
				}
			}
		}
	}
	if len(missing) > 0 {
		return &lint.Refusal{Findings: missing}
	}
	if r.hasBase {
		for _, e := range r.base.Manifest.Files {
			if strings.HasPrefix(e.Path, VendorPrefix) && !r.vendored[e.Path] && r.files[e.Path] == nil {
				r.removes[e.Path] = true
			}
		}
	}
	return nil
}

// resolver is the linter's resolver for references in the file at from:
// each allowlisted CDN file copied into the version under [VendorPrefix] and
// answered as a path relative to from's directory.
func (r *run) resolver(ctx context.Context, from string, depth int) func(lint.Ref) (string, error) {
	if r.s.vendor == nil {
		return nil
	}
	return func(ref lint.Ref) (string, error) {
		local, err := vendorPath(ref)
		if err != nil {
			return "", err
		}
		if !r.vendored[local] && !r.dry {
			if err := r.vendorFile(ctx, ref, local, depth); err != nil {
				return "", err
			}
		}
		return relativePath(path.Dir(from), local), nil
	}
}

// maxVendorDepth bounds how deep a copied stylesheet's own references are
// followed: a page's stylesheet, the stylesheet it imports, and the fonts
// that one names.
const maxVendorDepth = 3

// vendorFile copies one CDN file into the version at local.
func (r *run) vendorFile(ctx context.Context, ref lint.Ref, local string, depth int) error {
	if depth >= maxVendorDepth {
		return fmt.Errorf("the file is %d stylesheets deep, and copying follows at most %d", depth, maxVendorDepth)
	}
	host := strings.ToLower(ref.URL.Hostname())
	immutable := ref.Kind != lint.RefStylesheet || host != "fonts.googleapis.com"
	got, err := r.s.vendor.Fetch(ctx, vendorRequest(ref, immutable))
	if err != nil {
		return err
	}
	typ, err := typeOf(local, "")
	if err != nil {
		return err
	}
	body := got.Body
	switch ref.Kind {
	case lint.RefModule:
		if imports := lint.Imports(body); len(imports) > 0 {
			return fmt.Errorf("the module imports %q; copying a module graph is a bundler's job, so "+
				"load the library's classic build, or upload the module and what it imports",
				imports[0].Specifier)
		}
	case lint.RefStylesheet:
		var warnings []lint.Finding
		body, warnings, err = lint.CSS(local, body,
			lint.Options{Hosts: r.s.hosts, Resolve: r.resolver(ctx, local, depth+1)}, ref.URL)
		if err != nil {
			return err
		}
		r.warnings = append(r.warnings, warnings...)
	}
	if err := checkContent(local, typ, headOf(body, typ.Text), int64(len(body))); err != nil {
		return err
	}
	r.vendored[local] = true
	r.files[local] = &pending{path: local, typ: typ, text: body, produced: true}
	return nil
}
