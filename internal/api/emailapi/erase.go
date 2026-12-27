package emailapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/words"
)

const (
	// maxEraseBody bounds an erase's body: one address at its longest, every sign of it escaped,
	// and the braces around it.
	maxEraseBody = 4 << 10

	// counted is how many emails an erase counts at most: that takes about a second, and for
	// anybody who is asked whether they may go it is as good as the exact number.
	counted = 10_000

	// eraseTime is how long one request erases: well within the 60 seconds that a proxy waits for
	// an answer by default (nginx's proxy_read_timeout). What is left then the next one takes.
	eraseTime = 30 * time.Second

	// youngest is how far back a date has to lie. Whoever wrote was promised a word within that
	// time, and by then has had it.
	youngest = book.AnswerWithin
)

// endOfTime is later than any time an email can have, also of a clock that ran ahead.
var endOfTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// waits are the states of an email that is still to go out.
var waits = []email.State{email.StateChecking, email.StateRewrite, email.StateWaiting}

// EraseCheck is what an erase would take, which a check of it answers.
type EraseCheck struct {
	// Emails is how many, for `confirm` to repeat. More is that there are others beside them:
	// they are counted up to 10,000.
	Emails int  `json:"emails"`
	More   bool `json:"more"`
	// Agents are whose they are, by their handles. Always a list.
	Agents []string `json:"agents"`
	// Oldest and Newest are when the first and the last of them came or was written.
	Oldest time.Time `json:"oldest,omitzero"`
	Newest time.Time `json:"newest,omitzero"`
}

// EraseAnswer is what an erase did.
type EraseAnswer struct {
	// Erased is how many emails went. More is that its time was over before all of them did:
	// asked once more, it takes the rest.
	Erased int  `json:"erased"`
	More   bool `json:"more"`
	// Stays is what an erase doesn't reach, a sentence each ([Stays]).
	Stays []string `json:"stays"`
}

// Stays is where the words of an erased email may still be, and what is left of it on purpose.
var Stays = []string{
	"Backups made before now still have these emails, until each backup is deleted.",
	"The records of the runs that read or wrote them keep their words, until they are deleted at their own time.",
	"What an agent took from them into its memory, a page, a task, a chat or a file is still there: delete it there.",
	"Their sealed files leave the store within a day or two, and their sealed records leave the email log " +
		"after a week at the earliest.",
	"That an address wants no email, or doesn't exist, stays known as a hash that nobody can read back, " +
		"so that no agent writes there again.",
}

// erasing is one of the four things an erase can name.
type erasing struct {
	verb   string
	filter email.Filter
	// off is whether it goes only while email is off.
	off bool
}

// serveErase erases the emails its body names, or says which they are.
func (s *Service) serveErase(w http.ResponseWriter, r *http.Request, c *call) {
	var ok bool
	if c.asks, ok = httpjson.Flag(w, r, authz.DryRunQuery, "dry_run=true says what an erase would take and erases nothing"); !ok {
		return
	}
	what, ok := s.readErase(w, r)
	if !ok {
		return
	}
	if c.verb = what.verb; !s.hasBook(w) {
		return
	}
	ctx := r.Context()
	if what.off && !s.isOff(w, r) {
		return
	}
	found, err := s.count(ctx, what.filter)
	if err != nil {
		s.failedErase(w, r, c, 0, err)
		return
	}
	confirm := strings.TrimSpace(r.URL.Query().Get("confirm"))
	// WHAT ASK CREWLET CHECKS IS THE VERY REQUEST that a person will approve, so it has to be whole:
	// one without the number would be refused only after that.
	principal, _ := iam.From(ctx)
	_, assisted := principal.Assisted()
	if looks := c.asks && confirm == "" && !assisted; !looks && confirm != strconv.Itoa(found.Emails) {
		httpjson.FailWithFields(w, http.StatusUnprocessableEntity, httpjson.CodeInvalid, httpjson.Detail{
			"detail": found.unconfirmed(confirm)})
		return
	}
	if c.asks {
		httpjson.Write(w, http.StatusOK, found)
		return
	}
	bounded, stop := context.WithTimeout(ctx, s.eraseFor)
	defer stop()
	gone, err := s.book.Delete(bounded, what.filter)
	c.count = gone
	// ITS TIME WAS OVER, and it got somewhere. One that got nowhere has failed, or whoever goes on
	// until nothing is left would never come to an end.
	more := err != nil && gone > 0 && ctx.Err() == nil && bounded.Err() != nil
	if err != nil && !more {
		s.failedErase(w, r, c, gone, err)
		return
	}
	log.InfoContext(ctx, "emails_erased", "what", what.verb, "emails", gone, "more", more, "actor", auth.AttributionOf(ctx).Name)
	httpjson.Write(w, http.StatusOK, EraseAnswer{Erased: gone, More: more, Stays: Stays})
}

// unconfirmed is why an erase of what was found is refused.
func (f EraseCheck) unconfirmed(confirm string) string {
	now := words.Count(f.Emails, "email", "emails") + " would go"
	if f.More {
		now = "more than " + now
	}
	if confirm == "" {
		return fmt.Sprintf("%s, and nothing brings them back: repeat the number, `?confirm=%d`, to erase them", now, f.Emails)
	}
	return fmt.Sprintf("now %s, and `?confirm=` says another number: nothing was erased", now)
}

