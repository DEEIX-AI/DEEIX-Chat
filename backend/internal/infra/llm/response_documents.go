package llm

import (
	"strings"

	portllm "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

// collectResponseFiles 仅信任本次成功的解释器输出，不扫描 Markdown、工具参数或历史消息。
func collectResponseFiles(out *portllm.GenerateOutput, items []any) {
	containers := map[string]bool{}
	for _, raw := range items {
		item := asMap(raw)
		if item["type"] == "code_interpreter_call" && item["status"] == "completed" {
			if id, ok := item["container_id"].(string); ok && id != "" {
				containers[id] = true
			}
		}
	}
	if len(containers) == 0 {
		return
	}
	for _, raw := range items {
		item := asMap(raw)
		if item["type"] != "message" || item["role"] != "assistant" || (item["status"] != nil && item["status"] != "completed") {
			continue
		}
		for _, part := range asSlice(item["content"]) {
			block := asMap(part)
			if block["type"] != "output_text" {
				continue
			}
			for _, entry := range asSlice(block["annotations"]) {
				a := asMap(entry)
				cid, _ := a["container_id"].(string)
				fid, _ := a["file_id"].(string)
				name, _ := a["filename"].(string)
				if a["type"] != "container_file_citation" || !containers[cid] || fid == "" || strings.TrimSpace(name) == "" {
					continue
				}
				appendGeneratedFile(out, portllm.GeneratedFile{ContainerID: cid, FileID: fid, Filename: name})
				if out.GeneratedFilesTruncated {
					return
				}
			}
		}
	}
}
