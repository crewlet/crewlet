package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/version"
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
)

// operateFeatures is every feature this build serves, in the order the
// capabilities document lists them.
var operateFeatures = []OperateFeature{
	FeatureOperateHealth, FeatureOperateRevision, FeatureOperateFleet,
	FeatureOperateIntegrations, FeatureOperateUsage, FeatureOperateMembers,
	FeatureOperateSchedule, FeatureOperateBackup, FeatureOperateDrain,
	FeatureOperateStopBoxes,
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
	// People pages the identity directory ([engine.Engine.People]).
	People operatePeople
	// Node drains this node and stops its boxes ([engine.Engine]).
	Node operateNode
}

// operateDocument is the active company document and its revision, redacted.
type operateDocument interface {
	DocumentOf(ctx context.Context) (*config.Company, store.Revision, error)
}

// operatePeople is one page of the identity directory.
type operatePeople interface {
	People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error)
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
		// THE GRANT FIRST, before the path is matched: a caller without
		// it learns nothing of which operate routes exist.
		if !grant.Admits(a.guard.Credential(r)) {
			log.Warn("operate_refused", "route", r.URL.Path, "method", r.Method,
				"remote", a.guard.Client(r))
			httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
			return
		}
		routes.ServeHTTP(w, r)
	}))
	log.Info("operate_mounted", "path", auth.OperatePrefix, "versions", OperateVersions())
}

// operateV1 is version 1 of the operate routes.
func (a *App) operateV1(mount func(string, http.HandlerFunc)) {
	const v = auth.OperatePrefix + "v1/"
	mount("GET "+v+"health", a.serveOperateHealth)
	mount("GET "+v+"revision", a.serveOperateRevision)
	mount("GET "+v+"fleet", a.serveOperateFleet)
	mount("GET "+v+"integrations", a.serveOperateIntegrations)
	mount("GET "+v+"usage", a.serveOperateUsage)
	mount("GET "+v+"members", a.serveOperateMembers)
	mount("GET "+v+"schedule", a.serveOperateSchedule)
	mount("POST "+v+"backup", a.serveOperateBackup)
	mount("POST "+v+"drain", a.serveOperateDrain)
	mount("POST "+v+"stop-boxes", a.serveOperateStopBoxes)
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

// OperateRevision is GET /operate/v1/revision: the active revision and its
// document, credentials masked as `GET /config` masks them.
type OperateRevision struct {
	RevisionID  string          `json:"revision_id"`
	ParentID    string          `json:"parent_revision_id,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	ActivatedAt *time.Time      `json:"activated_at,omitempty"`
	Document    *config.Company `json:"document"`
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
	out := OperateRevision{RevisionID: revision.ID, ParentID: revision.ParentID,
		CreatedAt: revision.CreatedAt.UTC(), Document: company}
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

func (a *App) serveOperateBackup(w http.ResponseWriter, r *http.Request) {
	dir := filepath.Join(a.operateStaging, a.now().UTC().Format(operateBackupLayout))
	a.takeBackup(w, r, operateActor, dir)
}

// OperateDrain is POST /operate/v1/drain's answer.
type OperateDrain struct {
	Draining bool `json:"draining"`
}

// serveOperateDrain begins this node's drain and answers at once: the drain
// finishes the turns running here and hands the seats back, and /ready and
// GET /operate/v1/health say how far it has got. One way, as SIGTERM's is.
func (a *App) serveOperateDrain(w http.ResponseWriter, _ *http.Request) {
	if !a.runtime.ShuttingDown() {
		log.Info("operate_drain_begun", "by", operateActor.Name)
	}
	a.operateDrain.begin(a.operate.Node)
	writeJSON(w, http.StatusAccepted, OperateDrain{Draining: true})
}

func (a *App) serveOperateStopBoxes(w http.ResponseWriter, r *http.Request) {
	stopped := a.operate.Node.StopHeldRuns(r.Context(), sandbox.RunStop{
		By: operateActor.Name, ByKind: string(operateActor.Kind),
		OperatorID: operateActor.OperatorID, Reason: operateStopReason,
	})
	log.Info("operate_boxes_stopped", "seats", len(stopped.Seats), "failed", len(stopped.Failed))
	writeJSON(w, http.StatusOK, map[string]any{"seats": stopped.Seats, "failed": stopped.Failed})
}
