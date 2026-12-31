package queries

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A PAGE THAT IS LEFT PUTS NOTHING IN AN OPERATOR'S LOG. A browser gives up the reads it has under
// way with every page, and the Advisor's asks some twenty stores: each said it could not be read,
// of stores that were well. The same read failing while somebody waits for it is told as it was.
//
// Not parallel: it adds a destination to the process's logger.
//
// Mutation: log the read of the work patterns at WARN whoever left.
func TestAReadThatIsLeftPutsNothingInTheLog(t *testing.T) {
	var lines keptLines
	debug := slog.LevelDebug
	logging.SetFile(logging.FileSink{Writer: &lines, Format: logging.FormatJSON, Level: &debug})
	t.Cleanup(func() { logging.SetFile(logging.FileSink{}) })

	const event = "advisor_work_patterns_unreadable"
	for _, leaves := range []bool{false, true} {
		ctx, leave := context.WithCancel(t.Context())
		asked, want := func() {}, "WARN"
		if leaves {
			asked, want = leave, "DEBUG"
		}
		id := uuid.NewString()
		s := Sources{FleetTime: fleettime.New(nil, nil), Work: leftWork{asked: asked}}
		s.advisorEvidence(logging.WithRequestID(ctx, id), &config.Company{}, time.Now())
		leave()
		seen := false
		for _, line := range lines.of(t, id) {
			seen = seen || line["msg"] == event
			if leaves && line["level"] != "DEBUG" || line["msg"] == event && line["level"] != want {
				t.Errorf("left %t: %v at %v, want %s", leaves, line["msg"], line["level"], want)
			}
		}
		if !seen {
			t.Errorf("left %t: no %s among %v", leaves, event, lines.of(t, id))
		}
	}
}

// loud is the lines of this package that are warnings whoever left, one line each, and why.
var loud = map[string]string{
	"advisor_snapshot_flow_unreadable": "whether this node keeps the tracker is asked of no store",
	"run_answer_unreadable_seat":       "the row was read, and names no seat this build knows",
}

// EVERY READ HERE IS SOMEBODY'S, who may leave it, so its failure is logged at
// [logging.UnreadLevel] and never at a level of its own.
//
// Mutation: log any read's failure with WarnContext.
func TestEveryFailedReadIsLoggedByWhetherItsAskerLeft(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	found, levelled := map[string]int{}, 0
	fset := token.NewFileSet()
	for _, entry := range entries {
		if name := entry.Name(); !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch method.Sel.Name {
			case "UnreadLevel":
				levelled++
			case "WarnContext", "ErrorContext":
				event := ""
				if lit, ok := call.Args[1].(*ast.BasicLit); ok {
					event, _ = strconv.Unquote(lit.Value)
				}
				found[event]++
				if loud[event] == "" || found[event] > 1 {
					t.Errorf("%s: %q is a warning even where whoever asked has left: log it with "+
						"log.Log(ctx, logging.UnreadLevel(ctx), …), or say in `loud` why their leaving "+
						"can't be its cause", fset.Position(call.Pos()), event)
				}
			}
			return true
		})
	}
	for event := range loud {
		if found[event] == 0 {
			t.Errorf("loud names %q, which no line logs any more: drop it", event)
		}
	}
	if levelled == 0 {
		t.Error("no line is logged at logging.UnreadLevel, so this read the wrong files")
	}
}

// leftWork is a tracker whose patterns can't be read, asked before it answers.
type leftWork struct {
	patternsWork
	asked func()
}

func (w leftWork) WorkPatterns(context.Context, worklet.PatternsQuery) (worklet.WorkPatterns, error) {
	w.asked()
	return worklet.WorkPatterns{}, errors.New("no data node answered")
}

// keptLines is what the process logged while a test ran.
type keptLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *keptLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// of is the lines of one request.
func (l *keptLines) of(t *testing.T, request string) []map[string]any {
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
