package mailread_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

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
			if line := "\n" + word; !strings.Contains(m.Text, line) {
				t.Errorf("the page that shows it is read as\n%s", m.Text)
			}
		})
	}
}

// TestAPageOfOldIsReadByItsOwnRules holds what a <!doctype> changes: the case of classes and
// IDs, lengths without a unit, colors without their #, shares of a height that is not
// known, and what a table takes from around it.
// moving are the ways of a box to take off the page what comes after it, each beside a page that is like it and shows
// the text there.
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
}

func TestABoxTakesWhatComesAfterItOffThePage(t *testing.T) {
	t.Parallel()
	marks := regexp.MustCompile(`\x{27e6}[^\x{27e7}]*\x{27e7}`)
	// It reads whether the word stands in the copy beside its marks, and whether in one for what is off the page.
	read := func(page string) (shows, hides bool, text string) {
		m := readPage(t, page)
		return strings.Contains(marks.ReplaceAllString(m.Text, ""), word), strings.Contains(signOf(m, mailread.SignOffPage).Example, word), m.Text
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