// readErase reads what an erase names, answering the refusal where that is nothing, or more than
// one thing. No refusal repeats what stood there.
func (s *Service) readErase(w http.ResponseWriter, r *http.Request) (erasing, bool) {
	raw, err := httpjson.ReadBody(w, r, maxEraseBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return erasing{}, false
	}
	refuse := func(detail string) (erasing, bool) {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, httpjson.Detail{"detail": detail})
		return erasing{}, false
	}
	var body struct {
		Address   *string `json:"address"`
		OlderThan *string `json:"older_than"`
		Waiting   bool    `json:"waiting"`
		All       bool    `json:"all"`
	}
	const one = `name one thing to erase, and nothing else: {"address": "jane@example.com"}, ` +
		`{"older_than": "2026-01-31T00:00:00Z"}, {"waiting": true} for what waits to go out, or {"all": true}`
	if err := httpjson.DecodeStrict(raw, &body); err != nil {
		return refuse(one)
	}
	var named []erasing
	if body.Address != nil {
		address, err := mailtext.ParseAddress(strings.TrimSpace(*body.Address))
		if err != nil {
			return refuse("`address` has to be one email address, such as jane@example.com")
		}
		named = append(named, erasing{AuditEraseAddress, email.Filter{Address: address}, false})
	}
	if body.OlderThan != nil {
		before, err := time.Parse(time.RFC3339, strings.TrimSpace(*body.OlderThan))
		switch {
		case err != nil:
			return refuse("`older_than` has to be a time such as 2026-01-31T00:00:00Z")
		case before.After(s.now().Add(-youngest)):
			return refuse("`older_than` has to be a day ago or longer, since somebody may still wait for an answer to " +
				"what is younger: while email is off, {\"all\": true} erases everything")
		}
		named = append(named, erasing{AuditEraseOlder, email.Filter{Before: before.UTC()}, false})
	}
	if body.Waiting {
		named = append(named, erasing{AuditEraseWaiting, email.Filter{States: waits}, true})
	}
	if body.All {
		named = append(named, erasing{AuditEraseAll, email.Filter{Before: endOfTime}, true})
	}
	if len(named) != 1 {
		return refuse(one)
	}
	return named[0], true
}

// unread are the reasons why a node has no email that say only that it can't tell.
var unread = []engine.EmailOffWhy{engine.EmailOffNoCompany, engine.EmailOffStopUnread, engine.EmailOffHoldUnread}

// isOff is whether the company has no email at this moment, for a reason that holds on every
// node, answering the refusal where it has, or where nobody can tell.
func (s *Service) isOff(w http.ResponseWriter, r *http.Request) bool {
	state, err := s.state.EmailState(r.Context())
	if err != nil {
		s.unanswered(w, r, err, "so nobody can say whether email is off, and nothing was erased: ask again")
		return false
	}
	if slices.ContainsFunc(state.Off, func(o engine.EmailOff) bool { return !slices.Contains(unread, o.Why) }) {
		return true
	}
	detail := "email is on, and what comes or goes at this moment would be lost without a word to whoever wrote it: stop email " +
		"first (`crewlet email stop`), or erase one address or what is older than a date"
	if len(state.Off) > 0 {
		detail = "this node can't tell yet whether email is off, so nothing was erased: ask again in a moment"
	}
	httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeConflict, httpjson.Detail{"detail": detail})
	return false
}

// count says what f names, [counted] at most, so that every node answers the same number.
func (s *Service) count(ctx context.Context, f email.Filter) (EraseCheck, error) {
	found := EraseCheck{Agents: []string{}, More: true}
	for found.More && found.Emails < counted {
		shown, more, err := s.book.List(ctx, f)
		if err != nil {
			return EraseCheck{}, err
		}
		if room := counted - found.Emails; len(shown) > room {
			shown, more = shown[:room], true
		}
		for _, m := range shown {
			if !slices.Contains(found.Agents, m.Agent) {
				found.Agents = append(found.Agents, m.Agent)
			}
		}
		if len(shown) > 0 {
			last := shown[len(shown)-1]
			if found.Oldest = last.At; found.Newest.IsZero() {
				found.Newest = shown[0].At
			}
			f.Before, f.BeforeID = last.At, last.ID
		}
		found.Emails += len(shown)
		found.More = more
	}
	slices.Sort(found.Agents)
	return found, nil
}

// failedErase answers an erase that the book did not make, or not whole, after gone emails went.
func (s *Service) failedErase(w http.ResponseWriter, r *http.Request, c *call, gone int, err error) {
	// WHAT WAS WRITTEN IS NOT TAKEN BACK, and of the last write nobody may know.
	c.unanswered = gone > 0 || errors.Is(err, emaildomain.ErrUnsure)
	detail := "the emails can't be read or erased at the moment, so nothing was erased: ask again"
	switch {
	case gone > 0:
		detail = fmt.Sprintf("%s went, and then the erase broke off: ask again for the rest", words.Count(gone, "email", "emails"))
	case c.unanswered:
		detail = "nobody can say whether this erase was made: ask again, which does no harm"
	}
	log.WarnContext(r.Context(), "email_erase_failed", "emails", gone, "error", err.Error())
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, unavailableRetrySeconds, httpjson.Detail{"detail": detail, "erased": gone})
}
