package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/words"
)

// WHO IS WHO FOR AGENTS' EMAIL, as the door of a mail server asks it
// (internal/email/door.Company): whom an address of the company's stands for, whether whoever
// wrote is one of its people, and which domains are its own.
//
// WHAT THIS SERVER CAN'T TELL IS AN ERROR, which the other mail server hears as "later": it
// keeps the email and comes again. So a server that is behind turns nobody away for good, and
// nobody is taken for a colleague, or for a stranger, on half an answer.

// emailWho answers from this node's settings and its copy of the accounts.
type emailWho struct {
	engine *Engine

	mu      sync.Mutex
	carried emailRead[int]      // the most that a live server's build does with email
	people  emailRead[[]string] // the domains of the people's addresses
}

// emailRead is something that was read off the company's records, kept for a while.
type emailRead[T any] struct {
	value T
	at    time.Time // zero for never
}

// of is what is kept, or what read says where that is older than age. Under the lock of who
// asks, so that many who ask at once are one read.
func (r *emailRead[T]) of(now time.Time, age time.Duration, read func() (T, error)) (T, error) {
	if !r.at.IsZero() && now.Sub(r.at) < age {
		return r.value, nil
	}
	value, err := read()
	if err != nil {
		return value, err
	}
	r.value, r.at = value, now
	return value, nil
}

const (
	// emailBuildsFor is how long this server goes by which builds the others run. Five
	// addresses that nobody has end a connection, but a stranger opens many, and each would
	// list every server's record. A server says what it runs a few seconds after its start,
	// so this much later changes nothing.
	emailBuildsFor = 5 * time.Second

	// emailDomainsFor is how long it goes by the domains of the people's addresses. To read
	// them opens every person's, and a domain that nobody else had is rare: until it is
	// known, an email from there with one proof alone is taken as anybody else's.
	emailDomainsFor = time.Minute
)

// Now is whether an email may come to this server at this moment, and the error why not. All of it is
// in memory, since every connection asks, and each email once more before it is taken.
//
// WHAT IT TAKES HAS TO GET SOMEWHERE, so a server that takes on no work, or doesn't reach the
// company's streams, takes no email either.
func (w *emailWho) Now(context.Context) error {
	e := w.engine
	switch {
	case e.ShuttingDown():
		return errors.New("engine: this server is going down")
	case !e.emailDoorOpen():
		return errors.New("engine: a test of this mail server says no")
	case !e.admits():
		return errors.New("engine: this server takes on no work now")
	}
	if err := e.emailOn(); err != nil {
		return err
	}
	return e.BrokerLink()
}

// Target is whom an address of the company's stands for: an agent, by its handle, or the
// email that a return address was made for. PEOPLE HAVE NONE HERE.
//
// [email.ErrNobody] IS A NO FOR GOOD, so only a server says it that runs the settings the
// whole fleet is to run, while no other one runs a Crewlet that does more with email. Whom
// this server knows it answers from memory: one connection can ask a thousand times.
func (w *emailWho) Target(ctx context.Context, to mailtext.Address) (email.Target, error) {
	if target, err := w.target(ctx, w.engine.Company(), to); !errors.Is(err, email.ErrNobody) {
		return target, err
	}
	newest, err := w.engine.servedFleetRevision(ctx)
	if err != nil {
		return email.Target{}, fmt.Errorf("engine: this server may not have the newest settings, "+
			"so it can't say that an address is nobody's: %w", err)
	}
	switch most, err := w.carriedMost(ctx); {
	case err != nil:
		return email.Target{}, fmt.Errorf("engine: which Crewlet the other servers run can't be read, "+
			"so this one can't say that an address is nobody's: %w", err)
	case most > emailCarries():
		return email.Target{}, errors.New("engine: another server runs a newer Crewlet, which may know " +
			"an address that this one doesn't")
	}
	return w.target(ctx, newest, to)
}

