package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/exportlink"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/companyexport"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/secrets"
)

// exportMail records the links an exporter mails.
type exportMail struct {
	mu   sync.Mutex
	sent []platformmail.ExportReady
}

func (m *exportMail) QueueExportReady(_ context.Context, e platformmail.ExportReady) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, e)
	return nil
}

// exportWorld is an operate world whose node makes exports.
type exportWorld struct {
	operateWorld
	exports *companyexport.Exporter
	mail    *exportMail
	clock   *exportClock
}

type exportClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *exportClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }

// oneSection is an archive of one file.
type oneSection struct{}

func (oneSection) Name() string { return "company" }
func (oneSection) Entries(_ context.Context, emit func(companyexport.Entry) error) error {
	return emit(companyexport.Entry{Path: "company.yaml", Open: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("name: Acme\n")), nil
	}})
}

func newExportWorld(t *testing.T, mails bool) exportWorld {
	t.Helper()
	x, mail, clk := newExporter(t, mails)
	w := exportWorld{operateWorld: newOperateWorld(t, api.Options{Exports: x}), exports: x, mail: mail, clock: clk}
	w.people.byAddress = map[string]iamdomain.Sighting{"ada@example.com": adminAda}
	return w
}

// newExporter is an exporter over its own records, store and clock, mailing
// through its recorder where mails is set.
func newExporter(t *testing.T, mails bool) (*companyexport.Exporter, *exportMail, *exportClock) {
	t.Helper()
	clk := &exportClock{at: time.Now().UTC()}
	store, err := objstore.NewStoreAt(memobj.NewAt(clk.now), clk.now)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1",
		Keys: map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	mail := &exportMail{}
	o := companyexport.Options{Exports: coordmemory.NewFleet(), Objects: store, Cipher: cipher,
		Company: func() string { return "Acme" }, ExternalURL: "https://acme.example.com", Node: "node-a",
		Now: clk.now, Sections: func() []companyexport.Section { return []companyexport.Section{oneSection{}} }}
	if mails {
		o.Mail, o.Recipients = mail, heldAddresses{adminAda.ID: "ada@example.com"}
	}
	x, err := companyexport.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return x, mail, clk
}

// heldAddresses is the address the directory holds for each person an
// export's link may go to.
type heldAddresses map[string]string

func (h heldAddresses) ExportRecipient(_ context.Context, person string) (string, error) {
	if a, ok := h[person]; ok {
		return a, nil
	}
	return "", companyexport.ErrNotRecipient
}

// adminAda is the company's administrator whose address an export names.
var adminAda = iamdomain.Sighting{ID: "p-ada", Kind: iam.KindPerson, Stage: iam.StageActive,
	Grants: []iam.Grant{iam.GrantAdmin}}

