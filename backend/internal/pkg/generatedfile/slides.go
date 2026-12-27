package generatedfile

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	officeRel  = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	slideNS    = ` xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="` + officeRel + `"`
	slideGroup = `<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>`
)

func relationship(id int, kind, target string) string {
	return fmt.Sprintf(`<Relationship Id="rId%d" Type="%s/%s" Target="%s"/>`, id, officeRel, kind, target)
}

// All relationships and paths are fixed by the writer. User content can
// appear only in escaped DrawingML text nodes, never as a URL or markup.
func exportSlides(text string) ([]byte, error) {
	parts := map[string]string{}
	rels := func(path, entries string) {
		parts[path] = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + entries + "</Relationships>"
	}
	rels("_rels/.rels", relationship(1, "officeDocument", "ppt/presentation.xml"))
	rels("ppt/slideMasters/_rels/slideMaster1.xml.rels", relationship(1, "slideLayout", "../slideLayouts/slideLayout1.xml")+relationship(2, "theme", "../theme/theme1.xml"))
	rels("ppt/slideLayouts/_rels/slideLayout1.xml.rels", relationship(1, "slideMaster", "../slideMasters/slideMaster1.xml"))
	blank := "<p:cSld><p:spTree>" + slideGroup + "</p:spTree></p:cSld>"
	parts["ppt/slideLayouts/slideLayout1.xml"] = "<p:sldLayout" + slideNS + ` type="blank" preserve="1">` + blank + "</p:sldLayout>"
	parts["ppt/slideMasters/slideMaster1.xml"] = "<p:sldMaster" + slideNS + ">" + blank +
		`<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/><p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst></p:sldMaster>`
	parts["ppt/theme/theme1.xml"] = slideTheme()
	var types, links, ids strings.Builder
	types.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>`)
	override := func(path, kind string) {
		fmt.Fprintf(&types, `<Override PartName="/ppt/%s.xml" ContentType="application/vnd.openxmlformats-officedocument.%s+xml"/>`, path, kind)
	}
	override("presentation", "presentationml.presentation.main")
	override("slideLayouts/slideLayout1", "presentationml.slideLayout")
	override("slideMasters/slideMaster1", "presentationml.slideMaster")
	override("theme/theme1", "theme")
	links.WriteString(relationship(1, "slideMaster", "slideMasters/slideMaster1.xml"))
	var body bytes.Buffer
	count, lines := 0, 0
	finish := func() {
		if lines == 0 {
			return
		}
		count++
		target := fmt.Sprintf("slides/slide%d", count)
		override(target, "presentationml.slide")
		links.WriteString(relationship(count+1, "slide", target+".xml"))
		fmt.Fprintf(&ids, `<p:sldId id="%d" r:id="rId%d"/>`, 255+count, count+1)
		rels(fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", count), relationship(1, "slideLayout", "../slideLayouts/slideLayout1.xml"))
		parts["ppt/"+target+".xml"] = "<p:sld" + slideNS + "><p:cSld><p:spTree>" + slideGroup +
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Text"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="720000" y="500000"/><a:ext cx="10752000" cy="5858000"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr><p:txBody><a:bodyPr><a:normAutofit/></a:bodyPr><a:lstStyle/>` + body.String() + "</p:txBody></p:sp></p:spTree></p:cSld></p:sld>"
		lines = 0
		body.Reset()
	}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		line, heading := strings.CutPrefix(line, "# ")
		width, size := 72, 1900
		if heading {
			finish()
			width, size = 48, 3000
		}
		for _, part := range wrapLines(line, width) {
			if lines >= 10 {
				finish()
			}
			if count >= 100 {
				return nil, errors.New("too many slides")
			}
			fmt.Fprintf(&body, `<a:p><a:r><a:rPr sz="%d" b="%t"><a:solidFill><a:schemeClr val="tx1"/></a:solidFill></a:rPr><a:t>`, size, heading)
			if err := xml.EscapeText(&body, []byte(part)); err != nil {
				return nil, err
			}
			body.WriteString("</a:t></a:r></a:p>")
			lines++
		}
	}
	finish()
	parts["[Content_Types].xml"] = types.String() + "</Types>"
	rels("ppt/_rels/presentation.xml.rels", links.String())
	parts["ppt/presentation.xml"] = "<p:presentation" + slideNS + `><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst>` + ids.String() +
		`</p:sldIdLst><p:sldSz cx="12192000" cy="6858000" type="screen16x9"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, path := range slices.Sorted(maps.Keys(parts)) {
		part := parts[path]
		w, err := z.Create(path)
		if err != nil {
			return nil, err
		}
		if _, err = w.Write([]byte(xml.Header + part)); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Use a neutral, editable theme. Leave typeface selection and language to
// the presentation client rather than assuming particular fonts are installed.
func slideTheme() string {
	var colors strings.Builder
	for _, pair := range [][2]string{
		{"dk1", "000000"}, {"lt1", "FFFFFF"}, {"dk2", "44546A"}, {"lt2", "E7E6E6"},
		{"accent1", "4472C4"}, {"accent2", "ED7D31"}, {"accent3", "A5A5A5"},
		{"accent4", "FFC000"}, {"accent5", "5B9BD5"}, {"accent6", "70AD47"},
		{"hlink", "0563C1"}, {"folHlink", "954F72"},
	} {
		fmt.Fprintf(&colors, `<a:%s><a:srgbClr val="%s"/></a:%s>`, pair[0], pair[1], pair[0])
	}
	const fonts = `<a:latin typeface=""/><a:ea typeface=""/><a:cs typeface=""/>`
	const fill = `<a:solidFill><a:schemeClr val="phClr"/></a:solidFill>`
	return "<a:theme" + slideNS + ` name="Default"><a:themeElements><a:clrScheme name="Default">` + colors.String() +
		`</a:clrScheme><a:fontScheme name="Default"><a:majorFont>` + fonts + "</a:majorFont><a:minorFont>" + fonts +
		`</a:minorFont></a:fontScheme><a:fmtScheme name="Default"><a:fillStyleLst>` + strings.Repeat(fill, 3) +
		"</a:fillStyleLst><a:lnStyleLst>" + strings.Repeat("<a:ln>"+fill+"</a:ln>", 3) +
		"</a:lnStyleLst><a:effectStyleLst>" + strings.Repeat("<a:effectStyle><a:effectLst/></a:effectStyle>", 3) +
		"</a:effectStyleLst><a:bgFillStyleLst>" + strings.Repeat(fill, 3) + "</a:bgFillStyleLst></a:fmtScheme></a:themeElements></a:theme>"
}
