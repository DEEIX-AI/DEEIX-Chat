package generatedfile

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/coregx/gxpdf"
	"github.com/pdfcpu/pdfcpu/pkg/api"
)

func TestPDFTextPagination(t *testing.T) {
	pdf, err := Export("pdf", "# 示例\n"+strings.Repeat("正文 </stream> (x) /JavaScript\n", 60))
	if err != nil || MIME("a.pdf", pdf) != "application/pdf" || !bytes.Contains(pdf, []byte("/Count 2 ")) || bytes.Contains(pdf, []byte("/JavaScript")) {
		t.Fatal("unexpected PDF output")
	}
	if err := api.Validate(bytes.NewReader(pdf), nil); err != nil {
		t.Fatal(err)
	}
	if _, err = Export("pdf", strings.Repeat("文\n", 4000)); err == nil {
		t.Fatal("page limit ignored")
	}
}

func TestPDFMixedTextRoundTrip(t *testing.T) {
	const text = "Sample 文档\n第一行 123 & <text>\nRésumé"
	pdf, err := Export("pdf", text)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := gxpdf.OpenFromBytes(pdf)
	if err != nil {
		t.Fatal(err)
	}
	defer doc.Close()
	if got, err := doc.ExtractTextFromPage(1); err != nil || got != text {
		t.Fatalf("unexpected PDF text: %q (%v)", got, err)
	}
}

func TestPDFBaseFontAndUnsupportedCharacters(t *testing.T) {
	pdf, err := Export("pdf", "Résumé & notes\nSummary")
	if err != nil || bytes.Contains(pdf, []byte("/UniGB-")) || !bytes.Contains(pdf, []byte("/WinAnsiEncoding")) {
		t.Fatalf("unexpected Latin font selection: %v", err)
	}
	if err := api.Validate(bytes.NewReader(pdf), nil); err != nil {
		t.Fatal(err)
	}
	if _, err = Export("pdf", "uncodable \U0001F600"); err == nil {
		t.Fatal("silently accepted unsupported character")
	}
}

func TestPresentationExport(t *testing.T) {
	deck, err := Export("pptx", "# 第一页\n  <text>&\n# 第二页\n正文")
	if err != nil || MIME("slides.pptx", deck) != presentationMIME {
		t.Fatal("invalid presentation")
	}
	z, err := zip.NewReader(bytes.NewReader(deck), int64(len(deck)))
	if err != nil {
		t.Fatal(err)
	}
	forcedLocale := regexp.MustCompile(`(?:lang|typeface)="[^"]+`)
	seen := 0
	for _, part := range z.File {
		r, err := part.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil || xml.Unmarshal(body, new(struct{})) != nil || bytes.Contains(body, []byte("TargetMode=")) {
			t.Fatal(part.Name)
		}
		if forcedLocale.Match(body) {
			t.Fatalf("forced language or font in %s", part.Name)
		}
		if strings.HasPrefix(part.Name, "ppt/slides/slide") {
			seen++
		}
		if part.Name == "ppt/slides/slide1.xml" && !bytes.Contains(body, []byte("  &lt;text&gt;&amp;")) {
			t.Fatal("markup injected")
		}
	}
	if seen != 2 {
		t.Fatalf("expected two slides, got %d", seen)
	}
	if _, err = Export("pptx", strings.Repeat("# 标题\n", 101)); err == nil {
		t.Fatal("slide limit ignored")
	}
}