func (w exportWorld) send(t *testing.T, method, path, body string, header http.Header) operateCall {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	w.app.ServeHTTP(rec, req)
	return operateCall{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

func (w exportWorld) start(t *testing.T) operateCall {
	t.Helper()
	return w.send(t, http.MethodPost, "/operate/v1/exports", `{"mail_to":"ada@example.com"}`,
		http.Header{"Authorization": {"Bearer " + operateCredential}, "Content-Type": {"application/json"}})
}

// THE HOST ASKS FOR AN EXPORT AND READS WHERE IT STANDS, never its link: the
// link goes to the person who asked, by mail, and a second start while one
// builds is refused naming it.
func TestTheHostAsksForAnExportAndNeverSeesItsLink(t *testing.T) {
	t.Parallel()
	w := newExportWorld(t, true)
	got := w.start(t)
	if got.status != http.StatusAccepted {
		t.Fatalf("start answered %d: %s", got.status, got.body)
	}
	var started api.OperateExport
	if err := json.Unmarshal([]byte(got.body), &started); err != nil || started.State != "building" {
		t.Fatalf("start = %s, %v", got.body, err)
	}
	if again := w.start(t); again.status != http.StatusConflict || !strings.Contains(again.body, "export_running") ||
		!strings.Contains(again.body, started.ID.String()) {
		t.Errorf("a second start = %d %s; want 409 export_running naming the first", again.status, again.body)
	}
	w.exports.Pass(t.Context())
	read := do(t, w.app, http.MethodGet, "/operate/v1/exports/"+started.ID.String(), operateCredential)
	if read.status != http.StatusOK || !strings.Contains(read.body, `"state":"ready"`) {
		t.Fatalf("the status read = %d %s", read.status, read.body)
	}
	if len(w.mail.sent) != 1 || w.mail.sent[0].To != "ada@example.com" {
		t.Fatalf("mailed %+v; want the link to the person who asked", w.mail.sent)
	}
	_, secret, _ := strings.Cut(w.mail.sent[0].Link, ".")
	list := do(t, w.app, http.MethodGet, "/operate/v1/exports", operateCredential)
	for _, answer := range []string{got.body, read.body, list.body} {
		if strings.Contains(answer, secret) || strings.Contains(answer, "ada@example.com") {
			t.Errorf("an operate answer carries the link or the address: %s", answer)
		}
	}
}

// AN OPERATE EXPORT GOES ONLY TO AN ACTIVE ADMINISTRATOR: the operate grant
// reads none of the company's work, so it may send the archive's link only to
// a person who may read all of it. Every other address is refused and starts
// nothing; an administrator's is taken, and the audit names them by id.
//
// Mutation: check only that mail_to is an address, and every case starts.
func TestAnOperateExportGoesOnlyToAnActiveAdministrator(t *testing.T) {
	t.Parallel()
	w := newExportWorld(t, true)
	member := adminAda
	member.ID, member.Grants = "p-bob", nil
	removed := adminAda
	removed.ID, removed.Stage = "p-cy", iam.StageRetired
	machine := adminAda
	machine.ID, machine.Kind = "p-bot", iam.KindMachine
	w.people.byAddress["bob@example.com"] = member
	w.people.byAddress["cy@example.com"] = removed
	w.people.byAddress["bot@example.com"] = machine
	asJSON := http.Header{"Authorization": {"Bearer " + operateCredential}, "Content-Type": {"application/json"}}
	for _, address := range []string{"nobody@example.com", "bob@example.com", "cy@example.com", "bot@example.com"} {
		got := w.send(t, http.MethodPost, "/operate/v1/exports", `{"mail_to":"`+address+`"}`, asJSON)
		if got.status != http.StatusUnprocessableEntity || !strings.Contains(got.body, "export_recipient_not_admin") {
			t.Errorf("an export to %s = %d %s; want 422 export_recipient_not_admin", address, got.status, got.body)
		}
	}
	if all, _ := w.exports.List(t.Context()); len(all) != 0 {
		t.Fatalf("a refused recipient started %+v", all)
	}
	if got := w.start(t); got.status != http.StatusAccepted {
		t.Fatalf("an export to the administrator = %d %s", got.status, got.body)
	}
	var applied []types.OperatorActed
	for _, rec := range w.audit.acted() {
		if rec.Tool == "export" && rec.Outcome == types.AuditApplied {
			applied = append(applied, rec)
		}
	}
	if len(applied) != 1 || applied[0].Recipient != adminAda.ID {
		t.Errorf("the start's audit = %+v; want one applied export naming %s", applied, adminAda.ID)
	}
}

// THE LINK GOES TO THE ADDRESS THE DIRECTORY HOLDS, never the request's own
// spelling: an address the directory matches (case, a +tag) names the
// administrator, and the mail goes where the directory says they read.
//
// Mutation: mail the request's mail_to, and the link goes to the +tag.
func TestTheLinkGoesToTheAddressTheDirectoryHolds(t *testing.T) {
	t.Parallel()
	w := newExportWorld(t, true)
	asJSON := http.Header{"Authorization": {"Bearer " + operateCredential}, "Content-Type": {"application/json"}}
	if got := w.send(t, http.MethodPost, "/operate/v1/exports", `{"mail_to":"Ada+exports@Example.com"}`,
		asJSON); got.status != http.StatusAccepted {
		t.Fatalf("a start naming the administrator's tagged address = %d %s", got.status, got.body)
	}
	w.exports.Pass(t.Context())
	if len(w.mail.sent) != 1 || w.mail.sent[0].To != "ada@example.com" {
		t.Errorf("mailed %+v; want the link at the address the directory holds", w.mail.sent)
	}
}

// WITHOUT A MAIL HOOK THE HOST CANNOT ASK: the link would have nowhere to go.
func TestAnOperateExportNeedsPlatformMail(t *testing.T) {
	t.Parallel()
	w := newExportWorld(t, false)
	if got := w.start(t); got.status != http.StatusConflict || !strings.Contains(got.body, "exports_unavailable") {
		t.Errorf("a start with no mail hook = %d %s; want 409 exports_unavailable", got.status, got.body)
	}
}

// THE LINK OPENS ITS ARCHIVE AND NOTHING ELSE: its status with the secret in
// a header, the archive with it in a form; a wrong secret is an absent
// export, and an expired link answers 410.
func TestTheLinkOpensItsArchive(t *testing.T) {
	t.Parallel()
	w := newExportWorld(t, true)
	if got := w.start(t); got.status != http.StatusAccepted {
		t.Fatalf("start: %d %s", got.status, got.body)
	}
	w.exports.Pass(t.Context())
	idAndSecret := strings.TrimPrefix(w.mail.sent[0].Link, "https://acme.example.com"+companyexport.LinkRoute)
	id, secret, _ := strings.Cut(idAndSecret, ".")
	path := "/export/" + id

	view := w.send(t, http.MethodGet, path, "", http.Header{exportlink.SecretHeader: {secret}})
	if view.status != http.StatusOK || !strings.Contains(view.body, `"state":"ready"`) ||
		view.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("the link's status = %d %s", view.status, view.body)
	}
	form := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	fetch := w.send(t, http.MethodPost, path, url.Values{"secret": {secret}}.Encode(), form)
	if fetch.status != http.StatusOK || fetch.header.Get("Content-Type") != "application/zip" ||
		!strings.HasPrefix(fetch.header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("the fetch = %d %v", fetch.status, fetch.header)
	}
	z, err := zip.NewReader(strings.NewReader(fetch.body), int64(len(fetch.body)))
	if err != nil || len(z.File) != 2 || z.File[0].Name != "company/company.yaml" {
		t.Fatalf("the archive fetched is not the export's: %v", err)
	}
	if wrong := w.send(t, http.MethodPost, path, url.Values{"secret": {secret + "x"}}.Encode(), form); wrong.status !=
		http.StatusNotFound {
		t.Errorf("a wrong secret = %d %s; want 404", wrong.status, wrong.body)
	}
	if none := w.send(t, http.MethodGet, "/export/"+uuid.NewString(), "", http.Header{exportlink.SecretHeader: {secret}}); none.status != http.StatusNotFound {
		t.Errorf("another export's id with this secret = %d; want 404", none.status)
	}
	w.clock.mu.Lock()
	w.clock.at = w.clock.at.Add(companyexport.Lifetime)
	w.clock.mu.Unlock()
	if expired := w.send(t, http.MethodGet, path, "", http.Header{exportlink.SecretHeader: {secret}}); expired.status != http.StatusGone ||
		!strings.Contains(expired.body, "export_expired") {
		t.Errorf("an expired link = %d %s; want 410 export_expired", expired.status, expired.body)
	}
}

// A START NAMES ONE BARE ADDRESS: anything else in mail_to, or no mail_to, or
// a field beside it, is refused as invalid and starts nothing.
func TestAStartWithABadMailToIsRefused(t *testing.T) {
	t.Parallel()
	w := newExportWorld(t, true)
	asJSON := http.Header{"Authorization": {"Bearer " + operateCredential}, "Content-Type": {"application/json"}}
	for _, body := range []string{`{}`, `{"mail_to":""}`, `{"mail_to":"not an address"}`,
		`{"mail_to":"Ada <ada@example.com>"}`, `{"mail_to":"ada@example.com","to":"bob@example.com"}`, `[]`} {
		got := w.send(t, http.MethodPost, "/operate/v1/exports", body, asJSON)
		if got.status != http.StatusBadRequest || !strings.Contains(got.body, `"invalid"`) {
			t.Errorf("a start with %s = %d %s; want 400 invalid", body, got.status, got.body)
		}
	}
	if all, _ := w.exports.List(t.Context()); len(all) != 0 {
		t.Errorf("a refused start began %+v", all)
	}
}

// A LINK FOLLOWED BEFORE ITS ARCHIVE IS READY IS 409 export_not_ready, for
// its status read and its archive alike.
func TestALinkFollowedBeforeItsArchiveIsReadyRefuses(t *testing.T) {
	t.Parallel()
	w := newExportWorld(t, true)
	got := w.start(t)
	var started api.OperateExport
	if err := json.Unmarshal([]byte(got.body), &started); err != nil || got.status != http.StatusAccepted {
		t.Fatalf("start = %d %s, %v", got.status, got.body, err)
	}
	e, err := w.exports.Find(t.Context(), started.ID)
	if err != nil {
		t.Fatal(err)
	}
	link, err := w.exports.LinkOf(e)
	if err != nil {
		t.Fatal(err)
	}
	_, secret, _ := strings.Cut(strings.TrimPrefix(link, "https://acme.example.com"+companyexport.LinkRoute), ".")
	path := "/export/" + started.ID.String()
	view := w.send(t, http.MethodGet, path, "", http.Header{exportlink.SecretHeader: {secret}})
	fetch := w.send(t, http.MethodPost, path, url.Values{"secret": {secret}}.Encode(),
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}})
	for name, answer := range map[string]operateCall{"status read": view, "archive": fetch} {
		if answer.status != http.StatusConflict || !strings.Contains(answer.body, "export_not_ready") {
			t.Errorf("the %s of a building export = %d %s; want 409 export_not_ready", name, answer.status, answer.body)
		}
	}
}

