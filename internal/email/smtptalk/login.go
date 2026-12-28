package smtptalk

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Account is a login at a relay: a mail server that takes email from its customers and hands it
// on (RFC 6409).
type Account struct {
	// Host is the relay's name, which its certificate has to be for.
	Host string
	// AtOnce has the connection encrypted from its first byte (RFC 8314 section 3.3). Without
	// it that begins once the relay has said hello (STARTTLS).
	AtOnce bool
	// User and Password are the ones that the relay knows.
	User, Password string
	// Roots are the authorities whose certificates count, and nil is this machine's own.
	Roots *x509.CertPool
}

// String is the account without its password, for `%v`, which would print it.
func (a Account) String() string { return a.User + " at " + a.Host }

// GoString is [Account.String], for `%#v`, which that doesn't cover.
func (a Account) GoString() string { return a.String() }

// LogValue is [Account.String] in a log.
func (a Account) LogValue() slog.Value { return slog.StringValue(a.String()) }

// Why is what kept a login from coming about.
type Why string

// What keeps one from it, in the order of the talk.
const (
	// WhyAccount is an [Account] that can't be said: it lacks a name or the password, or has a
	// character in it that no login can carry.
	WhyAccount Why = "account"
	// WhyNoHost is that there is no server of that name, which whoever dials it finds.
	WhyNoHost Why = "no_such_host"
	// WhyAway is that nobody answered, or nothing that can be read.
	WhyAway Why = "away"
	// WhyLater is that the relay asks to come again, before there was a login.
	WhyLater Why = "later"
	// WhyUnwelcome is that it has something against this server, before there was a login.
	WhyUnwelcome Why = "unwelcome"
	// WhyClear is that it offers no encryption.
	WhyClear Why = "no_encryption"
	// WhyHandshake is that it encrypts in no way that is good enough, or not at this port.
	WhyHandshake Why = "handshake"
	// WhyName is a certificate for another name.
	WhyName Why = "certificate_name"
	// WhyAuthority is a certificate that nobody has signed whom this machine trusts.
	WhyAuthority Why = "certificate_authority"
	// WhyTime is one whose time is over, or has not come.
	WhyTime Why = "certificate_time"
	// WhyCertificate is one with anything else against it.
	WhyCertificate Why = "certificate"
	// WhyNoPassword is that the relay takes no login by a password.
	WhyNoPassword Why = "no_password_login"
	// WhyLogin is a no to this user name with this password.
	WhyLogin Why = "login"
	// WhyLoginLater is that it can't say now whether they are right.
	WhyLoginLater Why = "login_later"
	// WhySender is that it took the login and wants no email from an address of the company's.
	WhySender Why = "sender"
	// WhyNoEmail is that it took the login and an email's addresses, and then no email: mostly the
	// account has sent all that it may for now. Only an email finds that, and [Offer] sends none.
	WhyNoEmail Why = "no_email"
)

// Whys is every [Why].
var Whys = []Why{WhyAccount, WhyNoHost, WhyAway, WhyLater, WhyUnwelcome, WhyClear, WhyHandshake, WhyName, WhyAuthority,
	WhyTime, WhyCertificate, WhyNoPassword, WhyLogin, WhyLoginLater, WhySender, WhyNoEmail}

// Valid reports one of [Whys].
func (w Why) Valid() bool { return slices.Contains(Whys, w) }

// NoLogin is a relay that nothing can be sent through, mostly since there is no login. It has none
// of the relay's words.
type NoLogin struct {
	Why Why
	// Code and Enhanced are the relay's no in numbers, as [Result]'s, where it said one.
	Code     int
	Enhanced string
}

// Error is the reason and the numbers.
func (n *NoLogin) Error() string {
	text := "smtptalk: nothing can be sent through the relay: " + string(n.Why)
	if n.Code != 0 {
		text += fmt.Sprintf(" (%s)", strings.TrimSpace(fmt.Sprint(n.Code, " ", n.Enhanced)))
	}
	return text
}

