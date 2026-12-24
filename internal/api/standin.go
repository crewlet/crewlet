package api

import (
	"cmp"
	"fmt"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/words"
)

// EngineFailed is a node's engine that can't run, beside [StatusEngineFailed]: how many
// have failed in a row, since when, and when the next is started. NEVER WHY: /health is
// anybody's, and an error names files, addresses and what a document holds.
type EngineFailed struct {
	Tries   int       `json:"tries"`
	Since   time.Time `json:"since"`
	NextTry time.Time `json:"next_try"`
}

// failedEngine is the engine a [Boot] stands in for.
type failedEngine struct {
	EngineFailed
	// version is the release that failed, not this process's own, which may be the one
	// before it.
	version string
	// why is its error, told to whoever admin lets through.
	why   string
	admin func(*http.Request) bool
}

// NewStandIn is the boot surface of a node whose engine can't run, until the next is
// started (ADR-3451): engine is the last that failed.
func NewStandIn(bootstrap *config.Bootstrap, nodeID string, engine engineparent.Waiting) (*Boot, error) {
	b, err := NewBoot(bootstrap, nodeID)
	if err != nil {
		return nil, err
	}
	b.failed = &failedEngine{
		EngineFailed: EngineFailed{Tries: engine.Tries, Since: engine.Since.UTC(), NextTry: engine.Next.UTC()},
		version:      cmp.Or(engine.Version, version.String()),
		why:          engine.Error,
		admin:        auth.NodeAdmin(bootstrap),
	}
	return b, nil
}

// retryAfter is what is left until the next engine starts.
func (e *failedEngine) retryAfter() time.Duration { return max(time.Until(e.NextTry), time.Second) }

// refusal is what an answer to r says of it.
func (e *failedEngine) refusal(r *http.Request) httpjson.Detail {
	why := "why the engine failed is in this node's log, and in this answer to a token of the node's own " +
		"(api.auth.tokens) that holds admin"
	if e.admin(r) {
		why = e.why
	}
	return httpjson.Detail{
		"detail": why,
		"hint": fmt.Sprintf("the engine has failed %s since %s, and is started again at %s",
			words.Count(e.Tries, "time", "times"), e.Since.Format(time.RFC3339), e.NextTry.Format(time.RFC3339)),
		"failed": e.EngineFailed,
	}
}

// page is what a person who opens the dashboard is told of it.
func (e *failedEngine) page() []string {
	return []string{"Its engine has failed " + words.Count(e.Tries, "time", "times") + ". The next try is in " +
		spoken(time.Until(e.NextTry)) + ", and this page opens by itself once one works.",
		"The server's log says why."}
}

// pageAsks is how long that page waits before it asks again: never into the moment the
// next engine takes the listener over, since a browser that finds nobody there gives up.
func (e *failedEngine) pageAsks() time.Duration {
	if left := max(time.Until(e.NextTry), 0); left <= BootRetryAfter {
		return left + BootRetryAfter
	}
	return BootRetryAfter
}
