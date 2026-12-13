package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/setup"
	sshint "github.com/crewlet/crewlet/internal/ssh"
)

// The SSH tools on this node: what a seat reaches is read off the running
// document at every call, so turning the integration, a seat's access or a
// host off stops the next certificate; the certificate authority is resolved
// at every call and held only in memory.

// SSHToolDeps are the SSH tools' dependencies on this node, or the zero value
// (which serves neither) without an engine.
func SSHToolDeps(e *Engine) builtin.SSHDeps {
	if e == nil {
		return builtin.SSHDeps{}
	}
	return builtin.SSHDeps{Servers: sshServers{engine: e}, Requesters: turnRequesters{engine: e},
		Chart: ChartAuthorityOf(e), Clock: e.FleetTime()}
}

// sshRun is this node's SSH runner, made once.
func (e *Engine) sshRun() *sshint.Runner {
	e.sshRunnerOnce.Do(func() { e.sshRunner = sshint.NewRunner(sshAudit{engine: e}, sshAudit{engine: e}) })
	return e.sshRunner
}

// sshServers is [builtin.SSHServers] on this node.
type sshServers struct{ engine *Engine }

var _ builtin.SSHServers = sshServers{}

// Reach is what handle reaches as the running document says now.
func (s sshServers) Reach(handle string) config.SSHReach {
	c := s.engine.Company()
	if c == nil || c.Config == nil {
		return config.SSHReach{}
	}
	return c.Config.SSHReachOf(handle)
}

// reached is call's host as the seat reaches it now, every host it reaches,
// and what its command is signed and bounded by.
func (s sshServers) reached(ctx context.Context, call builtin.SSHCall) (config.SSHHost, []string, sshint.Use, error) {
	reach := s.Reach(call.Handle)
	h, ok := reach.Host(call.Host)
	if !ok {
		return config.SSHHost{}, nil, sshint.Use{}, fmt.Errorf("%w: %s", builtin.ErrSSHUnreached, call.Host)
	}
	block := s.engine.Company().Config.Integrations.SSH
	use := sshint.Use{Limits: block.Commands, SourceAddresses: block.Provisioning.SourceAddresses}
	value := strings.TrimSpace(s.engine.resolver().Value(block.Provisioning.CertificateAuthority))
	ca, err := setup.ParseSSHCertificateAuthority(value)
	if err != nil {
		// NO AUTHORITY SIGNS: the runner records the command as the
		// engine's error, and the reason is the log's.
		log.ErrorContext(ctx, "ssh_certificate_authority_unusable", "seat", call.Handle, "error", err.Error())
	} else {
		use.CA = ca
	}
	return h, reach.HostIDs(), use, nil
}

// Read runs call as its host's read user.
func (s sshServers) Read(ctx context.Context, call builtin.SSHCall) (sshint.Result, error) {
	h, hosts, use, err := s.reached(ctx, call)
	if err != nil {
		return sshint.Result{}, err
	}
	return s.engine.sshRun().Read(ctx, sshint.ReadCall{Use: use, Seat: call.Handle, Turn: call.Turn,
		Host: h, Hosts: hosts, Command: call.Command})
}

// Operate runs an approved call as its host's operate user.
func (s sshServers) Operate(ctx context.Context, call builtin.SSHCall) (sshint.Result, error) {
	h, _, use, err := s.reached(ctx, call)
	if err != nil {
		return sshint.Result{}, err
	}
	return s.engine.sshRun().Operate(ctx, s.operateCall(call, h, use))
}

// Denied records that a person denied call, whatever the seat reaches now.
func (s sshServers) Denied(ctx context.Context, call builtin.SSHCall) error {
	h := config.SSHHost{ID: call.Host}
	if c := s.engine.Company(); c != nil && c.Config != nil {
		if found, ok := c.Config.Integrations.SSH.Host(call.Host); ok {
			h = found
		}
	}
	return s.engine.sshRun().Denied(ctx, s.operateCall(call, h, sshint.Use{}))
}

func (sshServers) operateCall(call builtin.SSHCall, h config.SSHHost, use sshint.Use) sshint.OperateCall {
	return sshint.OperateCall{Use: use, Seat: call.Handle, Turn: call.Turn, HeldCall: call.HeldCall,
		Approver: call.Approver, Host: h, Command: call.Command, Stdin: call.Stdin}
}

// RecordVerdict records v in the access log before it acts, answering whether
// it is (Request, By)'s first: a verdict recorded twice acts once.
func (s sshServers) RecordVerdict(ctx context.Context, v builtin.DelegatedVerdict) (bool, error) {
	nv := accessdomain.NewVerdict{
		Request: v.Request, Kind: delegated.Kind(v.Kind), Rule: v.Rule, Handle: v.Handle,
		Turn: v.Turn, By: v.By, ByKind: accessdomain.VerdictBy(v.ByKind),
		Through: accessdomain.VerdictThrough(v.Through), Asked: delegated.Verdict(v.Asked),
		Confidence: delegated.Confidence(v.Confidence), Verdict: delegated.Verdict(v.Verdict), Final: v.Final,
		Overruled: v.Overruled, Sampled: v.Sampled, Digest: v.Digest, Host: v.Host, User: v.User,
		Subject: v.Subject, Decision: v.Decision, Item: v.Item, Reason: v.Reason, Findings: v.Findings,
	}
	if len(v.Stdin) > 0 {
		sum := sha256.Sum256(v.Stdin)
		nv.StdinBytes, nv.StdinSHA256 = int64(len(v.Stdin)), hex.EncodeToString(sum[:])
	}
	// MINTED AT THE REQUEST, never now: a retry after an unknown landing is
	// then the same operation, which lands once and reads as this giver's.
	minted := v.At
	if minted.IsZero() {
		return false, errors.New("engine: a verdict names when its request was made")
	}
	return sshAudit(s).RecordVerdict(ctx, minted.UTC(), nv)
}
