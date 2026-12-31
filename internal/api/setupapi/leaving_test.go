package setupapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A PAGE THAT IS LEFT PUTS NOTHING IN AN OPERATOR'S LOG. A browser gives up the reads it has
// under way with every page, which says nothing of a store, so whichever read it ends is a
// DEBUG line. The same read failing while somebody waits for it is told as it was.
//
// Not parallel: it adds a destination to the process's logger.
//
// Mutation: log one of these reads at a level of its own, and its row is loud.
func TestAPageThatIsLeftPutsNothingInTheLog(t *testing.T) {
	var lines leftLines
	debug := slog.LevelDebug
	logging.SetFile(logging.FileSink{Writer: &lines, Format: logging.FormatJSON, Level: &debug})
	t.Cleanup(func() { logging.SetFile(logging.FileSink{}) })

	unread := errors.New("the store did not answer")
	for name, c := range map[string]struct {
		// surface is one whose read fails, after it ran asked.
		surface func(t *testing.T, asked func()) *surface
		path    string
		event   string
		// stays is the line's level while somebody waits.
		stays string
	}{
		"the company in force": {func(t *testing.T, asked func()) *surface {
			s := newAccessSurface(t)
			s.gate.down.Store(true)
			s.gate.meanwhile.Store(&asked)
			return s
		}, "/setup/integrations", "setup_company_unavailable", "WARN"},
		"the agents' accounts": {func(t *testing.T, asked func()) *surface {
			s := newAccessSurface(t)
			s.access.asked, s.access.answerErr = asked, unread
			return s
		}, "/setup/integrations/robots/access", "setup_access_unread", "ERROR"},
		"what the app called things": {func(t *testing.T, asked func()) *surface {
			s := newSurface(t)
			s.seedDocument(t, strings.NewReplacer(robotsDigest, pastedDigest, `{"enabled": true`,
				`{"scope": ["p1"], "enabled": false`).Replace(robotsCompany))
			s.access.asked, s.access.answerErr = asked, unread
			return s
		}, "/setup/integrations/robots", "setup_names_unread", "WARN"},
		"who signed in": {func(t *testing.T, asked func()) *surface {
			return clubSurface(t, &fakeConsents{id: uuid.New(), unread: true, asked: asked})
		}, "/setup/integrations/club", "setup_consent_unread", "WARN"},
		"the servers' tests": {func(t *testing.T, asked func()) *surface {
			tests := &unreadTests{SSHTests: coordmemory.NewFleet(), err: unread}
			s := newSurfaceWithSSH(t, &fakeSSHAccess{}, tests)
			s.seed(t)
			s.connect(t, "ssh", `{"values": {"enabled": "true"}, "generate": ["certificate_authority"]}`)
			tests.asked = asked
			return s
		}, "/setup/integrations/ssh", "setup_ssh_tests_unavailable", "WARN"},
		"the servers' log": {func(t *testing.T, asked func()) *surface {
			s := newSurfaceWithSSH(t, unreadAudit{&fakeSSHAccess{}, asked, unread}, coordmemory.NewFleet())
			s.seed(t)
			return s
		}, "/setup/integrations/ssh/audit?kind=command", "setup_ssh_audit_unread", "WARN"},
	} {
		for _, leaves := range []bool{false, true} {
			ctx, leave := context.WithCancel(t.Context())
			asked := func() {}
			if leaves {
				asked = leave
			}
			s := c.surface(t, asked)
			id := uuid.NewString()
			s.serve(s.as(request(http.MethodGet, c.path, "", nil).WithContext(logging.WithRequestID(ctx, id))))
			leave()
			want, seen := c.stays, false
			if leaves {
				want = "DEBUG"
			}
			for _, line := range lines.of(t, id) {
				seen = seen || line["msg"] == c.event
				if leaves && line["level"] != "DEBUG" || line["msg"] == c.event && line["level"] != want {
					t.Errorf("%s, left %t: %v at %v, want %s", name, leaves, line["msg"], line["level"], want)
				}
			}
			if !seen {
				t.Errorf("%s, left %t: no %s among %v", name, leaves, c.event, lines.of(t, id))
			}
		}
	}

	// THE DOCUMENT ITSELF, read after the pointer to it was: nothing here fails but the leaving.
	s := newAccessSurface(t)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	asked := func() { leave() }
	s.gate.meanwhile.Store(&asked)
	id := uuid.NewString()
	res := s.serve(s.as(request(http.MethodGet, "/setup/integrations", "", nil).WithContext(logging.WithRequestID(ctx, id))))
	if held := lines.of(t, id); res.Code < http.StatusInternalServerError || len(held) == 0 {
		t.Errorf("a list whose reader left is answered %d with %v", res.Code, held)
	}
	for _, line := range lines.of(t, id) {
		if line["level"] != "DEBUG" {
			t.Errorf("the document, left: %v at %v", line["msg"], line["level"])
		}
	}
}

// unreadTests is the servers' tests that can't be read once asked is set, which runs before
// each answer.
type unreadTests struct {
	setupapi.SSHTests
	asked func()
	err   error
}

func (u *unreadTests) ListSSHTests(ctx context.Context) ([]coord.SSHTest, error) {
	if u.asked == nil {
		return u.SSHTests.ListSSHTests(ctx)
	}
	u.asked()
	return nil, u.err
}

// unreadAudit is the servers' log of commands that can't be read, asked before each answer.
type unreadAudit struct {
	*fakeSSHAccess
	asked func()
	err   error
}

func (u unreadAudit) Commands(context.Context, accessdomain.AuditQuery,
	statelog.Freshness) (accessdomain.CommandPage, error) {
	u.asked()
	return accessdomain.CommandPage{}, u.err
}

// leftLines is what the process's logger wrote, a JSON record a line.
type leftLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *leftLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// of is the lines of one request.
func (l *leftLines) of(t *testing.T, request string) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for scan := bufio.NewScanner(bytes.NewReader(l.buf.Bytes())); scan.Scan(); {
		var line map[string]any
		if err := json.Unmarshal(scan.Bytes(), &line); err != nil {
			t.Fatalf("a line of the log: %v", err)
		}
		if line[logging.RequestIDKey] == request {
			out = append(out, line)
		}
	}
	return out
}
