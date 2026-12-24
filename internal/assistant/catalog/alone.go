package catalog

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/authz"
)

// WHAT CREWLET MAY SEND BY ITSELF (ADR-3361): the changes whose verb the authority table lets
// the engine make unasked ([authz.AloneOf]), as the Advisor's model finds them, reads about them
// and names one. THE LIST IS THE TABLE'S and its words are the API reference's, so a row marked
// there is a request the model knows of once its route is mounted, and nothing here says what
// any of them is good for. What decides one sent is the route's own guard, as anybody's.

// Alone is what Crewlet may send by itself.
type Alone struct{ table *RouteTable }

// NewAlone is the changes among routes that the engine may make unasked. It refuses one that
// nothing says in words once it was sent ([resource.Done]): its history would name a request.
func NewAlone(routes []Route) (*Alone, error) {
	table, err := NewRouteTable(slices.DeleteFunc(slices.Clone(routes), func(r Route) bool {
		alone, _ := authz.AloneOf(r.Action)
		return r.reads() || !alone
	}))
	if err != nil {
		return nil, err
	}
	for _, r := range table.routes {
		if res, _ := resourceOf(r); res.Done == "" {
			return nil, fmt.Errorf("catalog: Crewlet may send %s by itself and nothing says what it did: give its "+
				"resource a Done", r.Pattern)
		}
	}
	return &Alone{table: table}, nil
}

// Patterns are its routes, sorted.
func (a *Alone) Patterns() []string { return a.table.patterns(func(Route) bool { return true }) }

// Document says what each of them does, or all the API reference says of the one route names.
func (a *Alone) Document(route string) (string, error) {
	if route == "" {
		var b strings.Builder
		for _, r := range a.table.routes {
			doc, _ := docOf(r.Pattern)
			fmt.Fprintf(&b, "%s: %s\n", r.Pattern, doc.Summary)
		}
		return b.String(), nil
	}
	r, err := a.lookup(route)
	if err != nil {
		return "", err
	}
	return documented(r, "you may send it by yourself"), nil
}

// lookup is the route named, or what is wrong with the name.
func (a *Alone) lookup(route string) (Route, error) {
	r, ok := a.table.Lookup(route)
	if ok {
		return r, nil
	}
	if r, values, filled := a.table.Filled(route); filled {
		return Route{}, fmt.Errorf("%q is a filled-in address: name the route as %s with path %s", route, r.Pattern,
			pathSaid(values))
	}
	return Route{}, fmt.Errorf("%q is nothing you may send by yourself: these are %s", route, strings.Join(a.Patterns(), ", "))
}

// AloneRequest is one request Crewlet may send by itself, named and not sent.
type AloneRequest struct {
	Request exec.Request
	// Route is the pattern it is on, and Path each wildcard's value.
	Route string
	Path  map[string]string
	// Did is what it does, as it is said once it was sent ("Tested MCP server linear").
	Did string
}

// Name is the one request args name: a route of the list, its wildcards filled from path, its
// query and its body.
func (a *Alone) Name(args Args) (AloneRequest, error) {
	r, err := a.lookup(args.String("route"))
	if err != nil {
		return AloneRequest{}, err
	}
	path, err := pathValues(args["path"])
	if err != nil {
		return AloneRequest{}, err
	}
	query, err := queryValues(args["query"])
	if err != nil {
		return AloneRequest{}, err
	}
	if _, asked := query[authz.DryRunQuery]; asked {
		return AloneRequest{}, fmt.Errorf("leave %s out: nothing is done by a request that only checks itself", authz.DryRunQuery)
	}
	req, err := fill(r.Pattern, path, query)
	if err != nil {
		return AloneRequest{}, err
	}
	if req.Body, err = bodyOf(args); err != nil {
		return AloneRequest{}, err
	}
	res, _ := resourceOf(r)
	did := strings.ReplaceAll(res.Done, "%s", phrased(res.Noun, addressValue(path)))
	return AloneRequest{Request: req, Route: r.Pattern, Path: path, Did: did}, nil
}

// bodyOf is a call's body as it is sent, nil where the call names none.
func bodyOf(args Args) ([]byte, error) {
	body, given := args["body"]
	if !given {
		return nil, nil
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("the body does not encode: %w", err)
	}
	if len(encoded) > GenericBodyBytes {
		return nil, fmt.Errorf("the body is %d bytes and the most a change through the API carries is %d; send a "+
			"narrower change", len(encoded), GenericBodyBytes)
	}
	return encoded, nil
}
