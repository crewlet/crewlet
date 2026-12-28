package growth_test

import (
	"math/rand/v2"
	"testing"

	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/growth"
)

// Each class has its handling: the held ones are decided as a never-delegated
// act, and nobody is asked about the others.
//
// Mutation: ask for a public act as spend, or hold nothing for admin, and a
// class is decided as another.
func TestEveryClassHasItsHandling(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		class growth.Class
		held  bool
		act   delegated.Kind
	}{
		{growth.ClassRead, false, ""},
		{growth.ClassOperate, false, ""},
		{growth.ClassPublic, true, delegated.KindPublicPost},
		{growth.ClassSpend, true, delegated.KindSpend},
		{growth.ClassAdmin, true, delegated.KindAccountAdmin},
		{growth.ClassNever, false, ""},
	} {
		if c.class.Held() != c.held || c.class.Act() != c.act {
			t.Errorf("%s: held %v act %q; want %v %q", c.class, c.class.Held(), c.class.Act(), c.held, c.act)
		}
		if c.held && c.act.Delegable() {
			t.Errorf("%s is held as %s, which a delegate may decide", c.class, c.act)
		}
	}
	if growth.ClassNever.Callable() || growth.Class("pay").Valid() {
		t.Error("never is callable, or an unknown class is valid")
	}
}

// Money round-trips exactly through micros for currencies with 0, 2, 3 and 6
// minor digits, and nothing passes through a float.
//
// Mutation: convert through float64, and some amount comes back a micro off.
func TestMoneyNeverPassesThroughAFloat(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		for digits, unit := range map[int]int64{0: 1_000_000, 2: 10_000, 3: 1_000, 6: 1} {
			micros := r.Int64N(1_000_000_000_000_000_000/unit) * unit
			text, err := growth.FormatAmount(micros, digits)
			if err != nil {
				t.Fatalf("%d micros at %d digits: %v", micros, digits, err)
			}
			if parsed, err := growth.ParseAmount(text); err != nil || parsed != micros {
				t.Fatalf("%d micros printed %q, read back %d (%v)", micros, text, parsed, err)
			}
		}
	}
	if m, _ := growth.ParseAmount("0.123456"); m != 123456 {
		t.Errorf("0.123456 read %d micros", m)
	}
	for _, bad := range []string{"", "-1", "1.1234567", "1e3", "1,00", "1234567890123"} {
		if _, err := growth.ParseAmount(bad); err == nil {
			t.Errorf("%q parsed as an amount", bad)
		}
	}
	if _, err := growth.FormatAmount(1, 7); err == nil {
		t.Error("seven minor digits formatted")
	}
}
