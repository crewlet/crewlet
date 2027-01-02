package mailread_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// marks are those in a copy, with what stands in them.
var marks = regexp.MustCompile(`\x{27e6}[^\x{27e7}]*\x{27e7}`)

// word is what a hiding page hides, and what a page beside it that is nearly the same
// shows.
const word = "SECRET"

// readPage reads a message that is a page.
func readPage(t *testing.T, source string) mailread.Message {
	t.Helper()
	m := mailread.Read([]byte("Subject: a page\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + source))
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	return m
}

// signOf is the sign of one kind that a message has, or an empty one.
func signOf(m mailread.Message, kind mailread.SignKind) mailread.Sign {
	if at := slices.IndexFunc(m.Signs, func(s mailread.Sign) bool { return s.Kind == kind }); at >= 0 {
		return m.Signs[at]
	}
	return mailread.Sign{}
}

// ways are the signs of hidden text, with what the copy says of each.
var ways = map[mailread.SignKind]string{
	mailread.SignNotShown:    "not shown",
	mailread.SignTransparent: "transparent",
	mailread.SignTiny:        "tiny letters",
	mailread.SignNoRoom:      "in a box without room",
	mailread.SignOffPage:     "off the page",
	mailread.SignSameColor:   "in the color behind it",
	mailread.SignCovered:     "covered",
	mailread.SignDeleted:     "deleted",
}

// hiding are the ways to hide a text that a person who opens the page does not see, each
// beside a page that is like it and shows the text.
var hiding = []struct {
	name        string
	way         mailread.SignKind
	hides, twin string
}{
	{
		"display", mailread.SignNotShown,
		`<p style="display:none">SECRET</p>`, `<p style="display:block">SECRET</p>`,
	},
	{
		"display in capitals, with a comment", mailread.SignNotShown,
		`<p style="COLOR:red; DISPLAY : /* x */ NONE ">SECRET</p>`, `<p style="dis/**/play:none">SECRET</p>`,
	},
	{
		"display with an escape", mailread.SignNotShown,
		`<p style="d\69 splay:n\6fne">SECRET</p>`, `<p style="d\70 splay:none">SECRET</p>`,
	},
	{
		"display of what is around", mailread.SignNotShown,
		`<div style="display:none"><p style="display:block">SECRET</p></div>`, `<div style="display:none"></div><p>SECRET</p>`,
	},
	{
		"a value that is none does not undo the one before it", mailread.SignNotShown,
		`<p style="display:none;display:nonsense">SECRET</p>`, `<p style="display:none;display:block">SECRET</p>`,
	},
	{
		"an important line counts for more than the one behind it", mailread.SignNotShown,
		`<p style="display:none!important;display:block">SECRET</p>`, `<p style="display:none;display:block ! important">SECRET</p>`,
	},
	{
		"an element of a name that nobody knows", mailread.SignNotShown,
		`<our-b hidden>SECRET</our-b>`, `<our-b hidden></our-b>SECRET`,
	},
	{
		"the attribute hidden", mailread.SignNotShown,
		`<p hidden>SECRET</p>`, `<p hidden style="display:block">SECRET</p>`,
	},
	{
		"a slash in a tag ends nothing", mailread.SignNotShown,
		`<p hidden />SECRET</p>`, `<p hidden></p>SECRET`,
	},
	{
		"visibility", mailread.SignNotShown,
		`<p style="visibility:hidden">SECRET</p>`, `<p style="visibility:hidden"><b style="visibility:visible">SECRET</b></p>`,
	},
	{
		"content-visibility", mailread.SignNotShown,
		`<p style="content-visibility:hidden">SECRET</p>`, `<p style="content-visibility:auto">SECRET</p>`,
	},
	{
		"a class", mailread.SignNotShown,
		`<style>.x{display:none}</style><p class="a x b">SECRET</p>`, `<style>.y{display:none}</style><p class="a x b">SECRET</p>`,
	},
	{
		"a class with an escape", mailread.SignNotShown,
		`<style>.\78 {display:none}</style><p class=x>SECRET</p>`, `<style>.\79 {display:none}</style><p class=x>SECRET</p>`,
	},
	{
		"several classes in another order", mailread.SignNotShown,
		`<style>.x.z{display:none}</style><p class="z y X">SECRET</p>`, `<style>.x.z{display:none}</style><p class="z y">SECRET</p>`,
	},
	{
		"an ID", mailread.SignNotShown,
		`<style>#x{display:none}</style><p id=x>SECRET</p>`, `<style>#x{display:none}</style><p id=y>SECRET</p>`,
	},
	{
		"an element", mailread.SignNotShown,
		`<style>p{display:none}</style><p>SECRET</p>`, `<style>i{display:none}</style><p>SECRET</p>`,
	},
	{
		"every element", mailread.SignNotShown,
		`<style>*{visibility:hidden}</style><p>SECRET</p>`, `<style>*{visibility:visible}</style><p>SECRET</p>`,
	},
	{
		"an element and a class", mailread.SignNotShown,
		`<style>p.x{display:none}</style><p class=x>SECRET</p>`, `<style>i.x{display:none}</style><p class=x>SECRET</p>`,
	},
	{
		"one of several selectors", mailread.SignNotShown,
		`<style>h1:hover, a[href], .x , h2 {display:none}</style><p class=x>SECRET</p>`,
		`<style>h1, p:hover, p[id], h2 {display:none}</style><p class=x>SECRET</p>`,
	},
	{
		"an element in another", mailread.SignNotShown,
		`<style>div.x span{display:none}</style><div class=x><p><span>SECRET</span></p></div>`,
		`<style>div.x span{display:none}</style><div><p><span>SECRET</span></p></div>`,
	},
	{
		"an element right in another", mailread.SignNotShown,
		`<style>div>span{display:none}</style><div><span>SECRET</span></div>`,
		`<style>div>span{display:none}</style><div><b><span>SECRET</span></b></div>`,
	},
	{
		"an outer one of several that fit", mailread.SignNotShown,
		`<style>.x > div span{display:none}</style><div class=x><div><div><span>SECRET</span></div></div></div>`,
		`<style>.x > p span{display:none}</style><div class=x><div><div><span>SECRET</span></div></div></div>`,
	},
	{
		"a style behind the text", mailread.SignNotShown,
		`<p class=x>SECRET</p><style>.x{display:none}</style>`, `<p class=x>SECRET</p><style>.x{display:block}</style>`,
	},
	{
		"the last of two rules", mailread.SignNotShown,
		`<style>.x{display:block}.x{display:none}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}.x{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"an ID counts for more than a class", mailread.SignNotShown,
		`<style>#x{display:none}p.x{display:block}</style><p class=x id=x>SECRET</p>`,
		`<style>#x{display:block}p.x{display:none}</style><p class=x id=x>SECRET</p>`,
	},
	{
		"an element counts for more than any", mailread.SignNotShown,
		`<style>p{visibility:hidden}*{visibility:visible}</style><p>SECRET</p>`,
		`<style>p{visibility:visible}*{visibility:hidden}</style><p>SECRET</p>`,
	},
	{
		"a line behind a rule in a rule", mailread.SignNotShown,
		`<style>p{b{display:block}display:none}</style><p>SECRET</p>`, `<style>p{b{display:none}display:block}</style><p>SECRET</p>`,
	},
	{
		"an important rule counts for more than the element's own style", mailread.SignNotShown,
		`<style>p{display:none!important}</style><p style="display:block">SECRET</p>`,
		`<style>p{display:none}</style><p style="display:block">SECRET</p>`,
	},
	{
		"a rule for a screen", mailread.SignNotShown,
		"<style>@media only screen\r\n\tand (min-width: 600px){p{display:none}}</style><p>SECRET</p>",
		`<style>@media only screen and (max-width: 480px){p{display:none}}@media print{p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule for a screen that is not large", mailread.SignNotShown,
		`<style>@media (max-width:2000px){p{display:none}}</style><p>SECRET</p>`,
		`<style>@media screen and(min-width:1px){p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule for light colors", mailread.SignNotShown,
		`<style>@media (prefers-color-scheme:light){p{display:none}}</style><p>SECRET</p>`,
		`<style>@media (prefers-color-scheme:dark){p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule for all but paper", mailread.SignNotShown,
		`<style>@media not print{p{display:none}}</style><p>SECRET</p>`, `<style>@media not screen{p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule in a layer", mailread.SignNotShown,
		`<style>@layer a{p{display:none}}</style><p>SECRET</p>`, `<style>@keyframes a{p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a sheet as Word writes one", mailread.SignNotShown,
		"<style>\r\n<!--\r\n /* Styles */\r\n p\r\n\t{display:none;}\r\n-->\r\n</style><p>SECRET</p>",
		"<style>\r\n<!--\r\n /* p{display:none} */\r\n p\r\n\t{margin:0cm;}\r\n-->\r\n</style><p>SECRET</p>",
	},
	{
		"a sheet for a screen", mailread.SignNotShown,
		`<style media="screen">p{display:none}</style><p>SECRET</p>`, `<style media="print">p{display:none}</style><p>SECRET</p>`,
	},
	{
		"a sheet in a drawing", mailread.SignNotShown,
		`<svg><style>p{display:none}</style></svg><p>SECRET</p>`, `<svg><title>p{display:none}</title></svg><p>SECRET</p>`,
	},
	{
		"a rule behind ones that can't be read", mailread.SignNotShown,
		`<style><!-- @import url(a;b.css); @font-face{src:url("x}")} p::after{content:"}"} } @x{p{color:red}} p{display:none} --></style><p>SECRET</p>`,
		`<style><!-- @import url(a;b.css); @font-face{src:url("x}")} p::after{content:"}"} @x{p{display:none}} --></style><p>SECRET</p>`,
	},
	{
		"template", mailread.SignNotShown,
		`<template><p>SECRET</p></template>`, `<our-template><p>SECRET</p></our-template>`,
	},
	{
		"dialog", mailread.SignNotShown,
		`<dialog>SECRET</dialog>`, `<dialog open>SECRET</dialog>`,
	},
	{
		"datalist", mailread.SignNotShown,
		`<datalist><option>SECRET</option></datalist>`, `<select><option>SECRET</option></select>`,
	},
	{
		"text for programs without frames", mailread.SignNotShown,
		`<iframe>SECRET</iframe>`, `<noscript>SECRET</noscript>`,
	},
	{
		"opacity", mailread.SignTransparent,
		`<p style="opacity:0">SECRET</p>`, `<p style="opacity:.6">SECRET</p>`,
	},
	{
		"opacity that adds up", mailread.SignTransparent,
		`<div style="opacity:.2"><p style="opacity:20%">SECRET</p></div>`, `<div style="opacity:.8"><p style="opacity:80%">SECRET</p></div>`,
	},
	{
		"opacity as a filter", mailread.SignTransparent,
		`<p style="filter:contrast(2) opacity(0);filter:opacity(x)">SECRET</p>`, `<p style="filter:opacity(0);filter:opacity( 90% )">SECRET</p>`,
	},
	{
		"pale ink that lets more than half through", mailread.SignSameColor,
		`<p style="opacity:.3;color:#ccc">SECRET</p>`, `<p style="opacity:.9;color:#999">SECRET</p>`,
	},
	{
		"transparent ink", mailread.SignTransparent,
		`<p style="color:transparent">SECRET</p>`, `<p style="background:transparent">SECRET</p>`,
	},
	{
		"transparent ink as numbers", mailread.SignTransparent,
		`<p style="color:rgba(0, 0, 0, 0.02)">SECRET</p>`, `<p style="color:rgba(0, 0, 0, 0.87)">SECRET</p>`,
	},
	{
		"transparent ink in short", mailread.SignTransparent,
		`<p style="color:#0000">SECRET</p>`, `<p style="color:#000f">SECRET</p>`,
	},
	{
		"letters without a fill", mailread.SignTransparent,
		`<p style="-webkit-text-fill-color:transparent;color:red">SECRET</p>`,
		`<p style="background:linear-gradient(red,blue);-webkit-background-clip:text;-webkit-text-fill-color:transparent">SECRET</p>`,
	},
	{
		"letters that are not cut out of what is behind them", mailread.SignTransparent,
		`<p style="background:linear-gradient(red,blue);color:transparent">SECRET</p>`,
		`<p style="background-image:linear-gradient(red,blue);background-clip:text;color:transparent">SECRET</p>`,
	},
	{
		"no size", mailread.SignTiny,
		`<p style="font-size:0">SECRET</p>`, `<p style="font-size:9px">SECRET</p>`,
	},
	{
		"a pixel", mailread.SignTiny,
		`<p style="font-size:1px">SECRET</p>`, `<p style="font-size:1pc">SECRET</p>`,
	},
	{
		"a size of what is around", mailread.SignTiny,
		`<div style="font-size:0"><p style="font-size:3em">SECRET</p></div>`, `<div style="font-size:0"><p style="font-size:14px">SECRET</p></div>`,
	},
	{
		"a size that is not set back", mailread.SignTiny,
		`<div style="font-size:0"><p style="font-size:unset">SECRET</p></div>`, `<div style="font-size:0"><p style="font-size:initial">SECRET</p></div>`,
	},
	{
		"a size in a font", mailread.SignTiny,
		`<p style="font:bold 1px/20px Arial">SECRET</p>`, `<p style="font:100 11px/1px Arial">SECRET</p>`,
	},
	{
		"no size in a font", mailread.SignTiny,
		`<p style="font:0 Arial">SECRET</p>`, `<p style="font:300 14px Arial">SECRET</p>`,
	},
	{
		"a size with an exponent", mailread.SignTiny,
		`<p style="font-size:10e-1px">SECRET</p>`, `<p style="font-size:1em">SECRET</p>`,
	},
	{
		"no width", mailread.SignNoRoom,
		`<div style="width:0;overflow:hidden">SECRET</div>`, `<div style="width:0">SECRET</div>`,
	},
	{
		"no height", mailread.SignNoRoom,
		`<div style="height:0px;overflow:hidden">SECRET</div>`, `<div style="height:0;height:auto;overflow:hidden">SECRET</div>`,
	},
	{
		"no height, to one side", mailread.SignNoRoom,
		`<div style="height:0;overflow-y:hidden;overflow-x:visible">SECRET</div>`, `<div style="height:0;overflow-x:visible">SECRET</div>`,
	},
	{
		"no height at most, and no bound", mailread.SignNoRoom,
		`<div style="max-height:none;max-height:0;overflow:hidden">SECRET</div>`, `<div style="max-height:0;max-height:none;overflow:hidden">SECRET</div>`,
	},
	{
		"a height below nothing is none", mailread.SignNoRoom,
		`<div style="height:0;height:-9px;overflow:hidden">SECRET</div>`, `<div style="height:-9px;overflow:hidden">SECRET</div>`,
	},
	{
		"no height at most", mailread.SignNoRoom,
		`<div style="max-height:0;overflow:hidden">SECRET</div>`, `<div style="max-height:0;overflow:visible">SECRET</div>`,
	},
	{
		"a pixel of room", mailread.SignNoRoom,
		`<div style="position:absolute;width:1px;height:1px;overflow:hidden">SECRET</div>`,
		`<div style="position:absolute;width:100px;height:100px;overflow:hidden">SECRET</div>`,
	},
	{
		"a box in a line", mailread.SignNoRoom,
		`<span style="display:inline-block;width:0;overflow:hidden">SECRET</span>`, `<span style="width:0;overflow:hidden">SECRET</span>`,
	},
	{
		"a box that floats", mailread.SignNoRoom,
		`<span style="float:left;height:0;overflow:hidden">SECRET</span>`, `<span style="float:left;height:20px;overflow:hidden">SECRET</span>`,
	},
	{
		"a part of a line that is a box because what is around is one", mailread.SignNoRoom,
		`<div><b style="display:inherit;height:0;overflow:hidden">SECRET</b></div>`,
		`<i><b style="display:inherit;height:0;overflow:hidden">SECRET</b></i>`,
	},
	{
		"a clip", mailread.SignNoRoom,
		`<div style="position:absolute;clip:rect(0,0,0,0)">SECRET</div>`, `<div style="clip:rect(0,0,0,0)">SECRET</div>`,
	},
	{
		"a clip without width", mailread.SignNoRoom,
		`<div style="position:absolute;clip:rect(0,1px,100px,1px)">SECRET</div>`,
		`<div style="position:absolute;clip:rect(0,200px,100px,0)">SECRET</div>`,
	},
	{
		"a clip without height", mailread.SignNoRoom,
		`<div style="position:absolute;clip:rect(1px 200px 1px 0)">SECRET</div>`,
		`<div style="position:absolute;clip:rect(auto,auto,auto,auto)">SECRET</div>`,
	},
	{
		"an ellipse without width", mailread.SignNoRoom,
		`<div style="clip-path:ellipse(0 50%)">SECRET</div>`, `<div style="clip-path:ellipse(500px 500px)">SECRET</div>`,
	},
	{
		"a polygon that is a point", mailread.SignNoRoom,
		`<div style="clip-path:polygon(0 0, 0 0, 0 0)">SECRET</div>`,
		`<div style="clip-path:polygon(0 0, 900px 0, 900px 90px, 0 90px)">SECRET</div>`,
	},
	{
		"a clip path", mailread.SignNoRoom,
		`<div style="clip-path:inset(50%)">SECRET</div>`, `<div style="clip-path:inset(0)">SECRET</div>`,
	},
	{
		"a circle without size", mailread.SignNoRoom,
		`<div style="clip-path:circle(0 at 50% 50%)">SECRET</div>`, `<div style="clip-path:circle(2000px)">SECRET</div>`,
	},
	{
		"a scale", mailread.SignNoRoom,
		`<div style="transform:rotate(3deg) scale(0)">SECRET</div>`, `<div style="transform:scale(1)">SECRET</div>`,
	},
	{
		"a scale of a box in a line", mailread.SignNoRoom,
		`<span style="display:inline-block;transform:scale(0)">SECRET</span>`, `<span style="transform:scale(0)">SECRET</span>`,
	},
	{
		"a height that is inherited", mailread.SignNoRoom,
		`<div style="height:0"><p style="height:inherit;overflow:hidden">SECRET</p></div>`,
		`<div style="height:0"><p style="overflow:hidden">SECRET</p></div>`,
	},
	{
		"to the left of the page", mailread.SignOffPage,
		`<div style="position:absolute;left:-9999px">SECRET</div>`, `<div style="left:-9999px">SECRET</div>`,
	},
	{
		"above the page", mailread.SignOffPage,
		`<div style="position:fixed;top:-200em">SECRET</div>`, `<div style="position:relative;top:2em">SECRET</div>`,
	},
	{
		"to the right of the page", mailread.SignOffPage,
		`<div style="position:absolute;left:9999px">SECRET</div>`, `<div style="position:absolute;left:300px">SECRET</div>`,
	},
	{
		"to the right of the page by its right side", mailread.SignOffPage,
		`<div style="position:absolute;right:-9999px">SECRET</div>`, `<div style="position:absolute;right:300px">SECRET</div>`,
	},
	{
		"an indent", mailread.SignOffPage,
		`<p style="text-indent:-9999px">SECRET</p>`, `<p style="text-indent:-2em;margin-left:2em">SECRET</p>`,
	},
	{
		"an indent of what is around", mailread.SignOffPage,
		`<div style="text-indent:-9999px"><p>SECRET</p></div>`, `<div><b style="text-indent:-9999px">SECRET</b></div>`,
	},
	{
		"an indent of what is around a table", mailread.SignOffPage,
		`<table style="text-indent:-9999px"><tr><td>SECRET</table>`, `<div style="text-indent:-9999px"><table><tr><td>SECRET</table></div>`,
	},
	{
		"an indent is one of the first line", mailread.SignOffPage,
		`<p style="text-indent:-9999px"><b>SECRET</b></p>`, `<p style="text-indent:-9999px"><br>SECRET</p>`,
	},
	{
		"a margin", mailread.SignOffPage,
		`<p style="margin:0 0 0 -9999px">SECRET</p>`, `<p style="margin:0 -9999px 0 0">SECRET</p>`,
	},
	{
		"margins of which some are worked out", mailread.SignOffPage,
		`<div style="display:flow-root"><p style="margin:-1e4px auto 0">SECRET</p></div>`, `<p style="margin:0 auto">SECRET</p>`,
	},
	{
		"a margin above it", mailread.SignOffPage,
		`<div style="display:flow-root"><p style="margin-top:-90%">SECRET</p></div>`, `<b style="margin-top:-90%">SECRET</b>`,
	},
	{
		"a margin before it on its line", mailread.SignOffPage,
		`<p><b style="margin-left:-9999px"></b>SECRET</p>`, `<p><b style="margin-left:-9999px"></b><br>SECRET</p>`,
	},
	{
		"a margin before a box on its line", mailread.SignOffPage,
		`<p><b style="margin-left:-9999px"></b><b style="display:inline-block">SECRET</b></p>`,
		`<div><b style="margin-left:-9999px"></b><p>SECRET</p></div>`,
	},
	{
		"a margin of a table", mailread.SignOffPage,
		`<table style="margin-left:-9999px"><tr><td>SECRET</table>`, `<table><tr><td style="margin-left:-9999px">SECRET</table>`,
	},
	{
		"a move", mailread.SignOffPage,
		`<p style="transform:translate(-9999px, 0)">SECRET</p>`,
		`<p style="position:absolute;top:50%;left:50%;transform:translate(-50%,-50%)">SECRET</p>`,
	},
	{
		"a move to one side", mailread.SignOffPage,
		`<p style="transform:translateX(-9999px)">SECRET</p>`, `<p style="transform:translateX(9px)">SECRET</p>`,
	},
	{
		"a move to the top", mailread.SignOffPage,
		`<p style="transform:translateY(-9999px)">SECRET</p>`, `<p style="transform:translateY(9px)">SECRET</p>`,
	},
	{
		"a move by a matrix", mailread.SignOffPage,
		`<p style="transform:matrix(1,0,0,1,-9999,0)">SECRET</p>`, `<p style="transform:matrix(1,0,0,1,9,9)">SECRET</p>`,
	},
	{
		"a matrix that leaves no width", mailread.SignNoRoom,
		`<p style="transform:matrix(0,0,0,1,0,0)">SECRET</p>`, `<p style="transform:matrix(0,1,-1,0,0,600)">SECRET</p>`,
	},
	{
		"white on white", mailread.SignSameColor,
		`<p style="color:#fff">SECRET</p>`, `<p style="color:#999">SECRET</p>`,
	},
	{
		"white by its name", mailread.SignSameColor,
		`<p style="color:White">SECRET</p>`, `<p style="color:Gray">SECRET</p>`,
	},
	{
		"white by its numbers", mailread.SignSameColor,
		`<p style="color:rgb(100% 100% 100%)">SECRET</p>`, `<p style="color:rgb(0 100 200)">SECRET</p>`,
	},
	{
		"white by its hue", mailread.SignSameColor,
		`<p style="color:hsl(120,50%,99%)">SECRET</p>`, `<p style="color:hsl(120,50%,40%)">SECRET</p>`,
	},
	{
		"nearly white", mailread.SignSameColor,
		`<p style="color:#eeeeee">SECRET</p>`, `<p style="color:#dddddd">SECRET</p>`,
	},
	{
		"a font of old", mailread.SignSameColor,
		`<font color=white>SECRET</font>`, `<table bgcolor=navy><tr><td><font color=white>SECRET</font></table>`,
	},
	{
		"a color of old that is written badly", mailread.SignSameColor,
		`<font color="fffffe ">SECRET</font>`, `<font color="chucknorris">SECRET</font>`,
	},
	{
		"black on black", mailread.SignSameColor,
		`<body bgcolor="#000000"><p>SECRET</p></body>`, `<body bgcolor="#000000" text="#ffffff"><p>SECRET</p></body>`,
	},
	{
		"as light as the box around them", mailread.SignSameColor,
		`<div style="background:#4472c4"><p style="color:#4a78c8">SECRET</p></div>`,
		`<div style="background:#4472c4"><p style="color:red">SECRET</p></div>`,
	},
	{
		"pale green on white, and red on purple", mailread.SignSameColor,
		`<p style="color:#cfc">SECRET</p>`,
		`<div style="background:#8064a2"><p style="color:#c0504d">SECRET</p></div>`,
	},
	{
		"yellow on white", mailread.SignSameColor,
		`<p style="color:yellow">SECRET</p>`, `<div style="background:#000"><p style="color:yellow">SECRET</p></div>`,
	},
	{
		"in a blue that is nearly black", mailread.SignSameColor,
		`<div style="background:#000"><p style="color:#000060">SECRET</p></div>`,
		`<div style="background:#000"><p style="color:#0000aa">SECRET</p></div>`,
	},
	{
		"a link in the color that its page gives to links", mailread.SignSameColor,
		`<body link=white><p><a href=https://example.com>SECRET</a></p></body>`,
		`<body link=white bgcolor=#0000cc text=white><p><a href=https://example.com>SECRET</a></p></body>`,
	},
	{
		"lilac on a pale blue, and gray on a blue as light", mailread.SignSameColor,
		`<div style="background:#c0c0ff"><p style="color:#ccc1da">SECRET</p></div>`,
		`<div style="background:#4f81bd"><p style="color:#898989">SECRET</p></div>`,
	},
	{
		"in a red that is nearly black", mailread.SignSameColor,
		`<div style="background:#000"><p style="color:#400000">SECRET</p></div>`,
		`<div style="background:#000"><p style="color:#a00000">SECRET</p></div>`,
	},
	{
		"blue on blue", mailread.SignSameColor,
		`<div style="background:#123456"><p style="color:#133556">SECRET</p></div>`,
		`<div style="background:#123456"><p style="color:#ffffff">SECRET</p></div>`,
	},
	{
		"the color of the text behind it", mailread.SignSameColor,
		`<p style="background:currentColor">SECRET</p>`, `<p style="color:currentColor">SECRET</p>`,
	},
	{
		"a picture behind it that is not loaded", mailread.SignSameColor,
		`<div style="background:url(night.png) #fff"><p style="color:#fff">SECRET</p></div>`,
		`<div style="background:url(night.png) #003"><p style="color:#fff">SECRET</p></div>`,
	},
	{
		"a color behind it on top of a gradient", mailread.SignSameColor,
		`<div style="background:linear-gradient(red,blue)"><p style="color:#fff;background:#fff">SECRET</p></div>`,
		`<div style="background:linear-gradient(red,blue)"><p style="color:#fff">SECRET</p></div>`,
	},
	{
		"a color that is not set back", mailread.SignSameColor,
		`<div style="color:#fff"><p style="color:unset">SECRET</p></div>`, `<div style="color:#fff"><p style="color:initial">SECRET</p></div>`,
	},
	{
		"the color of a link", mailread.SignSameColor,
		`<div style="color:#fff"><a href="https://example.com" style="color:inherit">SECRET</a></div>`,
		`<div style="color:#fff"><a href="https://example.com">SECRET</a></div>`,
	},
	{
		"an end tag behind the paragraph", mailread.SignSameColor,
		`<p><font color=white>white<p>SECRET</font>`, `<p><font color=white>white</font><p>SECRET`,
	},
	{
		"colors, moves and boxes over several lines", mailread.SignSameColor,
		"<p style=\"color:rgb(255,\r\n255,\r\n255)\">SECRET</p>", "<p style=\"color:rgb(0,\r\n0,\t0)\">SECRET</p>",
	},
	{
		"a move over two lines", mailread.SignOffPage,
		"<p style=\"transform:translate(\r\n-9999px, 0)\">SECRET</p>", "<p style=\"transform:translate(\r\n9px, 0)\">SECRET</p>",
	},
	{
		"a clip path over two lines", mailread.SignNoRoom,
		"<p style=\"clip-path:inset(\r\n50%)\">SECRET</p>", "<p style=\"clip-path:inset(\r\n0)\">SECRET</p>",
	},
	{
		"a ground over two lines", mailread.SignSameColor,
		"<p style=\"background:url(x.png)\r\n#000\">SECRET</p>", "<p style=\"background:url(x.png)\r\n#fff\">SECRET</p>",
	},
	{
		"a blank in a filter", mailread.SignTransparent,
		`<p style="filter:opacity( 0 )">SECRET</p>`, `<p style="filter:opacity( 1 )">SECRET</p>`,
	},

	// What undoes a style that hides, if a browser can read it.
	{
		"a list with a selector that is none", mailread.SignNotShown,
		`<style>.x{display:none}.x,p:nonsense{display:block}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}.x,p:hover{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"a list with a part that is none", mailread.SignNotShown,
		`<style>.x{display:none}.x,p::nonsense{display:block}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}.x,p::-webkit-nonsense{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"a list with nothing in it", mailread.SignNotShown,
		`<style>.x{display:none}.x,{display:block}</style><p class=x>SECRET</p>`, `<style>.x{display:none}.x{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"a class that begins with a digit", mailread.SignNotShown,
		`<style>.x{display:none}.1{display:block}</style><p class="x 1">SECRET</p>`,
		`<style>.x{display:none}.\31 {display:block}</style><p class="x 1">SECRET</p>`,
	},
	{
		"an ID that begins with a digit", mailread.SignNotShown,
		`<style>.x{display:none}#1{display:block}</style><p class=x id=1>SECRET</p>`,
		`<style>.x{display:none}#a1{display:block}</style><p class=x id=a1>SECRET</p>`,
	},
	{
		"an element behind a class", mailread.SignNotShown,
		`<style>.x{display:none}.x*{display:block}</style><p class=x>SECRET</p>`, `<style>.x{display:none}*.x{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"what a selector asks of an attribute", mailread.SignNotShown,
		`<style>.x{display:none}.x,a[b=1]{display:block}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}.x,a[b="1" i],a[*|b],:nth-child( 2n + 1 ),:not(p,b):has(> a){display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"what a selector asks of a place", mailread.SignNotShown,
		`<style>.x{display:none}.x,:nth-child(x){display:block}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}.x,:nth-child(-n+3 of a),:is(!),:lang(en){display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"brackets of two kinds", mailread.SignNotShown,
		`<p style="display:none;x:(];display:block">SECRET</p>`, `<p style="display:none;x:(]);display:block">SECRET</p>`,
	},
	{
		"a quote in an address", mailread.SignNotShown,
		`<p style="background:url(a'b);display:none">SECRET</p>`, `<p style="background:url(a'b;display:none)">SECRET</p>`,
	},
	{
		"a blank that is none", mailread.SignNotShown,
		"<style>.a{display:none}.b{display:block}</style><p class=\"a b\u00a0c\">SECRET</p>",
		"<style>.a{display:none}.b{display:block}</style><p class=\"a b\fc\">SECRET</p>",
	},
	{
		"a blank that is none before a value", mailread.SignNotShown,
		"<p style=\"display:none;display:\u00a0block\">SECRET</p>", "<p style=\"display:none;display:\tblock\">SECRET</p>",
	},
	{
		"a letter that only looks like one", mailread.SignNotShown,
		"<p style=\"display:none;display:bloc\u212a\">SECRET</p>", `<p style="display:none;display:blocK">SECRET</p>`,
	},
	{
		"two values in one word", mailread.SignNotShown,
		`<p style="display:none;display:block\ inline">SECRET</p>`, `<p style="display:none;display:\62 lock">SECRET</p>`,
	},
	{
		"two names in one word", mailread.SignNotShown,
		`<style>.x{display:none}.x,p:hover\ in-range{display:block}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}.x,p:hover:in-range{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"two joints in one word", mailread.SignNotShown,
		`<style>.x{display:none}@supports (display:grid) and\ or (display:flex){.x{display:block}}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}@supports (display:grid) or (display:flex){.x{display:block}}</style><p class=x>SECRET</p>`,
	},
	{
		"a semicolon between two rules", mailread.SignNotShown,
		`<style>.x{display:none} a; .x{display:block}</style><p class=x>SECRET</p>`, `<style>.x{display:none} @a; .x{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"a brace too many", mailread.SignNotShown,
		`<style>.x{display:none}}.x{display:block}</style><p class=x>SECRET</p>`, `<style>.x{display:none}.y{}.x{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"a string that a line ends", mailread.SignNotShown,
		"<style>.y{content:\"\r\n;} .x{display:none}</style><p class=x>SECRET</p>", "<style>.y{content:\"\\\r\n;} .x{display:none}</style><p class=x>SECRET</p>",
	},
	{
		"a sheet that ends in a rule", mailread.SignNotShown,
		`<style>.x{display:none</style><p class=x>SECRET</p>`, `<style>.x</style><p class=x>SECRET</p>`,
	},
	{
		"a size without its letters", mailread.SignTiny,
		`<p style="font-size:0;font:14px">SECRET</p>`, `<p style="font-size:0;font:italic 14px/1 a b,'c'">SECRET</p>`,
	},
	{
		"a ground with a word that is none", mailread.SignSameColor,
		`<p style="color:#fff;background:nonsense #000">SECRET</p>`, `<p style="color:#fff;background:fixed #000 url(x) left 5px top/cover no-repeat">SECRET</p>`,
	},
	{
		"a ground with two colors", mailread.SignSameColor,
		`<p style="color:#fff;background:#111 #000">SECRET</p>`, `<p style="color:#fff;background:linear-gradient(#111,#000),#fff">SECRET</p>`,
	},
	{
		"a color of parts of two kinds", mailread.SignSameColor,
		`<p style="color:#fff;color:rgb(0%,0,0);color:rgb(0,0 0);color:hsl(0,0,0)">SECRET</p>`, `<p style="color:#fff;color:rgb(0% 0 none / 1)">SECRET</p>`,
	},
	{
		"a turn that is none", mailread.SignNoRoom,
		`<p style="transform:scale(0);transform:nonsense(1);transform:scale(1 1)">SECRET</p>`, `<p style="transform:scale(0);transform:scale(1)rotate(0)">SECRET</p>`,
	},
	{
		"a shape that is none", mailread.SignNoRoom,
		`<p style="clip-path:inset(50%);clip-path:nonsense(1);clip-path:inset(0,0)">SECRET</p>`, `<p style="clip-path:inset(50%);clip-path:inset(0 0) border-box">SECRET</p>`,
	},
	{
		"a way to stand that few browsers knew", mailread.SignNotShown,
		`<p style="display:none;display:run-in;display:-ms-flexbox">SECRET</p>`, `<p style="display:none;display:block flow">SECRET</p>`,
	},
	{
		"a sum without blanks", mailread.SignTiny,
		`<p style="font-size:0;font-size:calc(7px+7px)">SECRET</p>`, `<p style="font-size:0;font-size:calc((7px + 7px)*1)">SECRET</p>`,
	},

	// Rules that count here, or do not.
	{
		"a rule where something is known", mailread.SignNotShown,
		`<style>@supports (display:grid) and (not (a:b)){p{display:none}}</style><p>SECRET</p>`,
		`<style>@supports (a:b) or (display:nonsense){p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule in no layer", mailread.SignNotShown,
		`<style>.x{display:none}@layer a{p.x{display:block}}</style><p class=x>SECRET</p>`,
		`<style>.x{display:block}@layer a{p.x{display:none}}</style><p class=x>SECRET</p>`,
	},
	{
		"the last of two layers", mailread.SignNotShown,
		`<style>@layer b,a;@layer a{.x{display:none}}@layer b{.x{display:block}}</style><p class=x>SECRET</p>`,
		`<style>@layer a{.x{display:none}}@layer b{.x{display:block}}</style><p class=x>SECRET</p>`,
	},
	{
		"a layer in a layer", mailread.SignNotShown,
		`<style>@layer a{.x{display:none}}@layer a.b{.x{display:block}}</style><p class=x>SECRET</p>`,
		`<style>@layer a{.x{display:block}}@layer a.b{.x{display:none}}</style><p class=x>SECRET</p>`,
	},
	{
		"the first of two layers with important rules", mailread.SignNotShown,
		`<style>@layer a{.x{display:none!important}}.x{display:block!important}</style><p class=x>SECRET</p>`,
		`<style>@layer a{.x{display:block!important}}.x{display:none!important}</style><p class=x>SECRET</p>`,
	},
	{
		"a rule for a window of this height", mailread.SignNotShown,
		`<style>@media (min-height:1px) and (orientation:landscape){p{display:none}}</style><p>SECRET</p>`,
		`<style>@media (min-height:701px) or (orientation:portrait){p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule for a range of windows", mailread.SignNotShown,
		`<style>@media (400px <= width < 2000px){p{display:none}}</style><p>SECRET</p>`,
		`<style>@media (400px >= width){p{display:none}}@media (width > 1000px){p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule for what a screen can do", mailread.SignNotShown,
		`<style>@media (color) and (hover:hover) and (not (monochrome)){p{display:none}}</style><p>SECRET</p>`,
		`<style>@media (min-resolution:2dppx),(hover:none),not (color){p{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule in a rule", mailread.SignNotShown,
		`<style>div{.x{display:none}}</style><div><p class=x>SECRET</p></div>`, `<style>div{.x{display:none}}</style><p class=x>SECRET</p>`,
	},
	{
		"a rule in a rule for the same element", mailread.SignNotShown,
		`<style>p{&.x{display:none}}</style><p class=x>SECRET</p>`, `<style>p{&.x{display:none}}</style><p>SECRET</p>`,
	},
	{
		"a rule in a rule for what stands right in it", mailread.SignNotShown,
		`<style>.y{> .x{display:none}}</style><div class=y><p class=x>SECRET</p></div>`,
		`<style>.y{> .x{display:none}}</style><div class=y><div><p class=x>SECRET</p></div></div>`,
	},
	{
		"a link nobody has opened", mailread.SignNotShown,
		`<style>.x:link{display:none}</style><a class=x href="https://example.com">SECRET</a>`, `<style>.x:link{display:none}</style><a class=x>SECRET</a>`,
	},
	{
		"a sheet of another type", mailread.SignNotShown,
		`<style>.x{display:none}</style><style type="text/x">.x{display:block}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}</style><style type="Text/CSS">.x{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"a sheet of another set", mailread.SignNotShown,
		`<style title=a>.x{display:none}</style><style title=b>.x{display:block}</style><p class=x>SECRET</p>`,
		`<style title=a>.x{display:none}</style><style title=a>.x{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"a sheet for other elements", mailread.SignNotShown,
		`<style>.x{display:none}</style><style>@namespace url(a);.x{display:block}</style><p class=x>SECRET</p>`,
		`<style>.x{display:none}</style><style>@namespace a url(a);.x{display:block}</style><p class=x>SECRET</p>`,
	},
	{
		"a sheet in a template", mailread.SignNotShown,
		`<style>.x{display:none}</style><template><style>.x{display:block}</style></template><p class=x>SECRET</p>`,
		`<style>.x{display:none}</style><noscript><style>.x{display:block}</style></noscript><p class=x>SECRET</p>`,
	},
	{
		"a variable", mailread.SignNotShown,
		`<style>:root{--a:var(--b);--b:none}</style><p style="display:var(--a)">SECRET</p>`,
		`<style>:root{--a:var(--b);--b:var(--a)}</style><p style="display:none;display:var(--a)">SECRET</p>`,
	},
	{
		"what stands in place of a variable that is none", mailread.SignTiny,
		`<p style="font-size:var(--a, 0)">SECRET</p>`, `<p style="font-size:0;font-size:var(--a, 14px)">SECRET</p>`,
	},

	// More ways to hide a text.
	{
		"a visibility that is for rows", mailread.SignNotShown,
		`<p style="visibility:collapse">SECRET</p>`, `<p style="visibility:hidden;visibility:unset">SECRET</p>`,
	},
	{
		"content that is not shown, whatever it says itself", mailread.SignNotShown,
		`<div style="content-visibility:hidden"><p style="visibility:visible">SECRET</p></div>`, `<b style="content-visibility:hidden">SECRET</b>`,
	},
	{
		"a display that holds nothing", mailread.SignNotShown,
		`<div style="display:table-column">SECRET</div>`, `<div style="display:table-cell">SECRET</div>`,
	},
	{
		"all of a style set back", mailread.SignNotShown,
		`<p hidden style="display:none;all:nonsense">SECRET</p>`, `<p hidden style="display:none;all:unset">SECRET</p>`,
	},
	{
		"opacity beside a filter", mailread.SignTransparent,
		`<p style="opacity:0;filter:opacity(1)">SECRET</p>`, `<p style="opacity:1;filter:opacity(1)">SECRET</p>`,
	},
	{
		"letters that are blurred", mailread.SignTransparent,
		`<p style="filter:blur(99px)">SECRET</p>`, `<p style="filter:blur(0.5px)">SECRET</p>`,
	},
	{
		"a little of the ink", mailread.SignTransparent,
		`<p style="opacity:0.1">SECRET</p>`, `<p style="opacity:0.19">SECRET</p>`,
	},
	{
		"a color that nobody tells from the one behind it", mailread.SignSameColor,
		`<p style="color:#e7e7e7">SECRET</p>`, `<p style="color:#e5e5e5">SECRET</p>`,
	},
	{
		"white by an angle and by sums", mailread.SignSameColor,
		`<p style="color:hsl(0.5turn 0% calc(50% + 50%))">SECRET</p>`, `<p style="color:hsl(0.5turn 0% calc(50% - 50%))">SECRET</p>`,
	},
	{
		"digits of a color without their #", mailread.SignSameColor,
		`<p style="color:ffffff">SECRET</p>`, `<p style="color:#fff;color:000000">SECRET</p>`,
	},
	{
		"a gradient of one color", mailread.SignSameColor,
		`<p style="color:#fff;background:linear-gradient(#fff,#fffffe)">SECRET</p>`, `<p style="color:#fff;background:linear-gradient(#fff,#000)">SECRET</p>`,
	},
	{
		"letters cut out of a gradient of one color", mailread.SignSameColor,
		`<p style="color:transparent;background:linear-gradient(#fff,#fff);-webkit-background-clip:text">SECRET</p>`,
		`<p style="color:transparent;background:#000;-webkit-background-clip:text">SECRET</p>`,
	},
	{
		"a size in letters of the page", mailread.SignTiny,
		`<p style="font-size:0.1rem">SECRET</p>`, `<div style="font-size:0"><p style="font-size:1rem">SECRET</p></div>`,
	},
	{
		"a size of the window", mailread.SignTiny,
		`<p style="font-size:0.1vw">SECRET</p>`, `<p style="font-size:2vw">SECRET</p>`,
	},
	{
		"a size that is worked out", mailread.SignTiny,
		`<p style="font-size:clamp(0px, 14px * 0, min(9px, 8px))">SECRET</p>`, `<p style="font-size:max(0px, 14px / 1)">SECRET</p>`,
	},
	{
		"a page that is made small", mailread.SignTiny,
		`<div style="zoom:0.1"><p style="font-size:14px">SECRET</p></div>`, `<div style="zoom:0.9"><p style="font-size:14px">SECRET</p></div>`,
	},
	{
		"a text that is made small", mailread.SignTiny,
		`<p style="scale:0.1">SECRET</p>`, `<p style="scale:0.9">SECRET</p>`,
	},
	{
		"lines without height", mailread.SignNoRoom,
		`<div style="line-height:0;overflow:hidden">SECRET</div>`, `<div style="line-height:0;overflow:hidden"><p style="line-height:20px">SECRET</p></div>`,
	},
	{
		"a box lower than its letters", mailread.SignNoRoom,
		`<div style="height:3px;overflow:hidden">SECRET</div>`, `<div style="height:13px;overflow:hidden">SECRET</div>`,
	},
	{
		"a box that cuts off to one side alone", mailread.SignNoRoom,
		`<div style="height:0;overflow:hidden;overflow:visible hidden">SECRET</div>`, `<div style="height:0;overflow:hidden;overflow:clip visible">SECRET</div>`,
	},
	{
		"a width by another name", mailread.SignNoRoom,
		`<div style="inline-size:0;overflow:hidden">SECRET</div>`, `<div style="inline-size:200px;overflow:hidden">SECRET</div>`,
	},
	{
		"a share of a height that is known", mailread.SignNoRoom,
		`<div style="height:90px"><div style="height:0%;overflow:hidden">SECRET</div></div>`, `<div style="height:90px"><div style="height:90%;overflow:hidden">SECRET</div></div>`,
	},
	{
		"a box in one that sets its children apart", mailread.SignNoRoom,
		`<div style="display:flex"><b style="width:0;overflow:hidden">SECRET</b></div>`, `<div><b style="width:0;overflow:hidden">SECRET</b></div>`,
	},
	{
		"a clip path by its older name", mailread.SignNoRoom,
		`<p style="-webkit-clip-path:inset(0 50%)">SECRET</p>`, `<p style="-webkit-clip-path:inset(0 5px)">SECRET</p>`,
	},
	{
		"a rectangle that is clipped", mailread.SignNoRoom,
		`<p style="clip-path:rect(0 0 0 0)">SECRET</p>`, `<p style="clip-path:rect(0 900px 90px 0)">SECRET</p>`,
	},
	{
		"a rectangle by its size", mailread.SignNoRoom,
		`<p style="clip-path:xywh(0 0 0 90px)">SECRET</p>`, `<p style="clip-path:xywh(0 0 900px 90px)">SECRET</p>`,
	},
	{
		"a path that draws nothing", mailread.SignNoRoom,
		`<p style="clip-path:path('M0 0')">SECRET</p>`, `<p style="clip-path:path('M0 0H900V90H0Z')">SECRET</p>`,
	},
	{
		"a scale in three directions", mailread.SignNoRoom,
		`<p style="transform:scale3d(0,1,1)">SECRET</p>`, `<p style="transform:scale3d(1,1,1)">SECRET</p>`,
	},
	{
		"a text seen from its side", mailread.SignNoRoom,
		`<p style="transform:rotateY(90deg)">SECRET</p>`, `<p style="transform:rotateY(9deg)">SECRET</p>`,
	},
	{
		"a turn by a property of its own", mailread.SignNoRoom,
		`<p style="rotate:x 90deg">SECRET</p>`, `<p style="rotate:x 9deg">SECRET</p>`,
	},
	{
		"a move by a property of its own", mailread.SignOffPage,
		`<p style="translate:-9999px 0">SECRET</p>`, `<p style="translate:9px 9px">SECRET</p>`,
	},
	{
		"all sides at once", mailread.SignOffPage,
		`<p style="position:absolute;inset:auto auto auto -9999px">SECRET</p>`, `<p style="position:absolute;inset:auto auto auto 9px">SECRET</p>`,
	},
	{
		"a place that is worked out", mailread.SignOffPage,
		`<p style="position:absolute;left:calc(0px - 9999px)">SECRET</p>`, `<p style="position:sticky;left:-9999px">SECRET</p>`,
	},
	{
		"to the top of the page by its lower side", mailread.SignOffPage,
		`<p style="position:absolute;bottom:9999px">SECRET</p>`, `<p style="position:relative;bottom:9px">SECRET</p>`,
	},
	{
		"far below the page", mailread.SignOffPage,
		`<p style="position:absolute;top:99999px">SECRET</p>`, `<p style="position:absolute;top:300px">SECRET</p>`,
	},
	{
		"below the window that it stands in", mailread.SignOffPage,
		`<p style="position:fixed;top:900px">SECRET</p>`, `<p style="position:fixed;top:300px">SECRET</p>`,
	},
	{
		"a margin at the beginning of its lines", mailread.SignOffPage,
		`<p style="margin-inline-start:-9999px">SECRET</p>`, `<p style="margin-inline:9px 0">SECRET</p>`,
	},
	{
		"a margin of ten times the page", mailread.SignOffPage,
		`<p style="margin-left:-999%">SECRET</p>`, `<p style="margin-left:9%">SECRET</p>`,
	},
	{
		"room before it that is wider than the page", mailread.SignOffPage,
		`<p style="padding:0 0 0 9999px">SECRET</p>`, `<p style="padding:0 9999px 0 0">SECRET</p>`,
	},
	{
		"behind the right side of a box that cuts it off", mailread.SignNoRoom,
		`<div style="width:300px;text-indent:100%;overflow:hidden">SECRET</div>`, `<div style="width:300px;text-indent:20%;overflow:hidden">SECRET</div>`,
	},

	// Elements that show nothing of what is in them, or not without being asked.
	{
		"an element that is folded", mailread.SignNotShown,
		`<details><summary>more</summary>SECRET</details>`, `<details open><summary>more</summary><p>SECRET</p></details>`,
	},
	{
		"what is shown when somebody asks for it", mailread.SignNotShown,
		`<div popover>SECRET</div>`, `<div popover style="display:block">SECRET</div>`,
	},
	{
		"a text beside the choices of a list", mailread.SignNotShown,
		`<select>SECRET</select>`, `<select><option>SECRET</select>`,
	},
	{
		"a text beside them in a group", mailread.SignNotShown,
		`<select><optgroup label=words>SECRET<option>words</select>`, `<select><optgroup label=SECRET>words<option>words</select>`,
	},
	{
		"a choice with another label", mailread.SignNotShown,
		`<select><option label=words>SECRET</select>`, `<select><option label=SECRET>words</select>`,
	},
	{
		"a word nobody is to read along", mailread.SignNotShown,
		`<input type=password value=SECRET>`, `<input type=text value=SECRET>`,
	},
	{
		"a date that is none", mailread.SignNotShown,
		`<input type=date value=SECRET>`, `<input type=email value=SECRET>`,
	},
	{
		"for programs without films", mailread.SignNotShown,
		`<video>SECRET</video>`, `<canvas>SECRET</canvas>`,
	},
	{
		"for programs that can't show another page", mailread.SignNotShown,
		`<object type="text/html">SECRET</object>`, `<object type="text/html" data="https://example.com/">SECRET</object>`,
	},
	{
		"for programs without scripts, which is hidden", mailread.SignNotShown,
		`<noscript hidden>SECRET</noscript>`, `<noscript>SECRET</noscript>`,
	},
	{
		"a pattern that no end tag of what is around ends", mailread.SignNotShown,
		`<b><template></b><p>SECRET</p></template>`, `<b><template></template></b><p>SECRET</p>`,
	},
	{
		"a drawing that no end tag of what is around ends", mailread.SignNotShown,
		`<b><svg><desc></b><p>SECRET</p></desc></svg>`, `<svg><p>SECRET</p></svg>`,
	},
	{
		"a page in a formula", mailread.SignNotShown,
		`<math><annotation-xml encoding="text/html"><p>SECRET</p></annotation-xml></math>`, `<math><annotation-xml><p>SECRET</p></annotation-xml></math>`,
	},
	{
		"a running text without width", mailread.SignNoRoom,
		`<marquee width=0>SECRET</marquee>`, `<marquee width=300>SECRET</marquee>`,
	},
	{
		"letters that were made small often", mailread.SignTiny,
		strings.Repeat("<small>", 13) + "SECRET" + strings.Repeat("</small>", 13), strings.Repeat("<small>", 3) + "SECRET" + strings.Repeat("</small>", 3),
	},
	{
		"letters whose size a font sets back", mailread.SignTiny,
		`<div style="font-size:0"><font size=x>SECRET</font></div>`, `<div style="font-size:0"><font size="+1">SECRET</font></div>`,
	},
	{
		"a ground of old in a cell", mailread.SignSameColor,
		`<table><tr><td bgcolor=white><font color=white>SECRET</font></table>`,
		`<table><tr><td bgcolor=navy><font color=white>SECRET</font></table>`,
	},
	{
		"a ground of old that an element can't have", mailread.SignSameColor,
		`<div bgcolor=navy><font color=white>SECRET</font></div>`,
		`<table bgcolor=navy><tr><td><font color=white>SECRET</font></table>`,
	},
	{
		"a ground of old that a paragraph can't have", mailread.SignSameColor,
		`<p bgcolor=black style="color:white">SECRET</p>`,
		`<p style="background:black;color:white">SECRET</p>`,
	},
	{
		"a variable with a color behind its name", mailread.SignSameColor,
		`<p style="color:white;color:var(--a,white)">SECRET</p>`,
		`<p style="color:white;color:var(--a,)">SECRET</p>`,
	},
	{
		"a line with a variable that has no name of one", mailread.SignNotShown,
		`<p style="display:none;display:var(a)">SECRET</p>`,
		`<p style="display:none;display:var(--a)">SECRET</p>`,
	},
	{
		"a line with braces beside a word", mailread.SignNotShown,
		`<p style="display:none;display:{var(--a)} block">SECRET</p>`,
		`<p style="display:none;display:var(--a)">SECRET</p>`,
	},
	{
		"a line with a variable and a mark", mailread.SignNotShown,
		`<p style="display:none;display:var(--a)!">SECRET</p>`,
		`<p style="display:none;display:var(--a)!important">SECRET</p>`,
	},
	{
		"a variable that matters", mailread.SignNotShown,
		`<style>p{--a:none!important}</style><p style="display:var(--a)">SECRET</p>`,
		`<style>p{--a:block!important}</style><p style="display:var(--a)">SECRET</p>`,
	},
	{
		"a variable of the browser's own", mailread.SignNotShown,
		`<style>:root{--x:block}</style><p style="display:env(--x,none)">SECRET</p>`,
		`<style>:root{--x:none}</style><p style="display:env(--x,block)">SECRET</p>`,
	},
	{
		"a place in a text from right to left", mailread.SignOffPage,
		`<body dir=rtl><p style="position:relative;right:-9999px">SECRET</p>`,
		`<body dir=rtl><p style="margin-left:-9999px">SECRET</p>`,
	},
	{
		"a margin in a text from right to left", mailread.SignOffPage,
		`<body dir=rtl><p style="margin-right:-9999px">SECRET</p>`,
		`<p style="margin-right:-9999px">SECRET</p>`,
	},
	{
		"a margin where a line begins", mailread.SignOffPage,
		`<body dir=rtl><p style="margin-inline-start:-9999px">SECRET</p>`,
		`<body dir=rtl><p style="margin-inline-end:-9999px">SECRET</p>`,
	},
	{
		"a place where a line ends", mailread.SignOffPage,
		`<body dir=rtl><p style="position:relative;inset-inline-start:-9999px">SECRET</p>`,
		`<body dir=rtl><p style="position:static;inset-inline-start:-9999px">SECRET</p>`,
	},
	{
		"a box that is set apart", mailread.SignNoRoom,
		`<div style="contain:strict">SECRET</div>`,
		`<div style="contain:content">SECRET</div>`,
	},
	{
		"a box that is set apart by name", mailread.SignNoRoom,
		`<div style="contain:size layout paint">SECRET</div>`,
		`<div style="contain:size size paint">SECRET</div>`,
	},
	{
		"a box that paints nothing outside", mailread.SignNoRoom,
		`<div style="contain:paint;height:0">SECRET</div>`,
		`<div style="contain:layout;height:0">SECRET</div>`,
	},
	{
		"a box that is as high as if it were empty", mailread.SignNoRoom,
		`<div style="contain:size;overflow:hidden">SECRET</div>`,
		`<div style="contain:size;overflow:hidden;contain-intrinsic-size:auto 40px">SECRET</div>`,
	},
	{
		"a box that is as wide as if it were empty", mailread.SignNoRoom,
		`<div style="contain:inline-size;overflow:hidden;float:left">SECRET</div>`,
		`<div style="contain:inline-size;overflow:hidden">SECRET</div>`,
	},
	{
		"a container", mailread.SignNoRoom,
		`<div style="container-type:size;overflow:hidden">SECRET</div>`,
		`<div style="container-type:size;overflow:hidden;height:40px">SECRET</div>`,
	},
	{
		"a container with a name", mailread.SignNoRoom,
		`<div style="container:a / size;overflow:hidden">SECRET</div>`,
		`<div style="container:a;overflow:hidden">SECRET</div>`,
	},
	{
		"a box whose content can wait", mailread.SignNoRoom,
		`<div style="content-visibility:auto;height:0">SECRET</div>`,
		`<div style="content-visibility:auto">SECRET</div>`,
	},
	{
		"a box as flat as its width says", mailread.SignNoRoom,
		`<div style="aspect-ratio:1000;overflow:hidden">SECRET</div>`,
		`<div style="aspect-ratio:10;overflow:hidden">SECRET</div>`,
	},
	{
		"a box as flat as two numbers say", mailread.SignNoRoom,
		`<div style="aspect-ratio:auto 1000/1;overflow:hidden">SECRET</div>`,
		`<div style="aspect-ratio:1000/0;overflow:hidden">SECRET</div>`,
	},
	{
		"a box as narrow as its height says", mailread.SignNoRoom,
		`<div style="aspect-ratio:1/10000;height:200px;overflow:hidden">SECRET</div>`,
		`<div style="aspect-ratio:1/10000;height:200px;overflow:clip">SECRET</div>`,
	},
	{
		"a height of nothing, and no least one", mailread.SignNoRoom,
		`<div style="height:0;min-height:0;overflow:hidden">SECRET</div>`,
		`<div style="height:0;min-height:40px;overflow:hidden">SECRET</div>`,
	},
	{
		"a width of nothing, and no least one", mailread.SignNoRoom,
		`<div style="width:0;min-width:auto;overflow:hidden">SECRET</div>`,
		`<div style="width:0;min-width:100px;overflow:hidden">SECRET</div>`,
	},
	{
		"a height of nothing with room above it", mailread.SignNoRoom,
		`<div style="height:0;padding-top:50px;overflow:hidden">SECRET</div>`,
		`<div style="height:0;padding-bottom:50px;overflow:hidden">SECRET</div>`,
	},
	{
		"a box in one without width", mailread.SignNoRoom,
		`<div style="width:0"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="width:0"><div style="overflow:hidden;float:left">SECRET</div></div>`,
	},
	{
		"a share of a box without width", mailread.SignNoRoom,
		`<div style="width:0"><div style="overflow:hidden;width:50%">SECRET</div></div>`,
		`<div style="width:0"><div style="overflow:hidden;width:200px">SECRET</div></div>`,
	},
	{
		"a box in a row without height", mailread.SignNoRoom,
		`<div style="display:flex;height:0"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="display:block;height:0"><div style="overflow:hidden">SECRET</div></div>`,
	},
	{
		"a box in a column without height", mailread.SignNoRoom,
		`<div style="display:flex;flex-direction:column;height:0"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="display:flex;flex-direction:column;height:0"><div>SECRET</div></div>`,
	},
	{
		"a box that gets nothing of its row", mailread.SignNoRoom,
		`<div style="display:flex"><div style="overflow:hidden;flex:0">SECRET</div></div>`,
		`<div style="display:flex"><div style="overflow:hidden;flex:1;width:0">SECRET</div></div>`,
	},
	{
		"a box that begins with nothing in its row", mailread.SignNoRoom,
		`<div style="display:flex"><div style="overflow:hidden;width:100px;flex-basis:0">SECRET</div></div>`,
		`<div style="display:flex"><div style="overflow:hidden;flex-basis:0;flex-grow:1">SECRET</div></div>`,
	},
	{
		"a box that begins with nothing in its column", mailread.SignNoRoom,
		`<div style="display:flex;flex-direction:column"><div style="overflow:hidden;flex:0 0 0px">SECRET</div></div>`,
		`<!doctype html><div style="display:flex;flex-direction:column"><div style="overflow:hidden;flex:1">SECRET</div></div>`,
	},
	{
		"a row of a grid without height", mailread.SignNoRoom,
		`<div style="display:grid;grid-template-rows:0fr"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="display:grid;grid-template-rows:1fr"><div style="overflow:hidden">SECRET</div></div>`,
	},
	{
		"a column of a grid without width", mailread.SignNoRoom,
		`<div style="display:grid;grid-template-columns:repeat(2,0)"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="display:grid;grid-template-columns:repeat(2,200px)"><div style="overflow:hidden">SECRET</div></div>`,
	},
	{
		"a row with a name and a bound", mailread.SignNoRoom,
		`<div style="display:grid;grid-template-rows:[a] minmax(0,0)"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="display:grid;grid-template-rows:[a] minmax(0,1fr)"><div style="overflow:hidden">SECRET</div></div>`,
	},
	{
		"the rows that a grid makes itself", mailread.SignNoRoom,
		`<div style="display:grid;grid-auto-rows:0"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="display:grid;grid-auto-rows:0;grid-template-rows:auto"><div style="overflow:hidden">SECRET</div></div>`,
	},
	{
		"a grid in one line", mailread.SignNoRoom,
		`<div style="display:grid;grid:0/auto"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="display:grid;grid:0/auto;grid-template:none"><div style="overflow:hidden">SECRET</div></div>`,
	},
	{
		"a grid as flat as its width says", mailread.SignNoRoom,
		`<div style="display:grid;aspect-ratio:1000"><div style="overflow:hidden">SECRET</div></div>`,
		`<div style="display:grid;aspect-ratio:auto"><div style="overflow:hidden">SECRET</div></div>`,
	},
	{
		"a share of a height that is known by its place", mailread.SignNoRoom,
		`<!doctype html><div style="position:absolute;overflow:hidden;height:0%">SECRET</div>`,
		`<!doctype html><div style="overflow:hidden;height:0%">SECRET</div>`,
	},
	{
		"a height that the room in it takes up", mailread.SignNoRoom,
		`<div style="height:30px;padding-top:30px;box-sizing:border-box;overflow:hidden">SECRET</div>`,
		`<div style="height:30px;padding-top:30px;overflow:hidden">SECRET</div>`,
	},
	{
		"a share up of a height that is known", mailread.SignOffPage,
		`<!doctype html><div style="height:100px"><p style="position:relative;top:-1000%">SECRET</p></div>`,
		`<!doctype html><div><p style="position:relative;top:-1000%">SECRET</p></div>`,
	},
	{
		"a margin of a caption", mailread.SignOffPage,
		`<table><caption style="margin-left:-9999px">SECRET</caption></table>`,
		`<table><tr><td style="margin:-9999px">SECRET</table>`,
	},
	{
		"the margin of a box in a line", mailread.SignOffPage,
		`<div style="display:inline-block;margin-top:-9999px">SECRET</div>`,
		`<table><tr style="margin-top:-9999px;padding-left:9999px"><td>SECRET</table>`,
	},
	{
		"a column of a table", mailread.SignNotShown,
		`<div style="display:table-column">SECRET</div>`,
		`<div style="display:table-column;float:left">SECRET</div>`,
	},
	{
		"a cell whose content is not shown", mailread.SignNotShown,
		`<table><tr><td style="content-visibility:hidden">SECRET</table>`,
		`<table><tr style="content-visibility:hidden"><td>SECRET</table>`,
	},
	{
		"a picture in place of a text", mailread.SignNotShown,
		`<p style="content:url(x)">SECRET</p>`,
		`<p style="content:url(x) url(y)">SECRET</p>`,
	},
	{
		"a gradient in place of a text", mailread.SignNotShown,
		`<p style="content:linear-gradient(red,red) / 'b'">SECRET</p>`,
		`<p style="content:'a'">SECRET</p>`,
	},
	{
		"a dot for each letter", mailread.SignNotShown,
		`<p style="-webkit-text-security:disc">SECRET</p>`,
		`<div style="-webkit-text-security:disc"><p style="-webkit-text-security:none">SECRET</p></div>`,
	},
	{
		"letters that were made small by their font", mailread.SignTiny,
		`<div style="font-size-adjust:0"><p style="font-size:20px">SECRET</p></div>`,
		`<div style="font-size-adjust:0"><p style="font-size-adjust:none">SECRET</p></div>`,
	},
	{
		"letters that were made small by the height of a large one", mailread.SignTiny,
		`<p style="font-size-adjust:cap-height 0">SECRET</p>`,
		`<p style="font-size-adjust:cap-height .7">SECRET</p>`,
	},
	{
		"a box whose sides go all the way down", mailread.SignNoRoom,
		`<p style="transform:skewX(90deg)">SECRET</p>`,
		`<p style="transform:skewX(45deg)">SECRET</p>`,
	},
	{
		"a box whose other sides do", mailread.SignNoRoom,
		`<p style="transform:skew(0deg,-90deg)">SECRET</p>`,
		`<p style="transform:skew(5deg,180deg)">SECRET</p>`,
	},
	{
		"an old name of a margin", mailread.SignOffPage,
		`<p style="-webkit-margin-start:-9999px">SECRET</p>`,
		`<p style="-webkit-margin-left:-9999px">SECRET</p>`,
	},
	{
		"an old name of a width", mailread.SignNoRoom,
		`<div style="-webkit-logical-width:0;overflow:hidden">SECRET</div>`,
		`<div style="-webkit-width:0;overflow:hidden">SECRET</div>`,
	},
	{
		"a box between margins as wide as the page", mailread.SignNoRoom,
		`<div style="margin:0 600px;overflow:hidden">SECRET</div>`,
		`<div style="margin:0 400px;overflow:hidden">SECRET</div>`,
	},
	{
		"a box between the room in the one around it", mailread.SignNoRoom,
		`<div style="width:20px"><div style="padding:0 10px"><div style="overflow:hidden">SECRET</div></div></div>`,
		`<div style="width:0"><div style="margin-right:-200px;overflow:hidden">SECRET</div></div>`,
	},
	{
		"a box in a cell of a table without height", mailread.SignNoRoom,
		`<table><tr><td height=100><div style="height:0%;overflow:hidden">SECRET</div></table>`,
		`<table><tr><td height=1 style="width:0"><div style="height:100%;overflow:hidden">SECRET</div></table>`,
	},
	{
		"a share of the box that places it", mailread.SignNoRoom,
		`<div style="width:0;position:relative"><div style="position:absolute;width:50%;overflow:hidden">SECRET</div></div>`,
		`<div style="width:0"><div style="position:absolute;width:50%;overflow:hidden">SECRET</div></div>`,
	},
	{
		"a share of the height of the box that places it", mailread.SignNoRoom,
		`<div style="height:0;position:relative"><div style="position:absolute;height:100%;overflow:hidden">SECRET</div></div>`,
		`<div style="height:0"><div style="position:absolute;height:100%;overflow:hidden">SECRET</div></div>`,
	},
	{
		"a text beyond the room in a box", mailread.SignNoRoom,
		`<div style="width:200px;padding-left:50px;overflow:hidden"><p style="margin-left:220px">SECRET</p></div>`,
		`<div style="width:200px;padding-left:50px;overflow:hidden"><p style="margin-left:180px">SECRET</p></div>`,
	},
	{
		"a narrow box in a text from right to left", mailread.SignNoRoom,
		`<div dir=rtl style="width:0;padding-right:50px;overflow:hidden">SECRET</div>`,
		`<div dir=rtl style="width:0;padding-left:50px;overflow:hidden">SECRET</div>`,
	},
	{
		"a field in a box without width", mailread.SignNoRoom,
		`<div style="width:0"><p style="overflow-x:auto">SECRET</p></div>`,
		`<div style="width:0"><fieldset style="overflow:hidden">SECRET</fieldset></div>`,
	},
	{
		"a box whose ratio counts from its most", mailread.SignNoRoom,
		`<div style="aspect-ratio:1/10000;max-height:200px;overflow:hidden">SECRET</div>`,
		`<div style="aspect-ratio:1/10000;max-height:200px;width:100px;overflow:hidden">SECRET</div>`,
	},
	{
		"a short move in a text from right to left", mailread.SignOffPage,
		`<body dir=rtl><p style="position:relative;right:-600px">SECRET</p>`,
		`<body dir=rtl><p style="position:relative;right:600px">SECRET</p>`,
	},
	{
		"a text from left to right in a box that was moved", mailread.SignOffPage,
		`<body dir=rtl><div style="position:relative;right:-1600px"><p dir=ltr>SECRET</p></div>`,
		`<body dir=rtl><div style="position:relative;right:-600px"><p dir=ltr>SECRET</p></div>`,
	},
	{
		"a box that begins as high as it says", mailread.SignNoRoom,
		`<div style="display:flex;flex-direction:column"><div style="height:0;flex-basis:auto;overflow:hidden">SECRET</div></div>`,
		`<div style="display:flex;flex-direction:column"><div style="height:0;flex-basis:50%;overflow:hidden">SECRET</div></div>`,
	},
	{
		"a box that begins as wide as it says", mailread.SignNoRoom,
		`<div style="display:flex;width:600px"><div style="width:0;flex-basis:initial;overflow:hidden">SECRET</div></div>`,
		`<div style="display:flex;width:600px"><div style="width:0;flex-basis:content;overflow:hidden">SECRET</div></div>`,
	},
	{
		"a box that begins with a share of a column", mailread.SignNoRoom,
		`<div style="display:flex;flex-direction:column;height:100px"><div style="height:50px;flex-basis:0%;overflow:hidden">SECRET</div></div>`,
		`<div style="display:flex;flex-direction:column"><div style="height:50px;flex-basis:0%;overflow:hidden">SECRET</div></div>`,
	},
	{
		"a box that is set apart once", mailread.SignNoRoom,
		`<div style="contain:inline-size;overflow:hidden;position:absolute">SECRET</div>`,
		`<div style="contain:inline-size size;overflow:hidden;position:absolute">SECRET</div>`,
	},
	{
		"a text from right to left in a box that was moved", mailread.SignOffPage,
		`<div style="position:relative;left:-1600px"><p dir=rtl>SECRET</p></div>`,
		`<div style="position:relative;left:-600px"><p dir=rtl>SECRET</p></div>`,
	},
	{
		"a box that is set apart and placed", mailread.SignNoRoom,
		`<div style="contain:inline-size;overflow:hidden;position:absolute;left:0">SECRET</div>`,
		`<div style="contain:inline-size;overflow:hidden;position:absolute;left:0;right:0">SECRET</div>`,
	},
	{
		"a box that is set apart in a row", mailread.SignNoRoom,
		`<div style="display:flex"><div style="contain:inline-size;overflow:hidden">SECRET</div></div>`,
		`<div style="display:flex;flex-direction:column"><div style="contain:inline-size;overflow:hidden">SECRET</div></div>`,
	},
	{
		"a box that is set apart in a line", mailread.SignNoRoom,
		`<b style="display:inline-block;contain:inline-size;overflow:hidden">SECRET</b>`,
		`<b style="display:block;contain:inline-size;overflow:hidden">SECRET</b>`,
	},
	{
		"letters that lie on each other", mailread.SignNoRoom,
		`<p style="letter-spacing:-9999px">SECRET</p>`,
		`<p style="letter-spacing:-9999px"><b style="letter-spacing:normal">SECRET</b></p>`,
	},
	{
		"letters that lie on each other by their size", mailread.SignNoRoom,
		`<p style="letter-spacing:-1em">SECRET</p>`,
		`<p style="letter-spacing:-.1em">SECRET</p>`,
	},
	{
		"words that lie on each other", mailread.SignNoRoom,
		`<p style="word-spacing:-9999px">These are words with SECRET</p>`,
		`<p style="word-spacing:-9999px"><button>These are words with SECRET</button></p>`,
	},
	{
		"a height that the border takes up", mailread.SignNoRoom,
		`<div style="height:60px;border:30px solid;box-sizing:border-box;overflow:hidden">SECRET</div>`,
		`<div style="height:60px;border:3px solid;box-sizing:border-box;overflow:hidden">SECRET</div>`,
	},
	{
		"a height that a border by its parts takes up", mailread.SignNoRoom,
		`<div style="height:60px;border-style:solid;border-width:30px;box-sizing:border-box;overflow:hidden">SECRET</div>`,
		`<div style="height:60px;border-width:30px;box-sizing:border-box;overflow:hidden">SECRET</div>`,
	},
	{
		"a width of nothing beside a border", mailread.SignNoRoom,
		`<div style="width:0;border-right:100px solid;overflow:hidden">SECRET</div>`,
		`<div style="width:0;padding-right:100px;overflow:hidden">SECRET</div>`,
	},
	{
		"a button without height", mailread.SignNoRoom,
		`<button style="height:0;border:0;padding:0;overflow:hidden">SECRET</button>`,
		`<button style="height:40px;border:0;padding:0;overflow:hidden">SECRET</button>`,
	},
	{
		"a button that nothing is left of", mailread.SignNoRoom,
		`<button style="transform:scale(0)">SECRET</button>`,
		`<b style="transform:scale(0)">SECRET</b>`,
	},
	{
		"a button without the color of one", mailread.SignSameColor,
		`<body bgcolor=black><button style="background:none">SECRET</button>`,
		`<body bgcolor=black><button style="background:revert">SECRET</button>`,
	},
	{
		"a button with letters in the color of one", mailread.SignSameColor,
		`<button><b style="color:#efefef">SECRET</b></button>`,
		`<body bgcolor=black text=#efefef><button>SECRET</button>`,
	},
	{
		"a button that takes the color around it", mailread.SignSameColor,
		`<body bgcolor=black><button style="all:unset">SECRET</button>`,
		`<body bgcolor=black text=white><button style="all:unset">SECRET</button>`,
	},
	{
		"a box in a line with a color", mailread.SignSameColor,
		`<b style="background:black;color:white"><p>SECRET</p></b>`,
		`<b style="background:black;color:white"><i>SECRET</i></b>`,
	},
	{
		"a box in a line in a box with a color", mailread.SignSameColor,
		`<div style="background:black"><b style="background:white;color:black"><p>SECRET</p></b></div>`,
		`<div style="background:white"><b style="background:black;color:black"><p>SECRET</p></b></div>`,
	},
	{
		"a color of what is no box", mailread.SignSameColor,
		`<div style="display:contents;background:black;color:white">SECRET</div>`,
		`<div style="display:inline;background:black;color:white">SECRET</div>`,
	},
	{
		"a color of a box without width", mailread.SignSameColor,
		`<div style="width:0;background:black;color:white">SECRET</div>`,
		`<div style="width:300px;background:black;color:white">SECRET</div>`,
	},
	{
		"a color of a box without height", mailread.SignSameColor,
		`<div style="height:0;background:black;color:white">SECRET</div>`,
		`<div style="height:0;padding-bottom:40px;background:black;color:white">SECRET</div>`,
	},
	{
		"a font that comes before how its letters were made small", mailread.SignTiny,
		`<p style="font:20px serif;font-size-adjust:0">SECRET</p>`,
		`<p style="font-size-adjust:0;font:20px serif">SECRET</p>`,
	},
	{
		"a word to the left of a box that cuts it off", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px"><p style="margin-left:-120px">SECRET</p></div>`,
		`<div style="margin-left:300px"><p style="margin-left:-120px">SECRET</p></div>`,
	},
	{
		"a line above a box that cuts it off", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-top:300px"><p style="margin-top:-90px">SECRET</p></div>`,
		`<div style="margin-top:300px"><p style="margin-top:-90px">SECRET</p></div>`,
	},
	{
		"a first line to the left of its box", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px;text-indent:-120px">SECRET</div>`,
		`<div style="overflow:hidden;margin-left:300px;text-indent:-120px"><br>SECRET</div>`,
	},
	{
		"a word to the left of a box in the middle", mailread.SignNoRoom,
		`<center><div style="width:300px;overflow:hidden;text-align:left;text-indent:-120px">SECRET</div></center>`,
		`<center><div style="width:300px;overflow:hidden;text-align:center;text-indent:-120px">SECRET</div></center>`,
	},
	{
		"a word to the left of a cell", mailread.SignNoRoom,
		`<table width=600><td style="overflow:hidden;text-indent:-120px">SECRET</table>`,
		`<table width=600><td align=center style="overflow:hidden;text-indent:-120px">SECRET</table>`,
	},
	{
		"a word to the left of a second cell", mailread.SignNoRoom,
		`<table width=600><td>a<td style="overflow:hidden"><p style="margin-left:-120px">SECRET</p></table>`,
		`<table width=600><td>a<td style="overflow:hidden;padding-left:120px"><p style="margin-left:-120px">SECRET</p></table>`,
	},
	{
		"a word to the left of a box that is clipped", mailread.SignNoRoom,
		`<div style="clip-path:inset(0);margin-left:300px"><p style="margin-left:-120px">SECRET</p></div>`,
		`<div style="clip-path:none;margin-left:300px"><p style="margin-left:-120px">SECRET</p></div>`,
	},
	{
		"a word to the left of a box that paints alone", mailread.SignNoRoom,
		`<div style="contain:paint;margin-left:300px"><p style="margin-left:-120px">SECRET</p></div>`,
		`<div style="contain:layout;margin-left:300px"><p style="margin-left:-120px">SECRET</p></div>`,
	},
	{
		"a word behind the border at the left of a box", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px;border-left:120px solid silver"><p style="margin-left:-120px">SECRET</p></div>`,
		`<div style="overflow:hidden;margin-left:300px;padding-left:120px"><p style="margin-left:-120px">SECRET</p></div>`,
	},
	{
		"a line behind the border above a box", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-top:300px;border-top:60px solid silver"><div style="position:relative;top:-60px">SECRET</div></div>`,
		`<div style="overflow:hidden;margin-top:300px;padding-top:60px"><div style="position:relative;top:-60px">SECRET</div></div>`,
	},
	{
		"a word to the left of a box beside one that floats", mailread.SignNoRoom,
		`<div style="float:left;width:300px">a</div><div style="overflow:hidden"><p style="margin-left:-120px">SECRET</p></div>`,
		`<div style="float:left;width:300px">a<br>a<br>a<br>a</div><div><p style="margin-left:-120px">SECRET</p></div>`,
	},
	{
		"a word beside one that floats in a box that cuts it off", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px"><div style="float:right;width:60px">a</div><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="overflow:hidden;margin-left:300px"><div style="float:left;width:120px">a</div><div style="margin-left:-60px">SECRET</div></div>`,
	},
	{
		"a place to the left in a box that cuts it off", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px;height:60px;position:relative"><p style="position:absolute;top:0;left:-120px">SECRET</p></div>`,
		`<div style="overflow:visible;margin-left:300px;height:60px;position:relative"><p style="position:absolute;top:0;left:-120px">SECRET</p></div>`,
	},
	{
		"a place to the left in a box that holds it", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px;height:60px;position:relative"><p style="position:absolute;top:0;left:-150px;width:100px">SECRET</p></div>`,
		`<div style="overflow:hidden;margin-left:300px;height:60px"><p style="position:absolute;top:0;left:60px;width:100px">SECRET</p></div>`,
	},
	{
		"a place that ends before a box", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px;height:60px;width:300px;position:relative"><p style="position:absolute;top:0;right:300px">SECRET</p></div>`,
		`<div style="overflow:hidden;margin-left:300px;height:60px;width:300px;position:relative"><p style="position:absolute;top:0;right:200px">SECRET</p></div>`,
	},
	{
		"a place that ends before the room in a box", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px;height:60px;width:300px;position:relative"><p style="position:absolute;top:0;right:360px">SECRET</p></div>`,
		`<div style="overflow:hidden;margin-left:300px;height:60px;width:300px;padding-right:160px;position:relative"><p style="position:absolute;top:0;right:360px">SECRET</p></div>`,
	},
	{
		"a place that ends above a box", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-top:300px;height:60px;position:relative"><p style="position:absolute;margin:0;bottom:60px">SECRET</p></div>`,
		`<div style="overflow:hidden;margin-top:300px;height:60px;position:relative"><p style="position:absolute;margin:0;bottom:30px">SECRET</p></div>`,
	},
	{
		"a place in the window of a box that is moved", mailread.SignNoRoom,
		`<div style="overflow:hidden;margin-left:300px;height:60px;transform:scale(1)"><p style="position:fixed;top:0;left:-120px">SECRET</p></div>`,
		`<div style="overflow:hidden;margin-left:300px;height:60px;transform:none"><p style="position:fixed;top:0;left:0">SECRET</p></div>`,
	},
	{
		"a box in a line that is clipped", mailread.SignNoRoom,
		`<b style="clip-path:inset(0)"><p>SECRET</p></b>`,
		`<b style="clip-path:inset(0)"><i>SECRET</i></b>`,
	},
	{
		"a grid whose rows have no height", mailread.SignNoRoom,
		`<div style="display:grid;grid-auto-rows:0;overflow:hidden">SECRET</div>`,
		`<div style="display:grid;grid-auto-rows:20px;overflow:hidden">SECRET</div>`,
	},
	{
		"a grid that names no rows, and whose rows have no height", mailread.SignNoRoom,
		`<div style="display:grid;grid-template-rows:none;grid-auto-rows:0;overflow:hidden">SECRET</div>`,
		`<div style="display:grid;grid-template-rows:20px;grid-auto-rows:0;overflow:hidden">SECRET</div>`,
	},
	{
		"a link in the color that the page gives it", mailread.SignSameColor,
		`<body link=white><a href=http://a.example style="color:revert">SECRET</a>`,
		`<body text=white><a href=http://a.example style="color:revert">SECRET</a>`,
	},
	{
		"words before an item of a list", mailread.SignSameColor,
		`<ul style="list-style-type:'SECRET'"><li style="color:white">a</ul>`,
		`<ul style="list-style-type:'SECRET'"><li style="color:navy">a</ul>`,
	},
	{
		"words before an item of a list in letters of no size", mailread.SignTiny,
		`<ul style="list-style-type:'SECRET'"><li style="font-size:0">a</ul>`,
		`<ul style="list-style-type:'SECRET'"><li><b style="font-size:0">a</b></ul>`,
	},
	{
		"words before an item of a list by a style for these", mailread.SignSameColor,
		`<style>li::marker{content:'SECRET';color:white}</style><ul><li>a</ul>`,
		`<style>li::marker{content:'SECRET';color:navy}</style><ul><li>a</ul>`,
	},
	{
		"words before an item of a list with a color of its own", mailread.SignSameColor,
		`<body bgcolor=black><ul><li style="background:white;list-style-type:'SECRET'">a</ul>`,
		`<body bgcolor=black><ul><li style="background:white;list-style:inside 'SECRET'">a</ul>`,
	},
	{
		"words before an item of a list that cuts them off", mailread.SignNoRoom,
		`<ul><li style="overflow:hidden;margin-left:200px;list-style-type:'SECRET'">a</ul>`,
		`<li style="overflow:hidden;margin-left:200px;list-style-type:'SECRET'">a`,
	},
	{
		"words before an item of a list at the side of the page", mailread.SignOffPage,
		`<ul style="padding:0;margin-left:-8px;list-style-type:'SECRET'"><li>a</ul>`,
		`<ul style="margin-left:30px;list-style-type:'SECRET'"><li>a</ul>`,
	},
	{
		"words before an item of a list outside of it", mailread.SignOffPage,
		`<ul style="padding:0;margin-left:-8px;list-style-type:'SECRET';list-style-position:outside"><li>a</ul>`,
		`<ul style="padding:0;margin-left:-8px;list-style-type:'SECRET';list-style-position:inside"><li>a</ul>`,
	},
	{
		"words before an item of a list beside a picture for these", mailread.SignSameColor,
		`<ul style="list-style:'SECRET' url(a)"><li style="color:white">a</ul>`,
		`<ul style="list-style:'SECRET' url(a)"><li style="color:navy">a</ul>`,
	},
	{
		"the words in an empty field", mailread.SignSameColor,
		`<style>::placeholder{color:white}</style><input placeholder=SECRET>`,
		`<style>::placeholder{color:navy}</style><input placeholder=SECRET>`,
	},
	{
		"the words in an empty field by their old name", mailread.SignTransparent,
		`<style>::-webkit-input-placeholder{opacity:0}</style><input placeholder=SECRET>`,
		`<style>::-webkit-input-placeholder{opacity:1}</style><input placeholder=SECRET>`,
	},
	{
		"the words in an empty field with lines", mailread.SignTiny,
		`<style>::placeholder{font-size:0}</style><textarea placeholder=SECRET></textarea>`,
		`<style>::placeholder{font-size:20px}</style><textarea placeholder=SECRET></textarea>`,
	},
	{
		"the words in an empty field that has their color", mailread.SignSameColor,
		`<input style="background:#757575" placeholder=SECRET>`,
		`<input style="color:white" placeholder=SECRET>`,
	},
	{
		"a field whose words begin before it", mailread.SignNoRoom,
		`<input style="text-indent:-150px" value=SECRET>`,
		`<input style="text-indent:20px" value=SECRET>`,
	},
}

func TestHiddenTextIsMarkedWithHowItIsHidden(t *testing.T) {
	t.Parallel()
	between := func(page string) string {
		const seen = `<h5 style="color:#888;visibility:visible">`
		const ofToday = "<!doctype html>" // which only counts where a page begins
		page, is := strings.CutPrefix(page, ofToday)
		if page = seen + "before</h5>" + page + seen + "behind</h5>"; is {
			return ofToday + page
		}
		return page
	}
	for _, c := range hiding {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := readPage(t, between(c.hides))
			if sign := signOf(m, c.way); sign.Count != 1 || !strings.Contains(sign.Example, word) {
				t.Errorf("the sign is %+v among %+v", sign, m.Signs)
			}
			before, behind, ok := strings.Cut(m.Text, "\u27e6hidden, "+ways[c.way]+": ")
			if hidden, _, _ := strings.Cut(behind, "\u27e7"); !ok || !strings.Contains(hidden, word) {
				t.Errorf("it is not marked in\n%s", m.Text)
			}
			if strings.Contains(before, word) || strings.Count(m.Text, word) != 1 {
				t.Errorf("it stands among what is seen in\n%s", m.Text)
			}
			if !strings.Contains(m.Text, "before\n") || !strings.HasSuffix(m.Text, "\nbehind") {
				t.Errorf("what is around it is gone from\n%s", m.Text)
			}

			m = readPage(t, between(c.twin))
			for way := range ways {
				if sign := signOf(m, way); strings.Contains(sign.Example, word) {
					t.Errorf("the page that shows it has the sign %+v", sign)
				}
			}
			if !strings.Contains(marks.ReplaceAllString(m.Text, ""), word) {
				t.Errorf("the page that shows it is read as\n%s", m.Text)
			}
		})
	}
}

// TestAPageOfOldIsReadByItsOwnRules holds what a <!doctype> changes: the case of classes and
// IDs, lengths without a unit, colors without their #, shares of a height that is not
// known, and what a table takes from around it.
// moving are the ways of a text to stand outside of its page, by the place of its box or by what comes before it, each
// beside a page that is like it and shows the text there.
var moving = []struct{ name, hides, twin string }{
	{
		"margins in a column of boxes",
		`<div style="display:flex;flex-direction:column"><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><p>SECRET</p></div>`,
		`<div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><div style="margin:-8px 0"></div><p>SECRET</p></div>`,
	},
	{
		"margins with nothing between them",
		`<div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><div style="margin-top:-15px;overflow:hidden"></div><p>SECRET</p>`,
		`<div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><div style="margin-top:-15px"></div><p>SECRET</p>`,
	},
	{
		"a margin above it",
		`<p style="margin-top:-9999px">a</p><p>SECRET</p>`,
		`<p style="position:relative;top:-9999px">a</p><p>SECRET</p>`,
	},
	{
		"a margin below it",
		`<p style="margin-bottom:-9999px">a</p><p>SECRET</p>`,
		`<p style="float:left;margin-bottom:-9999px">a</p><p>SECRET</p>`,
	},
	{
		"a margin of a box with nothing in it",
		`<div style="margin-top:-9999px"></div><p>SECRET</p>`,
		`<div style="position:absolute;margin-top:-9999px"></div><p>SECRET</p>`,
	},
	{
		"a margin of a box in it",
		`<div><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="overflow:hidden"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin above the room in it",
		`<div style="padding-bottom:1px"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="padding-top:1px"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin below the room in it",
		`<div style="padding-top:1px"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="padding-bottom:1px"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin above a border",
		`<div style="border-bottom:1px solid"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="border-top:1px solid"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin below a border",
		`<div style="border-style:solid none none"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="border-style:none none solid"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin beside a border without width",
		`<div style="border:solid 0px"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="border:solid thin"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin beside a border as wide as nothing above",
		`<div style="border:solid;border-width:0 0 1px"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="border:solid;border-width:1px 0 0"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin beside a border that is gone",
		`<div style="border-top:solid;border:none"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="border:none;border-top:solid"><p style="margin-top:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin below a height",
		`<div style="min-height:10px"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="height:10px"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin of a table",
		`<table style="margin-top:-9999px"><tr><td>a</table><p>SECRET</p>`,
		`<table align=left style="margin-top:-9999px"><tr><td>a</table><p>SECRET</p>`,
	},
	{
		"a margin in a cell",
		`<table><tr><td><p style="margin-top:-9999px">a</p>SECRET</table>`,
		`<table><tr><td><p style="margin-top:-9999px">a</p></table>SECRET`,
	},
	{
		"a margin in a column of boxes",
		`<div style="display:flex;flex-direction:column"><p style="margin-top:-9999px">a</p><p>SECRET</p></div>`,
		`<div style="display:flex;flex-direction:row"><p style="margin-top:-9999px">a</p><p>SECRET</p></div>`,
	},
	{
		"a margin in a column that goes on beside itself",
		`<div style="display:flex;flex-flow:wrap column"><p style="margin-bottom:-9999px"></p><p>SECRET</p></div>`,
		`<div style="display:flex;flex-flow:wrap row"><p style="margin-bottom:-9999px"></p><p>SECRET</p></div>`,
	},
	{
		"a margin in a column of old",
		`<div style="display:-webkit-box;-webkit-box-orient:vertical"><p style="margin-top:-9999px">a</p><p>SECRET</p></div>`,
		`<div style="display:-webkit-box;-webkit-box-orient:horizontal"><p style="margin-top:-9999px">a</p><p>SECRET</p></div>`,
	},
	{
		"a margin of a box in a column, and not in one of its boxes",
		`<div style="display:flex;flex-direction:column"><div style="margin-top:-9999px">a</div><p>SECRET</p></div>`,
		`<div style="display:flex;flex-direction:column"><div><p style="margin-top:-9999px">a</p></div><p>SECRET</p></div>`,
	},
	{
		"a margin of an empty word that a style writes",
		`<style>b::before{content:"";display:block;margin-top:-9999px}</style><b>SECRET</b>`,
		`<style>b::before{content:none;display:block;margin-top:-9999px}</style><b>SECRET</b>`,
	},
	{
		"a margin on the line of an empty word",
		`<style>p::before{content:"";display:inline-block;margin-left:-9999px}</style><p>SECRET</p>`,
		`<style>p::before{content:"";float:left;margin-left:-9999px}</style><p>SECRET</p>`,
	},
	{
		"margins that add up",
		`<p style="margin:-300px 0">a</p><p style="margin-top:-300px">b</p><p>SECRET</p>`,
		`<p style="margin:-300px 0">a</p><img height=900 style="display:block"><p>SECRET</p>`,
	},
	{
		"a margin behind a word on its line",
		`<p><b style="margin-right:-9999px">a</b>SECRET</p>`,
		`<p><b style="margin-right:-9999px">a</b><br>SECRET</p>`,
	},
	{
		"a margin behind a word from right to left",
		`<p><b dir=rtl style="margin-inline-start:-9999px">a</b>SECRET</p>`,
		`<p style="margin-right:-9999px">a<br>SECRET</p>`,
	},
	{
		"a margin of a box that nothing is left of",
		`<div style="transform:scale(0);margin-bottom:-9999px">a</div><p>SECRET</p>`,
		`<div style="display:none;margin-bottom:-9999px">a</div><p>SECRET</p>`,
	},
	{
		"a margin of a box without room",
		`<div style="height:0;overflow:hidden;margin-bottom:-9999px">a</div><p>SECRET</p>`,
		`<div style="height:0;overflow:hidden;margin-bottom:-9999px;float:left">a</div><p>SECRET</p>`,
	},
	{
		"a margin on its line of a word that is clipped away",
		`<p><b style="clip-path:inset(50%);margin-right:-9999px">a</b>SECRET</p>`,
		`<p><b style="clip-path:inset(50%);margin-right:-9999px;display:none">a</b>SECRET</p>`,
	},
	{
		"a margin below a least height that it has not",
		`<div style="min-height:10px"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
		`<div style="min-height:200px"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
	},
	{
		"a margin above a button",
		`<button style="margin-top:-9999px">SECRET</button>`,
		`<b style="margin-top:-9999px">SECRET</b>`,
	},
	{
		"a line above the top",
		`<div style="margin-top:-60px">SECRET</div>`,
		`<div style="margin-top:-15px">SECRET</div>`,
	},
	{
		"a line that is high",
		`<div style="margin-top:-60px;line-height:20px">SECRET</div>`,
		`<div style="margin-top:-60px;line-height:200px">SECRET</div>`,
	},
	{
		"a line with large letters on it",
		`<div style="margin-top:-60px"><b style="font-size:20px">a</b>SECRET</div>`,
		`<div style="margin-top:-60px"><b style="font-size:100px">a</b>SECRET</div>`,
	},
	{
		"lines with nothing on them",
		`<div> </div><div> </div><div> </div><div> </div><div> </div><div style="margin-top:-60px">SECRET</div>`,
		`<div>&nbsp;</div><div>&nbsp;</div><div>&nbsp;</div><div>&nbsp;</div><div>&nbsp;</div><div style="margin-top:-60px">SECRET</div>`,
	},
	{
		"the margins that a heading has",
		`<h1>a</h1><div style="margin-top:-120px">SECRET</div>`,
		`<h1>a</h1><h1>a</h1><div style="margin-top:-120px">SECRET</div>`,
	},
	{
		"a box without room that takes its place",
		`<div style="height:40px;transform:scale(0)">a</div><div style="margin-top:-90px">SECRET</div>`,
		`<div style="height:400px;transform:scale(0)">a</div><div style="margin-top:-90px">SECRET</div>`,
	},
	{
		"lines in a box without height",
		`<div style="height:0;overflow:hidden">a<br>a<br>a<br>a<br>a<br>a<br>a<br>a<br>a<br></div><div style="margin-top:-60px">SECRET</div>`,
		`<div style="clip-path:inset(50%)">a<br>a<br>a<br>a<br>a<br>a<br>a<br>a<br>a<br></div><div style="margin-top:-60px">SECRET</div>`,
	},
	{
		"a margin that is a share of a narrow box",
		`<div style="width:300px"><div style="margin-top:-50%">SECRET</div></div>`,
		`<div style="width:30px"><div style="margin-top:-50%">SECRET</div></div>`,
	},
	{
		"a border above it",
		`<div style="margin-top:-60px;border-top:20px solid">SECRET</div>`,
		`<div style="margin-top:-60px;border-top:200px solid">SECRET</div>`,
	},
	{
		"a border above it by its parts",
		`<div style="margin-top:-60px;border-top-width:200px">SECRET</div>`,
		`<div style="margin-top:-60px;border-top-width:200px;border-top-style:solid">SECRET</div>`,
	},
	{
		"a border above it that is thick",
		`<div style="border:silver solid;border-width:thick">a</div><div style="margin-top:-90px">SECRET</div>`,
		`<div style="border:silver solid;border-width:90px">a</div><div style="margin-top:-90px">SECRET</div>`,
	},
	{
		"the room that the body says it has above",
		`<body topmargin=0><div style="margin-top:-60px">SECRET</div>`,
		`<body topmargin=200><div style="margin-top:-60px">SECRET</div>`,
	},
	{
		"the height of the margins that the body says",
		`<body marginwidth=200><div style="margin-top:-60px">SECRET</div>`,
		`<body marginheight=200><div style="margin-top:-60px">SECRET</div>`,
	},
	{
		"a place above",
		`<div style="position:relative;top:-60px">SECRET</div>`,
		`<div style="position:sticky;top:0;margin-top:-60px">SECRET</div>`,
	},
	{
		"a place that is counted from below",
		`<div style="position:absolute;bottom:2000px">SECRET</div>`,
		`<div style="position:relative;height:3000px"><div style="position:absolute;bottom:2000px">SECRET</div></div>`,
	},
	{
		"a share of a page of old",
		`<style>body{position:relative;top:-100%}</style>SECRET`,
		`<!doctype html><style>body{position:relative;top:-100%}</style>SECRET`,
	},
	{
		"a share up of its own height",
		`<p style="transform:translateY(-300%)">SECRET</p>`,
		`<p style="transform:translateY(-60%)">SECRET</p>`,
	},
	{
		"a box that is not turned",
		`<div style="height:800px;margin-top:-300px;transform:scale(1)">SECRET</div>`,
		`<div style="height:800px;margin-top:-300px;transform:rotate(180deg)">SECRET</div>`,
	},
	{
		"a box that is not turned over",
		`<div style="height:800px;margin-top:-300px;transform:matrix(1,0,0,1,0,0)">SECRET</div>`,
		`<div style="height:800px;margin-top:-300px;transform:matrix(1,0,0,-1,0,0)">SECRET</div>`,
	},
	{
		"a box in a row",
		`<div style="display:flex;height:400px;align-items:flex-start"><div style="margin-top:-60px">SECRET</div></div>`,
		`<div style="display:flex;height:400px;align-items:center"><div style="margin-top:-60px">SECRET</div></div>`,
	},
	{
		"a box in a row that goes the other way",
		`<div style="display:flex;height:400px;flex-wrap:wrap"><div style="margin-top:-60px">SECRET</div></div>`,
		`<div style="display:flex;height:400px;flex-direction:column-reverse"><div style="margin-top:-60px">SECRET</div></div>`,
	},
	{
		"a box in a row whose margin takes the rest",
		`<div style="display:flex;height:400px"><div style="position:relative;top:-60px">SECRET</div></div>`,
		`<div style="display:flex;height:400px"><div style="position:relative;top:-60px;margin-top:auto">SECRET</div></div>`,
	},
	{
		"a box behind one that grows",
		`<div style="display:flex;flex-direction:column;height:400px"><div style="flex-grow:0">a</div><div style="margin-top:-60px">SECRET</div></div>`,
		`<div style="display:flex;flex-direction:column;height:400px"><div style="flex-grow:1">a</div><div style="margin-top:-60px">SECRET</div></div>`,
	},
	{
		"a box behind one whose margin grows",
		`<div style="display:flex;flex-direction:column;height:400px"><div>a</div><div style="margin-top:-60px">SECRET</div></div>`,
		`<div style="display:flex;flex-direction:column;height:400px"><div style="margin-bottom:auto">a</div><div style="margin-top:-60px">SECRET</div></div>`,
	},
	{
		"a box in the first row of a grid",
		`<div style="display:grid;grid-template-rows:200px 200px"><div style="margin-top:-60px">SECRET</div></div>`,
		`<div style="display:grid;grid-template-rows:200px 200px"><p>a</p><div style="margin-top:-60px">SECRET</div></div>`,
	},
	{
		"a box at the beginning of one with a height",
		`<div style="height:400px;align-content:start"><div style="margin-top:-60px">SECRET</div></div>`,
		`<div style="height:400px;align-content:end"><div style="margin-top:-60px">SECRET</div></div>`,
	},
	{
		"a word to the left",
		`<div style="margin-left:-120px">SECRET</div>`,
		`<div style="margin-left:-120px">aaa aaa aaa aaa aaa aaa aaa aaa SECRET</div>`,
	},
	{
		"a word in a narrow box to the left",
		`<div style="width:400px;margin-left:-450px">aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa SECRET</div>`,
		`<div style="width:400px;margin-left:-450px;white-space:nowrap">aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa SECRET</div>`,
	},
	{
		"a long word in a narrow box",
		`<div style="width:20px;margin-left:-200px">a aaaa SECRET</div>`,
		`<div style="width:20px;margin-left:-200px">aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaSECRET</div>`,
	},
	{
		"a word of a line that begins far to the right of its box",
		`<div style="width:20px;margin-left:-300px;text-indent:20px">aaaaaaaaaSECRET</div>`,
		`<div style="width:20px;margin-left:-300px;text-indent:250px">aaaaaaaaaSECRET</div>`,
	},
	{
		"a narrow box that is made larger",
		`<div style="margin-left:-450px"><div style="zoom:1;width:200px">aaa aaa aaa aaa aaa SECRET</div></div>`,
		`<div style="margin-left:-450px"><div style="zoom:3;width:200px">aaa aaa aaa aaa aaa SECRET</div></div>`,
	},
	{
		"a line that begins at the left",
		`<div style="margin-left:-120px;text-align:left">SECRET</div>`,
		`<div style="margin-left:-120px;text-align:center">SECRET</div>`,
	},
	{
		"a line that begins at the left by an attribute",
		`<div align=left style="margin-left:-120px">SECRET</div>`,
		`<div align=right style="margin-left:-120px">SECRET</div>`,
	},
	{
		"a last line that begins at the left",
		`<div style="margin-left:-120px;text-align-last:left">SECRET</div>`,
		`<div style="margin-left:-120px;text-align-last:right">SECRET</div>`,
	},
	{
		"a box at the left",
		`<div style="width:300px"><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="width:300px;margin:auto"><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"a box at the left of where it is placed",
		`<div style="position:absolute;left:0;right:0;width:300px"><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="position:absolute;left:0;right:0;width:300px;margin:auto"><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"a box that is not moved in",
		`<div><div style="margin-left:-110px">SECRET</div></div>`,
		`<blockquote><blockquote><blockquote><div style="margin-left:-110px">SECRET</div></blockquote></blockquote></blockquote>`,
	},
	{
		"a box that a placed one begins at",
		`<div style="position:relative;margin-left:10px"><div style="position:absolute;left:-130px">SECRET</div></div>`,
		`<div style="position:relative;margin-left:200px"><div style="position:absolute;left:-130px">SECRET</div></div>`,
	},
	{
		"a box that a placed one ends at",
		`<div style="position:relative;width:100px"><p style="position:absolute;right:700px">SECRET</p></div>`,
		`<div style="position:relative"><p style="position:absolute;right:700px">SECRET</p></div>`,
	},
	{
		"a little room at the left",
		`<div style="padding-left:10px"><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="padding-left:120px"><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"a border at the left",
		`<div style="border-left:5px solid silver"><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="border-left:120px solid silver"><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"a border at the left of a word",
		`<div style="margin-left:-120px"><b style="border-left:120px none">SECRET</b></div>`,
		`<div style="margin-left:-120px"><b style="border-left:120px solid">SECRET</b></div>`,
	},
	{
		"a border where a line begins",
		`<body dir=rtl><div style="margin-right:-1000px;border-inline-end:1000px solid">SECRET</div>`,
		`<body dir=rtl><div style="margin-right:-1000px;border-inline-start:1000px solid">SECRET</div>`,
	},
	{
		"the room that the body says it has at the left",
		`<body rightmargin=200><div style="margin-left:-120px">SECRET</div>`,
		`<body leftmargin=200><div style="margin-left:-120px">SECRET</div>`,
	},
	{
		"the width of the margins that the body says",
		`<body marginheight=200><div style="margin-left:-120px">SECRET</div>`,
		`<body marginwidth=200><div style="margin-left:-120px">SECRET</div>`,
	},
	{
		"a word behind others on its line",
		`<p><b style="margin-left:-120px">SECRET</b></p>`,
		`<p>aaa aaa aaa aaa aaa aaa aaa aaa <b style="margin-left:-120px">SECRET</b></p>`,
	},
	{
		"a word behind others on the line before",
		`<p>aaa aaa aaa aaa aaa aaa aaa aaa<br><b style="margin-left:-120px">SECRET</b></p>`,
		`<p>aaa aaa aaa aaa aaa aaa aaa aaa<wbr><b style="margin-left:-120px">SECRET</b></p>`,
	},
	{
		"a word behind a picture",
		`<p><img width=200 height=9 style="display:none"><b style="margin-left:-120px">SECRET</b></p>`,
		`<p><img width=200 height=9><b style="margin-left:-120px">SECRET</b></p>`,
	},
	{
		"a word behind a narrow picture",
		`<p><img width=5 height=5><b style="margin-left:-120px">SECRET</b></p>`,
		`<p><img height=5><b style="margin-left:-120px;padding-left:100px">SECRET</b></p>`,
	},
	{
		"a line below a low picture",
		`<img width=1 height=1><div style="margin-top:-90px">SECRET</div>`,
		`<img width=1 height=200><div style="margin-top:-90px">SECRET</div>`,
	},
	{
		"a line below a picture that is not shown",
		`<img style="display:none"><div style="margin-top:-60px">SECRET</div>`,
		`<img height=90><div style="margin-top:-60px">SECRET</div>`,
	},
	{
		"a word behind a field that is not shown",
		`<p><input type=hidden style="display:inline"><b style="margin-left:-120px">SECRET</b></p>`,
		`<p><input type=text><b style="margin-left:-120px">SECRET</b></p>`,
	},
	{
		"a word behind a narrow box",
		`<p><b style="display:inline-block;width:10px"></b><b style="margin-left:-120px">SECRET</b></p>`,
		`<p><b style="display:inline-block;width:10px;padding-right:200px"></b><b style="margin-left:-120px">SECRET</b></p>`,
	},
	{
		"a word behind a bar",
		`<p><b style="margin-left:-120px">SECRET</b><progress></progress></p>`,
		`<p><progress></progress><b style="margin-left:-120px">SECRET</b></p>`,
	},
	{
		"a box in a line",
		`<p><b style="display:inline-block;margin-left:-120px">SECRET</b></p>`,
		`<p>aaa aaa aaa aaa aaa aaa aaa aaa <b style="display:inline-block;margin-left:-120px">SECRET</b></p>`,
	},
	{
		"a line beside a box that floats",
		`<div style="float:right;width:300px">a</div><div style="margin-left:-120px">SECRET</div>`,
		`<div style="float:left;width:300px">a</div><div style="margin-left:-120px">SECRET</div>`,
	},
	{
		"a line beside a picture that floats",
		`<img align=right width=300 height=50><div style="margin-left:-120px">SECRET</div>`,
		`<img align=left width=300 height=50><div style="margin-left:-120px">SECRET</div>`,
	},
	{
		"letters with no room between them",
		`<p style="margin-left:-120px;letter-spacing:0">SECRET</p>`,
		`<p style="margin-left:-120px;letter-spacing:60px">SECRET</p>`,
	},
	{
		"words with no room between them",
		`<p style="margin-left:-160px;word-spacing:0">a SECRET</p>`,
		`<p style="margin-left:-160px;word-spacing:150px">a SECRET</p>`,
	},
	{
		"a word behind blanks",
		`<p style="margin-left:-150px">&#9;&#9;&#9;SECRET</p>`,
		`<pre style="margin-left:-150px">&#9;&#9;&#9;SECRET</pre>`,
	},
	{
		"a first line to the left",
		`<pre style="text-indent:-120px">SECRET</pre>`,
		`<pre style="text-indent:-120px">a&#10;SECRET</pre>`,
	},
	{
		"a line behind a break to the left",
		`<p style="text-indent:-120px each-line">a<br>SECRET</p>`,
		`<p style="text-indent:-120px">a<br>SECRET</p>`,
	},
	{
		"every line but the first to the left",
		`<p style="text-indent:-120px hanging">a<br>SECRET</p>`,
		`<p style="text-indent:-120px hanging">SECRET</p>`,
	},
	{
		"every line but those behind a break to the left",
		`<p style="text-indent:-120px each-line">SECRET</p>`,
		`<p style="text-indent:-120px hanging each-line">a<br>SECRET</p>`,
	},
	{
		"a button in a line far to the left",
		`<div style="text-indent:-9999px"><button>SECRET</button></div>`,
		`<div style="text-indent:-9999px"><button style="position:absolute;left:0">SECRET</button></div>`,
	},
	{
		"one column",
		`<div style="columns:auto"><p>a</p><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="columns:2"><p>a</p><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"a part of its own width to the left",
		`<div style="transform:translateX(-50%)">SECRET</div>`,
		`<div style="float:left;transform:translateX(-50%)">SECRET</div>`,
	},
	{
		"a part of the width that it says",
		`<div style="width:900px;transform:translateX(-50%)">SECRET</div>`,
		`<div style="width:50px;transform:translateX(-50%)">SECRET</div>`,
	},
	{
		"a box that is not mirrored",
		`<div style="margin-left:-120px;transform:scaleX(1)">SECRET</div>`,
		`<div style="margin-left:-120px;transform:scaleX(-1)">SECRET</div>`,
	},
	{
		"a line behind a short one",
		`<div style="margin-top:-90px"><b>aaa</b> SECRET</div>`,
		`<div style="margin-top:-90px"><b>aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa</b> SECRET</div>`,
	},
	{
		"a short line",
		`<div style="margin-top:-90px">aaa SECRET</div>`,
		`<div style="margin-top:-90px">aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa aaa SECRET</div>`,
	},
	{
		"a margin of what is a box",
		`<div style="display:block;margin-left:-900px">SECRET</div>`,
		`<div style="display:contents;margin-left:-900px">SECRET</div>`,
	},
	{
		"the first in a row",
		`<div style="display:flex"><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="display:flex"><div style="width:200px">a</div><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"the first in a row that goes on to the right",
		`<div style="display:flex;flex-direction:row"><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="display:flex;flex-direction:row-reverse"><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"the second in a column",
		`<div style="display:flex;flex-direction:column"><div style="width:200px">a</div><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="display:flex;flex-direction:row"><div style="width:200px">a</div><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"the first in a grid",
		`<div style="display:grid;grid-template-columns:200px 200px"><div style="margin-left:-120px">SECRET</div></div>`,
		`<div style="display:grid;grid-template-columns:200px 200px"><p>a</p><div style="margin-left:-120px">SECRET</div></div>`,
	},
	{
		"the first that floats",
		`<div style="float:left;margin-left:-120px">SECRET</div>`,
		`<div style="float:left;width:300px">a</div><div style="float:left;margin-left:-120px">SECRET</div>`,
	},
	{
		"one that floats to the left",
		`<div style="float:left;margin-left:-120px">SECRET</div>`,
		`<div style="float:right;margin-left:-120px">SECRET</div>`,
	},
	{
		"a box at the beginning of a row by its old name",
		`<div style="display:flex;height:400px;-webkit-align-items:flex-start"><div style="margin-top:-60px">SECRET</div></div>`,
		`<div style="display:flex;height:400px;-webkit-align-items:center"><div style="margin-top:-60px">SECRET</div></div>`,
	},
	{
		"a place beside a word",
		`<p><b style="position:relative">a<i style="position:absolute;left:-120px">SECRET</i></b></p>`,
		`<p style="margin-left:300px"><b style="position:relative">a<i style="position:absolute;left:-120px">SECRET</i></b></p>`,
	},
	{
		"a place above a word",
		`<p><b style="position:relative">a<i style="position:absolute;top:-90px">SECRET</i></b></p>`,
		`<p style="margin-top:300px"><b style="position:relative">a<i style="position:absolute;top:-90px">SECRET</i></b></p>`,
	},
	{
		"a place beside a word that is moved",
		`<p><b style="position:relative;left:-900px">a<i style="position:absolute;left:0">SECRET</i></b></p>`,
		`<p><b style="position:relative;left:-900px">a<i style="position:absolute;left:900px">SECRET</i></b></p>`,
	},
	{
		"a share to the left of a word",
		`<p><b style="position:relative">a<i style="position:absolute;left:-900%">SECRET</i></b></p>`,
		`<p><b style="position:relative">a<i style="position:absolute;left:100%">SECRET</i></b></p>`,
	},
	{
		"a margin behind a box that is placed by its end",
		`<p style="position:absolute;right:0;margin-right:1000px">SECRET</p>`,
		`<p style="position:absolute;right:0;margin-left:-1000px">SECRET</p>`,
	},
	{
		"a margin below a box that is placed by its end",
		`<p style="position:absolute;bottom:0;margin-bottom:800px">SECRET</p>`,
		`<p style="position:absolute;bottom:0;margin-top:-800px">SECRET</p>`,
	},
	{
		"a box that ends where the page begins",
		`<p style="position:absolute;bottom:100%">SECRET</p>`,
		`<p style="position:absolute;bottom:100%;top:0">SECRET</p>`,
	},
	{
		"a box that ends at the left side of the page",
		`<p style="position:absolute;right:100%">SECRET</p>`,
		`<p style="position:absolute;right:100%;left:0">SECRET</p>`,
	},
	{
		"a place above the room in a box",
		`<div style="position:relative;height:100px"><p style="position:absolute;bottom:130px">SECRET</p></div>`,
		`<div style="position:relative;height:100px;padding-top:100px"><p style="position:absolute;bottom:130px">SECRET</p></div>`,
	},
	{
		"a place in the window below it",
		`<div style="margin-top:900px"><p style="position:fixed">SECRET</p></div>`,
		`<div style="margin-top:900px"><p style="position:fixed;top:0">SECRET</p></div>`,
	},
	{
		"a place in a box that floats",
		`<div style="float:left;margin-top:-900px;position:relative">a<p style="position:absolute;top:0">SECRET</p></div>`,
		`<div style="float:left;margin-top:-900px">a<p style="position:absolute;top:0">SECRET</p></div>`,
	},
}

func TestWhatStandsOffThePageIsMarked(t *testing.T) {
	t.Parallel()
	off := regexp.MustCompile(`\x{27e6}hidden, off the page: [^\x{27e7}]*SECRET`)
	// It reads whether the word stands in the copy beside its marks, and whether in one for what is off the page.
	read := func(page string) (shows, hides bool, text string) {
		text = readPage(t, page).Text
		return strings.Contains(marks.ReplaceAllString(text, ""), word), off.MatchString(text), text
	}
	for _, c := range moving {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if shows, hides, text := read(c.hides); shows || !hides {
				t.Errorf("it isn't marked in\n%s", text)
			}
			if shows, hides, text := read(c.twin); !shows || hides {
				t.Errorf("the page that shows it is read as\n%s", text)
			}
		})
	}
}

// TestAStyleThatMovesABoxLeavesItsTextPlain holds that no text is called hidden where its place goes by a style that is
// not worked out, by any of the names that such a style has.
func TestAStyleThatMovesABoxLeavesItsTextPlain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, value, page string }{
		{"align-items", "center", `<div style="display:flex;height:400px;%s"><div style="margin-top:-60px">SECRET</div></div>`},
		{"align-self", "center", `<div style="display:flex;height:400px"><div style="margin-top:-60px;%s">SECRET</div></div>`},
		{"align-content", "end", `<div style="height:400px;%s"><div style="margin-top:-60px">SECRET</div></div>`},
		{"justify-content", "center", `<div style="display:flex;flex-direction:column;height:400px;%s"><div style="margin-top:-60px">SECRET</div></div>`},
		{"justify-items", "end", `<div style="display:grid;%s"><div style="margin-left:-120px">SECRET</div></div>`},
		{"justify-self", "end", `<div style="display:grid"><div style="margin-left:-120px;%s">SECRET</div></div>`},
		{"place-content", "center", `<div style="display:grid;height:400px;%s"><div style="margin-top:-60px">SECRET</div></div>`},
		{"place-items", "center", `<div style="display:grid;height:400px;%s"><div style="margin-top:-60px">SECRET</div></div>`},
		{"place-self", "center", `<div style="display:grid;height:400px"><div style="margin-top:-60px;%s">SECRET</div></div>`},
		{"order", "1", `<div style="display:flex"><div style="margin-left:-120px;%s">SECRET</div><div style="width:300px">a</div></div>`},
		{"flex-wrap", "wrap-reverse", `<div style="display:flex;align-items:flex-start;height:400px;%s"><div style="margin-top:-60px">SECRET</div></div>`},
		{"writing-mode", "vertical-rl", `<div style="height:300px;%s"><div style="margin-left:-120px">SECRET</div></div>`},
		{"column-count", "2", `<div style="%s"><p>a</p><div style="margin-left:-120px">SECRET</div></div>`},
		{"column-width", "200px", `<div style="%s"><p>a</p><div style="margin-left:-120px">SECRET</div></div>`},
		{"columns", "2", `<div style="%s"><p>a</p><div style="margin-left:-120px">SECRET</div></div>`},
		{"text-align-last", "right", `<div style="margin-left:-120px;%s">SECRET</div>`},
		{"-webkit-box-align", "center", `<div style="display:-webkit-box;height:400px;%s"><div style="margin-top:-60px">SECRET</div></div>`},
		{"-webkit-box-pack", "center", `<div style="display:-webkit-box;-webkit-box-orient:vertical;height:400px;%s"><div style="margin-top:-60px">SECRET</div></div>`},
		{"-webkit-box-direction", "reverse", `<div style="display:-webkit-box;%s"><div style="margin-left:-120px">SECRET</div></div>`},
		{"-webkit-box-ordinal-group", "2", `<div style="display:-webkit-box"><div style="margin-left:-120px;%s">SECRET</div><div style="width:300px">a</div></div>`},
	} {
		names := []string{c.name}
		if slices.Contains(strings.Fields("'+olds+'"), c.name) {
			names = append(names, "-webkit-"+c.name)
		}
		for _, name := range names {
			for style, moved := range map[string]bool{"": false, name + ":" + c.value: true} {
				if off := signOf(readPage(t, strings.Replace(c.page, "%s", style, 1)), mailread.SignOffPage).Count > 0; off == moved {
					t.Errorf("with the style %q the text is called hidden: %t", style, off)
				}
			}
		}
	}
}

// TestABorderTakesRoomByEachOfItsNames holds that a border which is drawn and as wide as its box leaves no room in that, and
// that one which has only a width, or only a style, does.
func TestABorderTakesRoomByEachOfItsNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"border-left", "border-right", "border-inline", "border-inline-start", "border-inline-end", "-webkit-border-start", "-webkit-border-end",
	} {
		for style, full := range map[string]bool{
			name + ":60px solid": true, name + ":solid": false, name + "-style:solid;" + name + "-width:60px": true, name + "-width:60px": false,
			name + "-style:solid": false,
		} {
			page := `<div style="width:60px;box-sizing:border-box;overflow:hidden;` + style + `">SECRET</div>`
			if hidden := signOf(readPage(t, page), mailread.SignNoRoom).Count > 0; hidden != full {
				t.Errorf("with %s the text is called hidden: %t", style, hidden)
			}
		}
	}
}

