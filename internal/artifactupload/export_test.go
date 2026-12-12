package artifactupload

import (
	"context"
	"encoding/json"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
)

// HeldBytes is every byte the reservation ledger holds on s's fleet clock.
func HeldBytes(ctx context.Context, s *Service) (int64, error) {
	raw, _, err := s.res.UploadLedger(ctx)
	if err != nil || raw == nil {
		return 0, err
	}
	var l ledger
	if err := json.Unmarshal(raw, &l); err != nil {
		return 0, err
	}
	return l.totals("", s.fleet).companyBytes, nil
}

// UploadState is how far an upload got, by its record: its state and each
// file's.
func UploadState(ctx context.Context, s *Service, upload string) (string, map[string]string, error) {
	r, _, err := s.readRecord(ctx, upload)
	if err != nil || r == nil {
		return "", nil, err
	}
	files := map[string]string{}
	for _, f := range r.Files {
		files[f.Path] = string(f.State)
	}
	return string(r.State), files, nil
}

// UploadKey is the key an upload minted for one of its files.
func UploadKey(ctx context.Context, s *Service, upload, path string) (string, error) {
	r, _, err := s.readRecord(ctx, upload)
	if err != nil || r == nil {
		return "", err
	}
	if i := r.fileAt(path); i >= 0 {
		return r.Files[i].Key.String(), nil
	}
	return "", nil
}

// Signed reports whether a binary type has a signature its bytes are held to.
func Signed(essence string) bool {
	_, ok := signatures[essence]
	return ok
}

// ClaimUpload claims req's upload for a finalize as req's operation under c's
// key, as a publish's first steps do, and leaves it as a run whose node died
// does: its lease held, never renewed nor given back.
func ClaimUpload(ctx context.Context, s *Service, c artifactsdomain.Call, req PublishRequest) error {
	r, err := heldRun(ctx, s, c, req)
	if err != nil {
		return err
	}
	_, _, err = r.claimUpload(ctx, req.Upload, purposePublish)
	return err
}

// HoldPublishLease takes the finalize lease of the record req's publish under
// c's key runs on (its upload, or its own reservation) and keeps it as a run
// whose node died after it answered does: held, never renewed nor given back.
func HoldPublishLease(ctx context.Context, s *Service, c artifactsdomain.Call, req PublishRequest) error {
	_, err := heldRun(ctx, s, c, req)
	return err
}

// heldRun is a run of req's operation under c's key holding the finalize lease
// of its record, the renewals ended and the lease never given back.
func heldRun(ctx context.Context, s *Service, c artifactsdomain.Call, req PublishRequest) (*run, error) {
	digest, err := askedOfPublish(req)
	if err != nil {
		return nil, err
	}
	principal, err := principalOf(c)
	if err != nil {
		return nil, err
	}
	r := &run{s: s, c: c, op: operationOf(c, digest), claim: claimant{Run: "a-run whose node died"},
		principal: principal, id: req.Artifact}
	record := req.Upload
	if record == "" {
		record = stageID(r.principal, r.op, req.Artifact.String())
	}
	if err := r.holdRecord(ctx, record, s.stillRunning(record)); err != nil {
		return nil, err
	}
	r.lease.end()
	<-r.lease.done
	return r, nil
}

// PublishStage is the reservation req's publish under c's key keeps for the
// objects it stores itself.
func PublishStage(c artifactsdomain.Call, req PublishRequest) (string, error) {
	digest, err := askedOfPublish(req)
	if err != nil {
		return "", err
	}
	principal, err := principalOf(c)
	if err != nil {
		return "", err
	}
	return stageID(principal, operationOf(c, digest), req.Artifact.String()), nil
}

// Brings is [run.brings] over a version whose files are new (true) or carried
// (false) from the version before.
func Brings(files map[string]bool, path string) bool {
	r := &run{files: map[string]*pending{}}
	for p, isNew := range files {
		r.files[p] = &pending{path: p, carried: !isNew}
	}
	return r.brings(path)
}

// ReasonOf is the refusals counter's reason for err.
func ReasonOf(err error) string { return reasonOf(err) }

// Refused is [refused]: whether err is a definite refusal.
func Refused(err error) bool { return refused(err) }

// UploadFiles is every file an upload's record holds, as `transport:state`,
// and each one's recorded content type by path.
func UploadFiles(ctx context.Context, s *Service, upload string) ([]string, map[string]string, error) {
	r, _, err := s.readRecord(ctx, upload)
	if err != nil || r == nil {
		return nil, nil, err
	}
	var files []string
	types := map[string]string{}
	for _, f := range r.Files {
		files = append(files, string(f.Transport)+":"+string(f.State))
		types[f.Path] = f.ContentType
	}
	return files, types, nil
}
