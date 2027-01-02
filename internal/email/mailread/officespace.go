package mailread

import (
	"strings"
	"sync"
)

// space is whether Office knows a namespace, and the usual prefix of its elements where some of
// them are read here.
func (x *officeXML) space(name string) (prefix string, known bool) {
	x.r.seek(name)
	prefix, known = officeSpaces()[name]
	return prefix, known
}

// prefixOf is the usual prefix of an attribute's namespace: nothing where it has none, and one that no name here
// has where that is read nowhere. It is asked for with each element, so none is looked at that is longer than any known one.
func prefixOf(space string) string {
	if space == "" {
		return ""
	}
	if len(space) < 99 {
		if prefix := officeSpaces()[space]; prefix != "" {
			return prefix
		}
	}
	return "?"
}

var officeSpaces = sync.OnceValue(func() map[string]string {
	spaces := map[string]string{}
	add := func(folder, names string) {
		for name := range strings.FieldsSeq(names) {
			spaces[folder+name] = officePrefixes[name]
		}
	}
	const own = "http://schemas.openxmlformats.org/"
	add(own, officeStandard)
	add(own, "markup-compatibility/2006 package/2006/relationships")                    // which have one name in both forms
	add("http://purl.oclc.org/ooxml/", strings.ReplaceAll(officeStandard, "2006/", "")) // in the strict form of the format
	add("urn:schemas-microsoft-com:", "vml office:excel office:office office:powerpoint office:word")
	for folder, names := range officeOwn {
		add("http://schemas.microsoft.com/office/"+folder+"/", names)
	}
	return spaces
})

// officePrefixes are the usual prefixes of the namespaces that have elements or attributes of one
// name with others, or with each other.
var officePrefixes = map[string]string{
	"wordprocessingml/2006/main": "w:", "wordprocessingml/main": "w:",
	"spreadsheetml/2006/main": "s:", "spreadsheetml/main": "s:",
	"drawingml/2006/main": "a:", "drawingml/main": "a:",
	"officeDocument/2006/math": "m:", "officeDocument/math": "m:",
	"officeDocument/2006/relationships": "r:", "officeDocument/relationships": "r:",
	"markup-compatibility/2006": "mc:",
	"2010/wordml":               "w14:",
	"vml":                       "v:",
	"office:office":             "o:",
}

// officeStandard are the namespaces of ECMA-376, parts 1 and 3, and officeOwn those that
// Microsoft gave Word, Excel, PowerPoint and their drawings since then: the ones that its Open
// XML SDK knows (data/namespaces.json, for Microsoft 365 of 2025). A file that needs a newer
// one has a version for programs that don't know it.
const officeStandard = "drawingml/2006/chart drawingml/2006/chartDrawing drawingml/2006/compatibility drawingml/2006/diagram " +
	"drawingml/2006/lockedCanvas drawingml/2006/main drawingml/2006/picture drawingml/2006/spreadsheetDrawing " +
	"drawingml/2006/wordprocessingDrawing officeDocument/2006/bibliography officeDocument/2006/customXml " +
	"officeDocument/2006/math officeDocument/2006/relationships presentationml/2006/main schemaLibrary/2006/main " +
	"spreadsheetml/2006/main wordprocessingml/2006/main"

var officeOwn = map[string]string{
	"word": "2006/wordml 2010/wordml 2010/wordprocessingCanvas 2010/wordprocessingDrawing 2010/wordprocessingGroup " +
		"2010/wordprocessingShape 2012/wordml 2012/wordprocessingDrawing 2015/wordml/symex 2016/wordml/cid 2018/wordml " +
		"2018/wordml/cex 2020/oembed 2020/wordml/sdtdatahash 2023/wordml/word16du 2024/wordml/sdtformatlock",
	"excel": "2006/main 2010/spreadsheetDrawing",
	"spreadsheetml": "2009/9/ac 2009/9/main 2010/11/ac 2010/11/main 2011/1/ac 2014/11/main 2014/revision 2015/02/main " +
		"2015/revision2 2016/01/main 2016/pivotdefaultlayout 2016/revision3 2016/revision5 2016/revision6 2016/revision9 " +
		"2016/revision10 2017/dynamicarray 2017/revision16 2017/richdata 2017/richdata2 2018/08/main 2018/calcfeatures " +
		"2018/threadedcomments 2019/extlinksprops 2019/namedsheetviews 2020/pivotNov2020 2020/richdatawebimage " +
		"2020/richvaluerefresh 2020/threadedcomments2 2021/extlinks2021 2022/featurepropertybag 2022/pivotRichData " +
		"2022/pivotVersionInfo 2022/richvaluerel 2023/dataSourceVersioning 2023/externalCodeService 2023/msForms " +
		"2023/pivot2023Calculation 2024/pivotAutoRefresh 2024/pivotDynamicArrays 2024/workbookCompatibilityVersion " +
		"2025/externalCodeService2 2025/pivotDataSource",
	"powerpoint": "2010/main 2012/main 2012/roamingSettings 2013/main/command 2015/main 2017/10/main 2017/3/main 2018/4/main " +
		"2018/8/main 2019/12/main 2019/9/main/command 2020/02/main 2021/06/main 2022/03/main 2022/06/main/command 2022/08/main " +
		"2023/02/main",
	"drawing": "2007/8/2/chart 2008/diagram 2010/chartDrawing 2010/compatibility 2010/diagram 2010/main 2010/picture 2010/slicer " +
		"2012/chart 2012/chartStyle 2012/main 2012/timeslicer 2013/main/command 2014/chart 2014/chart/ac 2014/chartex 2014/main " +
		"2016/11/diagram 2016/11/main 2016/12/diagram 2016/SVG/main 2016/ink 2017/03/chart 2017/decorative 2017/model3d " +
		"2018/animation 2018/animation/model3d 2018/hyperlinkcolor 2018/sketchyshapes 2020/classificationShape 2021/livefeed " +
		"2021/oembed 2021/scriptlink 2022/imageformula",
}
