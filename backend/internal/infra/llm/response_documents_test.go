package llm

import (
	"strconv"
	"strings"
	"testing"

	portllm "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

func TestResponseFilesRequireCompletedMatchingContainer(t *testing.T) {
	call := map[string]any{"type": "code_interpreter_call", "status": "completed", "container_id": "cntr_demo"}
	ref := map[string]any{"type": "container_file_citation", "container_id": "cntr_demo", "file_id": "cfile_test", "filename": "报告.docx"}
	block := map[string]any{"type": "output_text", "annotations": []any{ref, ref}}
	msg := map[string]any{"type": "message", "role": "assistant", "content": []any{block}}
	items := []any{msg, call}
	responseFiles := func() []portllm.GeneratedFile {
		out := &portllm.GenerateOutput{}
		collectResponseFiles(out, items)
		return out.GeneratedFiles
	}
	if len(responseFiles()) != 1 {
		t.Fatal("duplicates or order")
	}
	for _, ext := range []string{".xlsx", ".pdf", ".pptx", ".csv", ".png", ".md", ".json", ".txt"} {
		ref["filename"] = "report" + ext
		if files := responseFiles(); len(files) != 1 || files[0].Filename != "report"+ext {
			t.Fatal("missing output", ext)
		}
	}
	for _, bad := range []struct {
		obj          map[string]any
		field, other string
	}{
		{msg, "role", "user"}, {ref, "type", "file_citation"}, {ref, "container_id", "cntr_other"},
		{ref, "filename", ""}, {call, "status", "failed"}, {block, "type", "input_text"},
	} {
		orig := bad.obj[bad.field]
		bad.obj[bad.field] = bad.other
		if len(responseFiles()) != 0 {
			t.Errorf("unexpected document: %s", bad.field)
		}
		bad.obj[bad.field] = orig
	}
}

func TestResponseFileStreamTruncation(t *testing.T) {
	const call = `{"type":"code_interpreter_call","container_id":"cntr_1","status":"completed"}`
	refs := make([]string, 0, portllm.MaxGeneratedFiles+1)
	for i := 0; i <= portllm.MaxGeneratedFiles; i++ {
		refs = append(refs, `{"type":"container_file_citation","container_id":"cntr_1","file_id":"cfile_`+strconv.Itoa(i)+`","filename":"result.csv"}`)
	}
	for _, tc := range []struct {
		last      string
		truncated bool
	}{
		{refs[0], false}, {refs[portllm.MaxGeneratedFiles], true},
	} {
		msg := `{"type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[` + strings.Join(refs[:portllm.MaxGeneratedFiles], ",") + "," + tc.last + `]}]}`
		response := `{"status":"completed","output":[` + call + "," + msg + `]}`
		stream := "data: " + `{"type":"response.output_item.done","item":` + call + "}\n\n" +
			"data: " + `{"type":"response.output_item.done","item":` + msg + "}\n\n" +
			"data: " + `{"type":"response.completed","response":` + response + "}\n\n"
		result := &portllm.GenerateOutput{}
		if err := consumeOpenAIGenerateStream(portllm.EndpointResponses, portllm.AdapterOpenAIResponses, strings.NewReader(stream), result, nil, false); err != nil {
			t.Fatal(err)
		}
		if len(result.GeneratedFiles) != portllm.MaxGeneratedFiles || result.GeneratedFilesTruncated != tc.truncated {
			t.Errorf("count=%d truncated=%t, want truncated=%t", len(result.GeneratedFiles), result.GeneratedFilesTruncated, tc.truncated)
		}
	}
}
