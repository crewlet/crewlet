package atlasread

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/deployfiles"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
)

// codeSource is a source whose module hosts the company's code and hands over its files.
type codeSource struct {
	source
	host *connection.CodeHost
}

var _ collect.CodeHost = (*codeSource)(nil)

// OpenCode implements [collect.CodeHost].
func (s *codeSource) OpenCode(context.Context, collect.Input) (collect.CodeSession, error) {
	return &codeSession{asker: s.asker, host: s.host, stays: s.stays, agents: map[string][]string{}, read: map[string]bool{}}, nil
}

// codeSession is one pass over the repositories that the agents' accounts cover.
type codeSession struct {
	asker *ask.Asker
	host  *connection.CodeHost
	stays func(context.Context) error
	sent  atomic.Int64

	// agents are whose accounts cover each repository, by its path, and read is whom of
	// them something was read as.
	agents map[string][]string
	read   map[string]bool
}

// Repositories lists each that an agent's account covers and that is neither archived nor
// empty.
func (s *codeSession) Repositories(ctx context.Context) ([]collect.CodeRepository, bool, error) {
	if err := s.stays(ctx); err != nil {
		return nil, false, err
	}
	covered, whole, err := s.host.Covered(ask.Counting(ctx, &s.sent))
	if err != nil {
		return nil, false, err
	}
	var out []collect.CodeRepository
	for _, r := range covered {
		if r.Archived || r.Branch == "" {
			continue
		}
		s.agents[r.Path] = r.Agents
		key, _ := s.host.AtlasKey(r.Path) // One without is listed so, for the pass to count.
		repo := collect.CodeRepository{Key: key, ID: r.Path, Branch: r.Branch}
		if r.Stamp != "" {
			// ANOTHER DEFAULT BRANCH IS ANOTHER STAMP, whatever the host's says.
			repo.Stamp = r.Stamp + " " + r.Branch
		}
		out = append(out, repo)
	}
	return out, whole, nil
}

// as reads something of r as each agent whose account covers it, until one may: an account
// can cover a repository and not its code. WHOEVER READ SOMETHING BEFORE IS ASKED FIRST, or
// one that may read none would cost the pass a question at every repository.
func (s *codeSession) as(ctx context.Context, r collect.CodeRepository, do func(agent string) error) error {
	if err := s.stays(ctx); err != nil {
		return err
	}
	who := slices.Clone(s.agents[r.ID])
	slices.SortStableFunc(who, func(a, b string) int {
		switch {
		case s.read[a] == s.read[b]:
			return 0
		case s.read[a]:
			return -1
		}
		return 1
	})
	told := fmt.Errorf("%w: no agent's account covers it", collect.ErrCodeRefused)
	for i, agent := range who {
		err := do(agent)
		no, refused := errors.AsType[*ask.Refused](err)
		switch {
		// A host that asks for fewer requests ends the pass, as anything else does.
		case !refused || errors.Is(err, codehost.ErrWait):
			s.read[agent] = s.read[agent] || err == nil
			return err
		case i == 0:
			told = fmt.Errorf("%w: %w", collect.ErrCodeRefused, no)
		}
	}
	return told
}

// Tip is the commit that the default branch is at.
func (s *codeSession) Tip(ctx context.Context, r collect.CodeRepository) (tip string, err error) {
	err = s.as(ctx, r, func(agent string) error {
		tip, err = s.asker.CodeCommit(ask.Counting(ctx, &s.sent), agent, r.ID, r.Branch)
		return err
	})
	return tip, err
}

// Files lists those that a deploy or a dependency file could be by its name, since an
// answer has no room for every file of a large repository.
func (s *codeSession) Files(ctx context.Context, r collect.CodeRepository, tip string) ([]collect.CodeFile, error) {
	var files []ask.CodeFile
	var over bool
	err := s.as(ctx, r, func(agent string) (err error) {
		files, over, err = s.asker.CodeFiles(ask.Counting(ctx, &s.sent), agent, r.ID, tip, deployfiles.Names)
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case over:
		return nil, collect.ErrCodeTooLarge
	}
	out := make([]collect.CodeFile, len(files))
	for i, f := range files {
		out[i] = collect.CodeFile{Path: f.Path, OID: f.ID, Size: -1}
		if f.Size != nil {
			out[i].Size = *f.Size
		}
	}
	return out, nil
}

// Blob reads one.
func (s *codeSession) Blob(ctx context.Context, r collect.CodeRepository, oid string, limit int64) (raw []byte, over bool, err error) {
	err = s.as(ctx, r, func(agent string) error {
		raw, over, err = s.asker.CodeFile(ask.Counting(ctx, &s.sent), agent, r.ID, oid, limit)
		return err
	})
	return raw, over, err
}

// Calls is how many requests the program has sent.
func (s *codeSession) Calls() int { return int(s.sent.Load()) }

// Close has nothing to end: the engine signs each request as it goes.
func (*codeSession) Close(context.Context) {}
