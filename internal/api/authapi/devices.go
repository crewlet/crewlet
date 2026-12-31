package authapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/pushdevice"
	"github.com/crewlet/crewlet/internal/webpush"
)

// PathAuthPush is a person's own devices; one of them is named beneath it.
const PathAuthPush = "/auth/push"

// maxDeviceBodyBytes bounds a browser's statement: the longest address a push
// service may give one (webpush refuses past 2 KiB) with every byte escaped,
// and the rest beside it.
const maxDeviceBodyBytes = 16 << 10

// Devices is the browsers the company's people are told on, kept to what a
// person does with their own; [pushdevice.Devices] is a running node's.
type Devices interface {
	// Available reports whether this node sends push messages at all, and
	// ServerKey is the public key a browser subscribes under.
	Available() bool
	ServerKey(ctx context.Context) (string, error)

	// List is the devices a person is told on.
	List(ctx context.Context, person uuid.UUID) ([]pushdevice.Device, error)

	// TurnOn is a person turning notifications on in the browser they are at,
	// Keep that browser restating it as the dashboard loads.
	TurnOn(ctx context.Context, c pushdevice.Caller, s pushdevice.Stated) (pushdevice.Kept, error)
	Keep(ctx context.Context, c pushdevice.Caller, s pushdevice.Stated) (pushdevice.Kept, error)

	// Remove ends one of a person's devices, reporting whether it was on.
	Remove(ctx context.Context, person uuid.UUID, id string) (bool, error)
}

// devicesView is what a browser needs to turn notifications on, and where they
// are on already.
type devicesView struct {
	// Available is whether this node sends push messages: it needs an https
	// `api.external_url`.
	Available bool `json:"available"`
	// ServerKey is the public key a browser subscribes under, absent where
	// none are sent.
	ServerKey string       `json:"server_key,omitempty"`
	Devices   []deviceView `json:"devices"`
}

// deviceView is one device as its person's list shows it.
type deviceView struct {
	ID string `json:"id"`
	// UserAgent is the browser's own description, and Service the origin of its
	// push service. Both are absent where this node cannot open them.
	UserAgent string             `json:"user_agent,omitempty" untrusted:"name"`
	Service   string             `json:"service,omitempty"`
	Groups    []personpush.Group `json:"groups"`
	AddedAt   time.Time          `json:"added_at"`
	SeenAt    time.Time          `json:"seen_at"`
}

// deviceRequest is a browser stating that it takes notifications, and for what.
type deviceRequest struct {
	Endpoint  string             `json:"endpoint"`
	P256dh    string             `json:"p256dh"`
	Auth      string             `json:"auth"`
	ServerKey string             `json:"server_key"`
	Groups    []personpush.Group `json:"groups"`
	// TurnedOn is a person having pressed for it, rather than the page
	// restating what its browser holds.
	TurnedOn bool `json:"turned_on"`
}

// deviceAnswer is what became of a statement: on under an id, or off and why.
type deviceAnswer struct {
	On  bool           `json:"on"`
	ID  string         `json:"id,omitempty"`
	Off pushdevice.Off `json:"off,omitempty"`
	// Reached is whether its push service took the message a press sends. False
	// where nobody pressed, which sends none.
	Reached bool `json:"reached"`
}

// ListDevices answers the caller's own devices, and what the browser they are
// at needs to become one.
func (s *Service) ListDevices(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.deviceHolder(w, r, authz.ActionDirectoryRead)
	if !ok {
		return
	}
	held, err := s.devices.List(r.Context(), principal.ID)
	if err != nil {
		deviceFailed(w, r, "api_push_devices_unread", err)
		return
	}
	out := devicesView{Available: s.devices.Available(), Devices: make([]deviceView, 0, len(held))}
	if out.Available {
		if out.ServerKey, err = s.devices.ServerKey(r.Context()); err != nil {
			deviceFailed(w, r, "api_push_key_unread", err)
			return
		}
	}
	for _, d := range held {
		out.Devices = append(out.Devices, deviceView{ID: d.ID, UserAgent: d.Agent, Service: d.Service,
			Groups: d.Groups, AddedAt: d.AddedAt, SeenAt: d.SeenAt})
	}
	httpjson.Write(w, http.StatusOK, out)
}

