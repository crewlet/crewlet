// Package exportlink serves a company export's link (internal/companyexport):
// its status read and its archive, to whoever holds the link, which is the
// credential. It reads input nobody has authenticated, so it is a package of
// its own that issuereport.BeforeAuthentication names: a panic here is
// reported by its site alone.
//
// THE SECRET NEVER RIDES A URL: the link carries it in the fragment, the
// dashboard's export screen sends it in [SecretHeader] to the status read
// and as the form field `secret` to the archive's POST, which a browser saves
// as a file while it streams. A wrong secret answers as an absent export does,
// so a guess learns nothing.
package exportlink

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/paced"
	"github.com/crewlet/crewlet/internal/companyexport"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("api.exportlink")

// SecretHeader carries an export link's secret to its status read, which is
// a GET and has no body; never the query string, which every access log
// records.
const SecretHeader = "X-Crewlet-Export-Secret"

// The link's two routes: where the export stands, and the archive.
const (
	PatternView  = "GET " + auth.ExportPrefix + "{id}"
	PatternFetch = "POST " + auth.ExportPrefix + "{id}"
)

// maxFetchBody bounds the fetch's form: one secret.
const maxFetchBody = 1 << 10

// Exports is the company's exports, as a link opens them.
type Exports interface {
	Admit(ctx context.Context, id uuid.UUID, secret string) (coord.CompanyExport, error)
	Open(ctx context.Context, id uuid.UUID, secret string) (companyexport.Download, error)
}

// View is what an export's link shows before its archive is fetched.
type View struct {
	ID        uuid.UUID `json:"id"`
	State     string    `json:"state"`
	SizeBytes int64     `json:"size_bytes"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Service serves the link over exports; nil exports, on a node that makes
// none, answers every link as opening nothing.
type Service struct {
	Exports Exports
	// PaceClock is the clock the archive's download is paced on
	// ([paced.Pace]); nil takes time.Now, never a UTC conversion, which drops
	// the monotonic reading.
	PaceClock func() time.Time
}

// Mount mounts the link's two routes.
func (s Service) Mount(mux interface{ Handle(string, http.Handler) }) {
	mux.Handle(PatternView, http.HandlerFunc(s.view))
	mux.Handle(PatternFetch, http.HandlerFunc(s.fetch))
}

// refuse answers what a link cannot open, worded for the person following it.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, companyexport.ErrNotFound):
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound, map[string]string{
			"detail": "This link opens no export. Check that it was copied whole."})
	case errors.Is(err, companyexport.ErrExpired):
		httpjson.Fail(w, http.StatusGone, httpjson.CodeExportExpired)
	case errors.Is(err, companyexport.ErrNotReady):
		httpjson.Fail(w, http.StatusConflict, httpjson.CodeExportNotReady)
	default:
		log.WarnContext(r.Context(), "export_link_unread", "error", err.Error())
		httpjson.Fail(w, http.StatusServiceUnavailable, httpjson.CodeUnavailable)
	}
}

// export is the id the path names, where a secret was presented at all.
func (s Service) export(w http.ResponseWriter, r *http.Request, secret string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || s.Exports == nil || secret == "" {
		refuse(w, r, companyexport.ErrNotFound)
		return uuid.Nil, false
	}
	return id, true
}

// view is `GET /export/{id}`, the secret in [SecretHeader].
func (s Service) view(w http.ResponseWriter, r *http.Request) {
	secret := r.Header.Get(SecretHeader)
	id, ok := s.export(w, r, secret)
	if !ok {
		return
	}
	e, err := s.Exports.Admit(r.Context(), id, secret)
	if err != nil {
		refuse(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpjson.Write(w, http.StatusOK, View{ID: e.ID, State: string(e.State), SizeBytes: e.Size(),
		ExpiresAt: e.ExpiresAt.UTC()})
}

// fetch is `POST /export/{id}`, the secret the form field `secret`: the
// archive, streamed from its parts.
func (s Service) fetch(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFetchBody)
	secret := r.PostFormValue("secret")
	id, ok := s.export(w, r, secret)
	if !ok {
		return
	}
	d, err := s.Exports.Open(r.Context(), id, secret)
	if err != nil {
		refuse(w, r, err)
		return
	}
	defer func() { _ = d.Body.Close() }()
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", d.Name))
	h.Set("Content-Length", strconv.FormatInt(d.Size, 10))
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	now := s.PaceClock
	if now == nil {
		now = time.Now
	}
	// PACED, as every body this server streams (the server sets no write
	// timeout), and a failed copy ABORTS the response: the status is sent, so
	// a body short of its Content-Length is the one honest signal left.
	if err := paced.Send(w, d.Body, now); err != nil {
		log.WarnContext(r.Context(), "export_fetch_cut", "export", id, "error", err.Error())
		panic(http.ErrAbortHandler)
	}
}
