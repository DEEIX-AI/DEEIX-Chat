package filecontent

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	appupload "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/upload"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/gin-gonic/gin"
)

func TestSourceDownloadsAreNeverRenderedInline(t *testing.T) {
	for name, body := range map[string]string{
		"page.txt":  "<!doctype html><html>Example</html>",
		"chart.svg": `<svg xmlns="http://www.w3.org/2000/svg"><text>Example</text></svg>`,
	} {
		for _, public := range []bool{true, false} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			err := Write(c, &appupload.FileContentResult{
				File: model.FileObject{FileName: name}, ContentType: "text/plain",
				Reader: io.NopCloser(strings.NewReader(body)),
			}, public)
			h := w.Header()
			if err != nil || w.Body.String() != body || h.Get("Content-Type") != "text/plain" ||
				!strings.HasPrefix(h.Get("Content-Disposition"), "attachment;") ||
				h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'none'") {
				t.Fatalf("%s: unsafe source response: %v, %v", name, h, err)
			}
		}
	}
}

func TestSafeContentTypeDowngradesActiveContent(t *testing.T) {
	tests := []struct {
		contentType string
		want        string
	}{
		{contentType: "text/html; charset=utf-8", want: "text/plain; charset=utf-8"},
		{contentType: "application/javascript", want: "text/plain; charset=utf-8"},
		{contentType: "image/svg+xml", want: "text/plain; charset=utf-8"},
		{contentType: "application/pdf", want: "application/pdf"},
	}
	for _, tt := range tests {
		if got := safeContentType(tt.contentType); got != tt.want {
			t.Fatalf("safeContentType(%q) = %q, want %q", tt.contentType, got, tt.want)
		}
	}
}

func TestBuildContentDispositionDefaultsToAttachment(t *testing.T) {
	got := buildContentDisposition("report.html", false)
	want := `attachment; filename="report.html"; filename*=UTF-8''report.html`
	if got != want {
		t.Fatalf("unexpected disposition: got %q want %q", got, want)
	}
}
