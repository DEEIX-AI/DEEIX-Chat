package conversation

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/channel"
	appupload "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/upload"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/pkg/generatedfile"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

type containerFileDownloader interface {
	DownloadContainerFile(ctx context.Context, endpoint, key, headersJSON, containerID, fileID string, limit int64) ([]byte, error)
}
type anthropicFileDownloader interface {
	DownloadAnthropicFile(ctx context.Context, endpoint, key, headersJSON, fileID string, limit int64) (string, []byte, error)
}

const generatedFileSaveFailed = "generated_file_save_failed"

type generatedFileBatch struct {
	files     []llm.GeneratedFile
	truncated bool
}

func (b generatedFileBatch) present() bool { return len(b.files) != 0 || b.truncated }

func (b *generatedFileBatch) collect(route *channel.ResolvedRoute, input llm.GenerateInput, output *llm.GenerateOutput) {
	if !acceptsGeneratedFiles(route, input, output) {
		return
	}
	b.truncated = b.truncated || output.GeneratedFilesTruncated
next:
	for _, f := range output.GeneratedFiles {
		for _, existing := range b.files {
			if f == existing || (f.FileID != "" && existing.FileID == f.FileID && existing.ContainerID == f.ContainerID) {
				continue next
			}
		}
		if len(b.files) >= llm.MaxGeneratedFiles {
			b.truncated = true
			break
		}
		b.files = append(b.files, f)
	}
}

// Check the actual, policy-filtered tools, not just the model name or provider.
func acceptsGeneratedFiles(route *channel.ResolvedRoute, input llm.GenerateInput, output *llm.GenerateOutput) bool {
	if route == nil || input.DisableTools || input.Ephemeral || output == nil || (len(output.GeneratedFiles) == 0 && !output.GeneratedFilesTruncated) {
		return false
	}
	for _, tool := range providerToolOptionPayloads(input.Options["tools"]) {
		switch route.Protocol {
		case llm.AdapterOpenAIResponses:
			container, _ := tool["container"].(map[string]any)
			if tool["type"] == "code_interpreter" && container["type"] == "auto" {
				return true
			}
		case llm.AdapterAnthropicMessages:
			switch tool["type"] {
			case "code_execution_20250825", "code_execution_20260120":
				return true
			}
		case llm.AdapterGoogleGenerateContent, llm.AdapterGeminiInteractions:
			_, snake := tool["code_execution"].(map[string]any)
			_, camel := tool["codeExecution"].(map[string]any)
			if snake || camel || tool["type"] == "code_execution" {
				for _, call := range output.ServerToolCalls {
					if call.ToolName == "code_execution" && call.Status == "completed" && call.OutputJSON != "" {
						return true
					}
				}
			}
		}
	}
	return false
}

// Sandbox links aren't usable by the browser. Don't interpret arbitrary URLs or paths as sources.
var sandboxFileLink = regexp.MustCompile(`(?i)!?\[[^\]\r\n]*\]\(sandbox:/mnt/(?:data|user-data/outputs)/[^)\r\n]+\)`)

func documentReplyText(text string) string {
	return strings.TrimSpace(sandboxFileLink.ReplaceAllString(text, ""))
}

func (s *Service) fetchGeneratedFile(ctx context.Context, route *channel.ResolvedRoute, f llm.GeneratedFile, index int, limit int64) (string, []byte, error) {
	if route != nil && limit > 0 {
		src := mediaArtifactSourceFor(route)
		switch route.Protocol {
		case llm.AdapterOpenAIResponses:
			if client, ok := s.mediaDownloaderFor(src).(containerFileDownloader); ok && generatedfile.ValidName(f.Filename) {
				data, err := client.DownloadContainerFile(ctx, src.endpoint, src.apiKey, route.HeadersJSON, f.ContainerID, f.FileID, limit)
				return f.Filename, data, err
			}
		case llm.AdapterAnthropicMessages:
			if client, ok := s.mediaDownloaderFor(src).(anthropicFileDownloader); ok {
				return client.DownloadAnthropicFile(ctx, src.endpoint, src.apiKey, route.HeadersJSON, f.FileID, limit)
			}
		case llm.AdapterGoogleGenerateContent, llm.AdapterGeminiInteractions:
			name := generatedfile.InlineName(f.Filename, f.MIMEType, index)
			if name != "" && len(f.InlineBase64) <= base64.StdEncoding.EncodedLen(int(limit)) {
				data, err := base64.StdEncoding.DecodeString(f.InlineBase64)
				return name, data, err
			}
		}
	}
	return "", nil, errors.New("invalid generated file reference")
}

