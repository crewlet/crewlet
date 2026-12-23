package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	apiOperator "github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/words"
)

// The operate surface (docs/guides/operate.md); the package doc says why it
// admits its own grant and no principal.

// operateCapabilitiesPath is the capabilities document, outside every version
// so a caller learns which versions this engine serves before choosing one.
const operateCapabilitiesPath = auth.OperatePrefix + "capabilities"

// operateActor is who an operate write is recorded as: one segment, which no
// login grammar admits (every login carries a separator), so no person, token
// or service account is ever recorded under it.
var operateActor = iam.Actor{Name: "operate", Kind: iam.ActorOperator, OperatorID: "operate"}

// operateStopReason is what a box the operate surface stopped records as why.
const operateStopReason = "Stopped by whatever runs this deployment, through its operate grant."

// operateVersion is one served version of the operate routes.
type operateVersion struct {
	// name is the path segment, `v1`.
	name string
	// routes mounts the version's routes, each under `/operate/<name>/`.
	routes func(a *App, mount func(pattern string, h http.HandlerFunc))
}

// operateVersions are the versions this engine serves, oldest first: the
// current one and at most the one before it
// (TestAnEngineServesAtMostTwoOperateVersions).
var operateVersions = []operateVersion{
	{name: "v1", routes: (*App).operateV1},
}

// OperateVersions is the names of the operate versions this engine serves,
// oldest first.
func OperateVersions() []string {
	names := make([]string, 0, len(operateVersions))
	for _, v := range operateVersions {
		names = append(names, v.name)
	}
	return names
}

// OperateFeature names one thing this engine serves on the operate surface. A
// reader switches a feature on by its name, never by a version number.
type OperateFeature string

// The features. Only ever added to.
const (
	FeatureOperateHealth       OperateFeature = "operate.health"
	FeatureOperateRevision     OperateFeature = "operate.revision"
	FeatureOperateFleet        OperateFeature = "operate.fleet"
	FeatureOperateIntegrations OperateFeature = "operate.integrations"
	FeatureOperateUsage        OperateFeature = "operate.usage"
	FeatureOperateMembers      OperateFeature = "operate.members"
	FeatureOperateSchedule     OperateFeature = "operate.schedule"
	FeatureOperateBackup       OperateFeature = "operate.backup"
	FeatureOperateDrain        OperateFeature = "operate.drain"
	FeatureOperateStopBoxes    OperateFeature = "operate.stop_boxes"
	FeatureOperateLimits       OperateFeature = "operate.limits"
	FeatureOperateUsageTotals  OperateFeature = "operate.usage_totals"
	FeatureOperateStorageLimit OperateFeature = "operate.storage_limit"
	FeatureOperateNotices      OperateFeature = "operate.notices"
	FeatureOperateGauges       OperateFeature = "operate.gauges"
	FeatureOperateHold         OperateFeature = "operate.hold"
	FeatureOperateWithheld     OperateFeature = "operate.withheld"
)

// operateFeatures is every feature this build serves, in the order the
// capabilities document lists them.
var operateFeatures = []OperateFeature{
	FeatureOperateHealth, FeatureOperateRevision, FeatureOperateFleet,
	FeatureOperateIntegrations, FeatureOperateUsage, FeatureOperateMembers,
	FeatureOperateSchedule, FeatureOperateBackup, FeatureOperateDrain,
	FeatureOperateStopBoxes, FeatureOperateLimits, FeatureOperateUsageTotals, FeatureOperateStorageLimit,
	FeatureOperateNotices, FeatureOperateGauges, FeatureOperateHold, FeatureOperateWithheld,
}

// CapabilitiesSchema is the capabilities document's own version. Fields are
// only ever added, so a reader of schema 1 reads every later document.
const CapabilitiesSchema = 1

// Capabilities is what this engine serves on the operate surface.
type Capabilities struct {
	Schema int `json:"schema"`
	// Version is the engine's own ([version.String]), for a person reading
	// it; never what a reader decides a feature by.
	Version string `json:"version"`
	// Operate is the operate versions this engine serves, oldest first.
	Operate []string `json:"operate"`
	// Features is every feature this engine serves.
	Features []OperateFeature `json:"features"`
}

