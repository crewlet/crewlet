package companyexport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/store"
)

// realSecret stands in for a credential a company document holds.
const realSecret = "sk-ant-api03-not-a-real-key-but-a-secret-one"

const companyDoc = `
name: Acme
mission: Build things.
roles:
  - name: Release Manager
    handle: release
    goal: Ship each release on time.
    backstory: Has shipped many releases.
    responsibilities: [Cut releases, Write notes]
    mcp_env:
      github:
        GITHUB_TOKEN: "` + realSecret + `"
  - name: Grace Hopper
    handle: founder
    kind: human
`

type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// mailer records the export mails it was handed, the first refuse refused as
// a full queue, and one to an address the hook's rules refuse refused as the
// outbox does.
type mailer struct {
	mu     sync.Mutex
	sent   []platformmail.ExportReady
	refuse int
}

func (m *mailer) QueueExportReady(_ context.Context, e platformmail.ExportReady) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refuse > 0 {
		m.refuse--
		return platformmail.ErrFull
	}
	if err := platformmail.CheckAddress(e.To); err != nil {
		return err
	}
	m.sent = append(m.sent, e)
	return nil
}

// queued is how many mails were queued for export id.
func (m *mailer) queued(id uuid.UUID) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.sent {
		if e.ID == id.String() {
			n++
		}
	}
	return n
}

// directory is the people an export's link may go to, by id, and their
// addresses; a person missing is one who no longer may.
type directory struct {
	mu      sync.Mutex
	address map[string]string
}

func (d *directory) ExportRecipient(_ context.Context, person string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if a, ok := d.address[person]; ok {
		return a, nil
	}
	return "", ErrNotRecipient
}

// noDirectory is a node holding no identity directory, one without the data
// role: it reads no recipient.
type noDirectory struct{}

func (noDirectory) ExportRecipient(context.Context, string) (string, error) {
	return "", fmt.Errorf("this node holds no identity directory: %w", store.ErrNoEstate)
}

// logLines is the process's log as JSON records, for a test that reads it.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// captureLogs sends the process's log, debug records included, to the lines
// it answers until t ends. The log is the process's, so t never runs in
// parallel: every parallel test waits until the sequential ones have ended.
func captureLogs(t *testing.T) *logLines {
	t.Helper()
	l := &logLines{}
	logging.Configure(slog.LevelDebug, logging.FormatJSON, l)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	return l
}

// count is how many records say msg.
func (l *logLines) count(t *testing.T, msg string) int {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for line := range strings.SplitSeq(strings.TrimSpace(l.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a log line is not JSON: %q: %v", line, err)
		}
		if record["msg"] == msg {
			n++
		}
	}
	return n
}

// demote takes person off the people an export's link may go to.
func (d *directory) demote(person string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.address, person)
}

// ada is the administrator the rig's exports are mailed to.
const ada = "0193a2c8-0000-7000-8000-00000000ada0"

// rig is one company's fleet: its records, store, keyring and directory,
// which every node built on it shares.
type rig struct {
	t      *testing.T
	fleet  *memory.Fleet
	store  *objstore.Store
	cipher secrets.Cipher
	clock  *clock
	mail   *mailer
	people *directory
	doc    *config.Company
}

func newRig(t *testing.T) *rig {
	t.Helper()
	clk := &clock{at: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	store, err := objstore.NewStoreAt(memobj.NewAt(clk.now), clk.now)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1",
		Keys: map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := config.ParseCompanyDocument([]byte(companyDoc))
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, fleet: memory.NewFleet(), store: store, cipher: cipher, clock: clk, mail: &mailer{},
		people: &directory{address: map[string]string{ada: "ada@example.com"}}, doc: doc}
}

// node is one node of the rig's company, named node, building archives.
func (r *rig) node(node, company string) *Exporter {
	r.t.Helper()
	return r.nodeAhead(node, company, 0)
}

