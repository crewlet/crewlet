package growth

import (
	"slices"

	"github.com/crewlet/crewlet/internal/delegated"
)

// Class is what a tool or an operation does at an app, which decides how the
// engine handles a call to it (package doc, "Six classes").
//
// The constants are also their wire spelling, so an unknown value off the
// wire is a Class that fails [Class.Valid], never a panic.
type Class string

// The six classes.
const (
	// ClassRead reads and changes nothing. Nobody is asked.
	ClassRead Class = "read"
	// ClassOperate is a reversible change that neither starts or raises
	// spend nor publishes: a pause, a lowered budget or bid, a draft edit.
	// Nobody is asked; the access log records it.
	ClassOperate Class = "operate"
	// ClassPublic publishes to customers or the world, or retracts what the
	// integration published: held for an admin at a fresh step-up.
	ClassPublic Class = "public"
	// ClassSpend starts or raises money going out: held for an admin at a
	// fresh step-up, after the spend guard.
	ClassSpend Class = "spend"
	// ClassAdmin manages a vendor account itself: its users, access, keys,
	// billing setup and policies, and every irreversible change that is
	// neither spend nor public. Held for an admin at a fresh step-up.
	ClassAdmin Class = "admin"
	// ClassNever is not offered, with a stated reason ([Operation.Reason]).
	ClassNever Class = "never"
)

// Classes is every class, in rank order ([Class.Rank]).
func Classes() []Class {
	return []Class{ClassRead, ClassOperate, ClassPublic, ClassSpend, ClassAdmin, ClassNever}
}

// Valid reports whether c is a class this build knows.
func (c Class) Valid() bool { return slices.Contains(Classes(), c) }

// Callable reports whether a call of class c may be made at all.
func (c Class) Callable() bool { return c.Valid() && c != ClassNever }

// Held reports whether every call of class c waits for a person's decision.
func (c Class) Held() bool { return c == ClassSpend || c == ClassPublic || c == ClassAdmin }

// Rank orders the classes by how much a call can do: a write
// that both publishes and spends is spend, and one that also manages the
// account is admin. Never ranks above all, so it can never be outranked.
func (c Class) Rank() int { return slices.Index(Classes(), c) }

// Act is the decision a held class is asked as, "" for a class nobody is
// asked about.
func (c Class) Act() delegated.Kind {
	switch c {
	case ClassSpend:
		return delegated.KindSpend
	case ClassPublic:
		return delegated.KindPublicPost
	case ClassAdmin:
		return delegated.KindAccountAdmin
	}
	return ""
}