// capabilities is this engine's document.
func capabilities() Capabilities {
	return Capabilities{
		Schema:   CapabilitiesSchema,
		Version:  version.String(),
		Operate:  OperateVersions(),
		Features: slices.Clone(operateFeatures),
	}
}

// OperateSources are what the operate surface reads and writes beyond what the
// App already holds. Required where Tier A sets the grant.
type OperateSources struct {
	// Document is the active revision, redacted
	// ([configapi.Service.DocumentOf]).
	Document operateDocument
	// People pages and counts the identity directory ([engine.Engine.People],
	// [engine.Engine.PeopleCount]).
	People operatePeople
	// Node drains this node and stops its boxes ([engine.Engine]).
	Node operateNode
	// Limits is the company's operator limits record
	// ([coord.OperatorLimitsRecords]), written here and nowhere else.
	Limits coord.OperatorLimitsRecords
	// Storage is the last storage count ([coord.StorageCounts]), answered
	// beside the limits; nil answers none.
	Storage coord.StorageCounts
	// Totals is the series the usage totals are counted in
	// ([coord.UsageTotalsRecords]).
	Totals coord.UsageTotalsRecords
	// Boxes is the box meter's and the box home meter's shards
	// ([coord.BoxMeters], [coord.BoxHomeMeters]), which the totals' box
	// meters sum; nil lists them at zero, as a company with no kubernetes
	// boxes counts.
	Boxes operateBoxes
	// Runs is the fleet's record of its executors' runs
	// ([sandbox.CoordStore]), which the gauges count turns running from.
	Runs operateRuns
}

// operateBoxes is what the kubernetes boxes and their homes used.
type operateBoxes interface {
	coord.BoxMeters
	coord.BoxHomeMeters
}

// operateDocument is the active company document and its revision, redacted.
type operateDocument interface {
	DocumentOf(ctx context.Context) (*config.Company, store.Revision, error)
}

// operatePeople is one page of the identity directory, and its count of
// people.
type operatePeople interface {
	People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error)
	PeopleCount(ctx context.Context) (int, error)
}

// operateNode is the node's half of the operate writes.
type operateNode interface {
	// Drain is the engine's graceful stop's first half, one way.
	Drain(ctx context.Context)
	// StopHeldRuns ends every running box of the seats this node holds.
	StopHeldRuns(ctx context.Context, stop sandbox.RunStop) engine.RunsStopped
}

// missing names the sources a served grant needs and lacks.
func (s OperateSources) missing() []string {
	var names []string
	for _, field := range []struct {
		name   string
		absent bool
	}{
		{"Operate.Document", s.Document == nil},
		{"Operate.People", s.People == nil},
		{"Operate.Node", s.Node == nil},
		{"Operate.Limits", s.Limits == nil},
		{"Operate.Totals", s.Totals == nil},
		{"Operate.Runs", s.Runs == nil},
	} {
		if field.absent {
			names = append(names, "Options."+field.name)
		}
	}
	return names
}

// operateDrain runs the drain an operate request began, once, on a context the
// App ends at Stop.
type operateDrain struct {
	once sync.Once
	ctx  context.Context
	stop context.CancelFunc
	done sync.WaitGroup
}

// begin starts the drain unless one was already begun here.
func (d *operateDrain) begin(node operateNode) {
	d.once.Do(func() {
		d.done.Add(1)
		go func() {
			defer d.done.Done()
			node.Drain(d.ctx)
		}()
	})
}

// end cancels a drain begun here and waits for it to return.
func (d *operateDrain) end() {
	d.stop()
	d.done.Wait()
}