// nodeAhead is a node whose clock runs ahead of the rig's by skew.
func (r *rig) nodeAhead(node, company string, skew time.Duration) *Exporter {
	r.t.Helper()
	x, err := New(Options{Exports: r.fleet, Objects: r.store, Cipher: r.cipher,
		Company: func() string { return company }, ExternalURL: "https://acme.example.com", Mail: r.mail,
		Recipients: r.people, Node: node, EngineVersion: "test",
		Now: func() time.Time { return r.clock.now().Add(skew) },
		Sections: func() []Section {
			return []Section{DocumentSection(r.doc, r.clock.now()), AgentsSection(r.doc, r.clock.now())}
		}})
	if err != nil {
		r.t.Fatal(err)
	}
	return x
}

// secretOf is the link secret the mail carried for export id.
func (r *rig) secretOf(id uuid.UUID) string {
	r.t.Helper()
	r.mail.mu.Lock()
	defer r.mail.mu.Unlock()
	for _, m := range r.mail.sent {
		if m.ID == id.String() {
			_, secret, _ := strings.Cut(strings.TrimPrefix(m.Link, "https://acme.example.com"+LinkRoute), ".")
			return secret
		}
	}
	r.t.Fatalf("no mail was queued for %s", id)
	return ""
}

// unzip reads an archive's files by name.
func unzip(t *testing.T, raw []byte) (map[string]string, []string) {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("the archive is no zip: %v", err)
	}
	files := map[string]string{}
	var order []string
	for _, f := range z.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		files[f.Name] = string(b)
		order = append(order, f.Name)
	}
	return files, order
}

// fetch builds the export a start made and reads its archive by its link.
func (r *rig) fetch(x *Exporter, e coord.CompanyExport) map[string]string {
	r.t.Helper()
	x.Pass(r.t.Context())
	d, err := x.Open(r.t.Context(), e.ID, r.secretOf(e.ID))
	if err != nil {
		r.t.Fatalf("open the archive: %v", err)
	}
	raw, err := io.ReadAll(d.Body)
	_ = d.Body.Close()
	if err != nil || int64(len(raw)) != d.Size {
		r.t.Fatalf("read the archive: %d of %d bytes, %v", len(raw), d.Size, err)
	}
	files, order := unzip(r.t, raw)
	if order[len(order)-1] != ManifestPath {
		r.t.Errorf("the archive ends with %s; the manifest is written last", order[len(order)-1])
	}
	return files
}

