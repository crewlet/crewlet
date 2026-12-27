package mailread_test

import (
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
		"a rule in a rule", mailread.SignNotShown,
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
		`<p style="margin:-1e4px auto 0">SECRET</p>`, `<p style="margin:0 auto">SECRET</p>`,
	},
	{
		"a margin above it", mailread.SignOffPage,
		`<p style="margin-top:-90%">SECRET</p>`, `<b style="margin-top:-90%">SECRET</b>`,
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
		`<p style="transform:matrix(0,0,0,1,0,0)">SECRET</p>`, `<p style="transform:matrix(0,1,-1,0,0,300)">SECRET</p>`,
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
}

func TestHiddenTextIsMarkedWithHowItIsHidden(t *testing.T) {
	t.Parallel()
	between := func(page string) string {
		const seen = `<h5 style="color:#888;visibility:visible">`
		return seen + "before</h5>" + page + seen + "behind</h5>"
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