// mountOperate mounts the operate surface under [auth.OperatePrefix], or
// nothing where Tier A sets no grant: an unserved surface answers what an
// unknown path answers.
func (a *App) mountOperate(mux httpjson.Router, grant config.Operate, sources OperateSources) {
	if !grant.Serves() {
		return
	}
	a.operate = sources
	a.operateStaging = grant.StagingDir()
	a.operateBackupLimit = grant.Backups()
	ctx, stop := context.WithCancel(context.Background())
	a.operateDrain = &operateDrain{ctx: ctx, stop: stop}

	inner := http.NewServeMux()
	inner.HandleFunc("GET "+operateCapabilitiesPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, capabilities())
	})
	for _, v := range operateVersions {
		prefix := auth.OperatePrefix + v.name + "/"
		v.routes(a, func(pattern string, h http.HandlerFunc) {
			_, path, _ := strings.Cut(pattern, " ")
			if !strings.HasPrefix(path, prefix) {
				// A route outside its version's prefix is a defect in
				// this file, refused at boot rather than served.
				panic("api: operate route " + pattern + " is outside " + prefix)
			}
			inner.HandleFunc(pattern, h)
		})
	}
	routes := httpjson.Mux(inner)
	mux.Handle(auth.OperatePrefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// THE SOURCE, THEN THE GRANT, both before the path is matched: a
		// caller from elsewhere meets an unserved path, and one without
		// the grant learns nothing of which operate routes exist.
		client := a.guard.Client(r)
		if !grant.Allows(client) {
			log.WarnContext(r.Context(), "operate_refused_source", "route", r.URL.Path, logging.Remote(auth.ClientOf(r)))
			httpjson.NoRoute(w, r)
			return
		}
		presented := a.guard.Credential(r)
		if !grant.Admits(presented) {
			a.refuseOperate(w, r, presented)
			return
		}
		routes.ServeHTTP(w, r)
	}))
	log.Info("operate_mounted", "path", auth.OperatePrefix, "versions", OperateVersions())
}

// refuseOperate answers a request the grant did not admit, 401. A refused
// credential is a failed attempt, counted by source as the guard counts one;
// nothing presented is a caller that has not tried, and only logged.
func (a *App) refuseOperate(w http.ResponseWriter, r *http.Request, presented string) {
	if presented == "" {
		log.DebugContext(r.Context(), "operate_refused", "route", r.URL.Path, "method", r.Method,
			logging.Remote(auth.ClientOf(r)), "reason", "no credential")
	} else {
		a.guard.CountFailed(r)
		log.WarnContext(r.Context(), "operate_refused", "route", r.URL.Path, "method", r.Method,
			logging.Remote(auth.ClientOf(r)), "reason", "credential refused")
	}
	httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
}

// operateV1 is version 1 of the operate routes.
func (a *App) operateV1(mount func(string, http.HandlerFunc)) {
	const v = auth.OperatePrefix + "v1/"
	mount("GET "+v+"health", a.serveOperateHealth)
	mount("GET "+v+"revision", a.serveOperateRevision)
	mount("GET "+v+"fleet", a.serveOperateFleet)
	mount("GET "+v+"integrations", a.serveOperateIntegrations)
	mount("GET "+v+"usage", a.serveOperateUsage)
	mount("GET "+v+"usage/totals", a.serveOperateUsageTotals)
	mount("GET "+v+"gauges", a.serveOperateGauges)
	mount("GET "+v+"members", a.serveOperateMembers)
	mount("GET "+v+"schedule", a.serveOperateSchedule)
	mount("POST "+v+"backup", a.serveOperateBackup)
	mount("POST "+v+"drain", a.serveOperateDrain)
	mount("POST "+v+"stop-boxes", a.serveOperateStopBoxes)
	mount("GET "+v+"limits", a.serveOperateLimits)
	mount("PUT "+v+"limits", a.serveOperateSetLimits)
}

// OperateHealth is GET /operate/v1/health: what /health and /ready answer,
// together.
type OperateHealth struct {
	Health    Health    `json:"health"`
	Readiness Readiness `json:"readiness"`
}

func (a *App) serveOperateHealth(w http.ResponseWriter, r *http.Request) {
	readiness, _ := a.readiness(r.Context())
	writeJSON(w, http.StatusOK, OperateHealth{Health: a.health(r.Context()), Readiness: readiness})
}

