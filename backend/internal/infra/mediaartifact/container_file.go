package mediaartifact

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/outboundhttp"
	"golang.org/x/net/http/httpguts"
)

const generatedFileVariant = "generated-file"

// 网关可能对容器 ID 编码；仅接受单个路径段，拒绝路径分隔符和转义序列。
var containerIDPattern = regexp.MustCompile("^cntr_[A-Za-z0-9_+-]{1,1000}={0,2}$")
var containerFileIDPattern = regexp.MustCompile("^cfile_[A-Za-z0-9_-]{1,256}$")
var anthropicFileIDPattern = regexp.MustCompile("^file_[A-Za-z0-9_-]{1,256}$")

// DownloadContainerFile 仅对原服务发起受限的 GET，不跟随重定向，不接受模型提供的 URL。
func (c *Client) DownloadContainerFile(ctx context.Context, endpoint, key, headersJSON, containerID, fileID string, limit int64) ([]byte, error) {
	if !containerIDPattern.MatchString(containerID) || !containerFileIDPattern.MatchString(fileID) {
		return nil, errors.New("invalid container file reference")
	}
	target, err := fileEndpoint(endpoint, key, "/containers/"+url.PathEscape(containerID)+"/files/"+url.PathEscape(fileID)+"/content")
	if err != nil {
		return nil, err
	}
	result, err := c.download(ctx, downloadRequest{
		variant: generatedFileVariant, url: target, trustedEndpoint: endpoint,
		headers: fileHeaders(headersJSON, map[string]string{"Authorization": "Bearer " + strings.TrimSpace(key)}),
		timeout: 30 * time.Second, maxBytes: limit, failureLabel: "download container file",
	})
	return result.Data, err
}

func fileEndpoint(endpoint, key, path string) (string, error) {
	base, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.ForceQuery ||
		strings.TrimSpace(key) == "" {
		return "", errors.New("invalid file endpoint")
	}
	return outboundhttp.VersionedEndpointURL(base.String(), "v1", path), nil
}

// fileHeaders 只继承原路由的静态鉴权和租户头。不能向下载请求复制会话模板、Cookie 或传输控制头。
func fileHeaders(raw string, headers map[string]string) map[string]string {
	var configured map[string]any
	if raw == "" || json.Unmarshal([]byte(raw), &configured) != nil {
		return headers
	}
	for name, item := range configured {
		key := http.CanonicalHeaderKey(strings.TrimSpace(name))
		switch key {
		case "Authorization", "Api-Key", "X-Api-Key", "X-Auth-Token", "X-Tenant", "X-Tenant-Id", "X-Project-Id",
			"Openai-Organization", "Openai-Project", "Anthropic-Beta", "Anthropic-Version":
			value, ok := item.(string)
			if ok && strings.TrimSpace(value) != "" && !strings.Contains(value, "${") && httpguts.ValidHeaderFieldValue(value) {
				headers[key] = strings.TrimSpace(value)
			}
		}
	}
	return headers
}

// DownloadAnthropicFile 仅下载 Files API 明确标记为可下载的生成文件。
func (c *Client) DownloadAnthropicFile(ctx context.Context, endpoint, key, headersJSON, id string, limit int64) (string, []byte, error) {
	if !anthropicFileIDPattern.MatchString(id) || limit <= 0 {
		return "", nil, errors.New("invalid Anthropic file reference")
	}
	target, err := fileEndpoint(endpoint, key, "/files/"+id)
	if err != nil {
		return "", nil, err
	}
	req := downloadRequest{variant: generatedFileVariant, url: target, trustedEndpoint: endpoint,
		headers: fileHeaders(headersJSON, map[string]string{"X-Api-Key": strings.TrimSpace(key), "Anthropic-Version": "2023-06-01"}),
		timeout: 15 * time.Second, maxBytes: 64 << 10, failureLabel: "read generated file metadata"}
	meta, err := c.download(ctx, req)
	if err != nil {
		return "", nil, err
	}
	var info struct {
		ID, Filename string
		Downloadable bool
		Size         int64 `json:"size_bytes"`
	}
	if json.Unmarshal(meta.Data, &info) != nil || info.ID != id || !info.Downloadable || info.Filename == "" || info.Size <= 0 || info.Size > limit {
		return "", nil, errors.New("invalid generated file metadata")
	}
	req.url += "/content"
	req.maxBytes = info.Size
	req.timeout = 30 * time.Second
	req.failureLabel = "download generated file"
	result, err := c.download(ctx, req)
	if err != nil {
		return "", nil, err
	}
	if int64(len(result.Data)) != info.Size {
		return "", nil, errors.New("incomplete generated file")
	}
	return info.Filename, result.Data, nil
}
