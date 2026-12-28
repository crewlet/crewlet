package config

import (
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// EmailRelay is a mail server of somebody else's that takes what agents write and hands it on
// (`email.relay`), for a company whose host keeps port 25 shut. The company has an account there.
//
// ALL OF IT OR NONE: a relay is used only behind a certificate for its own name and a login, so one
// without a login is refused here, and there is no setting that sends without either.
type EmailRelay struct {
	Host     string `yaml:"host" json:"host" js:"required;maxlen=253" desc:"The relay's name, such as smtp.example.net, which its certificate has to be for. A server on your own network may be one."`
	Port     int    `yaml:"port,omitempty" json:"port,omitempty" js:"min=0;max=65535" desc:"The port where the relay takes email from its customers. Absent or 0 is 587. At 465 the connection is encrypted from its first byte, and at every other port once the relay has said hello (STARTTLS)."`
	Username string `yaml:"username" json:"username" js:"required" desc:"The user name of your account at the relay; ${VAR} supported."`
	Password string `secret:"true" yaml:"password" json:"password" js:"required" desc:"The password of that account; ${VAR} supported. Some relays call it an SMTP password, an app password or an API key. The engine logs in with it, and none of the processes that open emails ever has it."`
}

// defaultRelayPort is where a mail server takes email from those who have an account (RFC 6409).
const defaultRelayPort = 587

// On reports whether agents' email goes through a relay.
func (r EmailRelay) On() bool { return r != EmailRelay{} }

// Dialled is the port that the relay is reached at.
func (r EmailRelay) Dialled() int {
	if r.Port == 0 {
		return defaultRelayPort
	}
	return r.Port
}

// validateRelay holds the relay to a name that a certificate can be for, and to a login.
func (e Email) validateRelay(path Path) error {
	r := e.Relay
	if !r.On() {
		return nil
	}
	var p problems
	host, err := mailtext.ParseDomain(r.Host)
	switch {
	case r.Host == "":
		p.add(at(path, "host"), ErrMissing, "a relay needs its name, such as smtp.example.net")
	case err != nil:
		p.add(at(path, "host"), ErrShape, "%q is not a server's name: write the one that the relay's certificate is for, "+
			"such as smtp.example.net, and its port as `port`", r.Host)
	case strings.EqualFold(host, e.ServerName) || strings.EqualFold(host, e.Domain):
		p.add(at(path, "host"), ErrConflict, "%q is the agents' own mail server, which can't be its own relay: name the "+
			"one that you have an account at, or leave `relay` out", r.Host)
	}
	if r.Port < 0 || r.Port > 65535 {
		p.add(at(path, "port"), ErrOutOfRange, "%d is no port: write one from 1 to 65535, or leave it out for %d", r.Port, defaultRelayPort)
	}
	switch {
	case r.Username == "":
		p.add(at(path, "username"), ErrMissing, "a relay needs the user name of your account there, since nothing is sent through "+
			"one that asks for no login")
	case strings.ContainsFunc(r.Username, unicode.IsControl):
		p.add(at(path, "username"), ErrShape, "the user name holds a line break or another character that nobody sees: write it on one line")
	}
	if r.Password == "" {
		p.add(at(path, "password"), ErrMissing, "a relay needs the password of your account there: write it as a reference, such "+
			"as ${RELAY_PASSWORD}, and keep its value in the secret store")
	}
	return p.err()
}