// NO SECRET IS IN AN ARCHIVE: the document's credentials are masked in the
// company's document and in each agent's block, and the manifest says what
// is left out.
//
// Mutation: export the document unredacted, and this fails.
func TestNoSecretIsInAnArchive(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	e, err := x.Start(t.Context(), coord.CompanyExportByOperate, ada)
	if err != nil {
		t.Fatal(err)
	}
	files := r.fetch(x, e)
	for name, body := range files {
		if strings.Contains(body, realSecret) {
			t.Errorf("%s holds the credential", name)
		}
	}
	for _, want := range []string{"company/company.yaml", "agents/release/agent.yaml", "agents/release/instructions.md"} {
		if _, ok := files[want]; !ok {
			t.Errorf("the archive holds no %s (it holds %v)", want, keys(files))
		}
	}
	if _, ok := files["agents/founder/agent.yaml"]; ok {
		t.Error("a person's seat was exported as an agent")
	}
	if !strings.Contains(files["agents/release/instructions.md"], "Ship each release on time.") {
		t.Errorf("the instructions miss the goal: %q", files["agents/release/instructions.md"])
	}
	var m Manifest
	if err := json.Unmarshal([]byte(files[ManifestPath]), &m); err != nil || m.Format != FormatVersion ||
		m.Company != "Acme" || len(m.Sections) != 2 || len(m.LeftOut) == 0 {
		t.Errorf("the manifest = %+v, %v", m, err)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ONE EXPORT AT A TIME: a start while one builds is refused, naming it, and
// a start once it ended is taken.
func TestOneExportBuildsAtATime(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, b := r.node("node-a", "Acme"), r.node("node-b", "Acme")
	first, err := a.Start(t.Context(), coord.CompanyExportByOperate, ada)
	if err != nil {
		t.Fatal(err)
	}
	if held, err := b.Start(t.Context(), coord.CompanyExportByOperate, ada); !errors.Is(err, ErrRunning) ||
		held.ID != first.ID {
		t.Fatalf("a second start while one builds = %v, %v; want ErrRunning naming the first", held.ID, err)
	}
	a.Pass(t.Context())
	if _, err := b.Start(t.Context(), coord.CompanyExportByOperate, ada); err != nil {
		t.Errorf("a start after the first ended = %v", err)
	}
}

// AN EXPIRED LINK REFUSES, and the record is forgotten once the longest read
// of a part has passed too, so the collector takes its parts.
func TestAnExpiredLinkRefuses(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	e, err := x.Start(t.Context(), coord.CompanyExportByOperate, ada)
	if err != nil {
		t.Fatal(err)
	}
	r.fetch(x, e)
	secret := r.secretOf(e.ID)
	r.clock.advance(Lifetime)
	if _, err := x.Open(t.Context(), e.ID, secret); !errors.Is(err, ErrExpired) {
		t.Fatalf("an expired link opens: %v", err)
	}
	r.clock.advance(objstore.ReadBudget(PartBytes) + time.Second)
	x.Pass(t.Context())
	if all, _ := r.fleet.ListCompanyExports(t.Context()); len(all) != 0 {
		t.Errorf("an expired export is still kept: %+v", all)
	}
}

// A LINK OPENS ONLY ITS OWN COMPANY'S EXPORT, and a wrong secret refuses:
// each is an absent export, so a guess learns nothing. Another company's
// records never hold it.
func TestALinkForAnotherCompanyRefuses(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	acme := r.node("node-a", "Acme")
	e, err := acme.Start(t.Context(), coord.CompanyExportByOperate, ada)
	if err != nil {
		t.Fatal(err)
	}
	r.fetch(acme, e)
	secret := r.secretOf(e.ID)
	other := newRig(t).node("node-a", "Globex")
	if _, err := other.Open(t.Context(), e.ID, secret); !errors.Is(err, ErrNotFound) {
		t.Errorf("another company's link opened here: %v", err)
	}
	if _, err := acme.Open(t.Context(), e.ID, secret+"x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a wrong secret opened the archive: %v", err)
	}
}

// A RENAME KEEPS EVERY LINK WORKING: the link is bound to its export, never
// to the company's name.
//
// Mutation: bind the verifier to the company's name, and the renamed
// company's node refuses the link.
func TestARenameKeepsEveryLinkWorking(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	e := r.start(t, x)
	r.fetch(x, e)
	renamed := r.node("node-a", "Acme Robotics")
	if _, err := renamed.Open(t.Context(), e.ID, r.secretOf(e.ID)); err != nil {
		t.Errorf("a link after the company's rename = %v; want its archive", err)
	}
}

// A BUILD A NODE LEFT IS TAKEN UP by another once its claim lapses, and an
// export every build of which stopped fails visibly instead of building for
// ever.
func TestABuildANodeLeftIsTakenUpOrFailsVisibly(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, b := r.node("node-a", "Acme"), r.node("node-b", "Acme")
	e, err := a.Start(t.Context(), coord.CompanyExportByOperate, ada)
	if err != nil {
		t.Fatal(err)
	}
	// NODE A CLAIMED IT AND STOPPED: its claim stands until it lapses.
	claim := e
	claim.Holder, claim.HeldUntil, claim.Attempts = "node-a", r.clock.now().Add(ClaimHold), 1
	if _, won, err := r.fleet.UpdateCompanyExport(t.Context(), claim); err != nil || !won {
		t.Fatalf("node a's claim: %v %v", won, err)
	}
	b.Pass(t.Context())
	if got, _ := b.Find(t.Context(), e.ID); got.State != coord.CompanyExportBuilding || got.Holder != "node-a" {
		t.Fatalf("a peer took a build whose claim holds: %+v", got)
	}
	r.clock.advance(ClaimHold + time.Second)
	b.Pass(t.Context())
	if got, _ := b.Find(t.Context(), e.ID); got.State != coord.CompanyExportReady || got.Attempts != 2 {
		t.Fatalf("after the claim lapsed the export is %+v; want it built by the peer", got)
	}

	second, err := a.Start(t.Context(), coord.CompanyExportByOperate, ada)
	if err != nil {
		t.Fatal(err)
	}
	spent := second
	spent.Holder, spent.HeldUntil, spent.Attempts = "node-a", r.clock.now(), MaxAttempts
	if _, won, err := r.fleet.UpdateCompanyExport(t.Context(), spent); err != nil || !won {
		t.Fatalf("the spent claim: %v %v", won, err)
	}
	b.Pass(t.Context())
	r.clock.advance(ClaimHold + time.Second)
	b.Pass(t.Context())
	got, _ := b.Find(t.Context(), second.ID)
	if got.State != coord.CompanyExportFailed || got.Failure != FailureNodeLost {
		t.Errorf("an export every build of which stopped is %+v; want failed, node_lost", got)
	}
}

// A CLAIM LAPSES ON THE READER'S OWN CLOCK: a node whose clock runs an hour
// ahead of the holder's never takes a build its holder renews, and takes one
// up once the record has stood unchanged for ClaimHold by its own clock.
//
// Mutation: judge the lapse by HeldUntil against the reader's clock, and the
// node ahead takes the live build at its first look.
func TestAClaimLapsesOnTheReadersOwnClock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, ahead := r.node("node-a", "Acme"), r.nodeAhead("node-b", "Acme", time.Hour)
	e := r.start(t, a)
	claim := e
	claim.Holder, claim.HeldUntil, claim.Attempts = "node-a", r.clock.now().Add(ClaimHold), 1
	held, won, err := r.fleet.UpdateCompanyExport(t.Context(), claim)
	if err != nil || !won {
		t.Fatalf("node a's claim: %v %v", won, err)
	}
	stillA := func(when string) {
		t.Helper()
		if got, _ := ahead.Find(t.Context(), e.ID); got.Holder != "node-a" || got.Attempts != 1 {
			t.Fatalf("%s the node ahead left %+v; want node a's live build alone", when, got)
		}
	}
	ahead.Pass(t.Context())
	stillA("at its first look")
	r.clock.advance(renewEvery)
	held.HeldUntil = r.clock.now().Add(ClaimHold)
	if _, won, err := r.fleet.UpdateCompanyExport(t.Context(), held); err != nil || !won {
		t.Fatalf("node a's renewal: %v %v", won, err)
	}
	r.clock.advance(ClaimHold - renewEvery + time.Second)
	ahead.Pass(t.Context())
	stillA("a hold after its first look, the claim renewed since,")
	r.clock.advance(ClaimHold + time.Second)
	ahead.Pass(t.Context())
	if got, _ := ahead.Find(t.Context(), e.ID); got.State != coord.CompanyExportReady || got.Attempts != 2 {
		t.Errorf("a claim unrenewed for a hold left %+v; want it built by the node ahead", got)
	}
}