// StateDevice is a browser saying it takes notifications: a person turning them
// on there, or the page restating it.
//
// THE RESTATING ASKS NOBODY TO CONFIRM ANYTHING. A page that loads has no one to
// ask, so a proof that has lapsed is not refused but said to the devices
// ([pushdevice.Caller.Proved]), which confirm one that is on and add none.
func (s *Service) StateDevice(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.person(w, r)
	if !ok {
		return
	}
	body, err := httpjson.ReadBody(w, r, maxDeviceBodyBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var in deviceRequest
	if err = json.Unmarshal(body, &in); err != nil {
		httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeInvalidBody)
		return
	}
	d := s.decideOwn(r, principal, authz.ActionDeviceWrite)
	if !d.Allowed && (in.TurnedOn || d.Reason != authz.ReasonStepUp) {
		authz.EnvelopeRefusal(w, r, authz.Policy{Action: authz.ActionDeviceWrite}, d)
		return
	}
	v, ok := s.ownSession(w, r, principal.ID.String())
	if !ok {
		return
	}
	state := s.devices.Keep
	if in.TurnedOn {
		state = s.devices.TurnOn
	}
	// UNDER THE COMPANY'S OWN NUMBER ([session.Validation.Generation]): a device outlasts its session.
	kept, err := state(r.Context(),
		pushdevice.Caller{Person: principal.ID, Proved: d.Allowed, Session: coord.PushSession{
			Lineage: v.Bearer.Lineage.String(), Epoch: v.Bearer.Epoch, Generation: v.Generation,
			Start: v.Bearer.StartPosition, KeyTag: v.Bearer.KeyTag}},
		pushdevice.Stated{ServerKey: in.ServerKey, Agent: r.UserAgent(), Groups: in.Groups,
			Subscription: webpush.Subscription{Endpoint: in.Endpoint, P256dh: in.P256dh, Auth: in.Auth}})
	if err != nil {
		deviceFailed(w, r, "api_push_device_not_kept", err)
		return
	}
	if kept.Added {
		s.audit.Emit(r.Context(), types.IAMDeviceAdded{Device: kept.ID, Person: principal.ID.String(),
			Login: principal.Login, Lineage: v.Bearer.Lineage.String(), Remote: s.sourceOf(r)})
	}
	httpjson.Write(w, http.StatusOK, deviceAnswer{On: kept.Off == "", ID: kept.ID, Off: kept.Off,
		Reached: kept.Reached})
}

// RemoveDevice ends one of the caller's own devices from wherever they are. One
// that is not theirs, or not there, is answered as removed: it takes nothing of
// theirs either way.
func (s *Service) RemoveDevice(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.deviceHolder(w, r, authz.ActionSessionEnd)
	if !ok {
		return
	}
	id := r.PathValue("id")
	removed, err := s.devices.Remove(r.Context(), principal.ID, id)
	if err != nil {
		deviceFailed(w, r, "api_push_device_not_removed", err)
		return
	}
	if removed {
		by := iam.ActorFor(principal)
		s.audit.Emit(r.Context(), types.IAMDeviceRemoved{Device: id, Person: principal.ID.String(),
			By: by.Name, OperatorID: by.OperatorID})
	}
	httpjson.Write(w, http.StatusOK, map[string]string{"status": "removed"})
}

// deviceHolder resolves the caller and refuses one who may not take action over
// their own devices.
func (s *Service) deviceHolder(w http.ResponseWriter, r *http.Request, action authz.Action) (iam.Principal, bool) {
	principal, ok := s.person(w, r)
	if !ok {
		return iam.Principal{}, false
	}
	if d := s.decideOwn(r, principal, action); d.Unknown() || !d.Allowed {
		authz.EnvelopeRefusal(w, r, authz.Policy{Action: action}, d)
		return iam.Principal{}, false
	}
	return principal, true
}

// person resolves the caller and refuses one who is none: what waits on a
// person is told to people alone.
func (s *Service) person(w http.ResponseWriter, r *http.Request) (iam.Principal, bool) {
	principal, resolution := iam.From(r.Context())
	switch resolution {
	case iam.Resolved:
	case iam.Unknown:
		auth.UnavailableIdentity(w, iam.Reason(r.Context()))
		return iam.Principal{}, false
	default:
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
		return iam.Principal{}, false
	}
	if principal.Kind != iam.KindPerson {
		notAPerson(w, "Only people get notifications in a browser. Sign in as yourself.")
		return iam.Principal{}, false
	}
	return principal, true
}

// decideOwn asks the authority table whether principal may take action about
// themselves.
func (s *Service) decideOwn(r *http.Request, principal iam.Principal, action authz.Action) authz.Decision {
	self := principal.ID.String()
	return authz.Decide(r.Context(), principal, action,
		authz.Object{Kind: authz.KindPerson, Owner: self, ID: self}, authz.NoChart{}, s.signer.Clock())
}

// deviceFailed answers a listing, a statement or a removal that did not go
// through.
func deviceFailed(w http.ResponseWriter, r *http.Request, event string, err error) {
	switch {
	case errors.Is(err, pushdevice.ErrUnavailable):
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeNoExternalURL, map[string]string{
			"detail": "Notifications need this engine to have an https address of its own."})
		return
	case errors.Is(err, pushdevice.ErrTooMany):
		httpjson.Fail(w, http.StatusConflict, httpjson.CodeTooManyDevices)
		return
	case errors.Is(err, pushdevice.ErrInvalid), errors.Is(err, webpush.ErrInvalidSubscription):
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{
			"detail": "This engine can't send notifications to what this browser described."})
		return
	}
	if errors.Is(err, coord.ErrUnavailable) || r.Context().Err() != nil {
		log.WarnContext(r.Context(), event, "error", err)
		httpjson.Unavailable(w, httpjson.CodeUnavailable, auth.RetryIdentity(nil))
		return
	}
	log.ErrorContext(r.Context(), event, "error", err)
	httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
}