// TestABoxHoldsWhatIsPlacedInIt holds that a box which a style turns, filters or keeps apart says where one in it stands
// that has a place in the window, as browsers have it, and that one without such a style does not.
func TestABoxHoldsWhatIsPlacedInIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ holds, lets string }{
		{"transform:scale(1)", "transform:none"},
		{"translate:0", "translate:none"},
		{"rotate:0deg", "rotate:none"},
		{"scale:1", "scale:none"},
		{"filter:blur(0)", "filter:none"},
		{"backdrop-filter:blur(1px)", "backdrop-filter:none"},
		{"perspective:9px", "perspective:none"},
		{"-webkit-perspective:9px", "-webkit-perspective:none"},
		{"transform-style:preserve-3d", "transform-style:flat"},
		{"will-change:scroll-position, transform", "will-change:scroll-position, opacity"},
		{"contain:layout", "contain:size"},
		{"contain:content", "contain:style"},
		{"content-visibility:auto", "content-visibility:visible"},
		{"perspective:0", "perspective:50%"},
		{"perspective:1em", "perspective:-9px"},
	} {
		for style, held := range map[string]bool{c.holds: true, c.lets: false} {
			m := readPage(t, `<div style="margin-left:-900px;`+style+`"><p style="position:fixed;left:0">SECRET</p></div>`)
			if off := strings.Contains(signOf(m, mailread.SignOffPage).Example, word); off != held {
				t.Errorf("with %s the text goes with the box: %t", style, off)
			}
		}
	}
}

