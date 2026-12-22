package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"

	"github.com/crewlet/crewlet/internal/api/artifactsapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/artifactserve"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/static"
)

// THE ARTIFACTS SURFACE'S WIRING: its routes and its read questions over the
// engine's estate router (so a node whose own copy is out of service answers
// through a peer's, and a node without `data` through a data node), the chart
// the rest of the API decides by, the company's own artifacts settings read per
// decision, the Tier A plan quotas this node stamps, the upload pipeline the
// engine builds on first use, Worklet, which a link to a work item is
// checked against, and the frames minted for the artifact origin where the
// deployment names one.

// artifactsSurfaces builds the artifacts surface and its questions' source, or
// neither on an engine built with no estate router (which serves no estate to
// route).
//
// ONE GATE FOR BOTH, so a route and a question decide who may read a private
// artifact by one admission, and record the admin path's override by one rule.
func artifactsSurfaces(e *engine.Engine, boot *config.Bootstrap) (
	*artifactsapi.Service, *queries.ArtifactsSource, error) {

	arts, routed := engine.ArtifactsEstate(e)
	if !routed {
		return nil, nil, nil
	}
	gate := artifactsGate(e, boot, arts)
	// THE READY REPORTS ARE COUNTED INTO THE ENGINE'S OWN METER, beside the
	// events its recording sites count, so the burn alarm judges one ledger.
	ready, err := objectives.NewBeacon(e.Objectives(), nil, e.FleetTime())
	if err != nil {
		return nil, nil, fmt.Errorf("api: the ready beacon: %w", err)
	}
	opts := artifactsapi.Options{
		Gate: gate, Reads: arts, Writes: arts, Objects: engineObjects{e: e}, Ready: ready,
		// THE COMMENT THREADS, and who each comment wakes and tells, decided
		// as the agent tools decide it.
		Comments: arts, Routing: engine.ArtifactCommentRouter(e),
		// THE PIPELINE IS ASKED FOR PER REQUEST: the engine builds it on
		// first use, and a node that cannot (no object store, no
		// coordination store) answers the upload routes with why.
		Uploads: func() (artifactsapi.Pipeline, error) {
			pipeline, err := e.ArtifactUploads() //nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
			if err != nil {
				return nil, err
			}
			return pipeline, nil
		},
		WorkItems: func() (artifactsapi.WorkItems, error) { return companyWorklet(e) },
	}
	// THE FRAMES, only where the deployment names an artifact origin: the
	// ticket codec and the origin are the ones the origin's own handler is
	// built from (engine.ArtifactServing), so a frame minted here and the
	// document it loads there are one reading of the keyring and the URL.
	if boot.API.Artifacts.ExternalBase() != "" {
		tickets, origins, err := engine.ArtifactServing(e, boot) //nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
		if err != nil {
			return nil, nil, fmt.Errorf("api: the artifact frames: %w", err)
		}
		embedded, err := fs.Sub(static.FS(), "artifacts")
		if err != nil {
			return nil, nil, fmt.Errorf("api: the embedded artifact tree: %w", err)
		}
		frames, err := artifactserve.NewFrames(tickets, origins, embedded)
		if err != nil {
			return nil, nil, fmt.Errorf("api: the artifact frames: %w", err)
		}
		opts.Frames = frames
	}
	surface, err := artifactsapi.New(opts)
	if err != nil {
		return nil, nil, err
	}
	return surface, &queries.ArtifactsSource{Gate: gate, Reads: arts, Comments: surface}, nil
}

// artifactsGate is THE admission to one artifact on this node, for every
// surface that touches one (the artifacts' routes and questions and the
// datastore's alike): the artifact's head and its reader records through the
// estate router, the chart the rest of the API decides by, the company's own
// artifacts settings read per decision, the company's roster, the Tier A
// plan quotas this node stamps, and the address every artifact's link is on.
func artifactsGate(e *engine.Engine, boot *config.Bootstrap, arts estate.Artifacts) artifactsapi.Gate {
	return artifactsapi.Gate{
		Heads: arts, Chart: engine.ChartAuthorityOf(e), Marks: arts,
		Roster: companyRoster{e: e}, Limits: boot.Artifacts.Stamp,
		ExternalBase: boot.API.ExternalBase(), Clock: e.FleetTime(),
		Company: func() config.CompanyArtifacts {
			if company, _ := companyConfig(e); company != nil {
				return company.Artifacts
			}
			return config.CompanyArtifacts{}
		},
	}
}

// companyWorklet is Worklet as a link to a work item reads it, through the
// estate router: [artifactsapi.ErrWorkletNotUp] on a node not yet handed a
// company, and [artifactsapi.ErrNoWorklet] for a company whose work items
// another tracker keeps.
//
// ASKED PER REQUEST, for the reason the human write surface asks for its
// halves per request: Worklet comes up with the node's first company, which a
// node that booted with none meets after this surface is serving.
// [engine.Engine.NativeStarted] first, because it is monotonic, so a Worklet
// read as absent after it is one this company does not run.
func companyWorklet(e *engine.Engine) (artifactsapi.WorkItems, error) {
	if !e.NativeStarted() {
		return nil, artifactsapi.ErrWorkletNotUp
	}
	work, ok := engine.OperatorWork(e)
	if !ok {
		return nil, artifactsapi.ErrNoWorklet
	}
	return work, nil
}

// engineObjects is the engine's object store as the artifacts surface reads a
// version's bytes through it, verified: a node running none answers every read
// with the engine's own refusal.
type engineObjects struct{ e *engine.Engine }

func (o engineObjects) Open(ctx context.Context, obj objstore.Object) (io.ReadCloser, error) {
	return o.e.OpenObject(ctx, obj)
}

func (o engineObjects) OpenServed(ctx context.Context, obj objstore.Object) (io.ReadCloser, error) {
	return o.e.ServeObject(ctx, obj)
}

// companyRoster is the running company's units and seats, as the chart holds
// them on this node: what a listing's relations are enumerated over.
type companyRoster struct{ e *engine.Engine }

// Units is every unit key of the running company.
func (c companyRoster) Units(context.Context) ([]string, error) {
	_, o := companyConfig(c.e)
	if o == nil {
		return nil, artifactsapi.ErrNoRoster
	}
	var keys []string
	for u := range o.AllUnits() {
		keys = append(keys, u.Key())
	}
	return keys, nil
}

// Seats is every seat of the running company, each marked as an agent's or a
// person's.
func (c companyRoster) Seats(context.Context) ([]artifactsapi.RosterSeat, error) {
	_, o := companyConfig(c.e)
	if o == nil {
		return nil, artifactsapi.ErrNoRoster
	}
	var seats []artifactsapi.RosterSeat
	for r := range o.AllRoles() {
		seats = append(seats, artifactsapi.RosterSeat{Handle: r.Handle(), Agent: r.IsAgent()})
	}
	return seats, nil
}
