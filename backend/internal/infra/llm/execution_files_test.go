package llm

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"

	portllm "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

func TestClaudeExecutionFiles(t *testing.T) {
	const call = `{"type":"server_tool_use","name":"bash_code_execution","id":"srv_1","input":{}}`
	const result = `{"type":"bash_code_execution_tool_result","tool_use_id":"srv_1","content":{"type":"bash_code_execution_result","return_code":0,"content":[{"type":"bash_code_execution_output","file_id":"file_1"},{"type":"bash_code_execution_output","file_id":"file_1"},{"type":"bash_code_execution_output","file_id":"file_2"}]}}`
	payload := `{"content":[` + call + "," + result + `]}`
	classifier := anthropicToolClassifier{}
	out, err := parseAnthropicResponse([]byte(payload), classifier)
	if err != nil || len(out.GeneratedFiles) != 2 || out.GeneratedFiles[1].FileID != "file_2" {
		t.Fatalf("Claude JSON %v", err)
	}
	events := "data: " + `{"type":"content_block_start","index":0,"content_block":` + call + "}\n\n" +
		"data: " + `{"type":"content_block_start","index":1,"content_block":` + result + "}\n\n" +
		"data: " + `{"type":"message_stop"}` + "\n\n"
	stream := &portllm.GenerateOutput{}
	if err := consumeAnthropicStream(strings.NewReader(events), stream, nil, classifier); err != nil || len(stream.GeneratedFiles) != 2 {
		t.Fatalf("Claude stream: %v", err)
	}
	for _, bad := range []string{
		strings.Replace(payload, "srv_1", "other", 1),
		strings.Replace(payload, `"return_code":0`, `"return_code":1`, 1),
		strings.Replace(payload, `"return_code":0,`, "", 1),
		strings.Replace(payload, `"name":"bash_code_execution"`, `"name":"code_execution"`, 1),
		strings.ReplaceAll(payload, "bash_code_execution_output", "container_upload"),
		strings.Replace(payload, "server_tool_use", "tool_use", 1),
		strings.Replace(payload, "bash_code_execution", "web_search", 1),
	} {
		o, e := parseAnthropicResponse([]byte(bad), classifier)
		if e == nil && len(o.GeneratedFiles) != 0 {
			t.Fatal("accepted unrelated file")
		}
	}
}

func TestGeminiExecutionFiles(t *testing.T) {
	const packet = `{"candidates":[{"content":{"role":"model","parts":[{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"OK"}},{"inlineData":{"displayName":"a.csv","mimeType":"text/csv","data":"YSxi"}},{"thought":true,"inlineData":{"mimeType":"text/plain","data":"dA=="}},{"inline_data":{"mime_type":"text/plain","data":"YQ=="}},{"inlineData":{"mimeType":"image/png","data":"cG5n"}},{"fileData":{"fileUri":"https://example.invalid/"}}]}}]}`
	out, err := parseGeminiResponse([]byte(packet))
	if err != nil || len(out.GeneratedFiles) != 2 || len(out.GeneratedImages) != 1 || out.GeneratedFiles[0].Filename != "a.csv" || len(out.ServerToolCalls) != 1 {
		t.Fatalf("Gemini JSON: %v", err)
	}
	stream := &portllm.GenerateOutput{}
	if e := consumeGeminiStream(strings.NewReader("data: "+packet+"\n\n"), stream, nil); e != nil || len(stream.GeneratedFiles) != 2 || len(stream.GeneratedImages) != 1 {
		t.Fatalf("Gemini stream: %v", e)
	}
}

func TestGeminiSVGRequiresExecutionAndSkipsBitmapDecoder(t *testing.T) {
	const part = `{"inlineData":{"displayName":"diagram.svg","mimeType":"image/svg+xml; charset=utf-8","data":"PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciPjx0ZXh0PlNhbXBsZTwvdGV4dD48L3N2Zz4="}}`
	const ok = `{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"OK"}},`
	for _, result := range []string{"", ok} {
		packet := `{"candidates":[{"content":{"role":"model","parts":[{"text":"example"},` + result + part + `]}}]}`
		out, err := parseGeminiResponse([]byte(packet))
		if err != nil || len(out.GeneratedImages) != 0 || (len(out.GeneratedFiles) == 1) != (result == ok) {
			t.Fatalf("unexpected SVG routing: %v", err)
		}
	}
	const payload = `{"status":"completed","steps":[{"type":"code_execution_result","call_id":"code_1","result":"OK"},{"type":"model_output","content":[{"type":"image","mime_type":"image/svg+xml","data":"PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciPjx0ZXh0PlNhbXBsZTwvdGV4dD48L3N2Zz4="}]}]}`
	out, err := parseGeminiInteractionOutput([]byte(payload))
	if err != nil || len(out.GeneratedFiles) != 1 || len(out.GeneratedImages) != 0 {
		t.Fatalf("unexpected interaction SVG routing: %v", err)
	}
}

