package mediaartifact

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/shared/security"
)

func TestContainerFileGuardrails(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/v1/containers/cntr_test/files/cfile_redirect/content":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "/v1/containers/cntr_test/files/cfile_large/content":
			w.Write([]byte("too many bytes"))
		default:
			t.Error("unexpected destination")
		}
	}))
	defer srv.Close()
	client := New(security.NewStrictOutboundPolicy(true))
	get := func(cid, fid string) error {
		_, err := client.DownloadContainerFile(t.Context(), srv.URL, "test", "", cid, fid, 4)
		return err
	}
	if get("cntr_test", "cfile_../x") == nil || get("cntr_a%2Fb", "cfile_test") == nil || calls.Load() != 0 {
		t.Fatal("unsafe ID")
	}
	if get("cntr_test", "cfile_redirect") == nil || calls.Load() != 1 {
		t.Fatal("redirect followed")
	}
	if !errors.Is(get("cntr_test", "cfile_large"), ErrResponseTooLarge) || calls.Load() != 2 {
		t.Fatal("size limit not enforced")
	}
}

func TestContainerFileUsesRoutePathAndStaticCredentials(t *testing.T) {
	const headers = `{"x-tenant-id":"project","OpenAI-Organization":"org","X-Auth-Token":"${DEEIX_SESSION_ID}","Cookie":"omit","X-Forwarded-Host":"omit","X-Project-ID":"invalid\r\nvalue"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/gateway/v4/containers/cntr_ab+=/files/cfile_test/content" {
			t.Errorf("unexpected file request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("X-Tenant-ID") != "project" || r.Header.Get("OpenAI-Organization") != "org" {
			t.Error("missing route credentials or tenant headers")
		}
		for _, key := range []string{"X-Auth-Token", "Cookie", "X-Forwarded-Host", "X-Project-ID"} {
			if r.Header.Get(key) != "" {
				t.Errorf("unexpected header: %s", key)
			}
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	client := New(security.NewStrictOutboundPolicy(true))
	got, err := client.DownloadContainerFile(t.Context(), srv.URL+"/gateway/v4/", "test", headers, "cntr_ab+=", "cfile_test", 2)
	if err != nil || string(got) != "ok" {
		t.Fatalf("download failed: %v", err)
	}
}

func TestGeneratedFilesRequireOriginalOrigin(t *testing.T) {
	client := testClient(roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("cross-origin download should not start")
		return nil, nil
	}))
	_, err := client.download(t.Context(), downloadRequest{
		variant: generatedFileVariant, url: "https://files.example.test/data", trustedEndpoint: "https://api.example.test/",
		headers: map[string]string{"X-Api-Key": "test"}, maxBytes: 4, timeout: time.Second,
	})
	if err == nil {
		t.Fatal("accepted cross-origin request")
	}
}

func TestAnthropicFileDownload(t *testing.T) {
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "test" || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Tenant") != "demo" {
			t.Error("wrong file headers")
		}
		switch r.URL.Path {
		case "/gateway/v1/files/file_a":
			io.WriteString(w, `{"id":"file_a","filename":"a.txt","downloadable":true,"size_bytes":2}`)
		case "/gateway/v1/files/file_a/content":
			reads.Add(1)
			io.WriteString(w, "ok")
		case "/gateway/v1/files/file_b":
			io.WriteString(w, `{"id":"file_b","filename":"b.txt","downloadable":false,"size_bytes":2}`)
		case "/gateway/v1/files/file_c":
			http.Redirect(w, r, "/gateway/v1/files/file_a", http.StatusFound)
		default:
			t.Error("unexpected file request")
		}
	}))
	defer srv.Close()
	client := New(security.NewStrictOutboundPolicy(true))
	get := func(id string, limit int64) (string, []byte, error) {
		return client.DownloadAnthropicFile(t.Context(), srv.URL+"/gateway/v1", "test", `{"X-Tenant":"demo"}`, id, limit)
	}
	if name, b, e := get("file_a", 2); e != nil || name != "a.txt" || string(b) != "ok" {
		t.Fatal("download failed", e)
	}
	for _, id := range []string{"file_b", "file_a/../b", "file_c", "file_%2f"} {
		if _, _, e := get(id, 20); e == nil {
			t.Fatal("unsafe request")
		}
	}
	if _, _, e := get("file_a", 1); e == nil || reads.Load() != 1 {
		t.Fatal("limit not enforced")
	}
}
