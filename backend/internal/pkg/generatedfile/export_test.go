package generatedfile

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"io"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestExportOffice(t *testing.T) {
	document, err := Export("docx", "# Example\n检验文本 & <>")
	if err != nil || MIME("example.docx", document) != WordMIME {
		t.Fatalf("Word export: %v (%d bytes)", err, len(document))
	}
	r, err := zip.NewReader(bytes.NewReader(document), int64(len(document)))
	if err != nil {
		t.Fatal(err)
	}
	xml, err := r.Open("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer xml.Close()
	data, err := io.ReadAll(xml)
	if err != nil || !bytes.Contains(data, []byte("检验文本 &amp; &lt;&gt;")) {
		t.Fatal("missing or unescaped text")
	}
	sheet, err := Export("xlsx", "  name,item\n中文,\"=1+2\"\nend,value  ")
	if err != nil || MIME("book.xlsx", sheet) != workbookMIME {
		t.Fatalf("Excel export: %v (%d bytes)", err, len(sheet))
	}
	book, err := excelize.OpenReader(bytes.NewReader(sheet))
	if err != nil {
		t.Fatal(err)
	}
	defer book.Close()
	for axis, want := range map[string]string{"A1": "  name", "B3": "value  "} {
		if got, e := book.GetCellValue("Sheet1", axis); e != nil || got != want {
			t.Fatalf("cell %s: got %q want %q: %v", axis, got, want, e)
		}
	}
	if s, e := book.GetCellValue("Sheet1", "B2"); e != nil || s != "=1+2" {
		t.Fatal("value not preserved")
	}
	if s, e := book.GetCellFormula("Sheet1", "B2"); e != nil || s != "" {
		t.Fatal("formula injected")
	}
	if _, err := Export("xlsx", "a,b\nc"); err == nil {
		t.Fatal("inconsistent table")
	}
	if MIME("wrong.docx", sheet) != "" || MIME("wrong.xlsx", document) != "" {
		t.Fatal("wrong OOXML extension")
	}
}

func TestExportCSV(t *testing.T) {
	if b, err := Export("csv", "a,b\n=1+2,-5"); err != nil || string(b) != "a,b\n'=1+2,-5" {
		t.Fatal("unsafe CSV export")
	}
	b, err := Export("csv", "  key,value  \n")
	if err != nil {
		t.Fatal(err)
	}
	row, err := csv.NewReader(bytes.NewReader(b)).Read()
	if err != nil || len(row) != 2 || row[0] != "  key" || row[1] != "value  " {
		t.Fatalf("CSV field whitespace lost: %q, %v", row, err)
	}
}

func TestExportTextPreservesBody(t *testing.T) {
	for format, text := range map[string]string{
		"txt":  "    return 42\n",
		"md":   "  # A  \r\n\r\n",
		"json": " {\"key\": true}\n",
	} {
		if got, err := Export(format, text); err != nil || string(got) != text {
			t.Errorf("%s: expected %q, got %q (%v)", format, text, got, err)
		}
	}
	const fenced = "```go\n  var x int\n```"
	if got, err := Export("txt", fenced); err != nil || string(got) != fenced {
		t.Errorf("lost literal code fences: %q (%v)", got, err)
	}
}

func TestExportLimits(t *testing.T) {
	for _, invalid := range []string{"", " \t\n", "a\x00", "\xff"} {
		if _, err := Export("txt", invalid); err == nil {
			t.Errorf("accepted invalid text %q", invalid)
		}
	}
	if _, e := Export("docx", strings.Repeat("\nA", 8000)); e == nil {
		t.Fatal("paragraph limit")
	}
	if _, e := Export("txt", strings.Repeat("x", 1<<20+1)); e == nil {
		t.Fatal("size limit")
	}
}