// target is whom the address stands for by the settings of c.
func (w *emailWho) target(ctx context.Context, c *Company, to mailtext.Address) (email.Target, error) {
	if c == nil || c.Config == nil || c.Org == nil {
		return email.Target{}, errors.New("engine: this server runs no company yet")
	}
	if !strings.EqualFold(to.Domain(), c.Config.Email.Domain) {
		return email.Target{}, errors.New("engine: the address is at another domain than this server's settings have")
	}
	handle := strings.ToLower(to.Local())
	switch {
	case handle == "postmaster" || handle == "abuse":
		reads := c.Config.Email.Postmaster
		if c.Org.AgentSeatByHandle(reads) == nil {
			return email.Target{}, errors.New("engine: no agent reads what is written to the postmaster: " +
				"`email.postmaster` names none")
		}
		return email.Target{Agent: reads, Postmaster: true}, nil
	case strings.Contains(handle, "."):
		// NO HANDLE HAS A DOT, and every return address does, so the book is asked only here.
		emails, err := w.engine.allEmails()
		if err != nil {
			return email.Target{}, err
		}
		id, err := emails.Returned(ctx, to)
		return email.Target{Returned: id}, err
	case c.Org.AgentSeatByHandle(handle) == nil:
		return email.Target{}, email.ErrNobody
	}
	return email.Target{Agent: handle}, nil
}

// carriedMost is the most that the build of any live server does with email.
func (w *emailWho) carriedMost(ctx context.Context) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.carried.of(w.engine.now(), emailBuildsFor, func() (int, error) {
		leases, records, err := w.engine.statusListings(ctx, coord.NodeStatusRead{Mail: true})
		if err != nil {
			return 0, err
		}
		most := 0
		for _, r := range coord.LiveNodeStatuses(records, leases) {
			if r.Mail != nil {
				most = max(most, r.Mail.Carries)
			}
		}
		return most, nil
	})
}

// Writer is who the proven writer of an email is to the company. ONE OF ITS PEOPLE IS
// SOMEBODY ACTIVE WHO HAS EXACTLY THIS ADDRESS and a seat, and only where both proofs hold,
// since others can bring one of them about. Everybody else is an outsider, however well known.
func (w *emailWho) Writer(ctx context.Context, p mailproof.Result) (email.Party, error) {
	party := email.Party{Who: email.WhoOutsider, Address: p.Writer, Name: p.Name, Proof: provenBy(p)}
	seat, err := w.seatAt(ctx, p.Writer)
	if err != nil {
		return email.Party{}, fmt.Errorf("engine: whether one of the company's people wrote can't be told: %w", err)
	}
	if seat == "" {
		return party, nil
	}
	switch p.Both {
	case mailproof.Yes:
		party.Who, party.Seat = email.WhoPerson, seat
	case mailproof.Unknown:
		return email.Party{}, errors.New("engine: the address is that of one of the company's people, " +
			"and one of the two proofs can't be told now")
	}
	return party, nil
}

// provenBy names what proves the writer, and nothing where nothing does.
func provenBy(p mailproof.Result) string {
	proves := func(proof mailproof.Proof) bool { return proof.Proves() == mailproof.Yes }
	var by []words.Said
	if proves(p.SPF) {
		by = append(by, "SPF")
	}
	if slices.ContainsFunc(p.Signatures, proves) {
		by = append(by, "DKIM")
	}
	if len(by) == 0 {
		return ""
	}
	return words.And(by)
}

