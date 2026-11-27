package operator_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/worklet"
)

// processLog is the process's log as a case reads it, written from any
// goroutine.
type processLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *processLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *processLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// A PUBLISHED AUDIT RECORD'S FAILURE REACHES ITS CALLER.
//
// operator.Publish answers the publisher's own error, so a gesture that must
// not go on without its record can stop; the record it hands the publisher is
// the one Audit hands it, on the same topic under the operator's source, and
// it is published for a request whose caller has already gone. Audit still
// logs a failure as `operator_audit_not_published` and answers nothing. Not
// parallel: it reads the process's log. Mutation: swallow the error in
// Publish, and the caller is told a record landed that did not.
func TestAPublishedAuditRecordsFailureReachesItsCaller(t *testing.T) {
	var lines processLog
	logging.Configure(slog.LevelInfo, logging.FormatText, &lines)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })

	ctx, cancel := context.WithCancel(iam.WithPrincipal(t.Context(), founder))
	cancel()
	acted := operator.Acted(ctx, types.TransportAct, worklet.CreateWorkItemTool, newKey(),
		types.AuditUnknown, "", "")

	published, audited := &auditLog{}, &auditLog{}
	if err := operator.Publish(ctx, published, acted); err != nil {
		t.Fatalf("a record a working publisher took answered %v", err)
	}
	operator.Audit(ctx, audited, acted)
	got, want := published.published(), audited.published()
	if len(got) != 1 || len(want) != 1 {
		t.Fatalf("Publish handed over %d record(s) and Audit %d, want one each", len(got), len(want))
	}
	if got[0].Type != want[0].Type || got[0].Source != types.OperatorSource ||
		got[0].Source != want[0].Source || published.topics[0] != audited.topics[0] {
		t.Errorf("Publish handed over %s from %q on %s; Audit hands over %s from %q on %s",
			got[0].Type, got[0].Source, published.topics[0], want[0].Type, want[0].Source,
			audited.topics[0])
	}
	if p := payloadOf(t, got[0]); p.ActorName != "jane-founder" || p.OperatorID != "jane.founder" {
		t.Errorf("the published record names %+v, want the request's principal", p)
	}

	refused := errors.New("the broker refused the publish")
	failing := &auditLog{err: refused}
	if err := operator.Publish(ctx, failing, acted); !errors.Is(err, refused) {
		t.Errorf("a record the publisher refused answered %v, want the publisher's own error", err)
	}
	operator.Audit(ctx, failing, acted)
	if line := lines.String(); !strings.Contains(line, "msg=operator_audit_not_published") ||
		!strings.Contains(line, "level=ERROR") || !strings.Contains(line, refused.Error()) {
		t.Errorf("Audit logged %q for a record the publisher refused, want "+
			"operator_audit_not_published at error naming the cause", line)
	}
}
