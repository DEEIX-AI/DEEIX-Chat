package generatedfile

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/text/encoding/charmap"
)

// Both fixed-page exporters wrap long lines and reject oversized documents
// instead of silently truncating them.
func wrapLines(line string, width int) []string {
	var lines []string
	start, n := 0, 0
	for i, r := range line {
		units := 2
		if r >= ' ' && r < 127 {
			units = 1
		}
		if n+units > width {
			lines = append(lines, line[start:i])
			start = i
			n = 0
		}
		n += units
	}
	return append(lines, line[start:])
}

// Use PDF's standard fonts without loading files from the deployment.
// Only declare the reader-provided CJK fallback when a line needs it.
// All content is hex-encoded, never interpreted as PDF syntax.
func exportPDF(text string) ([]byte, error) {
	latin := charmap.Windows1252.NewEncoder()
	needsCJK := false
	var pages []string
	var page strings.Builder
	y := 780
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\t", "    "), "\n") {
		line, heading := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "# ")
		size := 11
		if heading {
			size = 16
		}
		if strings.IndexFunc(line, func(r rune) bool { return r > 0xffff || unicode.IsControl(r) }) >= 0 {
			return nil, errors.New("unsupported PDF character")
		}
		// Courier takes 0.6 em per character; CJK characters count as two units.
		for _, part := range wrapLines(line, 800/size) {
			if y < 55 {
				pages = append(pages, page.String())
				if len(pages) >= 100 {
					return nil, errors.New("too many PDF pages")
				}
				page.Reset()
				y = 780
			}
			if encoded, err := latin.String(part); err == nil {
				fmt.Fprintf(&page, "BT /F1 %d Tf 50 %d Td <%X> Tj ET\n", size, y, encoded)
			} else {
				needsCJK = true
				fmt.Fprintf(&page, "BT /F2 %d Tf 50 %d Td <", size, y)
				for _, r := range part {
					fmt.Fprintf(&page, "%04X", r)
				}
				page.WriteString("> Tj ET\n")
			}
			y -= size + 9
		}
	}
	pages = append(pages, page.String())
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"", // Filled below after assigning page references.
		"<< /Type /Font /Subtype /Type1 /BaseFont /Courier /Encoding /WinAnsiEncoding >>",
	}
	fonts := "/F1 3 0 R"
	if needsCJK {
		fonts += " /F2 4 0 R"
		objects = append(objects,
			"<< /Type /Font /Subtype /Type0 /BaseFont /STSong-Light /Encoding /UniGB-UCS2-H /DescendantFonts [5 0 R] >>",
			"<< /Type /Font /Subtype /CIDFontType0 /BaseFont /STSong-Light /CIDSystemInfo << /Registry (Adobe) /Ordering (GB1) /Supplement 4 >> /FontDescriptor 6 0 R /DW 1000 /W [1 95 500] >>",
			"<< /Type /FontDescriptor /FontName /STSong-Light /Flags 6 /FontBBox [-25 -254 1000 880] /ItalicAngle 0 /Ascent 880 /Descent -120 /CapHeight 700 /StemV 90 >>",
		)
	}
	var refs strings.Builder
	for _, p := range pages {
		id := len(objects) + 1
		fmt.Fprintf(&refs, "%d 0 R ", id)
		objects = append(objects, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << %s >> >> /Contents %d 0 R >>", fonts, id+1), pdfStream(p))
	}
	objects[1] = fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", len(pages), refs.String())
	var out, xref bytes.Buffer
	out.WriteString("%PDF-1.5\n%\xe2\xe3\xcf\xd3\n")
	fmt.Fprintf(&xref, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for i, obj := range objects {
		fmt.Fprintf(&xref, "%010d 00000 n \n", out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	offset := out.Len()
	out.Write(xref.Bytes())
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, offset)
	return out.Bytes(), nil
}

func pdfStream(s string) string {
	return fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(s), s)
}