// seatAt is the seat of the active person who has exactly this address, and empty for nobody.
func (w *emailWho) seatAt(ctx context.Context, address mailtext.Address) (string, error) {
	reader, sealer, err := w.accounts(ctx)
	if err != nil {
		return "", err
	}
	c := w.engine.Company()
	if c == nil || c.Org == nil {
		return "", errors.New("this server runs no company yet")
	}
	blinds := w.engine.PersonBlinder()
	if blinds == nil {
		return "", errors.New("this server has no key to look an address up with")
	}
	blinder, err := blinds.Blinder(ctx)
	if err != nil {
		return "", err
	}
	blind, err := blinder.Email(address.String())
	if err != nil {
		return "", err
	}
	end, err := w.engine.IdentityLogEnd(ctx) // BEFORE the rows, which are held to it.
	if err != nil {
		return "", err
	}
	row, err := reader.PersonAtAddress(ctx, blind, end)
	if err != nil || row.Kind != iam.KindPerson || row.Stage != iam.StageActive {
		return "", err
	}
	// A turn works for a seat, so somebody whose seat the company has given up has none here.
	if seat := c.Org.SeatByHandle(row.Seat); seat == nil || !seat.IsHuman() {
		return "", nil
	}
	// THE VERY ADDRESS, for the one that was looked up is without its plus tag, and what
	// stands behind the tag can be somebody else's, as at a list.
	opened, err := sealer.Open(row.ID, iamdomain.FieldEmail, string(row.EmailSealed))
	if err != nil {
		return "", err
	}
	if theirs, ok := parsedAddress(opened); !ok || theirs.Key() != address.Key() {
		return "", nil
	}
	return row.Seat, nil
}

// parsedAddress is the address somebody's account has, and false for none.
func parsedAddress(text string) (mailtext.Address, bool) {
	address, err := mailtext.ParseAddress(text)
	return address, err == nil
}

// accounts is this server's copy of the accounts, with what opens an address in it. One that
// is wrong rather than behind is an error.
func (w *emailWho) accounts(ctx context.Context) (*iamdomain.Reader, *iamdomain.Sealer, error) {
	reader := w.engine.IAM()
	if reader == nil {
		return nil, nil, errNoCoreRuntime
	}
	if _, out := w.engine.copyOutOfService(ctx, iamdomain.Domain{}.Name()); out {
		return nil, nil, errors.New("this server's copy of the accounts is out of service")
	}
	sealer, err := iamdomain.NewSealer(w.engine.cipher)
	return reader, sealer, err
}

// Own are the company's own domains: the one somebody registered that the agents' mail domain
// is at or below, and those of its active people's addresses. A mail service is never one,
// since anybody can have an address there, and of a domain that a service shares out among
// its customers only the company's name below it is ([book.Owner]).
func (w *emailWho) Own(ctx context.Context) ([]string, error) {
	c := w.engine.Company()
	if c == nil || c.Config == nil || c.Config.Email.Domain == "" {
		return nil, errors.New("engine: this server's settings have no mail domain")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	people, err := w.people.of(w.engine.now(), emailDomainsFor, func() ([]string, error) { return w.peoplesDomains(ctx) })
	if err != nil {
		return nil, fmt.Errorf("engine: which domains the company's people write from can't be read: %w", err)
	}
	return ownDomains(append([]string{c.Config.Email.Domain}, people...)), nil
}

// ownDomains is whose domain each is, once, without the mail services.
func ownDomains(domains []string) []string {
	var own []string
	for _, domain := range domains {
		if domain = book.Owner(strings.ToLower(domain)); !book.MailService(domain) {
			own = append(own, domain)
		}
	}
	slices.Sort(own)
	return slices.Compact(own)
}

// peoplesDomains is the domain of every active person's address.
func (w *emailWho) peoplesDomains(ctx context.Context) ([]string, error) {
	reader, sealer, err := w.accounts(ctx)
	if err != nil {
		return nil, err
	}
	domains := map[string]bool{}
	for after, more := "", true; more; {
		page, err := reader.People(ctx, iamdomain.PeopleQuery{Stage: iam.StageActive, After: after})
		if err != nil {
			return nil, err
		}
		for _, row := range page.People {
			if row.Kind != iam.KindPerson {
				continue
			}
			address, err := sealer.Open(row.ID, iamdomain.FieldEmail, string(row.EmailSealed))
			if err != nil {
				return nil, err
			}
			if theirs, ok := parsedAddress(address); ok {
				domains[theirs.Domain()] = true
			}
		}
		after, more = page.Next, page.Next != ""
	}
	out := make([]string, 0, len(domains))
	for domain := range domains {
		out = append(out, domain)
	}
	return out, nil
}