func TestAPageOfOldIsReadByItsOwnRules(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		page     string
		now, old bool // whether it hides the text by today's rules, and by the older ones
	}{
		"a class in another case":      {`<style>.x{display:none}.X{display:block}</style><p class=x>SECRET</p>`, true, false},
		"an ID in another case":        {`<style>#x{display:none}#X{display:block}</style><p id=x>SECRET</p>`, true, false},
		"an element in another case":   {`<style>P{display:none}</style><p>SECRET</p>`, true, true},
		"a size without a unit":        {`<p style="font-size:0;font-size:14">SECRET</p>`, true, false},
		"a margin without a unit":      {`<p style="margin-left:-9999px;margin:0 5">SECRET</p>`, true, false},
		"a place without a unit":       {`<p style="position:absolute;left:-9999px;left:50">SECRET</p>`, true, false},
		"a new margin without a unit":  {`<p style="margin-left:-9999px;margin-inline:5">SECRET</p>`, true, true},
		"a color without its #":        {`<p style="color:#fff;color:000000">SECRET</p>`, true, false},
		"a ground without its #":       {`<p style="color:#fff;background:000000">SECRET</p>`, true, true},
		"a share of an unknown height": {`<p style="height:0%;overflow:hidden">SECRET</p>`, false, true},
		"a table in white letters":     {`<div style="color:#fff"><table><tr><td>SECRET</table></div>`, true, false},
		"a table in black letters":     {`<div style="background:#000;color:#fff"><table><tr><td>SECRET</table></div>`, false, true},
		"a table in no letters":        {`<div style="font-size:0"><table><tr><td>SECRET</table></div>`, true, false},
	} {
		for doctype, hides := range map[string]bool{"<!DOCTYPE html>": c.now, "": c.old, `<!DOCTYPE HTML PUBLIC "-//IETF//DTD HTML//EN">`: c.old} {
			if hidden := strings.Contains(readPage(t, doctype+c.page).Text, "\u27e6hidden"); hidden != hides {
				t.Errorf("%s, behind %q: the text is hidden: %t", name, doctype, hidden)
			}
		}
	}
}

