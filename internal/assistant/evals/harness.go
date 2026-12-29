package evals

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/outside"
)

// Person is a person signed in through their own browser, holding the human
// seat handle and the apps given: the one principal the assistant serves.
func Person(name, seat string, apps ...iam.Grant) iam.Principal {
	return iam.Principal{ID: ID("person/" + name), Kind: iam.KindPerson,
		Stage: iam.StageActive, Login: name, Seat: seat, Grants: apps,
		Via: iam.SessionName(ID("session/" + name).String())}
}

// LogClock is the assistant log's clock as a rig's service reads it: the rig's
// clock, which stamped every proposal its store keeps, or the error
// [LogClock.Fail] set. It counts its reads.
type LogClock struct {
	now func() time.Time

	mu    sync.Mutex
	err   error
	reads int
}

// Clock implements assistant.LogClock.
func (l *LogClock) Clock(context.Context) (time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	if l.err != nil {
		return time.Time{}, l.err
	}
	return l.now(), nil
}

// Fail makes every later read answer err; nil restores the clock.
func (l *LogClock) Fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = err
}

// Reads is how many times the clock was read.
func (l *LogClock) Reads() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads
}

// Clock is a rig's clock: fixed at [Epoch] until it is moved.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock is a clock at [Epoch].
func NewClock() *Clock { return &Clock{now: Epoch} }

// Now is the clock's instant.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock on.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// companyDoc is a company document with Ask Crewlet on, on an ordinary Claude
// Code entry (a helper's run turns its web tools off whatever the entry says),
// and one human seat for each handle the caller names.
const companyDoc = `name: Nimbus
providers:
  llm:
    assistant:
      harness: claude-code
      model: sonnet
assistant:
  model: assistant
modules:
  acme_cloud: {source: ghcr.io/acme/crewlet-cloud, version: 1.0.0, digest: "sha256:` + zeroDigest + `"}
  acme_tracker: {source: ghcr.io/acme/crewlet-tracker, version: 1.0.0, digest: "sha256:` + zeroDigest + `"}
integrations:
  acme_cloud: {}
  acme_tracker: {}
roles:
%s`

// zeroDigest is the digest the cases' company names its apps by, which no package has:
// their files are this package's own.
const zeroDigest = "0000000000000000000000000000000000000000000000000000000000000000"

// The files of the two apps the cases' company has connected.
var (
	//go:embed acme_cloud.yaml
	acmeCloud []byte
	//go:embed acme_tracker.yaml
	acmeTracker []byte
)

// apps reads the definitions of the apps the cases' company names.
type apps struct{}

func (apps) Definition(_ context.Context, name string, _ config.Module) (*module.Definition, error) {
	if name == "acme_tracker" {
		return module.Parse(acmeTracker)
	}
	return module.Parse(acmeCloud)
}

// vendors are the vendors whose pages a case's company can open. A company that does not
// hold leaves none, and [Company] says why.
var vendors = sync.OnceValue(func() outside.Set {
	company, err := Company(context.Background(), true)
	if err != nil {
		return nil
	}
	c, _ := company()
	return outside.Of(c)
})

// Company is the company a case's people work for: Ask Crewlet on when on
// is set, and each of seats a human seat of that handle.
func Company(ctx context.Context, on bool, seats ...string) (assistant.Company, error) {
	return company(ctx, companyDoc, on, seats)
}

func company(ctx context.Context, doc string, on bool, seats []string) (assistant.Company, error) {
	var roles string
	for _, seat := range seats {
		roles += fmt.Sprintf("  - name: %s\n    handle: %s\n    kind: human\n", seat, seat)
	}
	if !on {
		doc = strings.Replace(doc, "  model: assistant\n", "", 1)
	}
	return parsedCompany(ctx, fmt.Appendf(nil, doc, roles))
}

// parsedCompany is the company doc describes, with its org.
func parsedCompany(ctx context.Context, doc []byte) (assistant.Company, error) {
	c, err := config.ParseCompanyDocument(doc)
	if err != nil {
		return nil, fmt.Errorf("evals: the company does not parse: %w", err)
	}
	if err = c.JudgeModules(ctx, apps{}, (*config.Company).Validate); err != nil {
		return nil, fmt.Errorf("evals: the company does not hold: %w", err)
	}
	o, err := c.Organization()
	if err != nil {
		return nil, fmt.Errorf("evals: the org does not build: %w", err)
	}
	return func() (*config.Company, *org.Organization) { return c, o }, nil
}

// namespace is the UUIDv5 namespace fixture ids are derived in.
var namespace = uuid.MustParse("6f9b2c4e-5a1d-5e3f-9c8b-1a2b3c4d5e6f")

// ID is a stable id for a name, so a golden file or a case never moves
// because an id was minted at random.
func ID(name string) uuid.UUID { return uuid.NewSHA1(namespace, []byte(name)) }

// Epoch is the instant every clock here starts at.
var Epoch = time.Date(2026, 10, 24, 9, 41, 0, 0, time.UTC)

// Key is a stable operation key for one question, in the shape
// internal/api/opkey scopes one to a person.
func Key(name string) string { return "0192f1a4-9b2d-7c03-a4e1-5f3b9d0c7a12.k" + name }
