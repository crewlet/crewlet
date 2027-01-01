// Package alloctest counts what a call allocates by itself.
//
// The count comes from a memory profile of EVERY allocation: those with the call's own frame on the
// stack. The process's counts (runtime.MemStats, testing.AllocsPerRun) take in what each other
// goroutine allocates meanwhile, a linked package's timer and the runtime's own among them (#2160).
// The least of several such counts leaves that out only where a call ends before the next of them
// comes, so it is wrong of a long call on a slow machine.
//
// TWO THINGS AREN'T COUNTED, since the call's frame isn't on their stacks: what it allocates on a
// goroutine that it starts, and what it does more than 32 frames down, where the profile cuts a stack.
package alloctest

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// Of is what f allocates, in heap objects, those that share a 16-byte block as one, and in bytes. What
// a sync.Pool makes again for it is in that, and lands at random: every collection empties a pool, as
// those before each reading here do, and under -race it drops a quarter of what is put back.
func Of(f func()) (objects, bytes uint64) { return In(f) }

// In is [Of] what f allocates in a part of it, within the functions whose names open with one of
// within, and without what a pool makes again.
func In(f func(), within ...string) (objects, bytes uint64) {
	Profiled(func() {
		objectsBefore, bytesBefore := recorded(within)
		measured(f)
		objects, bytes = recorded(within)
		objects, bytes = objects-objectsBefore, bytes-bytesBefore
	})
	return objects, bytes
}

// Package is what the name of every function in T's package opens with, as [In] takes it.
func Package[T any]() string { return reflect.TypeFor[T]().PkgPath() + "." }

// Profiled runs f while the memory profile records every allocation, and while nothing else is
// measured here, for a count of a package's own.
func Profiled(f func()) {
	measuring.Lock()
	defer measuring.Unlock()
	defer func(rate int) { runtime.MemProfileRate = rate }(runtime.MemProfileRate)
	runtime.MemProfileRate = 1
	f()
}

// measuring lets one call of [Profiled] at a time set the profile's rate.
var measuring sync.Mutex

// measured is the frame that [In] counts under.
//
//go:noinline
func measured(f func()) { f() }

// The names of two functions in a stack: the frame that [In] counts under, and a pool's Get, which
// calls its New.
var (
	measuredFrame = nameOf(measured)
	poolGetFrame  = nameOf((*sync.Pool).Get)
)

func nameOf(f any) string { return runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name() }

// recorded is what the memory profile holds under [measured], and where within names any function,
// within one of them and through no pool's Get. The profile may be two collections old
// (runtime.MemProfile), so two come first.
func recorded(within []string) (objects, bytes uint64) {
	runtime.GC()
	runtime.GC()
	var records []runtime.MemProfileRecord
	n, ok := runtime.MemProfile(nil, true)
	for !ok {
		records = make([]runtime.MemProfileRecord, n+64)
		n, ok = runtime.MemProfile(records, true)
	}
	for _, r := range records[:n] {
		if counts(r.Stack(), within) {
			objects += uint64(r.AllocObjects)
			bytes += uint64(r.AllocBytes)
		}
	}
	return objects, bytes
}

// counts is whether an allocation made on stack is one that [recorded] adds up.
func counts(stack []uintptr, within []string) bool {
	in := len(within) == 0
	for frames := runtime.CallersFrames(stack); ; {
		f, more := frames.Next()
		switch {
		case f.Function == measuredFrame:
			return in
		case len(within) > 0 && f.Function == poolGetFrame, !more:
			return false
		}
		in = in || slices.ContainsFunc(within, func(name string) bool { return strings.HasPrefix(f.Function, name) })
	}
}