// OperateRevision is GET /operate/v1/revision: which revision is active, and
// the SHA-256 of its document as `GET /config` answers it. Never the document,
// which holds the company's people, accounts and words.
type OperateRevision struct {
	RevisionID     string     `json:"revision_id"`
	ParentID       string     `json:"parent_revision_id,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	ActivatedAt    *time.Time `json:"activated_at,omitempty"`
	DocumentSHA256 string     `json:"document_sha256"`
}

func (a *App) serveOperateRevision(w http.ResponseWriter, r *http.Request) {
	company, revision, err := a.operate.Document.DocumentOf(r.Context())
	switch {
	case errors.Is(err, configapi.ErrNoActiveRevision):
		httpjson.NoActiveRevision(w, httpjson.Detail{
			"detail": "this engine has no active company revision yet"})
		return
	case err != nil:
		writeQueryError(w, r, "operate revision", queries.ClassifyFailure(err))
		return
	}
	document, err := json.Marshal(company)
	if err != nil {
		writeQueryError(w, r, "operate revision", err)
		return
	}
	sum := sha256.Sum256(document)
	out := OperateRevision{RevisionID: revision.ID, ParentID: revision.ParentID,
		CreatedAt: revision.CreatedAt.UTC(), DocumentSHA256: hex.EncodeToString(sum[:])}
	if !revision.ActivatedAt.IsZero() {
		at := revision.ActivatedAt.UTC()
		out.ActivatedAt = &at
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *App) serveOperateFleet(w http.ResponseWriter, r *http.Request) {
	fleet, err := a.sources.OperateFleet(r.Context())
	if err != nil {
		writeQueryError(w, r, "operate fleet", queries.ClassifyFailure(err))
		return
	}
	writeJSON(w, http.StatusOK, fleet)
}

func (a *App) serveOperateIntegrations(w http.ResponseWriter, r *http.Request) {
	states, err := a.sources.IntegrationStates(r.Context())
	if err != nil {
		writeQueryError(w, r, "operate integrations", queries.ClassifyFailure(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"integrations": states})
}

func (a *App) serveOperateUsage(w http.ResponseWriter, r *http.Request) {
	usage, err := a.sources.DailyUsage(r.Context(), r.URL.Query())
	if err != nil {
		writeQueryError(w, r, "operate usage", queries.ClassifyFailure(err))
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

// OperateMember is one person in the company as the operate surface reports
// them: by id, never by name, address or login.
type OperateMember struct {
	ID        string    `json:"id"`
	Role      string    `json:"role"`
	State     iam.Stage `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
}

// The roles an [OperateMember] holds.
const (
	OperateRoleAdmin  = "admin"
	OperateRoleMember = "member"
)

// OperateMembers is one page of GET /operate/v1/members.
type OperateMembers struct {
	Members []OperateMember `json:"members"`
	// Next is the cursor for the following page (`?after=`), empty at the
	// end.
	Next string `json:"next,omitempty"`
}

func (a *App) serveOperateMembers(w http.ResponseWriter, r *http.Request) {
	q := iamdomain.PeopleQuery{After: r.URL.Query().Get("after")}
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidQuery,
				map[string]string{"detail": "limit must be a positive number"})
			return
		}
		q.Limit = limit
	}
	page, err := a.operate.People.People(r.Context(), q)
	if errors.Is(err, store.ErrNoEstate) {
		err = fmt.Errorf("%w: %w", queries.ErrUnavailable, err)
	}
	if err != nil {
		writeQueryError(w, r, "operate members", queries.ClassifyFailure(err))
		return
	}
	out := OperateMembers{Members: make([]OperateMember, 0, len(page.People)), Next: page.Next}
	for _, p := range page.People {
		// PEOPLE ONLY: a service account is a credential, not a member.
		if p.Kind != iam.KindPerson {
			continue
		}
		role := OperateRoleMember
		if slices.Contains(p.Grants, iam.GrantAdmin) {
			role = OperateRoleAdmin
		}
		out.Members = append(out.Members, OperateMember{ID: p.ID, Role: role, State: p.Stage,
			UpdatedAt: p.UpdatedAt.UTC()})
	}
	writeJSON(w, http.StatusOK, out)
}

// OperateSchedule is GET /operate/v1/schedule.
type OperateSchedule struct {
	// NextFireAt is the soonest any schedule fires next, absent when none
	// will.
	NextFireAt *time.Time `json:"next_fire_at,omitempty"`
}

func (a *App) serveOperateSchedule(w http.ResponseWriter, _ *http.Request) {
	var out OperateSchedule
	if next, ok := a.sources.NextScheduleFire(); ok {
		at := next.UTC()
		out.NextFireAt = &at
	}
	writeJSON(w, http.StatusOK, out)
}

