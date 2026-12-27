package check

import (
	"context"
	"fmt"
	"regexp"
	"slices"
)

// Probe is one read at a vendor an integration declares, in its own package
// beside the typed client it runs on.
type Probe struct {
	// Integration is the integration's kind ("github"), Name the probe's
	// ("workflow_run").
	Integration, Name string
	// Title is what people call an integration the engine has no name of its
	// own for: an installed module's. Empty for a built-in one.
	Title string
	// Params are the target's parameters, in order.
	Params []ProbeParam
	// Fields are the result fields a run observes, the first the one a
	// condition reads by default ("conclusion").
	Fields []string
	// Credential is what the probe reads with, Permission what that
	// credential must hold, each in the vendor's words.
	Credential, Permission string
	// Calls is the vendor calls one run makes.
	Calls int
	// Said is what the probe reads, as a docs line says it.
	Said string
}

// ProbeParam is one probe parameter: one of the company's values, or a value
// held to a pattern under one.
type ProbeParam struct {
	Name string
	// Bound is a parameter whose value must be one the company holds
	// ([Bounds.Values]).
	Bound bool
	// Pattern holds an unbound parameter's value.
	Pattern *regexp.Regexp
	// Says is the pattern in words, where its declaration has them.
	Says string
	// Optional is a parameter a target may leave out.
	Optional bool
}

// Observation is what one probe run read.
type Observation struct {
	// Values are the probe's declared fields as read, each a typed value;
	// a field the run found nothing for is absent.
	Values map[string]string
	// Said is the integration's sentence for the reading: "The latest run of
	// deploy.yml on main succeeded."
	Said string
	// Pending is a reading of something the vendor has not settled (a run
	// queued or running, a zone pending): a condition it does not meet yet is
	// [OutcomePending], never a failure.
	Pending bool
}

// Prober runs one integration's declared probes, with the credential the
// engine already reads that integration with.
type Prober interface {
	// Holds reports whether the credential holds probe's read. A probe is
	// offered only where it does, so no permission is added for one.
	Holds(ctx context.Context, probe string) (bool, error)
	// Run reads once.
	Run(ctx context.Context, probe string, target map[string]string) (Observation, error)
}

// Probes are declared probes, as the caller assembles them from each
// integration's package.
type Probes []Probe

// Lookup is the probe of integration named name.
func (ps Probes) Lookup(integration, name string) (Probe, bool) {
	i := slices.IndexFunc(ps, func(p Probe) bool { return p.Integration == integration && p.Name == name })
	if i < 0 {
		return Probe{}, false
	}
	return ps[i], true
}

// Check holds a declaration to what a probe must say, for each
// integration's own test.
func (p Probe) Check() error {
	switch {
	case p.Integration == "" || p.Name == "":
		return fmt.Errorf("%w: a probe names its integration and itself", ErrInvalid)
	case len(p.Fields) == 0:
		return fmt.Errorf("%w: probe %s.%s observes no field", ErrInvalid, p.Integration, p.Name)
	case p.Credential == "" || p.Permission == "" || p.Said == "":
		return fmt.Errorf("%w: probe %s.%s names no credential, permission or reading", ErrInvalid,
			p.Integration, p.Name)
	case p.Calls < 1:
		return fmt.Errorf("%w: probe %s.%s makes no call", ErrInvalid, p.Integration, p.Name)
	}
	bound := false
	for _, param := range p.Params {
		if param.Bound == (param.Pattern != nil) {
			return fmt.Errorf("%w: probe %s.%s parameter %q is either bound or held to a pattern",
				ErrInvalid, p.Integration, p.Name, param.Name)
		}
		bound = bound || (param.Bound && !param.Optional)
	}
	if !bound {
		return fmt.Errorf("%w: probe %s.%s has no required bound parameter, so its target is not the "+
			"company's", ErrInvalid, p.Integration, p.Name)
	}
	return nil
}
