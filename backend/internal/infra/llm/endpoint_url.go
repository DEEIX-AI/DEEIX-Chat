package llm

import "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/outboundhttp"

func buildVersionedEndpointURL(baseURL string, defaultVersion string, endpointPath string) string {
	return outboundhttp.VersionedEndpointURL(baseURL, defaultVersion, endpointPath)
}