// flaky is the company's records with the next updates' outcomes scripted: a
// store that fails, or one whose answer is lost after the write landed.
type flaky struct {
	*memory.Fleet
	mu       sync.Mutex
	outcomes []string
	spent    chan struct{}
}

// script makes the next updates come out as outcomes ("fail", "unanswered"),
// and answers a channel closed once they all have.
func (f *flaky) script(outcomes ...string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcomes, f.spent = outcomes, make(chan struct{})
	return f.spent
}

func (f *flaky) UpdateCompanyExport(ctx context.Context, e coord.CompanyExport) (coord.CompanyExport, bool, error) {
	f.mu.Lock()
	outcome := ""
	if len(f.outcomes) > 0 {
		outcome, f.outcomes = f.outcomes[0], f.outcomes[1:]
		if len(f.outcomes) == 0 {
			close(f.spent)
		}
	}
	f.mu.Unlock()
	if outcome == "fail" {
		return coord.CompanyExport{}, false, errors.New("the coordination store is electing a leader")
	}
	stored, won, err := f.Fleet.UpdateCompanyExport(ctx, e)
	if outcome == "unanswered" {
		return coord.CompanyExport{}, false, err
	}
	return stored, won, err
}

// gate is a section that reads until the test lets it end, saying when it
// began.
type gate struct {
	began   chan<- struct{}
	release <-chan struct{}
}

