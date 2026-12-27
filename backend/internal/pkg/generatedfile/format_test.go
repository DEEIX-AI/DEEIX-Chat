package generatedfile

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"strings"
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

func TestGeneratedSourceIsDownloadableText(t *testing.T) {
	for _, body := range []string{"<!doctype html><html><body>example</body></html>", `<?xml version="1.0"?><root/>`} {
		if MIME("source.txt", []byte(body)) != "text/plain" || MIME("source.html", []byte(body)) != "" {
			t.Fatal("source must stay a plain text attachment")
		}
	}
	for _, body := range []string{"%PDF-1.4\n%%EOF", "GIF89a", "a\x00b", "a\xffb"} {
		if MIME("source.txt", []byte(body)) != "" {
			t.Fatal("invalid text accepted")
		}
	}
}

func TestStaticSVGDownload(t *testing.T) {
	const root = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 100">`
	const body = `<defs><marker id="arrow"><path d="M0 0L9 4L0 8Z"/></marker></defs><line x1="0" x2="80" marker-end="url(#arrow)"/><text x="5" y="20">A &amp; B</text>`
	name := InlineName("", "image/svg+xml; charset=utf-8", 1)
	if name != "result-1.svg" || MIME(name, []byte(`<?xml version="1.0"?>`+root+body+"</svg>")) != "text/plain" {
		t.Fatal("static diagram should download as source")
	}
	for _, raw := range []string{
		strings.Repeat(`<?xml version="1.0"?>`, 2) + root + body + "</svg>",
		root + `<rect width="2" width="3"/></svg>`,
		root + body, root + body + "</svg>trailing", strings.Repeat(root+body+"</svg>", 2),
		`<!DOCTYPE svg>` + root + body + "</svg>", `<?xml-stylesheet href="a"?>` + root + body + "</svg>",
		root + `<script/></svg>`, root + `<foreignObject/></svg>`, root + `<path onload="x"/></svg>`,
		root + `<path fill="url(https://example.invalid/)"/></svg>`, root + `<image href="x"/></svg>`,
		root + `<text style="color:red">x</text></svg>`, root + `<animate/></svg>`,
		root + strings.Repeat("<g>", 65) + strings.Repeat("</g>", 65) + "</svg>",
	} {
		if MIME(name, []byte(raw)) != "" {
			t.Fatal("invalid or active SVG accepted")
		}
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