// maxCommand is the longest command that a server has to read, its CRLF included (RFC 5321
// section 4.5.3.1.4). The answer to a question of AUTH may be 12,288 (RFC 4954 section 4).
const maxCommand = 512

// LogIn makes conn one that the relay at its other end takes email over, and returns that:
// encrypted, behind a certificate for the relay's own name, and logged in. A [Delivery] goes
// over it once, as [Delivery.Ready].
//
// NEITHER THE USER NAME NOR THE PASSWORD IS SAID BEFORE THAT CERTIFICATE IS CHECKED, and there is
// no way on without one, since whoever can change what passes would have both and every email.
// That is the other way round than with a stranger's server ([insecure]): here the settings say
// which name it has to have.
//
// An error is a [*NoLogin], and conn is closed then. ctx bounds how long it takes, and some
// seconds behind that it is over.
func LogIn(ctx context.Context, conn net.Conn, called string, account Account) (net.Conn, error) {
	wire := newWire(conn)
	name, bad := mailtext.ParseDomain(called)
	host, wrong := mailtext.ParseDomain(account.Host)
	if bad != nil || wrong != nil || account.User == "" || account.Password == "" || strings.Contains(account.User+account.Password, "\x00") {
		wire.close()
		return nil, &NoLogin{Why: WhyAccount}
	}
	account.Host = host
	stop := context.AfterFunc(ctx, wire.cut)
	defer stop()
	c := &client{wire: wire, name: name}
	why := c.logIn(ctx, account)
	if why == "" && (!stop() || wire.in.Buffered() > 0) {
		why = WhyAway // the time is over, or it says something that nobody has asked
	}
	if why != "" {
		if c.result.Code != 0 {
			c.say("QUIT", lastTime)
		}
		wire.close()
		return nil, c.noLogin(why)
	}
	// THE TIME FOR THE LOGIN IS OVER WITH IT, or it would cut off an email that takes longer, which
	// then counts as one that may have arrived.
	_ = conn.SetDeadline(time.Time{})
	return wire.conn, nil
}

// stepLogin is AUTH. It is no [Step] of a delivery, whose process knows of no login.
const stepLogin Step = "login"

// logIn goes through the talk as far as the login, and says what is in the way of it.
func (c *client) logIn(ctx context.Context, account Account) Why {
	if account.AtOnce {
		if why := c.trust(ctx, account); why != "" {
			return why
		}
	}
	if !c.greet() {
		return c.no(WhyUnwelcome, WhyLater)
	}
	if !account.AtOnce {
		if !c.offers.encryption {
			return WhyClear
		}
		if !c.ask(StepEncrypt, "STARTTLS", 2, commandTime) {
			return c.no(WhyClear, WhyLater)
		}
		if why := c.trust(ctx, account); why != "" {
			return why
		}
		// What it offered in the clear anybody could have written (RFC 3207 section 4.2).
		if !c.hello() {
			return c.no(WhyUnwelcome, WhyLater)
		}
	}
	return c.authenticate(account)
}

// no is why, where the relay has answered with a no for good, and later where it did with one for
// now. Any other answer is none.
func (c *client) no(why, later Why) Why {
	switch c.result.Code / 100 {
	case 5:
		return why
	case 4:
		return later
	}
	return WhyAway
}

// noLogin is why, with the last answer in numbers if that was a no.
func (c *client) noLogin(why Why) *NoLogin {
	if c.result.Code < 400 {
		return &NoLogin{Why: why}
	}
	return &NoLogin{Why: why, Code: c.result.Code, Enhanced: c.result.Enhanced}
}

// trust goes on over TLS, with the relay that the account is at and nobody else.
func (c *client) trust(ctx context.Context, account Account) Why {
	c.begin(StepEncrypt)
	conn := tls.Client(c.wire.raw, &tls.Config{ServerName: account.Host, RootCAs: account.Roots, MinVersion: tls.VersionTLS12})
	c.wire.readUntil(time.Now().Add(commandTime))
	c.wire.writeUntil(time.Now().Add(commandTime))
	if err := conn.HandshakeContext(ctx); err != nil {
		return whyNotTrusted(ctx, err)
	}
	c.wire.encrypt(conn)
	return ""
}

