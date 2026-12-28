// Package knowledgeapi serves `/knowledge`: an administrator's folder of Markdown on its way
// into the app that is the company's knowledge base, and what a node reads there as its tool
// skills.
//
// # One step a request
//
// `crewlet knowledge import` has the files and the order; this has the app, its credentials
// and the module that knows it. So the command asks what the knowledge base is, which of its
// spaces are missing, and then for one page after the other. A page that fails is that page's
// own failure, and a command that stops half way has written whole pages.
//
// # Who decides
//
// The reads are `config.read`. A page that is written or taken away is `knowledge.publish`:
// it carries the company's own account, and a tool skill among them is told to every agent.
package knowledgeapi

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/agent/skillsync"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module/ask"
)

var log = logging.Get("api.knowledge")

// Options wire the surface.
type Options struct {
	// Base is the company's knowledge base as this node reaches it now.
	Base func() publish.Base

	// Skills is where the company's tool skills are read from on this node.
	Skills func() skillsync.Source

	// Clock is the fleet's time every route is decided on.
	Clock fleettime.Clock
}

// Service is the surface.
type Service struct{ Options }

// New builds the surface, refusing a missing dependency by name.
func New(opts Options) (*Service, error) {
	if opts.Base == nil || opts.Skills == nil || opts.Clock.IsZero() {
		return nil, errors.New("knowledgeapi: Options.Base, Options.Skills and Options.Clock are required")
	}
	return &Service{opts}, nil
}

// Routes registers the surface.
func (s *Service) Routes(mux authz.Mux) error {
	router := authz.NewRouter(mux, authz.ContextGuard(authz.NoChart{}, s.Clock), s.Clock)
	read, write := authz.Policy{Action: authz.ActionConfigRead}, authz.Policy{Action: authz.ActionKnowledgePublish}
	return errors.Join(
		router.Handle("GET /knowledge/base", read, http.HandlerFunc(s.base)),
		router.Handle("GET /knowledge/spaces", read, http.HandlerFunc(s.spaces)),
		router.Handle("GET /knowledge/skills", read, http.HandlerFunc(s.skills)),
		router.Handle("GET /knowledge/skills/imported", read, http.HandlerFunc(s.imported)),
		router.Handle("PUT /knowledge/pages", write.WhenAbsent(authz.CreatesWhenAbsent()), http.HandlerFunc(s.put)),
		router.Handle("DELETE /knowledge/skills/{id}", write, http.HandlerFunc(s.remove)))
}

// Base is what the company's knowledge base is.
type Base struct {
	// Backend is what `knowledge.backend` says, and Title what the app is called.
	Backend string `json:"backend"`
	Title   string `json:"title"`

	// SkillsContainer is the space that the tool skills are in, empty where they are off.
	SkillsContainer string `json:"skills_container"`

	// Closed is why nothing can be published there, and empty where it can.
	Closed string `json:"closed"`
}

func (s *Service) base(w http.ResponseWriter, _ *http.Request) {
	base := s.Base()
	httpjson.Write(w, http.StatusOK, Base{Backend: base.Backend, Title: base.Title, SkillsContainer: base.Skills, Closed: base.Closed})
}

// maxSpaces is how many spaces one request asks for.
const maxSpaces = 100

// Spaces is which of the spaces asked for the app doesn't have.
type Spaces struct {
	Lacking []string `json:"lacking"`
}

func (s *Service) spaces(w http.ResponseWriter, r *http.Request) {
	keys := r.URL.Query()["key"]
	for i := range keys {
		keys[i] = strings.ToUpper(strings.TrimSpace(keys[i]))
	}
	if len(keys) == 0 || len(keys) > maxSpaces || slices.Contains(keys, "") {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidQuery,
			map[string]string{"detail": "name 1 to 100 spaces, each as key=ENG"})
		return
	}
	wiki, ok := s.wiki(w)
	if !ok {
		return
	}
	lacking, err := wiki.Lacking(r.Context(), keys)
	if err != nil {
		s.fail(w, r, "knowledge_spaces_unread", err)
		return
	}
	httpjson.Write(w, http.StatusOK, Spaces{Lacking: append([]string{}, lacking...)})
}

// maxPage bounds the body of a page: [publish.MaxText] with every character of it escaped,
// and its few words beside it.
const maxPage = 6*publish.MaxText + 64<<10

func (s *Service) put(w http.ResponseWriter, r *http.Request) {
	raw, err := httpjson.ReadBody(w, r, maxPage)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var page publish.Page
	if err = httpjson.DecodeStrict(raw, &page); err == nil {
		err = page.Valid()
	}
	if err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{"detail": err.Error()})
		return
	}
	wiki, ok := s.wiki(w)
	if !ok {
		return
	}
	done, err := publish.Put(r.Context(), wiki, page)
	if err != nil {
		s.fail(w, r, "knowledge_page_unpublished", err, "space", page.Space, "title", page.Title)
		return
	}
	log.InfoContext(r.Context(), "knowledge_page_published", "space", page.Space, "page", done.ID, "title", page.Title,
		"created", done.Created, "by", by(r))
	httpjson.Write(w, http.StatusOK, done)
}