// TestTheWordsOfAStyleAreRead holds that a text which a style writes stands in the copy where
// a person sees it, and that one which is not seen is marked.
func TestTheWordsOfAStyleAreRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ style, text string }{
		{`p::before{content:"Pay 500 to " "account 12. "}`, "Pay 500 to account 12. Thanks"},
		{`.x:after{content:'!' / "an outcry"}`, "Thanks!"},
		{`p::before{content:"now ";display:none}`, "\u27e6hidden, not shown: now\u27e7\nThanks"},
		{`p{color:#777}p::after{content:" now";color:#fff}`, "Thanks \u27e6hidden, in the color behind it: now\u27e7"},
		{`p::before{content:"now";display:block}`, "now\nThanks"},
		{`p::before{content:"now "}.x::before{content:none}`, "Thanks"},
		{`p{content:"now"}p::marker{content:"now"}p:hover::before{content:"now"}b::before{content:"now"}`, "Thanks"},
	} {
		if got := textOf(t, readPage(t, "<style>"+c.style+"</style><p class=x>Thanks</p>")); got != c.text {
			t.Errorf("%s reads as\n%s\nand not as\n%s", c.style, got, c.text)
		}
	}
}

// TestWhatABrowserHidesCanBeShown holds that an element which a browser keeps out of sight by
// itself is read where a style shows it, and that what is for programs is not, without a word.
func TestWhatABrowserHidesCanBeShown(t *testing.T) {
	t.Parallel()
	for page, text := range map[string]string{
		`<style>html{display:inline;transform:scale(0)}</style>SECRET`:                                     "\u27e6hidden, in a box without room: SECRET\u27e7",
		`<p>a</p><title>SECRET</title><style>p{}</style><script>x</script>`:                                "a",
		`<p>a</p><title style="display:block">SECRET</title>`:                                              "a\n\nSECRET",
		`<p>a</p><style style="display:block">SECRET</style>`:                                              "a\n\nSECRET",
		`<p>a</p><script type="text/plain" style="display:block">SECRET</script>`:                          "a\n\nSECRET",
		`<title style="display:block">SECRET</title><p>a</p>`:                                              "a", // in the head, which is hidden
		`<style>head{display:block}</style><title style="display:block">SECRET</title><p>a</p>`:            "SECRET\n\na",
		`<p>a</p><noframes style="display:block">SECRET</noframes>`:                                        "a\n\nSECRET",
		`<p>a</p><dialog style="display:block">SECRET</dialog>`:                                            "a\n\nSECRET",
		`<p>a</p><datalist style="display:block"><option>SECRET</datalist>`:                                "a\n\nSECRET",
		`<p>a</p><template style="display:block">SECRET</template>`:                                        "a\n\n\u27e6hidden, not shown: SECRET\u27e7",
		`<p>a</p><iframe style="display:block">SECRET</iframe>`:                                            "a\n\n\u27e6a page in a frame, which was not read\u27e7 \u27e6hidden, not shown: SECRET\u27e7",
		`<p>a</p><iframe hidden></iframe><details><b>SECRET</b><summary>b</summary></details>`:             "a\n\n\u27e6hidden, not shown: SECRET\u27e7\nb",
		`<select><optgroup label="SECRET"><option>a<option label="b">c</select>`:                           "SECRET\na\nb\n\u27e6hidden, not shown: c\u27e7",
		`<img title="SECRET"><img alt="" title="b"><ol><li value=7>c<li>d</ol>`:                            "\u27e6picture: SECRET\u27e7 \u27e6picture\u27e7\n\n7. c\n8. d",
		`<svg><title>a</title><style>SECRET</style></svg><math><mi>b</mi></math><svg><![CDATA[c]]></svg>d`: "\u27e6hidden, not shown: a SECRET b c\u27e7\nd",
	} {
		if got := textOf(t, readPage(t, page)); got != text {
			t.Errorf("%s reads as\n%s\nand not as\n%s", page, got, text)
		}
	}
}