// whyNotTrusted is what a handshake failed at.
func whyNotTrusted(ctx context.Context, err error) Why {
	if checked, is := errors.AsType[*tls.CertificateVerificationError](err); is {
		if _, is := errors.AsType[x509.HostnameError](checked); is {
			return WhyName
		}
		_, unknown := errors.AsType[x509.UnknownAuthorityError](checked)
		if _, none := errors.AsType[x509.SystemRootsError](checked); unknown || none {
			return WhyAuthority
		}
		if invalid, is := errors.AsType[x509.CertificateInvalidError](checked); is && invalid.Reason == x509.Expired {
			return WhyTime
		}
		return WhyCertificate
	}
	// TLS gives its own errors, and the relay's, the shape of one of the network's.
	broken, is := errors.AsType[*net.OpError](err)
	if ctx.Err() != nil || errors.Is(err, io.EOF) || is && broken.Op != "local error" && broken.Op != "remote error" {
		return WhyAway
	}
	return WhyHandshake
}

// authenticate says the user name and the password, once. PLAIN (RFC 4616) comes first, since it is
// a standard, and LOGIN, which never became one, is for a relay that offers nothing else. Both say
// the password as it is, which is why there is nobody else to hear it.
func (c *client) authenticate(account Account) Why {
	encoded := base64.StdEncoding.EncodeToString
	var taken bool
	switch {
	case c.offers.plain:
		said := encoded([]byte("\x00" + account.User + "\x00" + account.Password))
		if line := "AUTH PLAIN " + said; len(line)+2 <= maxCommand {
			taken = c.ask(stepLogin, line, 2, commandTime)
		} else {
			taken = c.ask(stepLogin, "AUTH PLAIN", 3, commandTime) && c.ask(stepLogin, said, 2, commandTime)
		}
	case c.offers.login:
		taken = c.ask(stepLogin, "AUTH LOGIN", 3, commandTime) &&
			c.ask(stepLogin, encoded([]byte(account.User)), 3, commandTime) &&
			c.ask(stepLogin, encoded([]byte(account.Password)), 2, commandTime)
	default:
		return WhyNoPassword
	}
	if !taken {
		return c.no(WhyLogin, WhyLoginLater)
	}
	return ""
}

// Offer asks the relay at the other end of conn, which [LogIn] gave, whether it would take an email
// from one address of the company's for another, and leaves. It sends none. The error is a
// [*NoLogin] where it wouldn't.
//
// THE RECEIVER IS NAMED TOO, since many say only there what they have against the sender or the
// login, as Postfix does. What such a server has against its own customer's address for the
// moment is no word about that, and neither is that nobody has that address.
func Offer(ctx context.Context, conn net.Conn, called string, from, to mailtext.Address) error {
	said, err := visit(ctx, conn, called, func(c *client) error {
		if c.ask(StepMail, "MAIL FROM:<"+from.String()+">", 2, commandTime) &&
			(c.ask(StepRcpt, "RCPT TO:<"+to.String()+">", 2, commandTime) || c.result.Code/100 == 4 || c.result.NoSuchAddress()) {
			c.result.Outcome = Greeted
		}
		return nil
	})
	switch {
	case err != nil:
		return &NoLogin{Why: WhyAccount}
	case said.Outcome == Greeted:
		return nil
	}
	relay := &client{result: said}
	return relay.noLogin(relay.no(WhySender, WhyLater))
}

// offered is what the other server's last answer says that it can do, as far as it is used here.
type offered struct{ encryption, plain, login bool }

// note takes one line of an answer to EHLO.
func (o *offered) note(line string) {
	word, rest, _ := strings.Cut(line, " ")
	switch strings.ToUpper(word) {
	case "STARTTLS":
		o.encryption = o.encryption || rest == ""
	case "AUTH":
		for way := range strings.FieldsSeq(strings.ToUpper(rest)) {
			o.plain, o.login = o.plain || way == "PLAIN", o.login || way == "LOGIN"
		}
	}
}