func TestInteractionExecutionFiles(t *testing.T) {
	// A replayed input or thought must not become a new assistant attachment.
	for _, kind := range []string{"user_input", "thought", "model_output"} {
		state := newGeminiInteractionStreamState()
		out := &portllm.GenerateOutput{}
		result := map[string]any{"event_type": "step.start", "index": 0, "step": map[string]any{"type": "code_execution_result", "call_id": "c1", "result": "OK"}}
		start := map[string]any{"event_type": "step.start", "index": 1, "step": map[string]any{"type": kind}}
		delta := map[string]any{"event_type": "step.delta", "index": 1, "delta": map[string]any{"type": "document", "mime_type": "text/plain", "data": "YQ=="}}
		for _, event := range []map[string]any{result, start, delta} {
			if err := applyGeminiInteractionStreamEvent(event, out, state, nil); err != nil {
				t.Fatal(err)
			}
		}
		if (len(out.GeneratedFiles) == 1) != (kind == "model_output") {
			t.Fatal("unexpected streamed attachment", kind)
		}
	}
	const result = `{"type":"code_execution_result","call_id":"code_1","result":"OK"}`
	const output = `{"type":"model_output","content":[{"type":"document","mime_type":"application/pdf","data":"YWJj"}]}`
	payload := `{"status":"completed","steps":[{"type":"user_input","content":[{"type":"document","mime_type":"text/plain","data":"bm8="}]},` + result + "," + output + `]}`
	out, e := parseGeminiInteractionOutput([]byte(payload))
	if e != nil || len(out.GeneratedFiles) != 1 || out.GeneratedFiles[0].MIMEType != "application/pdf" {
		t.Fatalf("Interactions JSON: %v", e)
	}
	events := "data: " + `{"event_type":"step.start","index":0,"step":{"type":"code_execution_result","call_id":"code_1"}}` + "\n\n" +
		"data: " + `{"event_type":"step.delta","index":0,"delta":{"type":"code_execution_result","result":"OK"}}` + "\n\n" +
		"data: " + `{"event_type":"step.start","index":1,"step":` + output + "}\n\n"
	partial := &portllm.GenerateOutput{}
	if err := consumeGeminiInteractionStream(strings.NewReader(events), partial, nil); err != nil || len(partial.GeneratedFiles) != 1 {
		t.Fatalf("split result lost: %v", err)
	}
	events +=
		"data: " + `{"event_type":"interaction.completed","interaction":` + payload + "}\n\n"
	stream := &portllm.GenerateOutput{}
	if err := consumeGeminiInteractionStream(strings.NewReader(events), stream, nil); err != nil || len(stream.GeneratedFiles) != 1 || len(stream.ServerToolCalls) != 1 {
		t.Fatalf("Interactions: %v, %d calls", err, len(stream.ServerToolCalls))
	}
}

