package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
)

// WHAT THE ADVISOR DOES BY ITSELF, SENT (ADR-3361): a request of this node's own API, made as
// the engine, so the route's guard, the drain gate and the audit judge it as they do a
// person's. This file says how a request is put together and what of its answer the model
// reads; which there are is the authority table's, and which to send the model's.

// advisorActs is what a look may do by itself, over this node's API.
type advisorActs struct {
	company func(context.Context) (*config.Company, string, error)
	send    *auth.EngineRequests
	// alone is what it may send, set once every route is mounted ([advisorActs.open]).
	alone *catalog.Alone
}

var _ modelpass.Acts = (*advisorActs)(nil)

func newAdvisorActs(company func(context.Context) (*config.Company, string, error)) (*advisorActs, error) {
	send, err := auth.NewEngineRequests(queries.AdvisorPrincipal())
	if err != nil {
		return nil, fmt.Errorf("api: what the Advisor does by itself: %w", err)
	}
	return &advisorActs{company: company, send: send}, nil
}

// open lets it send to the App whose routes and handler these are, once: from [New], when the
// table is complete and before anything is served.
func (s *advisorActs) open(routes []catalog.Route, h http.Handler) error {
	alone, err := catalog.NewAlone(routes)
	if err != nil {
		return fmt.Errorf("api: what the Advisor does by itself: %w", err)
	}
	for _, pattern := range alone.Patterns() {
		if _, known := aloneAnswers[pattern]; !known {
			return fmt.Errorf("api: the engine may send %s by itself and nothing says what its path names and "+
				"what of its answer a model may read: add its row to aloneAnswers", pattern)
		}
	}
	s.alone = alone
	return s.send.Bind(h)
}

// aloneAnswer is one request the engine may make by itself: the names the company has for the
// one wildcard of its path, nil where it has none, and the fields of its answer a model is handed.
type aloneAnswer struct {
	names func(*config.Company) []string
	told  []string
}

// aloneAnswers is every one of them. A FIELD NOT NAMED IS NOT HANDED OVER: an answer can say
// who asked and which account a model is signed in to, and what the Advisor reads of either is
// without them too.
var aloneAnswers = map[string]aloneAnswer{
	"POST /llm/providers/{key}/check": {names: modelsOf, told: []string{"entry", "node", "state", "smoke", "started_at",
		"deadline", "ended_at", "check", "failure"}},
	"POST /llm/providers/{key}/host-login/check": {names: modelsOf, told: []string{"node", "state", "method", "detail",
		"checked_at", "shares_login_with"}},
	"POST /llm/providers/{key}/retry": {names: modelsOf, told: []string{"node", "cleared", "still", "failed"}},
	"POST /mcp-servers/{name}/check": {names: toolServersOf, told: []string{"server", "seat", "at", "node", "ok", "nodes",
		"server_info", "tools", "warnings"}},
	"POST /mcp-servers/{name}/retry": {names: toolServersOf, told: []string{"server", "seat", "at", "node"}},
	"POST /gitlet/repair":            {told: []string{"repairing", "copies", "coverage"}},
}

// refusalTold is what a model is handed of a refusal: why, in the route's words.
var refusalTold = []string{"error", "reason", "message", "detail", "hint"}

// modelsOf, toolServersOf and agentsOf are what company calls its own.
func modelsOf(c *config.Company) []string { return c.Providers.ProviderOrder() }

func toolServersOf(c *config.Company) []string {
	var out []string
	for _, server := range c.MCPServers {
		out = append(out, server.Name)
	}
	return out
}

func agentsOf(c *config.Company) []string {
	var out []string
	for role := range c.EachRole() {
		if role.Kind != org.KindHuman {
			out = append(out, role.IdentityKey())
		}
	}
	return out
}

// Document says what the Advisor may send by itself, or all there is to know of one.
func (s *advisorActs) Document(route string) (string, error) { return s.alone.Document(route) }

// Name is the request args name. THE SETTING IS READ AGAIN FOR EACH, so an administrator who
// turns it off ends what a look already under way may do. What its path and its body name has
// to be the company's own, so no word of the model's stands in what the finding says was done.
func (s *advisorActs) Name(ctx context.Context, args map[string]any) (modelpass.Request, error) {
	named, err := s.alone.Name(args)
	if err != nil {
		return modelpass.Request{}, err
	}
	company, _, err := s.company(ctx)
	switch {
	case err != nil:
		return modelpass.Request{}, errors.New("the company's configuration could not be read just now, so nothing was " +
			"sent: ask once more")
	case !company.Advisor.MayActAlone():
		return modelpass.Request{}, errors.New("an administrator turned off what you may do by yourself, so nothing was " +
			"sent: give it as advice")
	}
	for wildcard, value := range named.Path {
		if err := among(wildcard, value, aloneAnswers[named.Route].names(company)); err != nil {
			return modelpass.Request{}, err
		}
	}
	did := named.Did
	if body, _ := args["body"].(map[string]any); body["seat"] != nil && body["seat"] != "" {
		seat, _ := body["seat"].(string)
		if err := among("seat", seat, agentsOf(company)); err != nil {
			return modelpass.Request{}, err
		}
		did += " for agent " + seat
	}
	return modelpass.Request{Did: did, Method: named.Request.Method, Path: named.Request.Path,
		Send: func(ctx context.Context) (modelpass.Reply, error) { return s.sent(ctx, named) }}, nil
}

// among refuses a value the company has none of, saying what it has.
func among(what, value string, has []string) error {
	if slices.Contains(has, value) {
		return nil
	}
	if len(has) == 0 {
		return fmt.Errorf("%s is %q, and the company has none", what, value)
	}
	return fmt.Errorf("%s is %q, which the company does not have: it has %s", what, value, strings.Join(has, ", "))
}

// sent sends one request as the engine, and answers what a model may read of its answer.
func (s *advisorActs) sent(ctx context.Context, named catalog.AloneRequest) (modelpass.Reply, error) {
	request := named.Request
	request.ReadLimit = exec.PreviewMaxResponseBytes
	answered, err := s.send.Do(ctx, request)
	if err == nil && len(answered.Body) == 0 {
		// A HANDLER THAT WROTE NOTHING left with its caller, the look's own end; every one of
		// these routes writes a body, whatever it answers.
		err = fmt.Errorf("%s answered nothing", named.Route)
	}
	if err != nil {
		log.WarnContext(ctx, "advisor_act_unanswered", "route", named.Route, "error", err.Error())
		return modelpass.Reply{}, err
	}
	reply := modelpass.Reply{Status: answered.Status}
	said := objectOf(answered)
	if said == nil {
		reply.Answer = "its answer is too long to read"
		return reply, nil
	}
	told := aloneAnswers[named.Route].told
	if answered.Status >= http.StatusBadRequest {
		told = refusalTold
		reply.Code, _ = said["error"].(string)
	}
	answer := map[string]any{}
	for _, field := range told {
		if v, has := said[field]; has {
			answer[field] = v
		}
	}
	reply.Answer = answer
	return reply, nil
}

// objectOf is the JSON object an answer is, nil where it was cut at its bound or is none.
func objectOf(answered exec.Response) map[string]any {
	var said map[string]any
	if answered.Truncated || json.Unmarshal(answered.Body, &said) != nil {
		return nil
	}
	return said
}
