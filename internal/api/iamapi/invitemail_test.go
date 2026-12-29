package iamapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/platformmail"
)

// recordingMailer is a mail hook's outbox that answers err and records what
// it was handed.
type recordingMailer struct {
	err       error
	handed    []platformmail.Invitation
	inviter   []iam.Principal
	withdrawn []string
}

func (m *recordingMailer) MailInvitation(_ context.Context, inv platformmail.Invitation, inviter iam.Principal) error {
	m.handed = append(m.handed, inv)
	m.inviter = append(m.inviter, inviter)
	return m.err
}

func (m *recordingMailer) WithdrawInvitation(_ context.Context, id string) error {
	m.withdrawn = append(m.withdrawn, id)
	return m.err
}

func inviteSarah(r *rig) answered {
	r.t.Helper()
	got := r.as(administrator(), http.MethodPost, "/iam/invitations",
		map[string]any{"email": "sarah@example.com", "seat": "platform-lead", "grants": iam.Apps})
	if got.status != http.StatusCreated {
		r.t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	return got
}

// WITH A MAIL HOOK, AN INVITATION'S LINK IS MAILED to the address it was
// issued for, as issued, by whoever issued it; and the answer still carries
// the link, so the issuer can send it should the mail not arrive.
//
// Mutation: hand the hook another link or expiry, or drop the link from the
// answer, and this fails.
func TestAnIssuedInvitationIsHandedToTheMailHook(t *testing.T) {
	t.Parallel()
	mailer := &recordingMailer{}
	r := newRig(t, func(o *iamapi.Options) { o.Mail = mailer })
	got := inviteSarah(r)
	if len(mailer.handed) != 1 {
		t.Fatalf("the hook was handed %d mails, want 1", len(mailer.handed))
	}
	inv := mailer.handed[0]
	if inv.ID != got.body["id"] || inv.To != "sarah@example.com" || inv.Link != got.body["url"] ||
		!inv.ExpiresAt.Equal(r.writer.invited.ExpiresAt) {
		t.Errorf("the hook was handed %+v; want the issued invitation (answer %v)", inv, got.body)
	}
	if mailer.inviter[0].ID != alice {
		t.Errorf("the inviter handed on is %v, want the caller", mailer.inviter[0].ID)
	}
	if got.body["mail"] != "queued" || got.body["mail_detail"] != nil {
		t.Errorf("the answer says mail %v (%v), want queued", got.body["mail"], got.body["mail_detail"])
	}
	if detail, _ := got.body["detail"].(string); strings.Contains(detail, "doesn't email this link") {
		t.Errorf("the answer says %q while the link was mailed", detail)
	}
}

// THE MAIL SAYS WHAT REDEEMING THE INVITATION MAKES THE PERSON: `admin` where
// it confers the admin grant, `member` where it confers apps or nothing.
//
// Mutation: call every invitation a member, or read the role off the
// inviter, and this fails.
func TestAnInvitationsMailCarriesItsRole(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		grants []iam.Grant
		want   platformmail.Role
	}{
		"admin":              {[]iam.Grant{iam.GrantAdmin}, platformmail.RoleAdmin},
		"an app and admin":   {[]iam.Grant{iam.GrantWorklet, iam.GrantAdmin}, platformmail.RoleAdmin},
		"every app":          {iam.Apps, platformmail.RoleMember},
		"the overview alone": {[]iam.Grant{}, platformmail.RoleMember},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mailer := &recordingMailer{}
			r := newRig(t, func(o *iamapi.Options) { o.Mail = mailer })
			got := r.as(administrator(), http.MethodPost, "/iam/invitations",
				map[string]any{"email": "sarah@example.com", "seat": "platform-lead", "grants": c.grants})
			if got.status != http.StatusCreated {
				t.Fatalf("status %d (body %v)", got.status, got.body)
			}
			if len(mailer.handed) != 1 || mailer.handed[0].Role != c.want {
				t.Errorf("the hook was handed %+v; want one invitation as %s", mailer.handed, c.want)
			}
		})
	}
}

// A MAIL THAT CANNOT BE QUEUED NEVER COSTS THE INVITATION: it is issued, its
// link is answered for the issuer to send, and the answer says why it was
// not mailed.
func TestAnInvitationWhoseMailIsNotQueuedIsStillIssued(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		says string
	}{
		"a full queue": {platformmail.ErrFull, "Too many mails"},
		"a mail the hook would refuse": {fmt.Errorf("%w: field company_name holds < or >", platformmail.ErrRefused),
			"field company_name holds < or >"},
		"an unreachable queue": {errors.New("coord: the store is unavailable"), "could not be reached"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, func(o *iamapi.Options) { o.Mail = &recordingMailer{err: c.err} })
			got := inviteSarah(r)
			if url, _ := got.body["url"].(string); url == "" {
				t.Fatalf("the answer carries no link: %v", got.body)
			}
			why, _ := got.body["mail_detail"].(string)
			if got.body["mail"] != "not_queued" || !strings.Contains(why, c.says) {
				t.Errorf("mail %v, mail_detail %q; want not_queued saying %q", got.body["mail"], why, c.says)
			}
			if strings.Contains(why, "coord:") {
				t.Errorf("mail_detail %q leaks an internal error", why)
			}
		})
	}
}

// WITHOUT A MAIL HOOK NOTHING CHANGES: the answer is the link, for its issuer
// to send, and says nothing of mail.
func TestWithPlatformMailOffTheLinkIsTheIssuersToSend(t *testing.T) {
	t.Parallel()
	got := inviteSarah(newRig(t))
	if _, said := got.body["mail"]; said {
		t.Errorf("an answer with platform mail off speaks of mail: %v", got.body)
	}
	if detail, _ := got.body["detail"].(string); !strings.Contains(detail, "doesn't email this link") {
		t.Errorf("detail = %q, want the issuer told to send the link", detail)
	}
}

// A CANCELLED INVITATION'S MAIL IS WITHDRAWN, so a link that no longer opens
// is not sent after an outage; a cancellation that did not land withdraws
// nothing, and a withdrawal that fails never fails the cancellation.
//
// Mutation: withdraw before the record's outcome is known, or not at all, and
// this fails.
func TestACancelledInvitationsMailIsWithdrawn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		refuse error
		err    error
		status int
		want   []string
	}{
		"cancelled":                   {nil, nil, http.StatusOK, []string{"inv-1"}},
		"cancelled, withdrawal fails": {nil, errors.New("coord: the store is unavailable"), http.StatusOK, []string{"inv-1"}},
		"never issued":                {iamdomain.ErrNoInvitation, nil, http.StatusNotFound, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mailer := &recordingMailer{err: c.err}
			r := newRig(t, func(o *iamapi.Options) { o.Mail = mailer })
			if c.refuse != nil {
				r.writer.refusals = map[string]error{"cancel": c.refuse}
			}
			got := r.as(administrator(), http.MethodDelete, "/iam/invitations/inv-1", nil)
			if got.status != c.status {
				t.Fatalf("answered %d, want %d (body %v)", got.status, c.status, got.body)
			}
			if !slices.Equal(mailer.withdrawn, c.want) {
				t.Errorf("withdrew %v, want %v", mailer.withdrawn, c.want)
			}
		})
	}
}
