package aws

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/smithy-go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/issued"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// Issuer issues each agent's session at use and keeps it, process-wide,
// until it runs short of what a caller asks or AWS withdraws it ([Withdrawn]).
// Nothing it holds is sealed.
type Issuer struct {
	// HTTP reaches AWS; nil is the engine's transport. A test hands one that
	// reaches a fake.
	HTTP *http.Client

	held issued.Cache[string, awssdk.Credentials]
	// now is the clock; nil is the wall clock.
	now func() time.Time
}

// ErrSettling is a seat whose role STS will not let the broker assume yet: a
// role just created, still propagating through IAM. A wait clears it; a role
// that stays refused is the access sync's to report.
var ErrSettling = errors.New("aws: the agent's role is not assumable yet")

// ErrUnread is an answer of AWS's that could not be read: cut off on its way, or a
// page of something between.
var ErrUnread = errors.New("the answer could not be read")

// Withdrawn reports whether err is AWS's clear no to a seat's session, by its status
// and code: STS not letting the broker assume the seat's role, or one that is gone
// (https://docs.aws.amazon.com/IAM/latest/UserGuide/troubleshoot_roles.html), or Roles
// Anywhere refusing the company's certificate, or knowing its anchor or profile no longer
// (https://docs.aws.amazon.com/rolesanywhere/latest/APIReference/API_GetProfile.html has
// both codes). AWS doesn't say how CreateSession answers a wrong clock: were it by the
// first code, a run would go without its session of fifteen minutes until that is right.
//
// A role still settling ([ErrSettling]) is refused in the same words, but one that
// gave out a session is past that, and where none did nothing is taken away.
func Withdrawn(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.Status == http.StatusForbidden && api.Code == "AccessDeniedException" ||
			api.Status == http.StatusNotFound && api.Code == "ResourceNotFoundException"
	}
	return Status(err) == http.StatusForbidden && (hasCode(err, "AccessDenied") || hasCode(err, "AccessDeniedException"))
}

// Passes reports a failure a wait clears: AWS not reached, an answer that could
// not be read, a throttle under any of its names and statuses, or a server's
// fault.
func Passes(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.transient() || api.Status == http.StatusRequestTimeout
	}
	var unreached *url.Error
	var unread *smithy.DeserializationError
	if errors.Is(err, ErrUnread) || errors.As(err, &unreached) || errors.As(err, &unread) {
		return true
	}
	status := Status(err)
	return status == http.StatusTooManyRequests || status == http.StatusRequestTimeout ||
		status >= http.StatusInternalServerError ||
		retry.IsErrorThrottles(retry.DefaultThrottles).IsErrorThrottle(err) == awssdk.TrueTernary
}

// SeatVariable is the variable an agent's session is issued under, and the
// one its box's credentials file holds.
func SeatVariable(handle string) string {
	return seataccess.SinkName(integration.KindAWS, CredentialsField, handle)
}

// SeatOn reports an agent seat with handle that is on at AWS in c.
func SeatOn(c *config.Company, handle string) bool {
	if c == nil || c.Integrations.AWS == nil || !c.Integrations.AWS.Enabled {
		return false
	}
	for role := range c.EachRole() {
		if role.IdentityKey() == handle {
			in := role.Integrations.AWS
			return in != nil && config.SeatAccessOn(in.Enabled)
		}
	}
	return false
}

// Session is the session of the agent with handle, good for at least life
// after the call: the one held while it is, else a new one, issued through
// the broker as the seat's own role.
func (i *Issuer) Session(ctx context.Context, c *config.Company, env *config.Resolver, handle string,
	life time.Duration) (awssdk.Credentials, error) {
	client, err := ClientFor(c, env, i.HTTP)
	if err != nil {
		return awssdk.Credentials{}, err
	}
	return i.session(ctx, client, handle, life)
}

// session is [Issuer.Session] through client.
func (i *Issuer) session(ctx context.Context, client *Client, handle string, life time.Duration) (awssdk.Credentials, error) {
	conn := client.conn
	slug := SeatSlug(handle)
	key := conn.Account + "/" + string(conn.Company) + "/" + slug
	now := time.Now
	if i.now != nil {
		now = i.now
	}
	at := now()
	if held, ok := i.held.Held(key, at, at.Add(life)); ok {
		return held, nil
	}
	if life >= time.Duration(SeatSeconds)*time.Second {
		return awssdk.Credentials{}, fmt.Errorf("aws: a session lasts %s, shorter than the %s asked",
			time.Duration(SeatSeconds)*time.Second, life)
	}
	role := conn.resolve("arn:{partition}:iam::{account}:role"+seatPath) + conn.Company.SeatRoleName(slug)
	ask := i.held.Ask(key)
	defer ask.End()
	creds, _, err := client.SeatSession(ctx, slug, role, SeatSeconds)
	if err == nil && !creds.Expires.After(at) {
		err = fmt.Errorf("aws: assume %s: answered a session with no expiry to come: %w", slug, ErrUnread)
	}
	if hasCode(err, "AccessDenied") {
		err = fmt.Errorf("%w: %w", ErrSettling, err)
	}
	if err != nil {
		if Withdrawn(err) {
			i.held.Withdraw(key, err)
		}
		return awssdk.Credentials{}, err
	}
	if err = ask.Answered(creds, creds.Expires); err != nil {
		return awssdk.Credentials{}, err
	}
	return creds, nil
}
