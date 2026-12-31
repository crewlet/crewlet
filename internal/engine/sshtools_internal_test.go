package engine

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// sshToolsDoc is a company whose sre seat operates api-1; %s are the SSH
// block's enabled flag, the seat's and the seat's hosts.
const sshToolsDoc = `
name: Acme
providers:
  sandbox: {fake: true}
integrations:
  ssh:
    enabled: %s
    provisioning:
      certificate_authority: "${SSH_CERTIFICATE_AUTHORITY}"
    hosts:
      - {id: api-1, address: api-1.example.com, host_keys: [%q], users: {read: crewlet-read, operate: crewlet-ops}}
      - {id: db-1, address: db-1.example.com, host_keys: [%q], users: {read: crewlet-read}}
roles:
  - name: SRE
    handle: sre
    integrations: {ssh: {enabled: %s, level: operate, hosts: [%s]}}
`

// sshHostKey is a server's public host key line.
func sshHostKey(t *testing.T) string {
	t.Helper()
	key, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public())
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

// TURNING SSH OFF STOPS ISSUANCE AT ONCE: reach is read off the running
// document at every call, so with the integration off, the seat off, or the
// host taken from the seat, a read and an operate command are refused as
// reaching no server, and the node never even builds its runner.
//
// Mutation: read the reach once when the deps are built, and every case runs.
func TestTurningSSHOffStopsIssuanceAtOnce(t *testing.T) {
	t.Parallel()
	line := sshHostKey(t)
	for name, doc := range map[string]string{
		"the integration off":    fmt.Sprintf(sshToolsDoc, "false", line, line, "true", "api-1"),
		"the seat off":           fmt.Sprintf(sshToolsDoc, "true", line, line, "false", "api-1"),
		"the host taken from it": fmt.Sprintf(sshToolsDoc, "true", line, line, "true", "db-1"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{}
			e.epoch.current.Store(specCompany(t, doc))
			servers := sshServers{engine: e}
			call := builtin.SSHCall{Handle: "sre", Turn: "turn-1", Host: "api-1", Command: "uptime",
				HeldCall: "held-1", Approver: "ops-lead"}
			if _, err := servers.Read(t.Context(), call); !errors.Is(err, builtin.ErrSSHUnreached) {
				t.Errorf("a read answered %v, want the server unreached", err)
			}
			if _, err := servers.Operate(t.Context(), call); !errors.Is(err, builtin.ErrSSHUnreached) {
				t.Errorf("an operate command answered %v, want the server unreached", err)
			}
			if e.sshRunner != nil {
				t.Error("the node built its runner for a seat that reaches nothing")
			}
		})
	}
}

// A HAND-ON WAKES A TURN WORKING FOR WHOEVER IT CARRIED (ADR-0109): the turn a
// colleague's call into a meet starts reads who it works for off the call's
// first message, whatever the kind; a call carrying nobody, and any other
// wake, carries nobody.
//
// Mutation: read the start's caller instead of its carrier, and the started
// turn works for the colleague who called.
func TestAHandOnWakesATurnWorkingForWhoeverItCarried(t *testing.T) {
	t.Parallel()
	call := func(w *types.WorkingFor) []*events.Event {
		return []*events.Event{events.New(types.MeetStart{Seat: "sre", Caller: "dev",
			Message: types.MeetMessage{Seq: 1, From: "dev", Text: "Tail the api log.", WorkingFor: w}},
			events.TraceContext{})}
	}
	stranger := &types.WorkingFor{Kind: types.WorkingForStranger}
	person := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	token := &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci",
		Apps: []iam.Grant{iam.GrantWorklet}}
	for name, tc := range map[string]struct {
		evs  []*events.Event
		want *types.WorkingFor
	}{
		"a call for a stranger":  {call(stranger), stranger},
		"a call for a person":    {call(person), person},
		"a call for a token":     {call(token), token},
		"a call carrying nobody": {call(nil), nil},
		"no wake at all":         {nil, nil},
		"any other wake": {[]*events.Event{events.New(types.ExternalNotification{
			NotificationSource: "slack"}, events.TraceContext{})}, nil},
	} {
		if got := workingForIn(tc.evs, "swe"); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the turn works for %+v, want %+v", name, got, tc.want)
		}
	}
}