func (gate) Name() string { return "gate" }
func (g gate) Entries(ctx context.Context, _ func(Entry) error) error {
	close(g.began)
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A BUILD OUTLIVES A STORE THAT FAILS FOR A WHILE: a renewal the store refuses
// is tried again at the next, and a write whose answer was lost after it
// landed is read back and carried on, so the build ends ready rather than
// abandoned.
//
// Mutation: take a failed renewal for a lost claim, and the build stops.
func TestABuildOutlivesAStoreThatFailsForAWhile(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	records := &flaky{Fleet: r.fleet}
	x := r.node("node-a", "Acme")
	x.o.Exports, x.renewEvery = records, time.Millisecond
	began, release := make(chan struct{}), make(chan struct{})
	x.o.Sections = func() []Section { return []Section{gate{began: began, release: release}} }
	e := r.start(t, x)
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		x.Pass(t.Context())
	}()
	<-began
	select { // a build that stopped spends no more of the script
	case <-records.script("fail", "fail", "unanswered"):
	case <-passed:
	}
	close(release)
	<-passed
	if got, _ := x.Find(t.Context(), e.ID); got.State != coord.CompanyExportReady || got.Attempts != 1 {
		t.Errorf("a build whose store failed for a while is %+v; want it ready at its first attempt", got)
	}
}

// A READY EXPORT IS MAILED BY ANY NODE WITH A HOOK: one built on a node that
// runs none is queued by a peer's pass, once, and the record says so.
//
// Mutation: mail only where the build ends, and the peer's pass sends none.
func TestAnExportEndedWithoutAHookIsMailedByAPeer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, b := r.node("node-a", "Acme"), r.node("node-b", "Acme")
	a.o.Mail = nil
	e := r.start(t, a)
	a.Pass(t.Context())
	if got, _ := a.Find(t.Context(), e.ID); got.State != coord.CompanyExportReady || !got.MailedAt.IsZero() ||
		r.mail.queued(e.ID) != 0 {
		t.Fatalf("built on a node with no hook: %+v, %d mailed; want ready and unmailed", got, r.mail.queued(e.ID))
	}
	b.Pass(t.Context())
	b.Pass(t.Context())
	if got, _ := b.Find(t.Context(), e.ID); got.MailedAt.IsZero() || r.mail.queued(e.ID) != 1 {
		t.Errorf("after the peer's passes: mailed at %v, %d queued; want it queued once and marked",
			got.MailedAt, r.mail.queued(e.ID))
	}
}

// A LINK GOES ONLY TO AN ADMINISTRATOR STILL ACTIVE WHEN IT IS MAILED, at
// the address the directory holds then: one demoted while the archive was
// built fails the export as recipient_not_admin, and nothing is mailed.
//
// Mutation: mail the recipient without asking the directory again, and the
// demoted administrator is sent the link.
func TestALinkGoesOnlyToAnAdministratorStillActiveWhenMailed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	kept := r.start(t, x)
	x.Pass(t.Context())
	if r.mail.queued(kept.ID) != 1 || r.mail.sent[0].To != "ada@example.com" {
		t.Fatalf("mailed %+v; want the link at the address the directory holds", r.mail.sent)
	}
	demoted := r.start(t, x)
	r.people.demote(ada)
	x.Pass(t.Context())
	got, _ := x.Find(t.Context(), demoted.ID)
	if got.Failure != FailureRecipient || len(got.Parts) != 0 || r.mail.queued(demoted.ID) != 0 {
		t.Errorf("an export whose recipient was demoted is %s %q with %d parts, mailed %d times; "+
			"want failed %s, nothing mailed", got.State, got.Failure, len(got.Parts), r.mail.queued(demoted.ID),
			FailureRecipient)
	}
}

