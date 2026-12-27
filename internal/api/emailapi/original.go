package emailapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/paced"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
)

// Book is the book of all the company's emails, as this surface reads and erases them
// ([emaildomain.Book]).
type Book interface {
	List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error)
	Body(ctx context.Context, id uuid.UUID) (email.Body, error)
	// Original is an email as it came in. Only its end says that all of it was whole.
	Original(ctx context.Context, id uuid.UUID) (io.ReadCloser, error)
	Delete(ctx context.Context, f email.Filter) (int, error)
}

// reading is what the routes over the book need, all of it or nothing.
type reading struct {
	book     Book
	state    queries.EmailReader
	readable func(ctx context.Context, id uuid.UUID) (email.Message, error)
	failed   func(w http.ResponseWriter, r *http.Request, what string, err error)
}

// hasBook reports whether the node has the book, answering the refusal where it has not.
func (s *Service) hasBook(w http.ResponseWriter) bool {
	if s.book != nil {
		return true
	}
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, unavailableRetrySeconds, httpjson.Detail{
		"detail": "this node doesn't reach the company's emails: ask through another node"})
	return false
}

// originalHead is how much of an original is read before the answer begins: enough to know that
// there is something to read, so that one that can't be read is a refusal and no empty file.
const originalHead = 32 << 10

// serveOriginal hands out one email as it came, or as it was to leave.
func (s *Service) serveOriginal(w http.ResponseWriter, r *http.Request) {
	if !s.hasBook(w) {
		return
	}
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeBadParams, httpjson.Detail{
			"detail": "an email is named by its id, which `GET /email/messages` lists"})
		return
	}
	m, err := s.readable(ctx, id)
	if err != nil {
		s.failed(w, r, "email_message", err)
		return
	}
	var head []byte
	src, err := s.original(ctx, m)
	if err == nil {
		defer func() { _ = src.Close() }()
		head, err = io.ReadAll(io.LimitReader(src, originalHead))
	}
	if err != nil {
		s.noOriginal(w, r, m.ID, err)
		return
	}
	h := w.Header()
	// NEVER WHAT ITS WRITER SAYS THAT IT IS: a browser that knows no kind saves it.
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "email-" + id.String() + ".eml"}))
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if err := paced.Send(w, io.MultiReader(bytes.NewReader(head), src), time.Now); err != nil {
		// THE STATUS IS SENT, so the one honest thing left is an answer without an end.
		log.WarnContext(ctx, "email_original_cut", "email", id.String(), "error", err.Error())
		panic(http.ErrAbortHandler)
	}
}

// original opens what there is of m: the bytes that came, or the finished email that an agent
// wrote, before it is signed.
func (s *Service) original(ctx context.Context, m email.Message) (io.ReadCloser, error) {
	if m.Size == 0 {
		return nil, email.ErrLost
	}
	if !m.Out {
		return s.book.Original(ctx, m.ID)
	}
	body, err := s.book.Body(ctx, m.ID)
	if err == nil && len(body.Bytes) == 0 {
		err = email.ErrLost
	}
	return io.NopCloser(bytes.NewReader(body.Bytes)), err
}

// noOriginal answers a download that has nothing to send.
func (s *Service) noOriginal(w http.ResponseWriter, r *http.Request, id uuid.UUID, err error) {
	switch {
	case errors.Is(err, email.ErrLost):
		httpjson.FailWithFields(w, http.StatusNotFound, httpjson.CodeNotFound, httpjson.Detail{
			"detail": "there is no original of this email: nothing is kept of one that was refused, of an automatic reply " +
				"or of a notice, and Crewlet's own sentence is made anew at each try"})
	case errors.Is(err, emaildomain.ErrUnreadable):
		log.ErrorContext(r.Context(), "email_original_broken", "email", id.String(), "error", err.Error())
		httpjson.FailWithFields(w, http.StatusInternalServerError, httpjson.CodeContentCorrupt, httpjson.Detail{
			"detail": "the file of this email is broken or gone, and asking again won't help: a backup may still have it"})
	default:
		log.WarnContext(r.Context(), "email_original_unavailable", "email", id.String(), "error", err.Error())
		httpjson.UnavailableWith(w, httpjson.CodeContentUnavailable, unavailableRetrySeconds, httpjson.Detail{
			"detail": "the file of this email can't be read at the moment"})
	}
}