// operateBackupLayout names a backup's directory under the staging directory:
// its UTC start, sortable, and unique while this node takes one at a time.
const operateBackupLayout = "20060102T150405.000000000Z"

// operateBackupSetting is the Tier A field that names the staging directory.
const operateBackupSetting = "operate.backup_dir"

func (a *App) serveOperateBackup(w http.ResponseWriter, r *http.Request) {
	held, err := operateBackups(a.operateStaging)
	if err != nil {
		log.WarnContext(r.Context(), "api_backup_failed", "by", operateActor.Name, "dir", a.operateStaging,
			logging.Remote(auth.ClientOf(r)), "error", err)
		bad := badSetting(operateBackupSetting)
		httpjson.FailWith(w, bad.status, bad.code, map[string]string{"hint": bad.hint})
		return
	}
	if held >= a.operateBackupLimit {
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeBackupLimit, map[string]string{
			"hint": "move a backup out of operate.backup_dir or remove one, or raise " +
				"operate.backup_limit"})
		return
	}
	to := destination{setting: operateBackupSetting,
		dir: filepath.Join(a.operateStaging, a.now().UTC().Format(operateBackupLayout))}
	// THE MANIFEST ALONE, with no path of this host's.
	if _, manifest, ok := a.takeBackup(w, r, operateActor, to); ok {
		writeJSON(w, http.StatusOK, manifest)
	}
}

// operateBackups counts the backups the staging directory holds: its entries
// named as an operate backup is, whatever their state. A directory not made
// yet holds none.
func operateBackups(staging string) (int, error) {
	entries, err := os.ReadDir(staging)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	held := 0
	for _, entry := range entries {
		if _, err := time.Parse(operateBackupLayout, entry.Name()); err == nil && entry.IsDir() {
			held++
		}
	}
	return held, nil
}

// OperateDrain is POST /operate/v1/drain's answer.
type OperateDrain struct {
	Draining bool `json:"draining"`
}

// serveOperateDrain begins this node's drain and answers at once: the drain
// finishes the turns running here and hands the seats back, and /ready and
// GET /operate/v1/health say how far it has got. One way, as SIGTERM's is.
func (a *App) serveOperateDrain(w http.ResponseWriter, r *http.Request) {
	log.InfoContext(r.Context(), "operate_drain_asked", "by", operateActor.Name, logging.Remote(auth.ClientOf(r)),
		"draining", a.runtime.ShuttingDown())
	a.operateDrain.begin(a.operate.Node)
	a.auditOperate(r, "drain", types.AuditApplied, 0)
	writeJSON(w, http.StatusAccepted, OperateDrain{Draining: true})
}

func (a *App) serveOperateStopBoxes(w http.ResponseWriter, r *http.Request) {
	// WithoutCancel, as a backup's: a caller that hangs up must not leave
	// some seats' boxes stopped and the rest running.
	stopped := a.operate.Node.StopHeldRuns(context.WithoutCancel(r.Context()), sandbox.RunStop{
		By: operateActor.Name, ByKind: string(operateActor.Kind),
		OperatorID: operateActor.OperatorID, Reason: operateStopReason,
	})
	outcome := types.AuditApplied
	if len(stopped.Failed) > 0 {
		outcome = types.AuditFailed
	}
	log.InfoContext(r.Context(), "operate_boxes_stopped", logging.Remote(auth.ClientOf(r)),
		"seats", len(stopped.Seats), "failed", len(stopped.Failed))
	a.auditOperate(r, "stop_boxes", outcome, len(stopped.Seats))
	writeJSON(w, http.StatusOK, map[string]any{"seats": stopped.Seats, "failed": stopped.Failed})
}

// auditOperate records one operate write on the runtime audit, as the
// operator surface records a call: the operate actor, the verb, what became of
// it, the client address and how many seats it acted on.
func (a *App) auditOperate(r *http.Request, verb string, outcome types.AuditOutcome, count int) {
	a.auditOperateRecord(r, types.OperatorActed{Tool: verb, Outcome: outcome, Count: count})
}

