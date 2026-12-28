package host

import (
	"bytes"
	"encoding/binary"
)

// The programs of these tests are written here, instruction by instruction, so that a
// case says what its program does and no toolchain or built file stands between: each
// is a list of steps, assembled into a module for WASI preview 1.

// step is one thing a program does, as instructions.
type step func(*assembly) []byte

// assembly is a module being put together.
type assembly struct {
	data []byte // what it says, from dataAt on
}

// Where a program keeps things in its memory: what it hands to WASI, what it reads, and
// what it says.
const (
	vectorAt   = 0   // a pointer and a length
	countAt    = 8   // how much was read or written, or how many events came
	waitAt     = 128 // what it waits for
	eventAt    = 256 // what came of it
	digitAt    = 512
	statAt     = 640
	heardAt    = 64 << 10 // the last line it read
	heardBytes = 64 << 10
	dataAt     = 128 << 10
)

// Its locals.
const (
	left   = 0 // lines still to hear
	at     = 1
	got    = 2  // bytes of the last line heard
	callee = 10 // the function that only calls itself, after nine imports and _start
)

// The functions it imports, by number.
const (
	fdWrite = iota
	fdRead
	pollOneoff
	procExit
	clockTime
	randomGet
	statOf
	setFlags
	yields
)

const page = 64 << 10

func u(n uint64) []byte { return binary.AppendUvarint(nil, n) }

