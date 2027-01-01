package api

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/fleetlink"
)

// mountFleetLink mounts the link that another node of the company asks this one's broker for at the address
// of its API (internal/fleetlink, which proves who it is). Exempt from the guard, and not public: a node
// comes to the address that the dashboard is opened at.
func mountFleetLink(mux httpjson.Router, links *fleetlink.Server) {
	mux.Handle("GET "+fleetlink.Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if links == nil {
			httpjson.Fail(w, http.StatusConflict, httpjson.CodeLinkNotTaken)
			return
		}
		links.Take(w, r, auth.ClientOf(r))
	}))
}