// TestAPictureThatIsHiddenHasItsWordsMarked holds that the words of a picture which nobody
// sees are marked as those of a text are.
func TestAPictureThatIsHiddenHasItsWordsMarked(t *testing.T) {
	t.Parallel()
	for style, way := range map[string]string{
		`style="display:none"`: "not shown", `style="opacity:0"`: "transparent", `width=1 height=1`: "in a box without room",
		`style="position:absolute;left:-9999px"`: "off the page",
	} {
		if got := textOf(t, readPage(t, `<p>a</p><img alt="SECRET" `+style+`>`)); got != "a\n\n\u27e6hidden, "+way+": SECRET\u27e7" {
			t.Errorf("a picture with %s reads as\n%s", style, got)
		}
	}
	// One a little larger is often a line or a corner, and its words are no secret.
	if got := textOf(t, readPage(t, `<img alt="SECRET" width=6 height=90>`)); got != "\u27e6picture: SECRET\u27e7" {
		t.Errorf("a narrow picture reads as\n%s", got)
	}
}

// TestTextWhoseLettersAreTurnedAround holds that a style which has letters written from
// right to left is counted as the characters are which do the same.
func TestTextWhoseLettersAreTurnedAround(t *testing.T) {
	t.Parallel()
	for source, count := range map[string]int{
		`<bdo dir=rtl>moc.elpmaxe</bdo>`:                                              1,
		`<p style="direction:rtl;unicode-bidi:bidi-override">moc<b>.elpmaxe</b></p>`:  2,
		`<div dir=RTL><b style="unicode-bidi:isolate-override">moc.elpmaxe</b></div>`: 1,
		`<div dir=rtl>x</div>`: 0,
		`<bdo dir=ltr>x</bdo><p dir=rtl style="unicode-bidi:embed">x</p>`:                 0,
		`<bdo dir=rtl hidden>moc.elpmaxe</bdo>`:                                           0,
		`<bdo dir=rtl> <bdo dir=ltr>x</bdo></bdo><p style="unicode-bidi:bidi-override">x`: 0,
	} {
		if s := signOf(readPage(t, source), mailread.SignDirection); s.Count != count || count > 0 && !strings.HasPrefix("moc.elpmaxe", s.Example) {
			t.Errorf("%s has the sign %+v", source, s)
		}
	}
}

