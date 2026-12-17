package generatedfile

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"testing"
)

func TestGeneratedFileValidation(t *testing.T) {
	good := map[string]string{"资料.MD": "# Notes", "example.txt": "hello", "a.csv": "a,b\n1,2", "f.json": "{\"a\":1}", "a.pdf": "%PDF-1.4\n%%EOF"}
	for name, s := range good {
		if MIME(name, []byte(s)) == "" {
			t.Errorf("rejected %s", name)
		}
	}
	for name, s := range map[string]string{"foo.json": "not json", "a.md": "<html>oops", "foo.pdf": "not a PDF", "a.txt": "\x00", "a.bmp": "foo", "a.jpeg": "bad", "a.exe": "exe", "a.txt.exe": "no", "../d.md": "no", "data.svg": "<svg/>"} {
		if MIME(name, []byte(s)) != "" {
			t.Errorf("accepted %s", name)
		}
	}
	if InlineName("", "text/plain;charset=utf-8", 2) != "result-2.txt" || InlineName("a.txt", "application/pdf", 1) != "" || InlineName("../x", "text/csv", 1) != "" {
		t.Fatal("inline filename policy")
	}
}

func TestPresentationArchive(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for k, v := range map[string]string{
		"_rels/.rels": "<Relationships/>", "ppt/presentation.xml": "<presentation/>",
		"[Content_Types].xml": fmt.Sprintf("<Types><Override PartName=\"/ppt/presentation.xml\" ContentType=\"%s.main+xml\"/></Types>", presentationMIME),
	} {
		f, e := z.Create(k)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = io.WriteString(f, v); e != nil {
			t.Fatal(e)
		}
	}
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	if MIME("slides.pptx", b.Bytes()) != presentationMIME {
		t.Fatal("presentation")
	}
}