func TestGeminiExecutionFilesStayWithTheirCandidate(t *testing.T) {
	const ok = `{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"OK"}}`
	const failed = `{"codeExecutionResult":{"outcome":"OUTCOME_FAILED","output":"error"}}`
	const doc = `{"inlineData":{"displayName":"out.csv","mimeType":"text/csv","data":"YSxi"}}`
	candidate := func(index, parts string) string {
		return `{"index":` + index + `,"content":{"role":"model","parts":[` + parts + `]}}`
	}
	packet := func(candidates ...string) string { return `{"candidates":[` + strings.Join(candidates, ",") + `]}` }
	stream := func(t *testing.T, want int, packets ...string) {
		t.Helper()
		out := &portllm.GenerateOutput{}
		if err := consumeGeminiStream(strings.NewReader("data: "+strings.Join(packets, "\n\ndata: ")+"\n\n"), out, nil); err != nil {
			t.Fatal(err)
		}
		if len(out.GeneratedFiles) != want {
			t.Fatalf("stream yielded %d files, want %d", len(out.GeneratedFiles), want)
		}
	}
	for _, first := range []string{doc, failed + "," + doc, ok + "," + failed + "," + doc, `{"thought":true,"codeExecutionResult":{"outcome":"OUTCOME_OK"}},` + doc} {
		payload := packet(candidate("0", first), candidate("1", ok))
		out, err := parseGeminiResponse([]byte(payload))
		if err != nil || len(out.GeneratedFiles) != 0 || len(out.ServerToolCalls) == 0 {
			t.Fatalf("unexpected candidate output: %v", err)
		}
		stream(t, 0, payload)
	}
	stream(t, 1, packet(candidate("0", ok)), packet(candidate("1", failed)), packet(candidate("0", doc)))
	stream(t, 0, packet(candidate("1", ok)), packet(candidate("0", doc)))
	stream(t, 0, packet(candidate("0", ok)), packet(candidate("0", failed)), packet(candidate("0", doc)))
}

func TestInlineFileByteLimit(t *testing.T) {
	maxSize := base64.StdEncoding.EncodedLen(portllm.MaxGeneratedFileBytes)
	encoded := strings.Repeat("A", maxSize)
	out := &portllm.GenerateOutput{}
	appendGeneratedFile(out, portllm.GeneratedFile{InlineBase64: encoded})
	if !out.GeneratedFilesTruncated || len(out.GeneratedFiles) != 0 {
		t.Fatal("oversized inline file accepted")
	}
	out = &portllm.GenerateOutput{}
	appendGeneratedFile(out, portllm.GeneratedFile{InlineBase64: encoded[:maxSize-1] + "="})
	if out.GeneratedFilesTruncated || len(out.GeneratedFiles) != 1 {
		t.Fatal("file at byte limit rejected")
	}
	appendGeneratedFile(out, portllm.GeneratedFile{InlineBase64: "YQ=="})
	if !out.GeneratedFilesTruncated || len(out.GeneratedFiles) != 1 {
		t.Fatal("combined byte limit ignored")
	}
}

func TestClaudeAndInteractionFilesTruncation(t *testing.T) {
	var files, documents []string
	for i := 0; i <= portllm.MaxGeneratedFiles; i++ {
		files = append(files, `{"type":"code_execution_output","file_id":"file_`+strconv.Itoa(i)+`"}`)
		documents = append(documents, `{"type":"document","filename":"file_`+strconv.Itoa(i)+`.txt","mime_type":"text/plain","data":"YQ=="}`)
	}
	payload := `{"content":[{"type":"server_tool_use","name":"code_execution","id":"s1"},{"type":"code_execution_tool_result","tool_use_id":"s1","content":{"type":"code_execution_result","return_code":0,"content":[` + strings.Join(files, ",") + `]}}]}`
	out, err := parseAnthropicResponse([]byte(payload), anthropicToolClassifier{})
	if err != nil || !out.GeneratedFilesTruncated || len(out.GeneratedFiles) != portllm.MaxGeneratedFiles {
		t.Fatalf("Claude truncation: %v", err)
	}
	const result = `{"type":"code_execution_result","call_id":"c1","result":"OK"}`
	step := `{"type":"model_output","content":[` + strings.Join(documents, ",") + `]}`
	raw := `{"event_type":"interaction.completed","interaction":{"steps":[` + result + "," + step + `]}}`
	stream := &portllm.GenerateOutput{}
	if e := consumeGeminiInteractionStream(strings.NewReader("data: "+raw+"\n\n"), stream, nil); e != nil || !stream.GeneratedFilesTruncated || len(stream.GeneratedFiles) != portllm.MaxGeneratedFiles {
		t.Fatalf("Interaction truncation: %v", e)
	}
	for _, invalid := range []string{
		strings.Replace(raw, result+",", "", 1),
		strings.Replace(raw, `"result":"OK"`, `"result":"error","is_error":true`, 1),
		strings.Replace(raw, step, step+`,{"type":"user_input"},`+step, 1),
	} {
		out, e := parseGeminiInteractionOutput([]byte(invalid))
		if e != nil || len(out.GeneratedFiles) > 0 || out.GeneratedFilesTruncated {
			t.Fatalf("unrelated file accepted: %v", e)
		}
	}
}