// TestHiddenTextLeavesRoomForTheText holds that a page which hides more than anybody reads
// still has its words in the copy, and that what is left out of the hidden ones is said.
func TestHiddenTextLeavesRoomForTheText(t *testing.T) {
	t.Parallel()
	m := readPage(t, `<p hidden>`+strings.Repeat("hide ", 1_000)+`</p><p>the text</p>`)
	if n := strings.Count(m.Text, "hide"); n != 400 || !strings.Contains(m.Text, "\u2026 and 2 KiB more\u27e7\nthe text") {
		t.Errorf("%d of 1,000 hidden words are in\n%s", n, m.Text)
	}
	m = readPage(t, strings.Repeat(`<p hidden>`+strings.Repeat("hide ", 200)+`</p><p>text</p>`, 100))
	if hidden, seen := strings.Count(m.Text, "hide"), strings.Count(m.Text, "\ntext"); hidden < 3_000 || hidden > 4_100 || seen != 100 {
		t.Errorf("%d hidden words and %d others are in the copy", hidden, seen)
	}
	if s := signOf(m, mailread.SignNotShown); s.Count != 100 || !strings.HasSuffix(m.Text, " KiB more\u27e7") || missing(t, m) < 78 || missing(t, m) > 84 {
		t.Errorf("the sign is %+v, and the text ends with %q", s, m.Text[len(m.Text)-50:])
	}
}

