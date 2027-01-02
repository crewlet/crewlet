package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/paced"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/nodeprogram"
)

// WHAT THE LINE ON A NEW SERVER FETCHES, before that server has anything that could sign a request. EXEMPT FROM THE GUARD, AND NOT PUBLIC, as what
// it asks later is ([App.mountNodeJoin]).
//
//   - GET /join.sh is the script. It holds no secret: where the dashboard is, and the sums of the programs.
//   - GET /fleet/join/{id}/programs/{sum} is one of those, for a machine that has the code of that id.

// NodeJoinPrograms is what the line gets from the node that answers it ([engine.NodeJoins]).
type NodeJoinPrograms interface {
	Script() (string, error)
	Program(ctx context.Context, id, sum string) (io.Reader, int64, error)
}

const (
	joinScript  = "GET " + nodeprogram.ScriptPath
	joinProgram = "GET " + nodejoin.AskPath + "{id}/programs/{sum}"
)

const (
	// maxJoinPrograms is how many are sent at once. Each keeps a core busy for the seconds that it is compressed in, and anybody can ask.
	maxJoinPrograms = 4

	// joinProgramAgain is how many seconds a machine waits that came while so many were: most of them are sent by then.
	joinProgramAgain = 5
)

// joinSending has a place for each program that is being sent.
type joinSending chan struct{}

func (a *App) mountJoinPrograms(mux httpjson.Router) {
	sending := make(joinSending, maxJoinPrograms)
	mux.Handle(joinScript, http.HandlerFunc(a.serveJoinScript))
	mux.Handle(joinProgram, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serveJoinProgram(w, r, sending) }))
}

func (a *App) serveJoinScript(w http.ResponseWriter, r *http.Request) {
	script, err := a.nodeJoins.Script()
	if err != nil {
		log.InfoContext(r.Context(), "api_node_join_no_script", "error", err)
		refuseJoinProgram(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(script)))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, script)
}

// serveJoinProgram sends one. THE PLACE IS TAKEN BEFORE ANYTHING IS READ, since nobody has proved anything by then.
func (a *App) serveJoinProgram(w http.ResponseWriter, r *http.Request, sending joinSending) {
	select {
	case sending <- struct{}{}:
		defer func() { <-sending }()
	default:
		httpjson.UnavailableWith(w, httpjson.CodeJoinProgramsBusy, joinProgramAgain, nil)
		return
	}
	id, sum := r.PathValue("id"), r.PathValue("sum")
	program, size, err := a.nodeJoins.Program(r.Context(), id, sum)
	if err != nil {
		log.DebugContext(r.Context(), "api_node_join_no_program", logging.Remote(auth.ClientOf(r)), "error", err)
		refuseJoinProgram(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	send := paced.Send
	if pagepolicy.AcceptsGzip(r.Header) {
		w.Header().Set("Content-Encoding", "gzip")
		send = paced.SendGzip
	} else {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	if err := send(w, program, time.Now); err != nil {
		log.InfoContext(r.Context(), "api_node_join_program_unsent", "join", id, "sum", sum, logging.Remote(auth.ClientOf(r)), "error", err)
		return
	}
	log.InfoContext(r.Context(), "api_node_join_program_given", "join", id, "sum", sum, logging.Remote(auth.ClientOf(r)))
}

func refuseJoinProgram(w http.ResponseWriter, err error) {
	if errors.Is(err, nodeprogram.ErrNone) {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeJoinNoProgram, map[string]string{"hint": "ask again, which may reach the server " +
			"that gave the script, or install Crewlet on the new one and run `crewlet join` there"})
		return
	}
	RenderJoinRefusal(err).Write(w)
}

var _ NodeJoinPrograms = (*engine.NodeJoins)(nil)
