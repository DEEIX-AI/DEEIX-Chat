package conversation

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/channel"
	infrallm "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/llm"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/shared/security"
)

// Exercise the actual wire formats, without native code execution or a provider-specific model name.
func TestAttachmentToolProtocolRoundTrip(t *testing.T) {
	const args = `{"format":"csv","title":"summary","content":"item,count\nsample,7"}`
	for _, tc := range []struct {
		protocol, path, schema, events string
	}{
		{
			protocol: llm.AdapterOpenAIResponses,
			path:     "/v1/responses",
			schema:   "parameters",
			events:   `data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"function_call","status":"completed","name":"deeix_create_file","call_id":"call_1","arguments":` + strconv.Quote(args) + `}]}}`,
		},
		{
			protocol: llm.AdapterGoogleGenerateContent,
			path:     "/v1beta/models/example:streamGenerateContent",
			schema:   "parametersJsonSchema",
			events:   `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"deeix_create_file","args":` + args + `}}]}}]}`,
		},
		{
			protocol: llm.AdapterAnthropicMessages,
			path:     "/v1/messages",
			schema:   "input_schema",
			events: `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tool_1","name":"deeix_create_file","input":{}}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + strconv.Quote(args) + `}}

data: {"type":"content_block_stop","index":0}

data: {"type":"message_stop"}`,
		},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) != 1 || r.Method != http.MethodPost || r.URL.Path != tc.path {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				var req struct {
					Tools []map[string]json.RawMessage `json:"tools"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Tools) != 1 {
					t.Errorf("expected one tool: count=%d err=%v", len(req.Tools), err)
					http.Error(w, "missing tool", http.StatusBadRequest)
					return
				}
				decl := req.Tools[0]
				if tc.protocol == llm.AdapterGoogleGenerateContent {
					var functions []map[string]json.RawMessage
					if err := json.Unmarshal(decl["functionDeclarations"], &functions); err != nil || len(functions) != 1 {
						t.Errorf("invalid function declarations: %v", err)
						http.Error(w, "missing function", http.StatusBadRequest)
						return
					}
					decl = functions[0]
				}
				if tc.protocol == llm.AdapterOpenAIResponses && string(decl["type"]) != `"function"` {
					t.Error("expected a function, not a hosted interpreter")
				}
				var schema struct {
					Properties struct {
						Format struct{ Enum []string }
					}
					Required []string
				}
				if err := json.Unmarshal(decl[tc.schema], &schema); err != nil || string(decl["name"]) != `"deeix_create_file"` || !slices.Equal(schema.Properties.Format.Enum, []string{"csv"}) || !slices.Equal(schema.Required, []string{"format", "title", "content"}) {
					t.Errorf("incorrect attachment schema: %+v err=%v", schema, err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.events+"\n\n")
			}))
			defer server.Close()
			route := &channel.ResolvedRoute{Protocol: tc.protocol, ModelCapabilitiesJSON: `{"autoCreateFiles":true}`}
			input := llm.GenerateInput{Messages: []llm.Message{{Role: "user", Content: "Make a downloadable table."}}}
			tool := offerAttachmentTool(&input, route, "text/csv", fileToolInherit)
			if tool == nil {
				t.Fatal("model opt-in not inherited")
			}
			client := infrallm.NewClient(security.NewStrictOutboundPolicy(true))
			cfg := llm.RouteConfig{Protocol: tc.protocol, Endpoint: llm.DefaultEndpointForAdapter(tc.protocol), BaseURL: server.URL, APIKey: "test-only", UpstreamModel: "example"}
			out, err := client.GenerateStream(t.Context(), cfg, input, func(llm.GenerateStreamEvent) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			rows := tool.terminal(out, "run", 4, 0)
			if len(rows) != 1 || rows[0].Status != "requested" || rows[0].ToolCallID == "" || len(out.ToolCalls) != 0 || requests.Load() != 1 {
				t.Fatalf("expected one terminal call awaiting storage: rows=%v pending=%d requests=%d", rows, len(out.ToolCalls), requests.Load())
			}
			if tool.failed || len(tool.files) != 1 || tool.files[0].name != "summary.csv" || string(tool.files[0].data) != "item,count\nsample,7" {
				t.Fatal("file contents were not preserved")
			}
		})
	}
}
