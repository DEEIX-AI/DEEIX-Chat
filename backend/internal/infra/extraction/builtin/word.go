package builtin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	docx "github.com/mmonterroca/docxgo/v2"
	"github.com/mmonterroca/docxgo/v2/domain"

	extractionport "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/extraction"
)

const (
	wordFormatDOC  = "doc"
	wordFormatDOCX = "docx"
)

type wordCommandRunner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, stdin io.Reader, name string, args ...string) (stdout string, stderr string, err error)
}

type execWordRunner struct{}

// WordResult 表示 Word 文档提取结果，契约定义在 ports/extraction。
type WordResult = extractionport.WordTextResult

// ExtractWordText 从 DOC / DOCX 中提取纯文本。
func ExtractWordText(ctx context.Context, absPath string, data []byte, mimeType string, fileName string) WordResult {
	return extractWordText(ctx, absPath, data, mimeType, fileName, execWordRunner{})
}

// ExtractDocxText 从 DOCX 字节中提取纯文本。
func ExtractDocxText(data []byte) string {
	document, err := docx.OpenDocumentFromBytes(data)
	if err != nil {
		return ""
	}
	return normalizeDocumentText(extractDocumentText(document))
}

func extractWordText(ctx context.Context, absPath string, data []byte, mimeType string, fileName string, runner wordCommandRunner) WordResult {
	switch resolveWordFormat(mimeType, fileName) {
	case wordFormatDOC:
		return WordResult{
			Text:   extractDocText(ctx, absPath, data, runner),
			Engine: "builtin_doc",
		}
	default:
		return WordResult{
			Text:   ExtractDocxText(data),
			Engine: "builtin_docx",
		}
	}
}

func resolveWordFormat(mimeType string, fileName string) string {
	mime := strings.ToLower(strings.TrimSpace(mimeType))
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(strings.TrimSpace(fileName)), "."))
	switch {
	case ext == wordFormatDOC:
		return wordFormatDOC
	case ext == wordFormatDOCX:
		return wordFormatDOCX
	case strings.Contains(mime, "wordprocessingml"):
		return wordFormatDOCX
	case strings.Contains(mime, "msword"):
		return wordFormatDOC
	default:
		return wordFormatDOCX
	}
}

func extractDocText(ctx context.Context, absPath string, data []byte, runner wordCommandRunner) string {
	if strings.TrimSpace(absPath) == "" || runner == nil {
		return ""
	}
	if text, err := extractDocTextWithAntiword(ctx, absPath, data, runner); err == nil {
		if text = normalizeCommandText(text); text != "" {
			return text
		}
	}
	text, err := extractDocTextWithTextutil(ctx, absPath, runner)
	if err != nil {
		return ""
	}
	return normalizeCommandText(text)
}

// Some writers append metadata after the last OLE sector. Antiword rejects
// unaligned files. Pad only its input stream, never the stored document.
func paddedDocInput(data []byte) io.Reader {
	const sectorSize = 512
	tail := len(data) % sectorSize
	if tail == 0 || len(data) < sectorSize ||
		!bytes.HasPrefix(data, []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")) ||
		// Compound file v3, little endian, sector shift 9.
		!bytes.Equal(data[26:32], []byte{3, 0, 0xfe, 0xff, 9, 0}) {
		return nil
	}
	return io.MultiReader(bytes.NewReader(data), bytes.NewReader(make([]byte, sectorSize-tail)))
}

func extractDocTextWithAntiword(ctx context.Context, absPath string, data []byte, runner wordCommandRunner) (string, error) {
	bin, err := runner.LookPath("antiword")
	if err != nil {
		return "", err
	}
	stdin := paddedDocInput(data)
	if stdin != nil {
		absPath = "-"
	}
	// Minimal images can use the C locale, which loses non-ASCII characters by default.
	stdout, stderr, runErr := runner.Run(ctx, stdin, bin, "-m", "UTF-8.txt", absPath)
	if runErr != nil {
		return "", commandError(runErr, stderr)
	}
	return stdout, nil
}

func extractDocTextWithTextutil(ctx context.Context, absPath string, runner wordCommandRunner) (string, error) {
	bin, err := runner.LookPath("textutil")
	if err != nil {
		return "", err
	}
	stdout, stderr, runErr := runner.Run(ctx, nil, bin, "-convert", "txt", "-stdout", absPath)
	if runErr != nil {
		return "", commandError(runErr, stderr)
	}
	return stdout, nil
}

func normalizeCommandText(raw string) string {
	return normalizeDocumentText(raw)
}

func normalizeDocumentText(raw string) string {
	value := strings.ReplaceAll(raw, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	value = strings.ReplaceAll(value, "\x00", "")
	lines := strings.Split(value, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		if item := strings.TrimSpace(line); item != "" {
			cleaned = append(cleaned, item)
		}
	}
	return strings.Join(cleaned, "\n")
}

func extractDocumentText(document domain.Document) string {
	if document == nil {
		return ""
	}
	var parts []string
	appendParagraphText(&parts, document.Paragraphs())
	appendTableText(&parts, document.Tables())
	return strings.Join(parts, "\n")
}

func appendParagraphText(parts *[]string, paragraphs []domain.Paragraph) {
	for _, paragraph := range paragraphs {
		if paragraph == nil {
			continue
		}
		if text := strings.TrimSpace(paragraph.Text()); text != "" {
			*parts = append(*parts, text)
		}
	}
}

func appendTableText(parts *[]string, tables []domain.Table) {
	for _, table := range tables {
		if table == nil {
			continue
		}
		for _, row := range table.Rows() {
			if row == nil {
				continue
			}
			for _, cell := range row.Cells() {
				if cell == nil || cell.IsHorizontallyMergedContinuation() {
					continue
				}
				appendParagraphText(parts, cell.Paragraphs())
				appendTableText(parts, cell.Tables())
			}
		}
	}
}

func commandError(err error, stderr string) error {
	if msg := strings.TrimSpace(stderr); msg != "" {
		return errors.New(msg)
	}
	return err
}

func (execWordRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (execWordRunner) Run(ctx context.Context, stdin io.Reader, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = stdin
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}
