package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/companyexport"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/platformmail"
)

// The company's exports (internal/companyexport): whatever runs the engine
// asks for one through the operate grant and reads where it stands, and the
// person it mails the link to fetches the archive through the link alone.

// companyExports is the company's exports, as the API serves them.
type companyExports interface {
	Start(ctx context.Context, by, mailTo string) (coord.CompanyExport, error)
	StartFor(ctx context.Context, personID string) (coord.CompanyExport, error)
	LinkOf(e coord.CompanyExport) (string, error)
	List(ctx context.Context) ([]coord.CompanyExport, error)
	Find(ctx context.Context, id uuid.UUID) (coord.CompanyExport, error)
	Admit(ctx context.Context, id uuid.UUID, secret string) (coord.CompanyExport, error)
	Open(ctx context.Context, id uuid.UUID, secret string) (companyexport.Download, error)
	// Mails reports whether this node mails a ready export's link.
	Mails() bool
}

// maxOperateExportBody bounds an operate start's body: one address.
const maxOperateExportBody = 1 << 10

// OperateExport is one export as the operate surface answers it: where it
// stands, never its link, which only its recipient is sent.
type OperateExport struct {
	ID          uuid.UUID  `json:"id"`
	State       string     `json:"state"`
	Failure     string     `json:"failure,omitempty"`
	RequestedAt time.Time  `json:"requested_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	SizeBytes   int64      `json:"size_bytes"`
}

// exportState is the state an export answers: an ended one past its expiry
// is `expired` until the sweep forgets it.
func exportState(e coord.CompanyExport, now time.Time) string {
	if e.State != coord.CompanyExportBuilding && !now.Before(e.ExpiresAt) {
		return "expired"
	}
	return string(e.State)
}

func operateExportOf(e coord.CompanyExport, now time.Time) OperateExport {
	out := OperateExport{ID: e.ID, State: exportState(e, now), Failure: e.Failure,
		RequestedAt: e.RequestedAt.UTC(), SizeBytes: e.Size()}
	if !e.EndedAt.IsZero() {
		ended, expires := e.EndedAt.UTC(), e.ExpiresAt.UTC()
		out.EndedAt, out.ExpiresAt = &ended, &expires
	}
	return out
}

// exportsUnavailable refuses an export on a node that cannot make one.
func exportsUnavailable(w http.ResponseWriter, detail string) {
	httpjson.FailWith(w, http.StatusConflict, httpjson.CodeExportsUnavailable,
		map[string]string{"detail": detail})
}

// serveOperateStartExport is `POST /operate/v1/exports`: an export whose link
// is mailed to `mail_to`, the person who asked. The link is never answered:
// the operate surface reads no content and hands out no way to it.
func (a *App) serveOperateStartExport(w http.ResponseWriter, r *http.Request) {
	if a.exports == nil {
		exportsUnavailable(w, "This node makes no exports: set api.external_url, and run it with "+
			"the object store.")
		return
	}
	if !a.exports.Mails() {
		exportsUnavailable(w, "An export asked for through the operate grant is mailed to the "+
			"person who asked, and this node sets no platform_mail to mail it by.")
		return
	}
	raw, err := httpjson.ReadBody(w, r, maxOperateExportBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var asked struct {
		MailTo string `json:"mail_to"`
	}
	if err = httpjson.DecodeStrict(raw, &asked); err != nil || platformmail.CheckAddress(asked.MailTo) != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalid, map[string]string{
			"detail": "Send {\"mail_to\": \"<address>\"}: one bare address of the person the link is for."})
		return
	}
	e, err := a.exports.Start(r.Context(), coord.CompanyExportByOperate, asked.MailTo)
	switch {
	case errors.Is(err, companyexport.ErrRunning):
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeExportRunning,
			httpjson.Detail{"export": operateExportOf(e, a.now())})
		a.auditOperate(r, "export", types.AuditRefused, 0)
		return
	case errors.Is(err, companyexport.ErrNotYet):
		exportsUnavailable(w, strings.TrimPrefix(err.Error(), companyexport.ErrNotYet.Error()+": "))
		return
	case err != nil:
		writeQueryError(w, r, "operate export", err)
		return
	}
	a.auditOperate(r, "export", types.AuditApplied, 0)
	writeJSON(w, http.StatusAccepted, operateExportOf(e, a.now()))
}

// serveOperateExports is `GET /operate/v1/exports`: every export kept, oldest
// first.
func (a *App) serveOperateExports(w http.ResponseWriter, r *http.Request) {
	out := []OperateExport{}
	if a.exports != nil {
		all, err := a.exports.List(r.Context())
		if err != nil {
			writeQueryError(w, r, "operate exports", err)
			return
		}
		for _, e := range all {
			out = append(out, operateExportOf(e, a.now()))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"exports": out})
}

// serveOperateExport is `GET /operate/v1/exports/{id}`.
func (a *App) serveOperateExport(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || a.exports == nil {
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
		return
	}
	e, err := a.exports.Find(r.Context(), id)
	switch {
	case errors.Is(err, companyexport.ErrNotFound):
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
	case err != nil:
		writeQueryError(w, r, "operate export", err)
	default:
		writeJSON(w, http.StatusOK, operateExportOf(e, a.now()))
	}
}

// The dashboard's half: an administrator asks for an export in Settings and
// follows it. Mounted beside the deployment's other controls
// ([App.deploymentRoutes]), so it takes `admin` and a recent proof to start
// one, as a backup does: an archive of everything the company holds.

// ExportRow is one export as an administrator reads it: where it stands,
// whether they asked for it, and, where this deployment mails no link, the
// link itself, to the one who asked once the archive is ready.
type ExportRow struct {
	OperateExport
	Yours bool   `json:"yours"`
	Link  string `json:"link,omitempty"`
}

// ExportsAnswer is `GET /exports`: every export kept, oldest first, and
// whether a ready one's link is mailed to whoever asked.
type ExportsAnswer struct {
	Exports []ExportRow `json:"exports"`
	Mailed  bool        `json:"mailed"`
}

// mountExports mounts the dashboard's export routes through mount.
func (a *App) mountExports(mount func(string, authz.Effect, http.HandlerFunc)) {
	mount("GET /exports", "", a.serveExports)
	mount("POST /exports", authz.EffectCreates, a.serveStartExportFor)
}

// asker is the person a request acts as, where it acts as one: an export is
// a person's, whose link only they are shown or mailed.
func asker(p iam.Principal) (string, bool) {
	if p.Kind != iam.KindPerson || p.ID == uuid.Nil {
		return "", false
	}
	return p.ID.String(), true
}

// exportRowOf is e as person reads it.
func (a *App) exportRowOf(e coord.CompanyExport, person string) ExportRow {
	row := ExportRow{OperateExport: operateExportOf(e, a.now()), Yours: e.By == person}
	if row.Yours && row.State == string(coord.CompanyExportReady) && !a.exports.Mails() {
		link, err := a.exports.LinkOf(e)
		if err != nil {
			log.Warn("company_export_link_unread", "export", e.ID, "error", err.Error())
		}
		row.Link = link
	}
	return row
}

// serveExports is `GET /exports`.
func (a *App) serveExports(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	out := ExportsAnswer{Exports: []ExportRow{}}
	if a.exports != nil {
		person, _ := asker(p)
		all, err := a.exports.List(r.Context())
		if err != nil {
			writeQueryError(w, r, "company exports", err)
			return
		}
		for _, e := range all {
			out.Exports = append(out.Exports, a.exportRowOf(e, person))
		}
		out.Mailed = a.exports.Mails()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// serveStartExportFor is `POST /exports`: an export asked for by the person
// signed in, mailed to their own address or shown to them alone.
func (a *App) serveStartExportFor(w http.ResponseWriter, r *http.Request) {
	if a.exports == nil {
		exportsUnavailable(w, "This node makes no exports: set api.external_url, and run it with "+
			"the object store.")
		return
	}
	p, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	person, ok := asker(p)
	if !ok {
		httpjson.FailWith(w, http.StatusForbidden, httpjson.CodeForbidden, map[string]string{
			"detail": "An export is asked for by a person, whose link only they receive. Sign in " +
				"as yourself to ask for one."})
		return
	}
	e, err := a.exports.StartFor(r.Context(), person)
	switch {
	case errors.Is(err, companyexport.ErrRunning):
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeExportRunning,
			httpjson.Detail{"export": a.exportRowOf(e, person)})
		return
	case errors.Is(err, companyexport.ErrNotYet):
		exportsUnavailable(w, strings.TrimPrefix(err.Error(), companyexport.ErrNotYet.Error()+": "))
		return
	case err != nil:
		writeQueryError(w, r, "company export", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, a.exportRowOf(e, person))
}