// auditOperateRecord is [App.auditOperate] for a record carrying more: the
// operate actor, transport and client are set here, whatever rec says.
func (a *App) auditOperateRecord(r *http.Request, rec types.OperatorActed) {
	rec.ActorName, rec.ActorKind = operateActor.Name, string(operateActor.Kind)
	rec.OperatorID, rec.Transport = operateActor.OperatorID, types.TransportOperate
	rec.Remote = a.guard.Client(r)
	apiOperator.Audit(r.Context(), a.audit, types.NewOperatorActed(rec))
}

// OperateLimits is the company's operator limits as the operate surface reads
// and writes them: each limit, null where none is set, and the version a
// write states it read.
type OperateLimits struct {
	MaxPeople            *int                   `json:"max_people"`
	MaxAgentSeats        *int                   `json:"max_agent_seats"`
	MaxStorageBytes      *int64                 `json:"max_storage_bytes"`
	StorageCountsBackups bool                   `json:"storage_counts_backups"`
	Notices              []coord.OperatorNotice `json:"notices"`
	// Hold is the company's hold, null where none is set.
	Hold *coord.OperatorHold `json:"hold"`
	// Withheld is the features withheld from the company, and PlanPage the
	// page a refusal of one links to, null where none is set.
	Withheld []coord.Feature `json:"withheld"`
	PlanPage *string         `json:"plan_page"`
	Version  uint64          `json:"version"`
	SetAt    *time.Time      `json:"set_at,omitempty"`
	// Storage is the last count of what the company stores, absent before
	// the first: read-only, never part of a write.
	Storage *OperateStorage `json:"storage,omitempty"`
}

// OperateStorage is the last storage count ([coord.StorageCount]).
type OperateStorage struct {
	Bytes       int64     `json:"bytes"`
	BackupBytes int64     `json:"backup_bytes"`
	CountedAt   time.Time `json:"counted_at"`
}

// operateLimitsOf is a record as the surface answers it, with the last count
// where there is one: every notice it holds, closed ones included, since only
// the writer removes them.
func operateLimitsOf(l coord.OperatorLimits, count *coord.StorageCount) OperateLimits {
	notices := l.Notices
	if notices == nil {
		notices = []coord.OperatorNotice{}
	}
	withheld := l.Withheld
	if withheld == nil {
		withheld = []coord.Feature{}
	}
	out := OperateLimits{MaxPeople: l.MaxPeople, MaxAgentSeats: l.MaxAgentSeats,
		MaxStorageBytes: l.MaxStorageBytes, StorageCountsBackups: l.StorageCountsBackups, Notices: notices,
		Hold: l.Hold, Withheld: withheld, Version: l.Version}
	if l.PlanPage != "" {
		page := l.PlanPage
		out.PlanPage = &page
	}
	if !l.SetAt.IsZero() {
		at := l.SetAt.UTC()
		out.SetAt = &at
	}
	if count != nil {
		out.Storage = &OperateStorage{Bytes: count.Bytes, BackupBytes: count.BackupBytes,
			CountedAt: count.CountedAt.UTC()}
	}
	return out
}

// storageCount is the last count for an answer, nil where none was taken or
// none can be read: the limits are answered either way, and an unread count
// is logged.
func (a *App) storageCount(r *http.Request) *coord.StorageCount {
	if a.operate.Storage == nil {
		return nil
	}
	count, found, err := a.operate.Storage.StorageCount(r.Context())
	if err != nil {
		log.WarnContext(r.Context(), "operate_storage_count_unread", "error", err)
		return nil
	}
	if !found {
		return nil
	}
	return &count
}

func (a *App) serveOperateLimits(w http.ResponseWriter, r *http.Request) {
	held, _, err := a.operate.Limits.OperatorLimits(r.Context())
	if err != nil {
		writeQueryError(w, r, "operate limits", queries.ClassifyFailure(err))
		return
	}
	writeJSON(w, http.StatusOK, operateLimitsOf(held, a.storageCount(r)))
}

// maxOperateLimitsBody bounds a limits write: four values, a version, every
// notice and the plan page at their widest, each escaped byte as a client may
// spell it.
const maxOperateLimitsBody = 32 << 10