func (s *Service) saveGeneratedFile(ctx context.Context, input persistMessageGenerationInput, out *assistantImageContentNormalization, name string, data []byte) bool {
	mimeType := generatedfile.MIME(name, data)
	if mimeType == "" || s.uploadSvc == nil {
		return false
	}
	upload, err := s.uploadSvc.UploadFile(ctx, appupload.UploadFileInput{
		UserID: input.SendInput.UserID, Purpose: "generated_document", FileName: name, MimeType: mimeType,
		DeclaredSize: int64(len(data)), Reader: bytes.NewReader(data),
	})
	if err != nil {
		return false
	}
	f := upload.File
	for _, row := range out.AttachmentRows {
		if row.FileID == f.FileID && row.FileName == name {
			return true
		}
	}
	a := attachmentsFromFiles([]model.FileObject{f})[0]
	// A user's blob can be reused across turns (e.g. identical Markdown and CSV).
	// Keep the original object intact, but label this attachment by the requested format.
	a.FileName = name
	a.MimeType = mimeType
	a.Kind = "file"
	if strings.HasPrefix(mimeType, "image/") {
		a.Kind = "image"
	}
	out.AttachmentSnapshots = append(out.AttachmentSnapshots, a)
	out.AttachmentRows = append(out.AttachmentRows, model.Attachment{
		ConversationID: input.SendInput.ConversationID, MessageID: input.AssistantMessage.ID, UserID: input.SendInput.UserID,
		FileID: f.FileID, Kind: a.Kind, FileName: a.FileName, MimeType: a.MimeType, FileSize: f.SizeBytes,
		SHA256: f.SHA256, StoragePath: f.StoragePath, Status: "active", UploadedAt: time.Now(),
	})
	return true
}

func (s *Service) appendGeneratedFiles(ctx context.Context, input persistMessageGenerationInput, out *assistantImageContentNormalization) error {
	remaining := int64(llm.MaxGeneratedFileBytes)
	downloadCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	failed := input.GeneratedFiles.truncated
	for i, f := range input.GeneratedFiles.files {
		if i >= llm.MaxGeneratedFiles || remaining <= 0 || downloadCtx.Err() != nil {
			failed = true
			break
		}
		name, data, err := s.fetchGeneratedFile(downloadCtx, input.Route, f, i+1, remaining)
		remaining -= int64(len(data))
		if err != nil || remaining < 0 || !s.saveGeneratedFile(ctx, input, out, name, data) {
			failed = true
		}
	}
	if tool := input.AttachmentTool; tool.used() {
		failed = failed || tool.failed
		for i := range tool.files {
			f := &tool.files[i]
			if len(input.GeneratedFiles.files)+i >= llm.MaxGeneratedFiles || ctx.Err() != nil {
				failed = true
				break
			}
			if int64(len(f.data)) <= remaining {
				remaining -= int64(len(f.data))
				f.saved = s.saveGeneratedFile(ctx, input, out, f.name, f.data)
			}
			if !f.saved {
				failed = true
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Keep diagnostic text out of the conversation and subsequent model input.
	if failed {
		input.AssistantMessage.ErrorCode = generatedFileSaveFailed
	}
	return nil
}
