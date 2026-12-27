package generatedfile

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	docx "github.com/mmonterroca/docxgo/v2"
	"github.com/xuri/excelize/v2"
)

const MaxExportTextBytes = 1 << 20

// ExportFormats omits any destination disallowed by the site upload policy.
func ExportFormats(allowed map[string]struct{}) []string {
	var result []string
	for _, format := range []string{"docx", "xlsx", "pdf", "pptx", "csv", "txt", "md", "json", "svg"} {
		mimeType := formats["."+format]
		if format == "svg" {
			mimeType = "text/plain" // Same policy as SVG uploads and downloads.
		}
		if _, ok := allowed[mimeType]; ok || len(allowed) == 0 {
			result = append(result, format)
		}
	}
	return result
}

// Export accepts the complete file body supplied to the tool. In particular,
// whitespace and fences in a text file are data, not chat formatting.
func Export(format, text string) ([]byte, error) {
	if len(text) > MaxExportTextBytes || !utf8.ValidString(text) || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) {
		return nil, errors.New("invalid export text")
	}
	switch format {
	case "pdf":
		return exportPDF(text)
	case "pptx":
		return exportSlides(text)
	case "docx":
		return exportWord(text)
	case "xlsx":
		return exportWorkbook(text)
	case "csv":
		return exportCSV(text)
	case "txt", "md", "json", "svg":
		return []byte(text), nil
	default:
		return nil, errors.New("unknown export format")
	}
}

func exportWord(text string) ([]byte, error) {
	if strings.Count(text, "\n") >= 4096 {
		return nil, errors.New("too many paragraphs")
	}
	d := docx.NewDocument()
	for line := range strings.SplitSeq(text, "\n") {
		p, err := d.AddParagraph()
		if err != nil {
			return nil, err
		}
		line = strings.TrimSuffix(line, "\r")
		if title, ok := strings.CutPrefix(line, "# "); ok {
			if err = p.SetStyle("Heading1"); err != nil {
				return nil, err
			}
			line = title
		}
		run, err := p.AddRun()
		if err != nil {
			return nil, err
		}
		if err = run.SetText(line); err != nil {
			return nil, err
		}
	}
	var b bytes.Buffer
	_, err := d.WriteTo(&b)
	return b.Bytes(), err
}

// Escape spreadsheet formula prefixes when building a CSV from model text.
func exportCSV(text string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	r := csv.NewReader(strings.NewReader(text))
	for {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		for i, v := range record {
			if trimmed := strings.TrimSpace(v); trimmed != "" && strings.ContainsRune("=+-@", rune(trimmed[0])) {
				if _, e := strconv.ParseFloat(trimmed, 64); e != nil {
					record[i] = "'" + v
				}
			}
		}
		if err = w.Write(record); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if !strings.HasSuffix(text, "\n") {
		return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), w.Error()
	}
	return buf.Bytes(), w.Error()
}

func exportWorkbook(text string) ([]byte, error) {
	book := excelize.NewFile()
	defer book.Close()
	rows := csv.NewReader(strings.NewReader(text))
	for row := 1; ; row++ {
		cells, err := rows.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(cells) > 256 || row > 10000 || row*len(cells) > 50000 {
			return nil, errors.New("too many cells")
		}
		for col, value := range cells {
			if utf8.RuneCountInString(value) > 32767 {
				return nil, errors.New("cell too long")
			}
			axis, err := excelize.CoordinatesToCellName(col+1, row)
			if err != nil {
				return nil, err
			}
			if err = book.SetCellStr("Sheet1", axis, value); err != nil {
				return nil, err
			}
		}
	}
	b, err := book.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