// serveOperateSetLimits replaces the limits, at the version the caller read
// (0 before any is set): a write that lost its race to another is refused
// 409 stale_version, naming the version that holds.
func (a *App) serveOperateSetLimits(w http.ResponseWriter, r *http.Request) {
	raw, err := httpjson.ReadBody(w, r, maxOperateLimitsBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	// NOTICES LEFT OUT ARE KEPT, so a caller written before they existed
	// rewrites the limits without clearing them; `[]` or null clears them.
	var asked struct {
		MaxPeople            *int                    `json:"max_people"`
		MaxAgentSeats        *int                    `json:"max_agent_seats"`
		MaxStorageBytes      *int64                  `json:"max_storage_bytes"`
		StorageCountsBackups *bool                   `json:"storage_counts_backups"`
		Notices              *[]coord.OperatorNotice `json:"notices"`
		Hold                 *operateHoldWrite       `json:"hold"`
		Withheld             *[]coord.Feature        `json:"withheld"`
		PlanPage             *string                 `json:"plan_page"`
		Version              uint64                  `json:"version"`
	}
	if err = httpjson.DecodeStrict(raw, &asked); err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalid,
			map[string]string{"detail": err.Error()})
		return
	}
	// THE LIMITS AS THEY STOOD, for the audit's before and the storage
	// members and notices a write leaves out; a write at another version is
	// refused below by the store whatever this read saw.
	before, _, err := a.operate.Limits.OperatorLimits(r.Context())
	if err != nil {
		writeQueryError(w, r, "operate limits", queries.ClassifyFailure(err))
		return
	}
	// STORAGE MEMBERS LEFT OUT ARE KEPT, so a caller written before them
	// rewrites the other limits without lifting the storage limit.
	next := coord.OperatorLimits{MaxPeople: asked.MaxPeople, MaxAgentSeats: asked.MaxAgentSeats,
		MaxStorageBytes: before.MaxStorageBytes, StorageCountsBackups: before.StorageCountsBackups,
		Notices: before.Notices, Hold: before.Hold, Withheld: before.Withheld, PlanPage: before.PlanPage,
		SetAt: a.now().UTC(), Version: asked.Version}
	if named(raw, "max_storage_bytes") {
		next.MaxStorageBytes = asked.MaxStorageBytes
	}
	if asked.StorageCountsBackups != nil {
		next.StorageCountsBackups = *asked.StorageCountsBackups
	}
	if asked.Notices != nil || noticesNull(raw) {
		next.Notices = nil
		if asked.Notices != nil && len(*asked.Notices) > 0 {
			next.Notices = *asked.Notices
		}
	}
	// THE HOLD LEFT OUT IS KEPT, so a caller written before it never lifts
	// it; null lifts it, and a hold kept keeps when it began (ADR-0205).
	if named(raw, "hold") {
		next.Hold = nil
		if asked.Hold != nil {
			next.Hold = &coord.OperatorHold{Reason: asked.Hold.Reason, Since: next.SetAt}
			if before.Hold != nil {
				next.Hold.Since = before.Hold.Since
			}
		}
	}
	// WITHHELD FEATURES AND THE PLAN PAGE LEFT OUT ARE KEPT, so a caller
	// written before them never gives a feature back; `[]` or null clears
	// them (ADR-0209).
	if named(raw, "withheld") {
		next.Withheld = nil
		if asked.Withheld != nil {
			next.Withheld = canonicalWithheld(*asked.Withheld)
		}
	}
	if named(raw, "plan_page") {
		next.PlanPage = ""
		if asked.PlanPage != nil {
			if *asked.PlanPage == "" {
				httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalid, map[string]string{
					"detail": "plan_page is an https address, or null for none"})
				return
			}
			next.PlanPage = *asked.PlanPage
		}
	}
	if err = next.Validate(); err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalid,
			map[string]string{"detail": err.Error()})
		return
	}
	stored, ok, err := a.operate.Limits.SetOperatorLimits(r.Context(), next)
	switch {
	case err != nil:
		writeQueryError(w, r, "operate limits", queries.ClassifyFailure(err))
		return
	case !ok:
		held, _, readErr := a.operate.Limits.OperatorLimits(r.Context())
		detail := httpjson.Detail{"detail": "the limits changed after they were read; " +
			"read them again and write at the version they hold"}
		if readErr == nil {
			detail["version"] = held.Version
		}
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeStaleVersion, detail)
		return
	}
	log.InfoContext(r.Context(), "operate_limits_set", logging.Remote(auth.ClientOf(r)), "version", stored.Version,
		"max_people", limitWords(stored.MaxPeople), "max_agent_seats", limitWords(stored.MaxAgentSeats),
		"was_max_people", limitWords(before.MaxPeople),
		"was_max_agent_seats", limitWords(before.MaxAgentSeats),
		"max_storage_bytes", storageWords(stored.MaxStorageBytes),
		"was_max_storage_bytes", storageWords(before.MaxStorageBytes),
		"storage_counts_backups", stored.StorageCountsBackups,
		"notices", len(stored.Notices), "was_notices", len(before.Notices),
		"hold", holdWords(stored.Hold), "was_hold", holdWords(before.Hold),
		"withheld", featureWords(stored.Withheld), "was_withheld", featureWords(before.Withheld))
	a.auditOperateRecord(r, types.OperatorActed{Tool: "set_limits", Outcome: types.AuditApplied,
		Limits: &types.LimitsChange{Before: limitsSet(before), After: limitsSet(stored)}})
	writeJSON(w, http.StatusOK, operateLimitsOf(stored, a.storageCount(r)))
}

