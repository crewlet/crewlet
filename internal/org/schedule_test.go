package org

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestScheduleDefaults(t *testing.T) {
	t.Parallel()
	// A schedule nobody annotated fires, catches up one missed tick, and
	// is capped — none of which an operator should have to write out.
	var s Schedule
	if !s.IsEnabled() {
		t.Error("an unannotated schedule is disabled")
	}
	if !s.CatchesUp() {
		t.Error("an unannotated schedule does not catch up")
	}
	if got := s.Timeout(); got != DefaultScheduleTimeout {
		t.Errorf("Timeout() = %v, want %v", got, DefaultScheduleTimeout)
	}
	if s.TargetsLead() {
		t.Error("an unannotated unit schedule targets the lead")
	}
	held := Schedule{Enabled: Off(), Catchup: Off(), TimeoutSeconds: 30}
	if held.IsEnabled() || held.CatchesUp() {
		t.Error("an explicit false did not stick")
	}
	if got := held.Timeout(); got != 30*time.Second {
		t.Errorf("Timeout() = %v, want 30s", got)
	}
}

func TestScheduleValidation(t *testing.T) {
	t.Parallel()
	valid := Schedule{Name: "standup", Cron: "0 9 * * 1-5", Task: "post the standup"}
	for _, tc := range []struct {
		name     string
		mutate   func(*Schedule)
		wantErr  bool
		mentions string
	}{
		{name: "valid", mutate: func(*Schedule) {}},
		{name: "valid with a zone", mutate: func(s *Schedule) { s.Timezone = "Europe/Amsterdam" }},
		{name: "valid lead target", mutate: func(s *Schedule) { s.Target = TargetLead }},
		{name: "no name", mutate: func(s *Schedule) { s.Name = " " }, wantErr: true, mentions: "name"},
		{name: "no task", mutate: func(s *Schedule) { s.Task = "" }, wantErr: true, mentions: "task"},
		{name: "four cron fields", mutate: func(s *Schedule) { s.Cron = "0 9 * *" }, wantErr: true, mentions: "cron"},
		{name: "six cron fields", mutate: func(s *Schedule) { s.Cron = "0 0 9 * * 1" }, wantErr: true, mentions: "cron"},
		{name: "unknown zone", mutate: func(s *Schedule) { s.Timezone = "Mars/Olympus" }, wantErr: true, mentions: "timezone"},
		// A HOST'S OWN CLOCK loads and is still refused: it is whatever
		// zone the node holding the scheduler duty is set to, so the
		// schedule would fire at a different instant every time the duty
		// moved.
		{name: "the host's own clock", mutate: func(s *Schedule) { s.Timezone = "Local" }, wantErr: true, mentions: "host"},
		{name: "the host's localtime link", mutate: func(s *Schedule) { s.Timezone = "localtime" }, wantErr: true, mentions: "host"},
		{name: "negative timeout", mutate: func(s *Schedule) { s.TimeoutSeconds = -1 }, wantErr: true, mentions: "timeout_seconds"},
		{
			// Pinning a unit schedule to one seat is a role schedule wearing
			// a disguise, and the error says so.
			name: "role-shaped target", mutate: func(s *Schedule) { s.Target = "Tech Lead" },
			wantErr: true, mentions: "each or lead",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := valid
			tc.mutate(&s)
			err := s.Validate("unit \"Team\"")
			switch {
			case tc.wantErr && !errors.Is(err, ErrInvalidSchedule):
				t.Fatalf("Validate() = %v, want ErrInvalidSchedule", err)
			case !tc.wantErr && err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			}
			if tc.mentions != "" && !strings.Contains(err.Error(), tc.mentions) {
				t.Errorf("error does not mention %q: %v", tc.mentions, err)
			}
		})
	}
}

