package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// EmailWayIn is whether anybody has seen that other mail servers get in at port 25. NO TEST OF OURS
// CAN: a server that tries its own port never leaves its network. So it opens no door and shuts
// none, and an email shows it that a server outside brought ([email.Message.SPF]).
type EmailWayIn struct {
	// Answer is yes once such an email is in the book, and otherwise that nobody can tell.
	Answer coord.MailAnswer `json:"answer"`
	// Last is when the last of them came.
	Last time.Time `json:"last,omitzero"`
	Said string    `json:"said"`
	// Do is how to find out.
	Do string `json:"do,omitempty"`
}

// lastEmailFromOutside is when the last such email came, and zero for none.
func (e *Engine) lastEmailFromOutside(ctx context.Context) (time.Time, error) {
	book, err := e.allEmails()
	if err != nil {
		return time.Time{}, err
	}
	return book.WayIn(ctx)
}

// emailWayIn is what the book says of that, which can't be read for unread.
func emailWayIn(last time.Time, unread error) EmailWayIn {
	switch {
	case unread != nil:
		return EmailWayIn{Answer: coord.MailCantTell, Said: "The company's emails can't be read at the moment, so nobody can " +
			"say whether other mail servers reach yours.", Do: "Ask again in a minute. If this lasts, the server's log says why."}
	case last.IsZero():
		return EmailWayIn{Answer: coord.MailCantTell, Said: "No email here shows that other mail servers reach yours, and no " +
			"test of Crewlet's can see whether port 25 is open inwards.",
			Do: "Once a server's door is open, write to an agent from a mailbox elsewhere, such as your own, and look here " +
				"again. If nothing comes, open port 25 inwards in the server's firewall, and in that of its host."}
	}
	return EmailWayIn{Answer: coord.MailYes, Last: last,
		Said: "Other mail servers reach yours: SPF shows that one outside brought an email."}
}