// A REFUSED MAIL IS QUEUED AGAIN: the export stays unmailed, and the next
// pass queues it.
func TestARefusedMailIsQueuedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.mail.refuse = 1
	x := r.node("node-a", "Acme")
	e := r.start(t, x)
	x.Pass(t.Context())
	if got, _ := x.Find(t.Context(), e.ID); got.State != coord.CompanyExportReady || !got.MailedAt.IsZero() {
		t.Fatalf("an export whose mail was refused is %+v; want ready, unmailed", got)
	}
	x.Pass(t.Context())
	if got, _ := x.Find(t.Context(), e.ID); got.MailedAt.IsZero() || r.mail.queued(e.ID) != 1 {
		t.Errorf("the next pass left it mailed at %v, %d queued; want it queued", got.MailedAt, r.mail.queued(e.ID))
	}
}

// A MAIL THE HOOK NEVER TAKES FAILS THE EXPORT, ONCE: an address the
// directory holds that the hook's rules refuse ends the export as
// mail_refused, its parts freed and the failure logged once, and no pass on
// any node queues it again.
//
// Mutation: take the refusal for one a later pass may clear, and the export
// stays ready while every pass logs company_export_unmailed.
func TestAMailTheHookRefusesFailsTheExportOnce(t *testing.T) { // not parallel: it reads the process's log
	logs := captureLogs(t)
	r := newRig(t)
	r.people.address[ada] = "adá@example.com" // the hook takes printable ASCII alone
	a, b := r.node("node-a", "Acme"), r.node("node-b", "Acme")
	e := r.start(t, a)
	a.Pass(t.Context())
	b.Pass(t.Context())
	a.Pass(t.Context())
	got, _ := a.Find(t.Context(), e.ID)
	if got.State != coord.CompanyExportFailed || got.Failure != FailureMailRefused || len(got.Parts) != 0 ||
		r.mail.queued(e.ID) != 0 {
		t.Errorf("an export whose mail the hook refuses is %s %q with %d parts, mailed %d times; want failed %s, "+
			"naming no part", got.State, got.Failure, len(got.Parts), r.mail.queued(e.ID), FailureMailRefused)
	}
	failed, unmailed := logs.count(t, "company_export_failed"), logs.count(t, "company_export_unmailed")
	if failed != 1 || unmailed != 0 {
		t.Errorf("three passes logged %d failures and %d unmailed; want the failure once, nothing unmailed", failed,
			unmailed)
	}
}

// A NODE WITHOUT THE DIRECTORY LEAVES THE MAIL QUIETLY to one that holds it:
// a node with a hook but no data role logs no failure on any pass, and the
// export stays ready for a peer with the directory to mail.
//
// Mutation: log a node's missing directory as an unread one, and each of its
// passes logs company_export_unmailed.
func TestANodeWithoutTheDirectoryLeavesTheMailQuietly(t *testing.T) { // not parallel: it reads the process's log
	logs := captureLogs(t)
	r := newRig(t)
	built, edge, peer := r.node("node-a", "Acme"), r.node("node-b", "Acme"), r.node("node-c", "Acme")
	built.o.Mail = nil
	edge.o.Recipients, edge.o.Sections = noDirectory{}, nil
	e := r.start(t, built)
	built.Pass(t.Context())
	edge.Pass(t.Context())
	edge.Pass(t.Context())
	got, _ := edge.Find(t.Context(), e.ID)
	if got.State != coord.CompanyExportReady || !got.MailedAt.IsZero() {
		t.Fatalf("after the passes of a node without the directory the export is %+v; want ready, unmailed", got)
	}
	if unmailed, elsewhere := logs.count(t, "company_export_unmailed"),
		logs.count(t, "company_export_mailed_elsewhere"); unmailed != 0 || elsewhere != 2 {
		t.Fatalf("two passes logged %d unmailed and %d left to a peer; want none unmailed, two left", unmailed,
			elsewhere)
	}
	peer.Pass(t.Context())
	if got, _ := peer.Find(t.Context(), e.ID); got.MailedAt.IsZero() || r.mail.queued(e.ID) != 1 {
		t.Errorf("the peer's pass left it mailed at %v, %d queued; want it queued once and marked", got.MailedAt,
			r.mail.queued(e.ID))
	}
}