// A SCHEDULE'S NAME IS BOUNDED AS ITS CONVERSATION'S KEY SPELLS IT, and
// refused at its field past the bound. The executor log refuses a key past its
// bound, and the key spells the name escaped as a URL path segment, so the
// name is measured that way, never as it reads, as a query would escape it, or
// trimmed: accented letters read short and escape long, a space is three bytes
// in a path and one in a query, and padding spaces stay in the key. A
// Kubernetes object name at its longest is admitted whatever the bound is:
// crewlet-operator bounds a Schedule no tighter.
//
// Mutation: measure the name as it reads, as url.QueryEscape spells it, or
// trimmed; report the refusal at another field; or lower ScheduleNameMaxBytes
// below 253 — and a row goes red.
func TestAScheduleNameIsBoundedAsItsKeySpellsIt(t *testing.T) {
	t.Parallel()
	at := ScheduleNameMaxBytes
	// Two letters and spaces between them, at the bound once each space is
	// three bytes, and a third of it in a query, where a space is one.
	spaced := "a" + strings.Repeat(" ", (at-2)/3) + "b" + strings.Repeat("s", (at-2)%3)
	// Forty spaces before the name, which its key keeps and a trim drops.
	padded := strings.Repeat(" ", 40) + strings.Repeat("s", at-120)
	// A DNS subdomain at its longest, 253 bytes: four labels a dot apart.
	kubernetes := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." +
		strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
	if len(kubernetes) != 253 {
		t.Fatalf("the premise: the Kubernetes name is %d bytes, want 253", len(kubernetes))
	}
	for name, tc := range map[string]struct {
		name    string
		refused bool
	}{
		"nothing escaped, at the bound":     {name: strings.Repeat("s", at)},
		"nothing escaped, a byte past it":   {name: strings.Repeat("s", at+1), refused: true},
		"every slash escaped, at the bound": {name: strings.Repeat("/", at/3) + strings.Repeat("s", at%3)},
		"short to read, past the bound escaped": {
			name: strings.Repeat("é", at/6+1), refused: true},
		"spaces escaped, at the bound":     {name: spaced},
		"spaces escaped, a byte past it":   {name: spaced + "s", refused: true},
		"kept in a path, at the bound":     {name: strings.Repeat(":", at)},
		"padded, at the bound":             {name: padded},
		"padded, a byte past it":           {name: padded + "s", refused: true},
		"a Kubernetes name at its longest": {name: kubernetes},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := Schedule{Name: tc.name, Cron: "0 9 * * 1-5", Task: "post the standup"}
			var atName []fieldError
			for _, f := range s.faults("unit \"Team\"") {
				if len(f.field) == 1 && f.field[0] == "name" && errors.Is(f.err, ErrInvalidSchedule) {
					atName = append(atName, f)
				}
			}
			switch {
			case tc.refused && (len(atName) != 1 ||
				!strings.Contains(atName[0].err.Error(), fmt.Sprintf("limit is %d", at))):
				t.Fatalf("a name past the bound once escaped was refused at its field %v, want once, "+
					"saying the limit", atName)
			case !tc.refused && len(atName) != 0:
				t.Fatalf("a name within the bound once escaped was refused: %v", atName[0].err)
			}
		})
	}
}

// A SCHEDULE'S TASK IS BOUNDED, and refused at its field past the bound: each fire
// carries it to a mailbox that takes only so much.
//
// Mutation: leave the task unmeasured, or refuse one at the bound.
func TestAScheduleTaskIsBounded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		bytes   int
		refused bool
	}{"at the bound": {bytes: ScheduleTaskMaxBytes}, "a byte past it": {bytes: ScheduleTaskMaxBytes + 1, refused: true}} {
		s := Schedule{Name: "standup", Cron: "0 9 * * 1-5", Task: strings.Repeat("t", tc.bytes)}
		faults := s.faults("unit \"Team\"")
		if !tc.refused && len(faults) != 0 {
			t.Errorf("a task %s was refused: %v", name, faults[0].err)
		}
		if tc.refused && (len(faults) != 1 || !slices.Equal(faults[0].field, []any{"task"}) ||
			!strings.Contains(faults[0].err.Error(), fmt.Sprintf("the limit is %d", ScheduleTaskMaxBytes))) {
			t.Errorf("a task %s was refused as %v, want once at its field, saying the limit", name, faults)
		}
	}
}

// TestDuplicateScheduleNamesRejected: the name is half the idempotency key,
// so two schedules sharing one would each suppress the other's fire.
func TestDuplicateScheduleNamesRejected(t *testing.T) {
	t.Parallel()
	standup := Schedule{Name: "standup", Cron: "0 9 * * *", Task: "post"}
	r := &Role{Name: "Dev", Schedules: []Schedule{standup, standup}}
	if err := r.Validate(); !errors.Is(err, ErrInvalidSchedule) {
		t.Errorf("role Validate() = %v, want ErrInvalidSchedule", err)
	}
	u := &Unit{Name: "Team", Roles: []*Role{{Name: "Dev"}}, Schedules: []Schedule{standup, standup}}
	if err := u.Validate(); !errors.Is(err, ErrInvalidSchedule) {
		t.Errorf("unit Validate() = %v, want ErrInvalidSchedule", err)
	}
}