// operateHoldWrite is the hold a limits write sets: its reason alone, since
// when it began is the engine's to keep.
type operateHoldWrite struct {
	Reason coord.NoticeKind `json:"reason"`
}

// holdWords is the hold as a log line and the audit say it: its reason, or
// none.
func holdWords(h *coord.OperatorHold) string {
	if h == nil {
		return "none"
	}
	return string(h.Reason)
}

// canonicalWithheld is features in the order the record holds them
// ([coord.Features]), one this engine does not name last, where Validate
// refuses it; a feature named twice stays twice, refused the same way.
func canonicalWithheld(features []coord.Feature) []coord.Feature {
	out := slices.Clone(features)
	rank := func(f coord.Feature) int {
		if i := slices.Index(coord.Features, f); i >= 0 {
			return i
		}
		return len(coord.Features)
	}
	slices.SortStableFunc(out, func(a, b coord.Feature) int { return rank(a) - rank(b) })
	return out
}

// featureWords is the withheld features as a log line says them.
func featureWords(features []coord.Feature) string {
	if len(features) == 0 {
		return "none"
	}
	return words.And(features)
}

// named reports whether a limits write names member, null included, matching
// keys without regard to case as encoding/json does, so a key the decode
// took is never read as left out.
func named(raw []byte, member string) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil {
		return false
	}
	for k := range members {
		if strings.EqualFold(k, member) {
			return true
		}
	}
	return false
}

// storageWords is the storage limit as a log line says it.
func storageWords(limit *int64) string {
	if limit == nil {
		return "none"
	}
	return strconv.FormatInt(*limit, 10)
}

// noticesNull reports a limits write that names `notices` as null, which
// clears them where leaving the member out keeps them.
func noticesNull(raw []byte) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil {
		return false
	}
	value, named := members["notices"]
	return named && string(value) == "null"
}

// limitsSet is the limits as the audit records them: each notice by its id
// alone, since its words are the writer's to keep.
func limitsSet(l coord.OperatorLimits) types.OperatorLimitsSet {
	out := types.OperatorLimitsSet{MaxPeople: l.MaxPeople, MaxAgentSeats: l.MaxAgentSeats,
		MaxStorageBytes: l.MaxStorageBytes, StorageCountsBackups: l.StorageCountsBackups}
	if l.Hold != nil {
		out.Hold = string(l.Hold.Reason)
	}
	for _, f := range l.Withheld {
		out.Withheld = append(out.Withheld, string(f))
	}
	out.PlanPage = l.PlanPage
	for _, n := range l.Notices {
		out.Notices = append(out.Notices, n.ID)
	}
	return out
}

// limitWords is a limit as a log line says it: its number, or none.
func limitWords(limit *int) string {
	if limit == nil {
		return "none"
	}
	return strconv.Itoa(*limit)
}