// stall is a section that reads until its node stops, saying when it began.
type stall struct{ began chan<- struct{} }

func (stall) Name() string { return "stall" }
func (s stall) Entries(ctx context.Context, _ func(Entry) error) error {
	close(s.began)
	<-ctx.Done()
	return ctx.Err()
}

// A NODE THAT STOPS MID-BUILD HANDS THE BUILD BACK, its claim cleared and its
// attempt given back, and a peer's next pass builds it: a stop never fails an
// export.
//
// Mutation: end the build when its pass's context ends, and the export fails
// as build_failed.
func TestANodeThatStopsMidBuildHandsItToAPeer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, b := r.node("node-a", "Acme"), r.node("node-b", "Acme")
	began := make(chan struct{})
	a.o.Sections = func() []Section { return []Section{stall{began: began}} }
	e := r.start(t, a)
	ctx, stop := context.WithCancel(t.Context())
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		a.Pass(ctx)
	}()
	<-began
	stop()
	<-passed
	if got, _ := b.Find(t.Context(), e.ID); got.State != coord.CompanyExportBuilding || got.Holder != "" ||
		got.Attempts != 0 {
		t.Fatalf("a build its node stopped is %+v; want it building, held by nobody, no attempt spent", got)
	}
	b.Pass(t.Context())
	if got, _ := b.Find(t.Context(), e.ID); got.State != coord.CompanyExportReady || got.Attempts != 1 {
		t.Errorf("the peer's pass left %+v; want it built", got)
	}
}

// PAST THE KEPT EXPORTS THE OLDEST ENDED ONE EXPIRES AT ONCE: its link stops
// working, but its record (and so its parts) stays until the download begun
// on it can have finished, then goes, so the company keeps a bounded number.
//
// Mutation: forget the oldest at the start, and its record is gone while a
// download may still read its parts.
func TestTheCompanyKeepsABoundedNumberOfExports(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	first := r.start(t, x)
	r.fetch(x, first) // a download begun on it
	for range Kept {
		r.start(t, x)
		x.Pass(t.Context())
	}
	if _, err := x.Open(t.Context(), first.ID, r.secretOf(first.ID)); !errors.Is(err, ErrExpired) {
		t.Errorf("the oldest export's link past the kept ones = %v; want it expired", err)
	}
	held, err := x.Find(t.Context(), first.ID)
	if err != nil || len(held.Parts) == 0 {
		t.Fatalf("the oldest export's record is %+v, %v; want it kept while a download may read it", held, err)
	}
	if held.DownloadedAt.IsZero() {
		t.Fatalf("premise: the oldest export's download left no stamp: %+v", held)
	}
	r.clock.advance(readGrace(held) + 2*objstore.AssumedClockSkew + time.Second) // the rig's clock stood still since
	x.Pass(t.Context())
	all, _ := r.fleet.ListCompanyExports(t.Context())
	if len(all) != Kept || all[0].ID == first.ID {
		t.Errorf("the company keeps %d exports, the oldest %v; want %d without the first", len(all), all[0].ID, Kept)
	}
}