// A NODE THAT MAKES NO EXPORTS SAYS SO: a start is 409 exports_unavailable,
// the list is empty, and an export's read and every link are 404.
func TestANodeWithNoExporterMakesNone(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	id := uuid.NewString()
	start := w.app
	got := func(method, path, body string, header http.Header) operateCall {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range header {
			req.Header[k] = v
		}
		rec := httptest.NewRecorder()
		start.ServeHTTP(rec, req)
		return operateCall{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
	}
	grant := http.Header{"Authorization": {"Bearer " + operateCredential}, "Content-Type": {"application/json"}}
	if a := got(http.MethodPost, "/operate/v1/exports", `{"mail_to":"ada@example.com"}`, grant); a.status !=
		http.StatusConflict || !strings.Contains(a.body, "exports_unavailable") {
		t.Errorf("a start = %d %s; want 409 exports_unavailable", a.status, a.body)
	}
	if a := got(http.MethodGet, "/operate/v1/exports", "", grant); a.status != http.StatusOK ||
		strings.TrimSpace(a.body) != `{"exports":[]}` {
		t.Errorf("the list = %d %s; want none", a.status, a.body)
	}
	if a := got(http.MethodGet, "/operate/v1/exports/"+id, "", grant); a.status != http.StatusNotFound {
		t.Errorf("an export's read = %d %s; want 404", a.status, a.body)
	}
	if a := got(http.MethodGet, "/export/"+id, "", http.Header{exportlink.SecretHeader: {"s3cret"}}); a.status !=
		http.StatusNotFound {
		t.Errorf("a link's status read = %d %s; want 404", a.status, a.body)
	}
	if a := got(http.MethodPost, "/export/"+id, url.Values{"secret": {"s3cret"}}.Encode(),
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}); a.status != http.StatusNotFound {
		t.Errorf("a link's archive = %d %s; want 404", a.status, a.body)
	}
}

// THE DASHBOARD SENDS AN EXPORT LINK'S SECRET IN THE HEADER ITS READ READS:
// spelled otherwise, every link the export screen opened would be an absent
// export.
func TestTheDashboardSendsAnExportLinksSecretInTheHeaderItsReadReads(t *testing.T) {
	t.Parallel()
	got, err := clientsource.Scalar(clientsource.Tree(t), "EXPORT_SECRET_HEADER")
	if err != nil {
		t.Fatalf("%v: this gate cannot run without the dashboard's declaration", err)
	}
	if got != exportlink.SecretHeader {
		t.Errorf("the dashboard sends the export secret as %q and the read reads %q", got, exportlink.SecretHeader)
	}
}
