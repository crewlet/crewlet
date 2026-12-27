// Package book decides what becomes of every email, in and out: which step may follow
// which, who may take it, how many there may be, and who still waits for a word.
//
// IT IS PURE. A decision is a function of the book as it stands ([View]) and of what it is
// held to ([Limits]): rows and numbers in, a [Change] out. There is no clock, no store and
// no goroutine here. A store keeps rows and numbers, asks for a decision, writes the change
// if nothing came in between, and asks again if something did. IT KNOWS NOTHING ABOUT
// STATES, LIMITS OR WHO MAY ANSWER, so two stores can't differ about them.
package book