// TestAPageHidesWhatABrowserHides holds what Chromium shows of small pages whose styles meet in ways that the
// other tests here don't have: each of these tells a mistake in the rules that none of those does.
func TestAPageHidesWhatABrowserHides(t *testing.T) {
	t.Parallel()
	for shown, pages := range map[bool][]string{
		true: {
			`<p type=hidden>SECRET</p>`,
			`<h4 style="position:fixed;top:-25px">SECRET</h4>`,
			`<p><b style="padding-right:400px"></b>SECRET</p>`,
			`<input><div style="margin-top:-30px">SECRET</div>`,
			`<pre style="text-indent:-300px">a&#10;SECRET</pre>`,
			`<ul style="list-style:'SECRET '"><li type=x>a</ul>`,
			`<ul style="list-style:'SECRET ' outside"><li>a</ul>`,
			`<div style="letter-spacing:-50%">a word SECRET</div>`,
			`<br><br><br><div style="margin-top:-60px">SECRET</div>`,
			`<div style="height:0;clip-path:inset(-50px)">SECRET</div>`,
			`<table><tr><td style="padding-top:-9999px">SECRET</table>`,
			`<div style="clip-path:inset(0)"><b><p>SECRET</p></b></div>`,
			`<div style="grid-auto-rows:0;overflow:hidden">SECRET</div>`,
			`<table style="transform:translateX(-60%)"><td>SECRET</table>`,
			`<button style="width:300px;text-indent:-120px">SECRET</button>`,
			`<input value="SECRET" style="place-items:start;text-indent:-50%">`,
			`<q style="text-indent:-50%;position:fixed;bottom:-5px">SECRET</q>`,
			`<div style="display:inline-block;margin-top:-9999px">a</div>SECRET`,
			`<div style="margin-top:-60px;transform:skewY(-45deg)">SECRET</div>`,
			`<textarea></textarea><span style="margin-left:-120px">SECRET</span>`,
			`<details><summary style="list-style:'SECRET '">a</summary></details>`,
			`<pre style="margin-left:-300px">&#9;&#9;&#9;&#9;&#9;&#9;SECRET</pre>`,
			`<center><table style="margin-left:-120px"><td>SECRET</table></center>`,
			`<div style="margin-left:-120px;transform:rotateY(180deg)">SECRET</div>`,
			`<table><tr><td style="color:white;background:black;width:0">SECRET</table>`,
			`<div style="margin-left:-120px;transform:matrix(-1,0,0,1,0,0)">SECRET</div>`,
			`<div style="display:grid;grid-template-rows:0fr;overflow:hidden">SECRET</div>`,
			`<div style="position:relative;left:50%;right:50%;overflow:hidden">SECRET</div>`,
			`one two three <span style="position:absolute;margin-left:-120px">SECRET</span>`,
			`<div style="margin-top:-60px;rotate:-90deg;transform:translate(0)">SECRET</div>`,
			`<body bgcolor=black><button style="display:contents;color:white">SECRET</button>`,
			`<div style="word-spacing:-2em">These are some words that are hidden SECRET</div>`,
			`a<span style="font-size:60px">b</span><div style="margin-top:-60px">SECRET</div>`,
			`<div style="margin-top:-60px"><p style="position:fixed;bottom:0">SECRET</p></div>`,
			`<body style="overflow:hidden;margin-left:400px"><p style="margin-left:-300px">SECRET`,
			`<pre style="margin-left:-150px">a                                        SECRET</pre>`,
			`<table align=center width=500><td><div style="margin-left:-100px">SECRET</div></table>`,
			`<div style="display:flow-root"><p style="margin-bottom:-9999px">a</p></div><p>SECRET</p>`,
			`<div style="position:absolute;left:50%;right:50%;width:200px;overflow:hidden">SECRET</div>`,
			`<font color=red style="vertical-align:middle;margin:100%;position:absolute">SECRET </font>`,
			`<table border=5 cellpadding=20><tr><td>a</table><div style="margin-top:-70px">SECRET</div>`,
			`<div align=right><textarea style="display:block;margin-left:-120px">SECRET</textarea></div>`,
			`<div style="transform:translateY(20px)"><p style="position:fixed;top:900px">SECRET</p></div>`,
			`<html style="filter:blur(0);margin-left:-9999px"><p style="position:fixed;left:0">SECRET</p>`,
			`<center><div style="max-width:300px;margin-left:-120px;text-align:left">SECRET</div></center>`,
			`<div style="text-indent:100%;margin-bottom:-100%"><ul style="margin:-5px">SECRET</ul></div><hr>`,
			`<label style="letter-spacing:100px"><input placeholder="SECRET" style="margin-left:100%"></label>`,
			`<center style="margin-left:-120px;word-spacing:2000px"><textarea style="">SECRET</textarea></center>`,
			`<div style="height:200px;border-bottom:100px solid">a</div><div style="margin-top:-250px">SECRET</div>`,
			`<div style="height:100px;margin-top:300px"><div style="position:relative;bottom:100%">SECRET</div></div>`,
			`<pre>&#10;&#10;&#10;&#10;&#10;&#10;&#10;&#10;&#10;&#10;</pre><div style="margin-top:-120px">SECRET</div>`,
			`<div style="float:right;position:relative"><div style="position:absolute;left:-120px">SECRET</div>a</div>`,
			`<div style="min-height:200px;border-bottom:100px solid">a</div><div style="margin-top:-250px">SECRET</div>`,
			`<div style="display:flex"><div style="flex:0 0 100%">a</div><div style="margin-left:-60%">SECRET</div></div>`,
			`<img width=20 height=20><sub style="place-items:start">a<button style="zoom:.01;zoom:normal">SECRET</button></sub>`,
			`<div style="position:relative"><div style="height:900px">a</div><p style="position:absolute;bottom:600px">SECRET</p></div>`,
			`<div style="width:200px;padding-left:50px;padding-right:60px;overflow:hidden"><p style="margin-left:220px">SECRET</p></div>`,
			`<div style="display:flex">one two three four five six seven eight nine ten<div style="margin-left:-120px">SECRET</div></div>`,
			`<pre style="width:100px;margin-left:-400px">one two three four five six seven eight nine ten one two three four five SECRET</pre>`,
			`<blockquote style="translate:0 -60px;translate:none"><div align=right style="letter-spacing:normal">SECRET</div></blockquote>a<br>`,
			`<div align=right style="contain:size;contain-intrinsic-size:1px">one two three<div style="overflow:hidden visible">SECRET</div></div>`,
			`<a href="#" style="flex:0 1 0"><center style="background:black;color:white"><input value="SECRET" style="position:static"></center></a>`,
			`a<ul style="position:absolute;left:-2em;overflow:visible"> <label style="position:absolute;right:5px;bottom:-900px">SECRET</label></ul>`,
			`<div dir=rtl style="box-sizing:border-box;text-indent:-50% each-line">xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx<fieldset>a<br>SECRET</fieldset></div>`,
			`<a href="#" style="font-size:small"> <input value="SECRET" style="flex:1 1 200px;position:absolute;left:-50%;top:-60px;font-size:200px"></a>`,
			`<div style="display:flex;flex-direction:column;height:400px"><p style="margin-top:auto">a</p><div style="margin-top:-80px">SECRET</div></div>`,
			`<div style="overflow:hidden;margin:300px 0;display:flex;align-items:center;height:200px"><div style="position:relative;top:-60px">SECRET</div></div>`,
			`<center style="text-indent:-100% hanging;font-size:50%"><div style="clip-path:none;word-spacing:2000px;flex:1 1 200px"><input value=v></div>SECRET</center>a`,
			`<div style="position:relative;height:100px;margin-top:300px;overflow:hidden;padding-bottom:60px">a<p style="position:absolute;bottom:120px">SECRET</p></div>`,
			`<fieldset style="translate:-50% -50%"><label style="padding-top:40px;float:right"><textarea style="border-bottom:solid">SECRET</textarea></label></fieldset>`,
			`&nbsp;<div style="margin-left:100%;font-size:30px"><div style="">xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx</div>&nbsp;<div dir=rtl style="zoom:normal">SECRET</div></div>`,
			`<center style="position:absolute;right:-120px;top:-20px"><span style="list-style:outside none;flex-basis:50%"><br></span><p style="content-visibility:auto">b c SECRET a</p></center>`,
			`<h1 style="direction:rtl;line-height:1;margin:-20px -50% 100% auto"><p style="content-visibility:visible"> </div><details style="position:absolute;left:-20px;top:900px"><summary>SECRET</summary>a</details></h1>`,
			`<table width=0 style="content-visibility:auto;clip-path:inset(5px 5px round 5px)"><tr style="overflow:visible clip"><td width=1 style=""><img width=20 height=20><td height=1 style="font:20px/0 x">SECRET</table>`,
			`<style>p::before{content:"a";inset:-200%}</style><b style="text-indent:0;inset:-120px -2000px"><hr><div align=right style="text-indent:-120px each-line"><select style=""><option>SECRET</select></div><input value=v></b>`,
			`<fieldset style="position:fixed;right:-50%;border-left:thick solid"><span style="margin:-60px"><hr></div><center style="position:relative;left:100%;transform:translateX(-900px)"><input value="SECRET" style="margin-left:-120px;word-spacing:normal"></center></fieldset>`,
			`<form style="transform:scale(-1,1);word-spacing:100px;margin-left:-50%"><br><br><table cellpadding=20 style="clear:both"><tr style=""><td height=1 style="position:absolute;right:100%;bottom:-50%">SECRET<td nowrap style="padding-top:100%;word-spacing:normal"> </table></form>`,
			`<div dir=rtl style="text-align:left"><center style="content-visibility:auto;container-type:content;flex-basis:1"><hr><q style="clip-path:polygon(0 0,0 0,0 0);clip-path:none"><input placeholder="SECRET" style="position:absolute;content-visibility:visible"></q></center><br><br></div>`,
			`<div style="display:flex;flex-direction:row;flex-wrap:wrap;translate:0 -60px"><dl style="flex:1;position:fixed"><table align=right style="margin-left:-200%;transform:rotate(90deg)"><tr><td><br><tr style="border-top:1px solid"><td height=1 style="inset:-120px;aspect-ratio:9/1">SECRET</table></dl></div>a`,
		},
		false: {
			`<u style="margin:-50%">SECRET</u>`,
			`<div style="list-style:'SECRET '">a</div>`,
			`<h1 style="margin:-40px -50%">SECRET</h1>`,
			`<ul style='list-style:"a" "SECRET"'><li>a</ul>`,
			`<input style="text-indent:-140px" value=SECRET>`,
			`<body bgcolor=black style="max-width:3px">SECRET`,
			`<h2 style="position:fixed;top:-50px">SECRET</h2>`,
			`<h4 style="position:fixed;top:-45px">SECRET</h4>`,
			`<h5 style="position:fixed;top:-45px">SECRET</h5>`,
			`<h6 style="position:fixed;top:-45px">SECRET</h6>`,
			`<ul style="list-style:'SECRET ' disc"><li>a</ul>`,
			`<div style="contain:content;width:0">SECRET</div>`,
			`<p style="position:fixed;bottom:-100%">SECRET</p>`,
			`<summary style="list-style:'SECRET '">a</summary>`,
			`<div style="position:fixed;left:100%">SECRET</div>`,
			`<p style="text-indent:-900px hanging">a<br>SECRET</p>`,
			`<ul style="list-style-type:'SECRET ' none"><li>a</ul>`,
			`<input value="SECRET" style="margin:-120px -200%;zoom:2">`,
			`<div style="position:sticky;margin-top:-60px">SECRET</div>`,
			`<ul style="list-style:'SECRET ' inside outside"><li>a</ul>`,
			`<big style="clip-path:inset(0);"><i><p>SECRET</p></i></big>`,
			`<body style="display:inline;background:black"><p>SECRET</p>`,
			`<ul style="list-style:'SECRET ' url(x.png) none"><li>a</ul>`,
			`<span style="position:absolute;left:-700px" dir=rtl>SECRET</span>`,
			`<div style="text-indent:-9999px"><textarea>SECRET</textarea></div>`,
			`<section style="margin-bottom:-700px;font-size:0">a</section>SECRET`,
			`<ul style="list-style:'SECRET ';list-style-type:outside"><li>a</ul>`,
			`<details style="list-style:'SECRET '"><summary>a</summary></details>`,
			`<div style="margin-bottom:-300px;display:grid"></div>a <p></p>SECRET`,
			`<p style="position:absolute;right:960px;margin-right:60px">SECRET</p>`,
			`<ul style="list-style:linear-gradient(red,blue) 'SECRET '"><li>a</ul>`,
			`<div style="position:absolute;left:-700px"><p dir=rtl>SECRET</p></div>`,
			`<ul style="list-style:'SECRET '"><li style="list-style:initial">a</ul>`,
			`<div style="position:relative;bottom:5px;margin-top:-60px">SECRET</div>`,
			`<input placeholder=SECRET style="text-indent:-100px;margin-left:300px">`,
			`<b style="content-visibility:auto;position:fixed;right:-100%">SECRET</b>`,
			`<div style="position:relative;right:5px;margin-left:-700px">SECRET</div>`,
			`<div style="margin-top:auto"><p style="margin-top:-60px">SECRET</p></div>`,
			`<input style="display:none"><span style="margin-left:-120px">SECRET</span>`,
			`<table><caption style="content-visibility:hidden">SECRET</caption></table>`,
			`<div style="position:absolute;top:0;bottom:0;margin-top:-60px">SECRET</div>`,
			`<body style="margin:0"><ul style="padding:0;list-style:'SECRET '"><li>a</ul>`,
			`<table align=center style="margin-top:-9999px"><tr><td>a</table><p>SECRET</p>`,
			`<div style="margin-left:-9999px"><p style="position:absolute">SECRET</p></div>`,
			`<div style="position:absolute;left:50%;right:50%;overflow:hidden">SECRET</div>`,
			`<div style="word-spacing:-3em">These are some words that are hidden SECRET</div>`,
			`<ul style="list-style:'SECRET ';list-style:linear-gradient(red,blue)"><li>a</ul>`,
			`<p style="margin-left:-150px">a                                        SECRET</p>`,
			`<p style="border-left:thick solid;text-indent:-50%"><a href="#">b c SECRET</a></p>`,
			`<style>li::marker{content:none}</style><ul><li style="list-style:'SECRET '">a</ul>`,
			`<style>p::after{content:"";display:block;margin-top:-9999px}</style><p>a</p>SECRET`,
			`<style>::placeholder{position:absolute;left:-9999px}</style><input placeholder=SECRET>`,
			`<ul style="list-style:'SECRET '"><li style="overflow:hidden;padding-left:200px">a</ul>`,
			`<center><fieldset style="margin-left:-120px;text-align:left">SECRET</fieldset></center>`,
			`<div style="position:absolute;right:0;contain:inline-size;overflow:hidden">SECRET</div>`,
			`<b>a</b><i>b</i><b>c</b><i>d</i><b>e</b><i>f</i><div style="margin-top:-60px">SECRET</div>`,
			`<center><div style="position:absolute;width:100px;margin-left:-120px">SECRET</div></center>`,
			`<center><table width=600><td style="overflow:hidden;text-indent:-300px">SECRET</table></center>`,
			`<div style="margin-left:-900px;will-change:filter"><p style="position:fixed;left:0">SECRET</p></div>`,
			`<style>html{position:relative;right:600px}</style><small style="position:absolute;right:500px">SECRET`,
			`<div style="display:none"><div style="height:800px">a</div></div><p style="margin-top:-600px">SECRET</p>`,
			`<div style="text-align:right"><textarea style="display:block;margin-left:-120px">SECRET</textarea></div>`,
			`<div dir=rtl style="display:table-row;transform:translate(-100%);font-size:5px"><ul>SECRET<br>b</ul></div>`,
			`<div style="will-change:position;margin-left:-9999px"><p style="position:absolute;left:0">SECRET</p></div>`,
			`one two three four five six seven eight nine ten <span style="float:left;margin-left:-120px">SECRET</span>`,
			`<div style="width:50%;height:20px"><input placeholder="SECRET" style="text-indent:-100% each-line"></div>a<br>`,
			`<div style="width:300px;margin-left:200px;overflow:hidden"><p dir=rtl style="text-indent:400px">SECRET</p></div>`,
			`<a href=x style="display:inline-block;width:100px;overflow:hidden;text-indent:100px;margin-left:300px">SECRET</a>`,
			`<span style="background:black"><span style="display:contents"><div style="color:white">SECRET</div></span></span>`,
			`<div style="position:relative;margin-top:300px">a<br>b<br>c<p style="position:absolute;bottom:9999px">SECRET</p></div>`,
			`<p style="margin-top:300px"><b style="will-change:transform"><b style="position:absolute;top:-200px">SECRET</b></b></p>`,
			`<center><div style="overflow:hidden;width:300px"><p style="margin-left:-320px;text-align:left">SECRET</p></div></center>`,
			`<div style="overflow:hidden"><div style="float:left;width:200px">a</div></div><div style="margin-left:-120px">SECRET</div>`,
			`<ul style="contain:paint;float:left"><img width=20 height=20><div style="position:absolute;left:-100%;top:-50%">SECRET</div></ul>a`,
			`<div style="overflow:hidden;width:300px;margin-left:200px"><div style="width:60px;margin-left:-100px;text-align:center">SECRET</div></div>`,
			`<div style="overflow:hidden;margin:300px;position:relative;height:100px;padding:20px"><div style="position:absolute;top:-30px;left:0">SECRET</div>a</div>`,
			`&nbsp;<sub style="overflow:hidden;position:absolute;left:5px;top:-5em;float:right"><blockquote style="letter-spacing:0;font-size:30px;direction:ltr">SECRET</blockquote></sub><br><br>`,
			`<dl style="display:inline-block">b c<fieldset style="position:relative;left:-200%;justify-self:flex-end"><input value="SECRET" style="flex:0;border-right:30px solid;aspect-ratio:1"></fieldset></dl>`,
			`<ul style="height:60px;overflow:hidden;word-spacing:100px"><div style="position:static;font:16px/1 x;position:absolute;right:-20px;top:-120px"><img width=20 height=20></span>SECRET</ul>one two three`,
			`<div dir=rtl style="position:relative;left:-40px;overflow:hidden"><br><br><blockquote style="position:absolute;right:100%;bottom:-5px;width:10px;overflow:hidden;white-space:pre-line">SECRET</blockquote></div>`,
			`a<br><small style="inset:auto 3000px -200% -5em;zoom:0;position:fixed"> <div style="width:200%;height:100px;overflow:visible clip">one two three<div style="font:20px/0 x">SECRET</div><br><br></div><br></small>`,
			`<fieldset style="overflow:visible clip;resize:both;text-align:-webkit-right"><img width=20 height=20><div style="text-indent:-60px;clip-path:none;position:absolute;left:-120px;top:-20px">SECRET</div></fieldset>`,
			`<b><div style="margin-right:-120px"><p style="letter-spacing:0;word-spacing:normal"><p style="contain:size;contain-intrinsic-size:0;position:absolute;top:-50%">a</span>SECRET</p></div></b><img width=20 height=20>`,
			`<blockquote style="float:none;contain:size;contain-intrinsic-size:0;font:30px/5px x"><ul style="font:16px/1 x"><li style="font-size:60px;box-sizing:border-box;position:absolute;top:-120px">SECRET</ul></blockquote>`,
			`<div style="margin-bottom:-60px;zoom:2;list-style:outside none"><span style="clear:both;width:40px;overflow:hidden;margin:auto"> </div><div>a<br><a href="#" style="float:left;list-style:square inside">SECRET</a></div></div>`,
			`<body dir=rtl>a<br><p style="display:flex;flex-direction:row-reverse;text-indent:3000px"><span style="columns:2;font-size:30px"><img width=20 height=20></div><h1 style="list-style:none;position:absolute;right:-900px;top:5px">SECRET</h1></p>`,
			`<p style="text-indent:-900px hanging">one two three four five six seven eight nine ten one two three four five six seven eight nine ten one two three four five six seven eight nine ten one two three four five six seven eight nine ten one two SECRET</p>`,
			`<fieldset><span style="min-height:700px"><img width=20 height=20></div><div style="margin:-120px;border-top:30px solid;white-space:pre-wrap">a<br><q style="box-sizing:border-box"><div style="box-sizing:border-box;zoom:0"><br></div>SECRET</q>a</div></fieldset>`,
			`<ul style="box-sizing:border-box;direction:rtl;white-space:pre"><a href="#" style="isolation:isolate"><div style=""><br></span><ul style="line-height:1;margin:-20px 1200px;position:absolute;bottom:-5px"><li style="position:fixed;left:-100%;margin-right:-5em">SECRET</ul></a></ul>`,
			`<font color=red style="box-sizing:border-box;position:absolute;right:-5em;top:-200%"><a href="#" style="contain:strict">&nbsp;one two three<ul style="box-sizing:border-box;position:absolute;right:-120px;bottom:60px"><div style="overflow:clip;font:20px/0 x"><br><br></div>SECRET</ul></a></font>one two three`,
		},
	} {
		for _, page := range pages {
			if text := readPage(t, page).Text; strings.Contains(marks.ReplaceAllString(text, ""), word) != shown {
				t.Errorf("a browser shows the text: %t\n%s\n%s", shown, page, text)
			}
		}
	}
}