// threeParts is a ready export of three whole parts that expired at ended,
// a download begun at downloaded (zero for none).
func threeParts(ended, downloaded time.Time) coord.CompanyExport {
	e := coord.CompanyExport{Seq: 1, ID: uuid.Must(uuid.NewV7()), State: coord.CompanyExportReady,
		By: coord.CompanyExportByOperate, Sealed: "sealed", Verifier: strings.Repeat("ab", 32),
		RequestedAt: ended, EndedAt: ended, ExpiresAt: ended, MailedAt: ended, DownloadedAt: downloaded}
	for i := range 3 {
		e.Parts = append(e.Parts, objstore.Object{Key: objstore.KeyAt(ended.Add(time.Duration(i))),
			Hash: objstore.Hash(strings.Repeat("0", 64)), Size: PartBytes})
	}
	return e
}

// AN EXPIRED RECORD OUTLIVES THE LAST DOWNLOAD BEGUN ON IT: a download reads
// every part in turn, so the record stays every part's read budget from when
// it began (and the clocks' margin), not one part's.
//
// Mutation: forget a downloaded export one part's read after it began, and a
// three-part archive's record goes while the download reads it.
func TestAnExpiredRecordOutlivesTheLastDownloadBegunOnIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	e := threeParts(r.clock.now(), r.clock.now())
	if _, won, err := r.fleet.StartCompanyExport(t.Context(), e); err != nil || !won {
		t.Fatalf("the record: %v %v", won, err)
	}
	r.clock.advance(objstore.ReadBudget(PartBytes) + 2*objstore.AssumedClockSkew + time.Second)
	x.Pass(t.Context())
	if _, err := x.Find(t.Context(), e.ID); err != nil {
		t.Fatalf("a three-part archive's record went one part's read after its download began: %v", err)
	}
	r.clock.advance(2 * objstore.ReadBudget(PartBytes))
	x.Pass(t.Context())
	if _, err := x.Find(t.Context(), e.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the record outlived every part's read: %v", err)
	}
}

// AN ARCHIVE NOBODY IS FETCHING IS FORGOTTEN AT ITS EXPIRY, however many parts
// it holds, so the store keeps no archive past its link for a download nobody
// began; a download stamps the record before it reads.
//
// Mutation: hold every expired record for its archive's read grace, and the
// unfetched archive outlives its expiry.
func TestAnArchiveNobodyIsFetchingIsForgottenAtItsExpiry(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	e := threeParts(r.clock.now(), time.Time{})
	if _, won, err := r.fleet.StartCompanyExport(t.Context(), e); err != nil || !won {
		t.Fatalf("the record: %v %v", won, err)
	}
	r.clock.advance(time.Second)
	x.Pass(t.Context())
	if _, err := x.Find(t.Context(), e.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("an expired archive nobody fetched is still kept: %v", err)
	}
	fetched := r.start(t, x)
	files := r.fetch(x, fetched)
	if got, _ := x.Find(t.Context(), fetched.ID); got.DownloadedAt.IsZero() || len(files) == 0 {
		t.Errorf("a download left the record %+v; want when it began", got)
	}
}

// AN ARCHIVE IS CUT INTO PARTS AND READ BACK WHOLE, and one past its parts
// is refused as too large rather than stored short.
func TestAnArchiveIsCutIntoPartsAndReadBackWhole(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	content := bytes.Repeat([]byte("0123456789"), 25)
	var parts []objstore.Object
	err := putParts(t.Context(), r.store, bytes.NewReader(content), 100, 3, func(o objstore.Object) error {
		parts = append(parts, o)
		return nil
	})
	if err != nil || len(parts) != 3 || parts[2].Size != 50 {
		t.Fatalf("putParts = %d parts, %v; want 100, 100 and 50 bytes", len(parts), err)
	}
	back, err := io.ReadAll(concat(t.Context(), r.store, parts))
	if err != nil || !bytes.Equal(back, content) {
		t.Errorf("the parts read back %d bytes, %v; want the archive whole", len(back), err)
	}
	err = putParts(t.Context(), r.store, bytes.NewReader(content), 100, 2, func(objstore.Object) error { return nil })
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("an archive past its parts = %v; want ErrTooLarge", err)
	}
}
