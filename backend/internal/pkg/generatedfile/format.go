// Package generatedfile validates generated attachments before they enter the upload pipeline.
package generatedfile

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	WordMIME         = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	workbookMIME     = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	presentationMIME = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
)

var formats = map[string]string{
	".svg":  "image/svg+xml",
	".docx": WordMIME, ".xlsx": workbookMIME, ".pptx": presentationMIME,
	".pdf": "application/pdf", ".csv": "text/csv", ".txt": "text/plain", ".md": "text/markdown",
	".json": "application/json", ".png": "image/png", ".jpg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
}

func extension(name string) string {
	switch ext := strings.ToLower(path.Ext(name)); ext {
	case ".jpeg":
		return ".jpg"
	case ".markdown":
		return ".md"
	default:
		return ext
	}
}

func ValidName(name string) bool {
	return utf8.ValidString(name) && len(name) <= 200 && len(name) > len(path.Ext(name)) &&
		name[0] != '.' && formats[extension(name)] != "" && !strings.ContainsAny(name, "/\\:*?\"<>|") &&
		strings.TrimSpace(name) == name && strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

// InlineName uses a fixed extension for unnamed inline blobs. No remote URLs.
func InlineName(name, rawMIME string, index int) string {
	t, _, err := mime.ParseMediaType(rawMIME)
	if err != nil {
		return ""
	}
	if name == "" {
		name = fmt.Sprintf("result-%d", index)
	}
	for ext, m := range formats {
		if m == t {
			if path.Ext(name) == "" {
				name += ext
			}
			if ValidName(name) && extension(name) == ext {
				return name
			}
		}
	}
	return ""
}

// MIME returns "" on mismatch. Never trust a filename alone for Office archives or binary data.
func MIME(name string, data []byte) string {
	if !ValidName(name) || len(data) == 0 {
		return ""
	}
	ext := extension(name)
	t := formats[ext]
	switch ext {
	case ".svg":
		// Like uploaded SVG, keep the extension for download but never send
		// it to the image renderer or serve it as an active document.
		if !staticSVG(data) {
			return ""
		}
		return "text/plain"
	case ".docx", ".xlsx", ".pptx":
		if !validOffice(data, ext) {
			return ""
		}
	case ".pdf":
		if !bytes.HasPrefix(data, []byte("%PDF-")) || !bytes.HasSuffix(bytes.TrimSpace(data), []byte("%%EOF")) {
			return ""
		}
	case ".png", ".jpg", ".webp", ".gif":
		if http.DetectContentType(data) != t {
			return ""
		}
	case ".json":
		if !utf8.Valid(data) || !json.Valid(data) {
			return ""
		}
	default:
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return ""
		}
		// Source code in a .txt file may sniff as HTML/XML. Keep the declared
		// text/plain download; never expose the sniffed type to the browser.
		detected, _, _ := strings.Cut(http.DetectContentType(data), ";")
		if detected != "text/plain" && !(ext == ".txt" && (detected == "text/html" || detected == "text/xml")) {
			return ""
		}
	}
	return t
}

type officeRoot struct{ file, root, content string }

var officeRoots = map[string]officeRoot{
	".docx": {"word/document.xml", "document", WordMIME + ".main+xml"},
	".xlsx": {"xl/workbook.xml", "workbook", workbookMIME + ".main+xml"},
	".pptx": {"ppt/presentation.xml", "presentation", presentationMIME + ".main+xml"},
}

func validOffice(data []byte, ext string) bool {
	if !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return false
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(r.File) > 1024 {
		return false
	}
	want := officeRoots[ext]
	left := int64(64 << 20)
	seen := map[string]bool{}
	for _, f := range r.File {
		name := strings.TrimSuffix(strings.ToLower(f.Name), "/")
		if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || seen[name] || f.Flags&1 != 0 || f.Mode()&fs.ModeSymlink != 0 ||
			strings.HasSuffix(name, "vbaproject.bin") || strings.Contains(name, "/activex/") || f.UncompressedSize64 > uint64(left) {
			return false
		}
		seen[name] = true
		src, err := f.Open()
		if err != nil {
			return false
		}
		limited := &io.LimitedReader{R: src, N: left + 1}
		valid := checkOfficePart(name, limited, want)
		_, err = io.Copy(io.Discard, limited)
		_ = src.Close()
		if !valid || err != nil || limited.N == 0 {
			return false
		}
		left = limited.N - 1
	}
	return seen["[content_types].xml"] && seen["_rels/.rels"] && seen[want.file]
}

func checkOfficePart(name string, r io.Reader, want officeRoot) bool {
	switch name {
	case "[content_types].xml":
		var types struct {
			XMLName xml.Name `xml:"Types"`
			Parts   []struct {
				PartName    string `xml:"PartName,attr"`
				ContentType string `xml:"ContentType,attr"`
			} `xml:"Override"`
		}
		if xml.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&types) != nil {
			return false
		}
		found := false
		for _, p := range types.Parts {
			t := strings.ToLower(p.ContentType)
			if strings.Contains(t, "macroenabled") || strings.Contains(t, "vbaproject") {
				return false
			}
			if p.PartName == "/"+want.file && t == want.content {
				found = true
			}
		}
		return found
	case want.file:
		var root struct{ XMLName xml.Name }
		return xml.NewDecoder(r).Decode(&root) == nil && root.XMLName.Local == want.root
	}
	return true
}