// Imported is every page of a tool skill that an import wrote.
type Imported struct {
	Skills []publish.Skill `json:"skills"`
}

func (s *Service) imported(w http.ResponseWriter, r *http.Request) {
	wiki, space, ok := s.shelf(w)
	if !ok {
		return
	}
	all, err := publish.Skills(r.Context(), wiki, space)
	if err != nil {
		s.fail(w, r, "knowledge_skills_unread", err)
		return
	}
	httpjson.Write(w, http.StatusOK, Imported{Skills: all})
}

func (s *Service) remove(w http.ResponseWriter, r *http.Request) {
	wiki, space, ok := s.shelf(w)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := publish.Remove(r.Context(), wiki, space, id); err != nil {
		s.fail(w, r, "knowledge_skill_not_removed", err, "page", id)
		return
	}
	log.InfoContext(r.Context(), "knowledge_skill_removed", "space", space, "page", id, "by", by(r))
	w.WriteHeader(http.StatusNoContent)
}

// Skills is what a node finds in the space of the tool skills now, by the rules it loads them
// by. It changes nothing that runs.
type Skills struct {
	Container string `json:"container"`

	// Pages is how many the space has, and Ordinary how many of them are no skills.
	Pages    int `json:"pages"`
	Ordinary int `json:"ordinary"`

	Loaded []Loaded `json:"loaded"`

	// Undecodable are the titles of those that say they are skills and can't be read as one.
	Undecodable []string `json:"undecodable" untrusted:"name"`
}

// Loaded is one skill.
type Loaded struct {
	Key   string `json:"key"`
	Title string `json:"title" untrusted:"name"`
}

func (s *Service) skills(w http.ResponseWriter, r *http.Request) {
	from := s.Skills()
	switch {
	case from.Container == "":
		closed(w, skillsOff)
		return
	case from.Walk == nil:
		closed(w, from.Unreadable)
		return
	}
	pages, err := from.Walk(r.Context(), from.Container)
	if err != nil {
		s.fail(w, r, "knowledge_skills_unread", err)
		return
	}
	loaded, report := skills.Admit(pages, skills.Origin{Backend: from.Backend, Container: from.Container})
	out := Skills{Container: from.Container, Pages: report.Pages, Ordinary: report.Ordinary,
		Loaded: make([]Loaded, len(loaded)), Undecodable: append([]string{}, report.Undecodable...)}
	for i, skill := range loaded {
		out.Loaded[i] = Loaded{Key: skill.Key, Title: skill.Title}
	}
	httpjson.Write(w, http.StatusOK, out)
}

const skillsOff = "this company has its tool skills turned off: knowledge.skills_container is empty"

// wiki is where the pages go, or an answer that says why nothing can.
func (s *Service) wiki(w http.ResponseWriter) (publish.Wiki, bool) {
	base := s.Base()
	if base.Wiki == nil {
		closed(w, base.Closed)
	}
	return base.Wiki, base.Wiki != nil
}

// shelf is that, and the space of the tool skills there.
func (s *Service) shelf(w http.ResponseWriter) (publish.Wiki, string, bool) {
	base := s.Base()
	switch {
	case base.Wiki == nil:
		closed(w, base.Closed)
	case base.Skills == "":
		closed(w, skillsOff)
	default:
		return base.Wiki, base.Skills, true
	}
	return nil, "", false
}

func closed(w http.ResponseWriter, why string) {
	httpjson.FailWith(w, http.StatusConflict, httpjson.CodeKnowledgeClosed, map[string]string{"detail": why})
}

// fail answers for a step that the app, or its module, did not do.
func (s *Service) fail(w http.ResponseWriter, r *http.Request, what string, err error, of ...any) {
	log.WarnContext(r.Context(), what, append([]any{"error", err, "by", by(r)}, of...)...)
	status := http.StatusBadGateway
	if errors.Is(err, publish.ErrMoved) || errors.Is(err, publish.ErrNotOurs) || errors.Is(err, publish.ErrTwice) {
		status = http.StatusConflict
	}
	detail := err.Error()
	if no, refused := errors.AsType[*ask.Refused](err); refused {
		detail = strings.TrimSpace(no.Said + " " + no.Remedy)
		if no.URL != "" { // In brackets, or the full stop of the sentence would be read as its end.
			detail += " (" + no.URL + ")"
		}
	}
	httpjson.FailWith(w, status, httpjson.CodeKnowledgeFailed, map[string]string{"detail": detail})
}

// by is who asked, for the log.
func by(r *http.Request) string { return auth.AttributionOf(r.Context()).Name }
