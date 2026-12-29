package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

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

// emailWho answers from this node's settings and its copy of the accounts ([newEmailWho]).
type emailWho struct {
	engine *Engine

	carried memo[int]      // the most that a live server's build does with email
	people  memo[[]string] // the domains of the people's addresses
}

// newEmailWho is who is who on e's node: one for all who ask, since it keeps what it read.
func newEmailWho(e *Engine) *emailWho {
	return &emailWho{engine: e,
		carried: memo[int]{fresh: emailBuildsFor, now: e.now}, people: memo[[]string]{fresh: emailDomainsFor, now: e.now}}
}

// emailRead is what m holds, or what read says where that is older than m goes by it.
//
// ONE READ FOR ALL WHO ASK MEANWHILE, so it doesn't end with the one who asked first: a
// stranger who hangs up would else fail it for everybody. Each waits no longer than their ctx.
func emailRead[T any](ctx context.Context, m *memo[T], read func(context.Context) (T, error)) (T, error) {
	return m.serve(ctx, m.fresh, func(T) bool { return true }, func(context.Context) (T, error) {
		own, done := context.WithTimeout(context.WithoutCancel(ctx), servingRead)
		defer done()
		return read(own)
	})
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

// Target is whom an address of the company's stands for: an agent, by its handle, a system or a
// site that the company listed (emailprivate.go), or the email that a return address was made
// for. PEOPLE HAVE NONE HERE.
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
	if to.Domain() != string(c.Config.Email.Domain) {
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
		// NO HANDLE HAS A DOT, and every address does that the engine makes itself: first those
		// that the settings lead to, and only for the others the book.
		if private, err := w.private(ctx, c, to); err != nil || private.Private() {
			return private, err
		}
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
	return emailRead(ctx, &w.carried, func(ctx context.Context) (int, error) {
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
// since others can bring one of them about, and where nothing speaks against it that they sent it
// there now, since both hold on a copy too that somebody sends on. Everybody else is an outsider,
// however well known, and one with the address of a colleague has the reason.
//
// AT A PRIVATE ADDRESS IT IS THE ONE THAT THE ADDRESS WAS GIVEN TO, or an outsider: nobody else
// has any business there, one of the company's own people neither.
func (w *emailWho) Writer(ctx context.Context, to email.Target, p mailproof.Result, doubt email.Doubt) (email.Party, error) {
	if to.Private() {
		return w.listedWriter(ctx, to, p)
	}
	party := email.Party{Who: email.WhoOutsider, Address: p.Writer, Name: p.Name, Proof: provenBy(p)}
	_, seat, err := w.engine.emailPeople().At(ctx, p.Writer)
	if err != nil {
		return email.Party{}, fmt.Errorf("engine: whether one of the company's people wrote can't be told: %w", err)
	}
	if seat == "" {
		return party, nil
	}
	switch {
	case doubt != "": // first, since no proof takes it away and nobody has to wait for one
		party.Doubt = doubt
	case p.Both == mailproof.Yes:
		party.Who, party.Seat = email.WhoPerson, seat
	case p.Both == mailproof.Unknown:
		return email.Party{}, errors.New("engine: the address is that of one of the company's people, " +
			"and one of the two proofs can't be told now")
	default:
		party.Doubt = email.DoubtProof
	}
	return party, nil
}

// provenBy names what proves the writer, and nothing where nothing does.
func provenBy(p mailproof.Result) string {
	var by []words.Said
	if p.SPF.Proves() == mailproof.Yes {
		by = append(by, "SPF")
	}
	if p.Signed() == mailproof.Yes {
		by = append(by, "DKIM")
	}
	if len(by) == 0 {
		return ""
	}
	return words.And(by)
}

// emailPeople is what email asks of the company's accounts of one of its people: who has an
// address as an email comes and as its wake is asked for, and who is in a seat as the turn starts
// and as a wake is asked for that tells of an email they wanted.
type emailPeople interface {
	// At is the account and the seat of the active person who has exactly this address, empty
	// for nobody.
	At(ctx context.Context, address mailtext.Address) (account, seat string, err error)
	// In is whether whoever is in seat may act for the company, and their account. An agent has none,
	// and neither has a person whom the chart knows by their contacts alone.
	In(ctx context.Context, seat string) (account string, acts bool, err error)
}

// emailPeople is the company's accounts.
func (e *Engine) emailPeople() emailPeople {
	if e.email.people != nil {
		return e.email.people
	}
	return emailAccounts{e}
}

// emailAccounts is [emailPeople] of a node.
type emailAccounts struct{ engine *Engine }

// In implements [emailPeople] through the router, since a turn also starts on a node that has
// no accounts of its own. THAT THE CHART HAS NO SUCH SEAT ends the news of an email for good, so only
// a server says it that runs the settings the whole fleet is to run, as in [emailAccounts.At].
func (a emailAccounts) In(ctx context.Context, seat string) (account string, acts bool, err error) {
	holder, err := turnRequesters(a).Requester(ctx, seat)
	if errors.Is(err, errNoSuchSeat) {
		if _, behind := a.engine.servedFleetRevision(ctx); behind != nil {
			return "", false, errOldSettings(behind)
		}
		holder, err = turnRequesters(a).Requester(ctx, seat) // by the newest ones, which may have come this moment
	}
	switch {
	case errors.Is(err, errNoSuchSeat):
		return "", false, nil
	case err != nil || !holder.Stage.MayAct():
		return "", false, err
	case holder.ID == uuid.Nil:
		return "", true, nil
	}
	return holder.ID.String(), true, nil
}

// errOldSettings is why a server can't say for good that nobody has a seat.
func errOldSettings(err error) error {
	return fmt.Errorf("this server may not have the newest settings, so it can't say that the company has "+
		"given up a seat: %w", err)
}

// At implements [emailPeople], on the rows that [emailAccounts.rowAt] says.
func (a emailAccounts) At(ctx context.Context, address mailtext.Address) (account, seat string, err error) {
	sealer, err := iamdomain.NewSealer(a.engine.cipher)
	if err != nil {
		return "", "", err
	}
	c := a.engine.Company()
	if c == nil || c.Org == nil {
		return "", "", errors.New("this server runs no company yet")
	}
	blinds := a.engine.PersonBlinder()
	if blinds == nil {
		return "", "", errors.New("this server has no key to look an address up with")
	}
	blinder, err := blinds.Blinder(ctx)
	if err != nil {
		return "", "", err
	}
	blind, err := blinder.Email(address.String())
	if err != nil {
		return "", "", err
	}
	row, err := a.rowAt(ctx, blind)
	if err != nil || row.Kind != iam.KindPerson || row.Stage != iam.StageActive {
		return "", "", err
	}
	// A turn works for a seat, so somebody whose seat the company has given up has none here. THAT
	// IS A NO FOR GOOD, so as in [emailWho.Target] only a server says it that runs the settings the
	// whole fleet is to run: one that is behind may know the account and not yet its seat.
	isTheirs := func(c *Company) bool { seat := c.Org.SeatByHandle(row.Seat); return seat != nil && seat.IsHuman() }
	if row.Seat != "" && !isTheirs(c) {
		if c, err = a.engine.servedFleetRevision(ctx); err != nil {
			return "", "", errOldSettings(err)
		}
	}
	if !isTheirs(c) {
		return "", "", nil
	}
	// THE VERY ADDRESS, for the one that was looked up is without its plus tag, and what
	// stands behind the tag can be somebody else's, as at a list.
	opened, err := sealer.Open(row.ID, iamdomain.FieldEmail, string(row.EmailSealed))
	if err != nil {
		return "", "", err
	}
	if theirs, ok := parsedAddress(opened); !ok || theirs.Key() != address.Key() {
		return "", "", nil
	}
	return row.ID, row.Seat, nil
}

// rowAt is the row of whoever has an address that blinds so, from this server's own copy of the
// accounts, held to the end of their log: a mail server has one, and one that is wrong rather than
// behind is an error. AN AGENT ALSO WORKS ON A NODE THAT HAS NONE, and writes to somebody from
// there. That one asks another node, whose rows can be a moment behind. Nothing rests on it: the
// server that checks the email and delivers it asks its own rows again ([Engine.hasLeft]).
func (a emailAccounts) rowAt(ctx context.Context, blind string) (iamdomain.PersonRow, error) {
	if a.engine.router != nil && a.engine.local == nil {
		return a.engine.router.AnyPeople(nil).PersonAtAddress(ctx, blind)
	}
	reader, _, err := a.copy(ctx)
	if err != nil {
		return iamdomain.PersonRow{}, err
	}
	end, err := a.engine.IdentityLogEnd(ctx) // BEFORE the rows, which are held to it.
	if err != nil {
		return iamdomain.PersonRow{}, err
	}
	return reader.PersonAtAddress(ctx, blind, end)
}

// parsedAddress is the address somebody's account has, and false for none.
func parsedAddress(text string) (mailtext.Address, bool) {
	address, err := mailtext.ParseAddress(text)
	return address, err == nil
}

// copy is this server's copy of the accounts, with what opens an address in it.
func (a emailAccounts) copy(ctx context.Context) (*iamdomain.Reader, *iamdomain.Sealer, error) {
	reader := a.engine.IAM()
	if reader == nil {
		return nil, nil, errNoCoreRuntime
	}
	if _, out := a.engine.copyOutOfService(ctx, iamdomain.Domain{}.Name()); out {
		return nil, nil, errors.New("this server's copy of the accounts is out of service")
	}
	sealer, err := iamdomain.NewSealer(a.engine.cipher)
	return reader, sealer, err
}

// Own are the company's own domains: the one somebody registered that the agents' mail domain
// is at or below, and those of its active people's addresses. A mail service is never one,
// since anybody can have an address there, and of a domain that a service shares out among
// its customers only the company's name below it is ([mailtext.Owner]).
func (w *emailWho) Own(ctx context.Context) ([]string, error) {
	c := w.engine.Company()
	if c == nil || c.Config == nil || c.Config.Email.Domain == "" {
		return nil, errors.New("engine: this server's settings have no mail domain")
	}
	people, err := emailRead(ctx, &w.people, emailAccounts{w.engine}.domains)
	if err != nil {
		return nil, fmt.Errorf("engine: which domains the company's people write from can't be read: %w", err)
	}
	return ownDomains(append([]string{string(c.Config.Email.Domain)}, people...)), nil
}

// ownDomains is whose domain each is, once, without the mail services. Each is in small letters, as
// [mailtext.Address.Domain] is.
func ownDomains(domains []string) []string {
	var own []string
	for _, domain := range domains {
		if domain = mailtext.Owner(domain); !book.MailService(domain) {
			own = append(own, domain)
		}
	}
	slices.Sort(own)
	return slices.Compact(own)
}

// domains is the domain of every active person's address. ONE THAT CAN'T BE OPENED IS LEFT
// OUT, since a key that was dropped would else keep out every email, whoever wrote it.
func (a emailAccounts) domains(ctx context.Context) (domains []string, err error) {
	reader, sealer, err := a.copy(ctx)
	if err != nil {
		return nil, err
	}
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
				log.WarnContext(ctx, "email_address_unreadable", "person", row.ID, "error", err.Error(),
					"detail", "the domain of this person's address doesn't count as one of the company's own")
				continue
			}
			if theirs, ok := parsedAddress(address); ok {
				domains = append(domains, theirs.Domain())
			}
		}
		after, more = page.Next, page.Next != ""
	}
	return domains, nil
}
