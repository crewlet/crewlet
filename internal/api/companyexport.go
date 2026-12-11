package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/companyexport"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/store"
)

// The company's exports (internal/companyexport): whatever runs the engine
// asks for one through the operate grant and reads where it stands, and the
// person it mails the link to fetches the archive through the link alone.

// companyExports is the company's exports, as the API serves them.
type companyExports interface {
	Start(ctx context.Context, by, mailTo string) (coord.CompanyExport, error)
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
// is mailed to `mail_to`, which must be an active administrator's address in
// the company's identity directory, since the archive is the company's work
// and the operate grant reads none of it. The link is never answered, and the
// audit names the administrator by id, never the address.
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
	person, err := a.operate.People.PersonByAddress(r.Context(), asked.MailTo)
	if errors.Is(err, store.ErrNoEstate) {
		err = fmt.Errorf("%w: %w", queries.ErrUnavailable, err)
	}
	if err != nil {
		writeQueryError(w, r, "operate export", queries.ClassifyFailure(err))
		return
	}
	if !exportRecipient(person) {
		httpjson.FailWith(w, http.StatusUnprocessableEntity, httpjson.CodeExportRecipientNotAdmin,
			map[string]string{"detail": "mail_to is not the address of an active person who holds admin " +
				"in this company's identity directory."})
		a.auditOperate(r, "export", types.AuditRefused, 0)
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
	a.auditOperateRecord(r, types.OperatorActed{Tool: "export", Outcome: types.AuditApplied, Recipient: person.ID})
	writeJSON(w, http.StatusAccepted, operateExportOf(e, a.now()))
}

// exportRecipient reports whether an operate export's link may go to person:
// an active person, never a machine, who holds admin.
func exportRecipient(person iamdomain.Sighting) bool {
	return person.ID != "" && person.Kind == iam.KindPerson && person.Stage == iam.StageActive &&
		slices.Contains(person.Grants, iam.GrantAdmin)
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
