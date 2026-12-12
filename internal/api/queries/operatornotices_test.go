package queries_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// A MEMBER IS SHOWN ONLY WHAT IS OPEN, the most severe first: a notice whose
// end has passed is the writer's to remove, never the members' to read.
//
// Mutation: drop the end check, or the ordering, and this names it.
func TestAMemberIsShownTheOpenOperatorNoticesMostSevereFirst(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	past, ahead := pinned.Add(-time.Minute), pinned.Add(time.Hour)
	notice := func(id string, s coord.NoticeSeverity, ends *time.Time) coord.OperatorNotice {
		return coord.OperatorNotice{ID: id, Kind: coord.NoticeGeneral, Severity: s, Title: id, EndsAt: ends}
	}
	if _, ok, err := fleet.SetOperatorLimits(t.Context(), coord.OperatorLimits{SetAt: pinned,
		Notices: []coord.OperatorNotice{
			notice("info", coord.NoticeInfo, nil),
			notice("ended", coord.NoticeCritical, &past),
			notice("billing", coord.NoticeCritical, &ahead),
			notice("maint", coord.NoticeWarning, nil),
		}}); err != nil || !ok {
		t.Fatalf("premise: SetOperatorLimits = (%v, %v)", ok, err)
	}
	got := answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), OperatorLimits: fleet}, "operator_notices", nil).(queries.OperatorNotices)
	var ids []string
	for _, n := range got.Notices {
		ids = append(ids, n.ID)
	}
	if want := []string{"billing", "maint", "info"}; len(ids) != len(want) ||
		ids[0] != want[0] || ids[1] != want[1] || ids[2] != want[2] {
		t.Errorf("a member is shown %v, want %v", ids, want)
	}
}

// NO RECORD IS AN EMPTY LIST, and a record that cannot be read is no answer:
// read as empty, a store that did not answer would close every notice.
//
// Mutation: answer an empty list on a failed read, and this names it.
func TestOperatorNoticesThatCannotBeReadAreUnavailable(t *testing.T) {
	t.Parallel()
	got := answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), OperatorLimits: coordmemory.NewFleet()}, "operator_notices", nil)
	if n := got.(queries.OperatorNotices).Notices; n == nil || len(n) != 0 {
		t.Errorf("a company with no record is shown %#v, want an empty list", n)
	}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), OperatorLimits: unreadLimits{}})
	if _, err := r.Answer(everyGrant(t), "operator_notices", nil); !errors.Is(err, queries.ErrUnavailable) {
		t.Errorf("an unreadable record answered %v, want unavailable", err)
	}
}

// unreadLimits is a limits record the store does not give up.
type unreadLimits struct{}

func (unreadLimits) OperatorLimits(context.Context) (coord.OperatorLimits, bool, error) {
	return coord.OperatorLimits{}, false, errors.New("the store did not answer")
}

func (unreadLimits) SetOperatorLimits(context.Context, coord.OperatorLimits) (coord.OperatorLimits, bool, error) {
	return coord.OperatorLimits{}, false, errors.New("the store did not answer")
}

// THE DASHBOARD READS A NOTICE AS THE ENGINE SENDS IT: every member of
// OperatorNotice, OperatorNoticesAnswer and WithheldFeature is a JSON key of
// the Go type, and the reverse, optional exactly where the engine omits it, and
// the kinds, severities and features are the engine's closed sets.
//
// Mutation: add a field to coord.OperatorNotice, or a severity, and leave the
// dashboard's declaration as it is.
func TestTheDashboardReadsTheOperatorNoticesAsSent(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	for _, pair := range []struct {
		declaration string
		typ         reflect.Type
	}{
		{"OperatorNotice", reflect.TypeFor[coord.OperatorNotice]()},
		{"OperatorNoticesAnswer", reflect.TypeFor[queries.OperatorNotices]()},
		{"WithheldFeature", reflect.TypeFor[queries.WithheldFeature]()},
	} {
		members, err := clientsource.Interface(tree, pair.declaration)
		if err != nil {
			t.Fatal(err)
		}
		declared := map[string]bool{}
		for _, m := range members {
			declared[m.Name] = m.Optional
		}
		sent := map[string]bool{}
		for field := range pair.typ.Fields() {
			name, opts, _ := strings.Cut(field.Tag.Get("json"), ",")
			sent[name] = strings.Contains(opts, "omitempty")
		}
		if !maps.Equal(declared, sent) {
			t.Errorf("the dashboard's %s is %v (member: optional); the engine sends %v",
				pair.declaration, declared, sent)
		}
	}
	for _, union := range []struct {
		declaration string
		want        []string
	}{
		{"OperatorNoticeKind", words(coord.NoticeKinds)},
		{"OperatorNoticeSeverity", words(coord.NoticeSeverities)},
		{"FeatureKey", words(coord.Features)},
	} {
		got, err := clientsource.Union(tree, union.declaration)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		slices.Sort(union.want)
		if !slices.Equal(got, union.want) {
			t.Errorf("the dashboard's %s is %v; the engine sends %v", union.declaration, got, union.want)
		}
	}
}

// words is a closed set's values as strings.
func words[T ~string](set []T) []string {
	out := make([]string, len(set))
	for i, w := range set {
		out[i] = string(w)
	}
	return out
}