// s is n as a signed number.
func s(n int64) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		if n >>= 7; n == 0 && b&0x40 == 0 || n == -1 && b&0x40 != 0 {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func join(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func number(n int64) []byte     { return append([]byte{0x41}, s(n)...) }
func number64(n int64) []byte   { return append([]byte{0x42}, s(n)...) }
func get(local uint64) []byte   { return append([]byte{0x20}, u(local)...) }
func set(local uint64) []byte   { return append([]byte{0x21}, u(local)...) }
func call(f uint64) []byte      { return append([]byte{0x10}, u(f)...) }
func again(depth uint64) []byte { return append([]byte{0x0d}, u(depth)...) }

var (
	block       = []byte{0x02, 0x40}
	loop        = []byte{0x03, 0x40}
	when        = []byte{0x04, 0x40}
	end         = []byte{0x0b}
	drop        = []byte{0x1a}
	unreachable = []byte{0x00}
	add         = []byte{0x6a}
	divide      = []byte{0x6e}
	remain      = []byte{0x70}
	sub         = []byte{0x6b}
	equal       = []byte{0x46}
	differ      = []byte{0x47}
	less        = []byte{0x49}
	more        = []byte{0x4a}
	load32      = []byte{0x28, 2, 0}
	load8       = []byte{0x2d, 0, 0}
	store32     = []byte{0x36, 2, 0}
	store64     = []byte{0x37, 3, 0}
	store8      = []byte{0x3a, 0, 0}
	growMemory  = []byte{0x40, 0}
)

// growTable adds n empty entries to its table, eight bytes each.
func growTable(n int64) []byte { return join([]byte{0xd0, 0x70}, number(n), []byte{0xfc, 0x0f, 0}) }

// put stores n at an address.
func put(address, n int64) []byte { return join(number(address), number(n), store32) }

// write writes memory to one of its outputs.
func write(to, from int64, length []byte) []byte {
	return join(put(vectorAt, from), number(vectorAt+4), length, store32,
		number(to), number(vectorAt), number(1), number(countAt), call(fdWrite), drop)
}

func writing(to int64, text string) step {
	return func(a *assembly) []byte {
		from := int64(dataAt + len(a.data))
		a.data = append(a.data, text...)
		return write(to, from, number(int64(len(text))))
	}
}

// say writes a line of the protocol, and complain one to its standard error.
func say(line string) step      { return writing(1, line+"\n") }
func complain(line string) step { return writing(2, line+"\n") }

// hear reads n lines.
func hear(n int) step {
	return func(*assembly) []byte {
		return join(number(int64(n)), set(left), loop,
			put(vectorAt, heardAt), put(vectorAt+4, heardBytes),
			number(0), number(vectorAt), number(1), number(countAt), call(fdRead), drop,
			number(countAt), load32, set(got),
			get(got), number(0), equal, when, unreachable, end, // the input's end
			number(0), set(at), loop,
			number(heardAt), get(at), add, load8, number('\n'), equal, when, get(left), number(1), sub, set(left), end,
			get(at), number(1), add, set(at),
			get(at), get(got), less, again(0), end,
			get(left), number(0), more, again(0), end)
	}
}

// questionAt is where the question begins in the line that asks it.
const questionAt = int64(len(`{"protocol":1,"question":"`))

// either hears a question of one letter, and does yes where it is this one, and no where
// it is another. So one program, in one process, has runs that go differently.
func either(letter byte, yes, no []step) step {
	return func(a *assembly) []byte {
		body := join(hear(1)(a), number(heardAt+questionAt), load8, number(int64(letter)), equal, when)
		for _, do := range yes {
			body = append(body, do(a)...)
		}
		body = append(body, 0x05)
		for _, do := range no {
			body = append(body, do(a)...)
		}
		return append(body, end...)
	}
}

// answerHeard answers with the last line it heard.
func answerHeard(a *assembly) []byte {
	return join(writing(1, `{"answer":`)(a), write(1, heardAt, join(get(got), number(1), sub)), writing(1, "}\n")(a))
}

// code is a step that is the same in every program.
func code(parts ...[]byte) step { return func(*assembly) []byte { return join(parts...) } }

var (
	// forever goes round without an end, and crash traps.
	forever = code(loop, []byte{0x0c, 0}, end)
	crash   = code(unreachable)

	// swallow takes memory a page at a time and writes to each, until it is told
	// that there is no more, and goes on.
	swallow = code(block, loop, number(1), growMemory, set(at), get(at), number(-1), equal, again(1),
		get(at), number(page), []byte{0x6c}, number(1), store8, []byte{0x0c, 0}, end, end)

	// pile grows a table, which no cap on its memory counts, until it is told no, and
	// gigabyte by as much at once.
	pile     = code(loop, growTable(1<<20), number(-1), differ, again(0), end)
	gigabyte = code(growTable(1<<27), drop)

	// descend calls itself without an end.
	descend = code(call(callee))

	// unblock has its input say at once that nothing has come.
	unblock = code(number(0), number(nonBlocking), call(setFlags), drop)
)

// The clocks a program has.
const wall, monotonic = 0, 1

// looksAt looks at one of them.
func looksAt(clock int64) step {
	return code(number(clock), number64(1), number(eventAt), call(clockTime), drop)
}

// round does a step again and again.
func round(does step) step {
	return func(a *assembly) []byte { return join(loop, does(a), []byte{0x0c, 0}, end) }
}

// exit ends it with an exit code.
func exit(with int64) step { return code(number(with), call(procExit)) }

// clockWait is a wait of ms milliseconds, at an address.
func clockWait(address, ms int64) []byte {
	return join(put(address, 0), put(address+4, 0), put(address+8, 0), put(address+12, 0), put(address+16, 1),
		put(address+20, 0), number(address+24), number64(ms*1e6), store64, put(address+32, 0), put(address+36, 0),
		put(address+40, 0), put(address+44, 0))
}

// nap sleeps.
func nap(ms int64) step {
	return code(clockWait(waitAt, ms), number(waitAt), number(eventAt), number(1), number(countAt), call(pollOneoff), drop)
}

// watch waits for input or for ms milliseconds, whichever is first, and logs how many
// of the two came: "2" with input, "1" without.
func watch(ms int64) step {
	return func(a *assembly) []byte {
		return join(clockWait(waitAt, ms),
			put(waitAt+48, 0), put(waitAt+52, 0), put(waitAt+56, 1), put(waitAt+64, 0),
			number(waitAt), number(eventAt), number(2), number(countAt), call(pollOneoff), drop,
			number(digitAt), number(countAt), load32, number('0'), add, store8,
			writing(1, `{"log":"`)(a), write(1, digitAt, number(1)), writing(1, "\"}\n")(a))
	}
}

// tell logs the number that instructions leave, in two digits.
func tell(parts ...[]byte) step {
	return func(a *assembly) []byte {
		digit := func(at64 int64, does []byte) []byte {
			return join(number(at64), get(at), number(10), does, number('0'), add, store8)
		}
		return join(join(parts...), set(at), digit(digitAt, divide), digit(digitAt+1, remain),
			writing(1, `{"log":"`)(a), write(1, digitAt, number(2)), writing(1, "\"}\n")(a))
	}
}

// reading tries to read, and leaves how that went.
func reading() []byte {
	return join(put(vectorAt, heardAt), put(vectorAt+4, heardBytes),
		number(0), number(vectorAt), number(1), number(countAt), call(fdRead))
}

// module is a WebAssembly module made of sections.
func module(sections ...[]byte) []byte {
	return append([]byte("\x00asm\x01\x00\x00\x00"), join(sections...)...)
}

func section(id byte, body []byte) []byte { return join([]byte{id}, u(uint64(len(body))), body) }

func list(items ...[]byte) []byte { return append(u(uint64(len(items))), join(items...)...) }

func name(n string) []byte { return append(u(uint64(len(n))), n...) }

// signature is a function's type, of 32-bit numbers but for those named.
func signature(params []byte, results int) []byte {
	return join([]byte{0x60}, u(uint64(len(params))), params, u(uint64(results)), bytes.Repeat([]byte{0x7f}, results))
}

func imported(from, what string, kind uint64) []byte {
	return join(name(from), name(what), []byte{0}, u(kind))
}

func exported(what string, kind byte, n uint64) []byte { return join(name(what), []byte{kind}, u(n)) }

func function(locals int, body []byte) []byte {
	all := join(list(join(u(uint64(locals)), []byte{0x7f})), body, end)
	return append(u(uint64(len(all))), all...)
}

// built is a program that does the steps one after another, and then ends.
func built(steps ...step) []byte {
	const i32, i64 = 0x7f, 0x7e
	a := &assembly{}
	var body []byte
	for _, do := range steps {
		body = append(body, do(a)...)
	}
	const wasi = "wasi_snapshot_preview1"
	pages := uint64(dataAt+len(a.data))/page + 1
	return module(
		section(1, list(
			signature([]byte{i32, i32, i32, i32}, 1), signature([]byte{i32}, 0), signature([]byte{i32, i64, i32}, 1),
			signature([]byte{i32, i32}, 1), signature(nil, 0), signature(nil, 1))),
		section(2, list(
			imported(wasi, "fd_write", 0), imported(wasi, "fd_read", 0), imported(wasi, "poll_oneoff", 0),
			imported(wasi, "proc_exit", 1), imported(wasi, "clock_time_get", 2), imported(wasi, "random_get", 3),
			imported(wasi, "fd_fdstat_get", 3), imported(wasi, "fd_fdstat_set_flags", 3), imported(wasi, "sched_yield", 5))),
		section(3, list(u(4), u(4))),
		section(4, list([]byte{0x70, 0, 0})),
		section(5, list(join([]byte{0}, u(pages)))),
		section(7, list(exported("_start", 0, 9), exported("memory", 2, 0))),
		section(10, list(function(3, body), function(0, call(callee)))),
		section(11, list(join([]byte{0}, number(dataAt), end, name(string(a.data))))))
}

// answers is the program that answers its question with itself.
var answers = built(hear(1), answerHeard)
