package tools

import (
	"context"
	"slices"
)

// DescribedAmong is a tool whose description names another tool, which it says
// only to a reader offered that one ([DescriptionAmong]).
type DescribedAmong interface {
	// DescriptionAmong is the description for a reader offered the tools
	// named in offered. Description is this with nothing offered.
	DescriptionAmong(offered []string) string
}

// DescriptionAmong is tool's description for a reader offered the tools named
// in offered: a [DescribedAmong] tool's own, through every [Wrapper] around it,
// else its Description.
func DescriptionAmong(tool Callable, offered []string) string {
	for t := tool; t != nil; {
		if d, ok := t.(DescribedAmong); ok {
			return d.DescriptionAmong(offered)
		}
		w, ok := t.(Wrapper)
		if !ok {
			break
		}
		t = w.Unwrap()
	}
	return tool.Description()
}

type (
	offeredKey struct{}
	listedKey  struct{}
)

// WithOffered is ctx carrying the names of the tools its call's caller is
// offered, in place of any offer ctx carries: a [Surface]'s active names,
// which it puts on every call it makes, or an operator catalogue's. AN OFFER
// IS ONE CALL'S: a call made from within another, as a seat woken inline by
// another seat's call on the queue's in-memory twin is, carries its own
// caller's, never the outer one's. A tool calling another through [Invoke]
// passes its own ctx on, and so its caller's offer.
func WithOffered(ctx context.Context, names []string) context.Context {
	return context.WithValue(ctx, offeredKey{}, slices.Clone(names))
}

// WithListed is ctx carrying what a reader is listed of the surface it hands
// the call to, where that is fewer tools than the surface offers: a bridge's
// list of its run ([Surface.ToolDefsListed]). The surface offers the call only
// the names both hold and takes the list off it ([offerOf]), so no call made
// from within it is narrowed by the list.
func WithListed(ctx context.Context, names []string) context.Context {
	return context.WithValue(ctx, listedKey{}, slices.Clone(names))
}

// offerOf is ctx without the list [WithListed] put on it, and the offer of
// its call to a surface offering active: active, within that list.
func offerOf(ctx context.Context, active []string) (context.Context, []string) {
	listed, said := ctx.Value(listedKey{}).([]string)
	if !said {
		return ctx, active
	}
	offer := slices.DeleteFunc(slices.Clone(active), func(name string) bool { return !slices.Contains(listed, name) })
	return context.WithValue(ctx, listedKey{}, nil), offer
}

// Offered is the names [WithOffered] put on ctx, nil where no caller said.
func Offered(ctx context.Context) []string {
	names, _ := ctx.Value(offeredKey{}).([]string)
	return names
}

// Offers reports whether the call in ctx is made by a caller offered the tool
// named: what a result or a refusal goes by to name another tool. False where
// no caller said, so an answer to a caller that says nothing names no tool.
func Offers(ctx context.Context, name string) bool {
	return slices.Contains(Offered(ctx), name)
}
