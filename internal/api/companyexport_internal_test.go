package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/companyexport"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/secrets"
)

type exportMailer struct {
	mu   sync.Mutex
	sent []platformmail.ExportReady
}

func (m *exportMailer) QueueExportReady(_ context.Context, e platformmail.ExportReady) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, e)
	return nil
}

type companySection struct{}

func (companySection) Name() string { return "company" }
func (companySection) Entries(_ context.Context, emit func(companyexport.Entry) error) error {
	return emit(companyexport.Entry{Path: "company.yaml", Open: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("name: Acme\n")), nil
	}})
}

// exportApp is an App whose exporter mails a ready link where mails is set.
func exportApp(t *testing.T, mails bool) (*App, *companyexport.Exporter, *exportMailer) {
	t.Helper()
	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1",
		Keys: map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	mail := &exportMailer{}
	o := companyexport.Options{Exports: coordmemory.NewFleet(), Objects: store, Cipher: cipher,
		Company: func() string { return "Acme" }, ExternalURL: "https://acme.example.com", Node: "node-a",
		Sections: func() []companyexport.Section { return []companyexport.Section{companySection{}} }}
	if mails {
		o.Mail = mail
		o.AddressOf = func(context.Context, string) (string, error) { return "grace@example.com", nil }
	}
	x, err := companyexport.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return &App{exports: x, now: time.Now}, x, mail
}

// as sends one request to h as principal.
func as(t *testing.T, h http.HandlerFunc, method string, p iam.Principal) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, "/exports", nil)
	req = req.WithContext(iam.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec.Code, rec.Body.String()
}

func admin() iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: "grace.hopper", Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantAdmin}}
}

// AN ADMINISTRATOR'S EXPORT IS SHOWN WITH ITS LINK TO THEM ALONE where no mail
// hook runs: another administrator reading the list sees where it stands and
// never the link, and with a mail hook nobody is shown it.
//
// Mutation: answer the link to every reader, and the second reader sees it.
func TestAnExportsLinkIsShownToWhoAskedAlone(t *testing.T) {
	t.Parallel()
	for _, mails := range []bool{false, true} {
		a, x, mail := exportApp(t, mails)
		grace, ada := admin(), admin()
		if status, body := as(t, a.serveStartExportFor, http.MethodPost, grace); status != http.StatusAccepted {
			t.Fatalf("mails=%v: start = %d %s", mails, status, body)
		}
		if status, body := as(t, a.serveStartExportFor, http.MethodPost, ada); status != http.StatusConflict ||
			!strings.Contains(body, "export_running") {
			t.Errorf("mails=%v: a start while one builds = %d %s", mails, status, body)
		}
		x.Pass(t.Context())
		read := func(p iam.Principal) ExportsAnswer {
			_, body := as(t, a.serveExports, http.MethodGet, p)
			var out ExportsAnswer
			if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Exports) != 1 {
				t.Fatalf("mails=%v: the list = %s, %v", mails, body, err)
			}
			return out
		}
		mine, theirs := read(grace), read(ada)
		if !mine.Exports[0].Yours || theirs.Exports[0].Yours || theirs.Exports[0].Link != "" {
			t.Errorf("mails=%v: another administrator reads %+v", mails, theirs.Exports[0])
		}
		switch {
		case mails && (mine.Exports[0].Link != "" || !mine.Mailed || len(mail.sent) != 1):
			t.Errorf("with a mail hook the asker reads %+v and %d mails went", mine, len(mail.sent))
		case !mails && (!strings.HasPrefix(mine.Exports[0].Link, "https://acme.example.com/dashboard#/export/") ||
			mine.Mailed):
			t.Errorf("with no mail hook the asker reads %+v; want the link", mine)
		}
	}
}

// AN EXPORT IS A PERSON'S: a token acting as itself is refused, since there
// is nobody to show or mail the link to.
func TestOnlyAPersonAsksForAnExport(t *testing.T) {
	t.Parallel()
	a, _, _ := exportApp(t, false)
	machine := iam.Principal{ID: uuid.New(), Login: "token:founder", Kind: iam.KindMachine,
		Grants: []iam.Grant{iam.GrantAdmin}}
	if status, body := as(t, a.serveStartExportFor, http.MethodPost, machine); status != http.StatusForbidden {
		t.Errorf("a machine's start = %d %s; want 403", status, body)
	}
}

// STARTING AN EXPORT IS A DEPLOYMENT CONTROL, as a backup is: `admin` and a
// recent proof; reading where exports stand takes `admin`.
func TestTheExportRoutesTakeTheDeploymentsControls(t *testing.T) {
	t.Parallel()
	want := map[string]authz.Action{"POST /exports": authz.ActionFleetOperate, "GET /exports": authz.ActionFleetRead}
	(&App{}).deploymentRoutes(func(pattern string, _ authz.Effect, _ http.HandlerFunc) {
		if action, ok := want[pattern]; ok {
			if got := deploymentPolicy(pattern).Action; got != action {
				t.Errorf("%s is held to %s, want %s", pattern, got, action)
			}
			delete(want, pattern)
		}
	})
	if len(want) != 0 {
		t.Errorf("not mounted with the deployment's controls: %v", want)
	}
}