// A DUPLICATED SCHEDULE NAME IS ONE MESSAGE NAMING EVERY SCHEDULE, AND A BLANK
// NAME IS NEVER A DUPLICATE.
//
// Pairwise reporting turned one name used three times into two collisions,
// neither naming all three, and two schedules with no name into a
// "duplicate schedule name" about the empty string on top of the missing
// name each one already reported.
func TestADuplicatedScheduleNameIsOneMessageAndABlankNameIsNot(t *testing.T) {
	t.Parallel()
	standup := Schedule{Name: "standup", Cron: "0 9 * * *", Task: "post"}
	blank := Schedule{Name: " ", Cron: "0 9 * * *", Task: "post"}
	r := &Role{Name: "Dev", Schedules: []Schedule{standup, blank, standup, blank, standup}}

	var duplicates, missing []string
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, inner := range joined.Unwrap() {
				walk(inner)
			}
			return
		}
		switch msg := err.Error(); {
		case strings.Contains(msg, "duplicate schedule name"):
			duplicates = append(duplicates, msg)
		case strings.Contains(msg, "name must not be empty"):
			missing = append(missing, msg)
		}
	}
	walk(r.Validate())

	if len(duplicates) != 1 {
		t.Fatalf("%d duplicate messages, want one for the one duplicated name: %v", len(duplicates), duplicates)
	}
	for _, want := range []string{`"standup"`, "3 schedules", "schedules[0], schedules[2], schedules[4]"} {
		if !strings.Contains(duplicates[0], want) {
			t.Errorf("the duplicate message does not name %s: %s", want, duplicates[0])
		}
	}
	if len(missing) != 2 {
		t.Errorf("%d missing-name messages, want one per blank schedule: %v", len(missing), missing)
	}
}

// TestFanOutNeedsADirectAgentMember: `each` never reaches descendants and
// never wakes a human, so a unit without a direct agent member has nothing
// to fan out to — and would silently no-op every minute it was due.
func TestFanOutNeedsADirectAgentMember(t *testing.T) {
	t.Parallel()
	standup := Schedule{Name: "standup", Cron: "0 9 * * *", Task: "post the standup"}
	for _, tc := range []struct {
		name    string
		unit    *Unit
		wantErr bool
	}{
		{
			name:    "humans only",
			unit:    &Unit{Name: "Team", Roles: []*Role{human()}, Schedules: []Schedule{standup}},
			wantErr: true,
		},
		{
			name: "agents live in a child unit only",
			unit: &Unit{
				Name: "Dept", Schedules: []Schedule{standup},
				Children: []*Unit{{Name: "Team", Roles: []*Role{{Name: "Dev"}}}},
			},
			wantErr: true,
		},
		{
			name: "mixed unit is fine — the fan-out skips the human",
			unit: &Unit{Name: "Team", Roles: []*Role{human(), {Name: "Dev"}}, Schedules: []Schedule{standup}},
		},
		{
			name: "a lead target does not fan out at all",
			unit: &Unit{
				Name: "Dept", Lead: "dev",
				Schedules: []Schedule{{Name: "report", Cron: "0 17 * * 5", Task: "report", Target: TargetLead}},
				Children:  []*Unit{{Name: "Team", Roles: []*Role{{Name: "Dev"}}}},
			},
		},
		{
			name: "a disabled schedule is config an operator is holding",
			unit: &Unit{
				Name: "Team", Roles: []*Role{human()},
				Schedules: []Schedule{{Name: "standup", Cron: "0 9 * * *", Task: "post", Enabled: Off()}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.unit.Validate()
			if got := errors.Is(err, ErrUnrunnableSchedule); got != tc.wantErr {
				t.Errorf("ErrUnrunnableSchedule = %v, want %v (err: %v)", got, tc.wantErr, err)
			}
		})
	}
}

// TestRoleScheduleIgnoresTarget: the runner of a role schedule is always
// that role, so a target there is inert rather than wrong.
func TestRoleScheduleIgnoresTarget(t *testing.T) {
	t.Parallel()
	r := &Role{Name: "Dev", Schedules: []Schedule{
		{Name: "report", Cron: "0 17 * * 5", Task: "weekly report", Target: TargetLead},
	}}
	if err := r.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
}
