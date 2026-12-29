package geoip

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/config"
)

// Saved from GET https://api.ip2location.io/?ip=8.8.8.8&format=json without a key.
const ip2LocationKeylessAnswer = `{"ip":"8.8.8.8","country_code":"US","country_name":"United States of America","region_name":"California","city_name":"Mountain View","latitude":37.38605,"longitude":-122.08385,"zip_code":"94043","time_zone":"-08:00","asn":"15169","as":"Google LLC","is_proxy":false,"message":"Limit to 1,000 queries per day. Sign up for a Free plan at https://www.ip2location.io to get 50K queries per month."}`

func newIP2LocationTestClient(t *testing.T, token string, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &Client{
		provider:   "ip2location",
		baseURL:    server.URL,
		token:      token,
		httpClient: server.Client(),
	}
}

func TestLookupIP2LocationKeyless(t *testing.T) {
	// Lookup normalizes a bare IPv4 address to its IPv4-mapped IPv6 form before querying.
	client := newIP2LocationTestClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("ip"); got != "::ffff:8.8.8.8" {
			t.Errorf("unexpected ip query: %q", got)
		}
		if got := r.URL.Query().Get("format"); got != "json" {
			t.Errorf("unexpected format query: %q", got)
		}
		if _, ok := r.URL.Query()["key"]; ok {
			t.Errorf("unexpected key query: %s", r.URL.RawQuery)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("unexpected authorization header: %q", got)
		}
		_, _ = w.Write([]byte(ip2LocationKeylessAnswer))
	})

	auditCtx, err := client.Lookup(context.Background(), "8.8.8.8")
	if err != nil {
		t.Fatalf("lookup failed: %v", err)
	}
	if auditCtx.GeoSource != "geoip_api" || auditCtx.GeoAccuracy != "ip" {
		t.Fatalf("unexpected geo source or accuracy: %s %s", auditCtx.GeoSource, auditCtx.GeoAccuracy)
	}
	if auditCtx.CountryCode != "US" {
		t.Fatalf("unexpected country code: %s", auditCtx.CountryCode)
	}
	if auditCtx.RegionName != "California" || auditCtx.CityName != "Mountain View" {
		t.Fatalf("unexpected region or city: %q %q", auditCtx.RegionName, auditCtx.CityName)
	}
	if auditCtx.TimezoneName != "-08:00" {
		t.Fatalf("unexpected timezone: %s", auditCtx.TimezoneName)
	}
	if auditCtx.IPLatitude == nil || auditCtx.IPLongitude == nil {
		t.Fatal("expected coordinates")
	}
	if *auditCtx.IPLatitude != 37.38605 || *auditCtx.IPLongitude != -122.08385 {
		t.Fatalf("unexpected coordinates: %v %v", *auditCtx.IPLatitude, *auditCtx.IPLongitude)
	}
}

func TestLookupIP2LocationWithToken(t *testing.T) {
	client := newIP2LocationTestClient(t, "test-key", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("unexpected authorization header: %q", got)
		}
		if strings.Contains(r.URL.RawQuery, "test-key") {
			t.Errorf("token must not be sent in the query: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"country_code":"US","region_name":"California","city_name":"Mountain View","latitude":37.38605,"longitude":-122.08385,"time_zone":"-08:00"}`))
	})

	auditCtx, err := client.Lookup(context.Background(), "8.8.8.8")
	if err != nil {
		t.Fatalf("lookup failed: %v", err)
	}
	if auditCtx.CountryCode != "US" || auditCtx.CityName != "Mountain View" {
		t.Fatalf("unexpected location: %q %q", auditCtx.CountryCode, auditCtx.CityName)
	}
}

func TestLookupIP2LocationIPv6(t *testing.T) {
	client := newIP2LocationTestClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("ip"); got != "2001:4860:4860::8888" {
			t.Errorf("unexpected ip query: %q", got)
		}
		_, _ = w.Write([]byte(`{"country_code":"US","region_name":"California","city_name":"Mountain View"}`))
	})

	auditCtx, err := client.Lookup(context.Background(), "2001:4860:4860::8888")
	if err != nil {
		t.Fatalf("lookup failed: %v", err)
	}
	if auditCtx.CountryCode != "US" {
		t.Fatalf("unexpected country code: %s", auditCtx.CountryCode)
	}
	if auditCtx.IPLatitude != nil || auditCtx.IPLongitude != nil {
		t.Fatal("missing coordinates must stay empty")
	}
}

func TestLookupIP2LocationErrors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "invalid ip", status: http.StatusBadRequest, body: `{"error":{"error_code":10001,"error_message":"Invalid IP address."}}`, wantErr: "geo lookup failed: 400 Bad Request"},
		{name: "invalid key", status: http.StatusUnauthorized, body: `{"error":{"error_code":10000,"error_message":"Invalid API key."}}`, wantErr: "geo lookup failed: 401 Unauthorized"},
		{name: "quota spent", status: http.StatusTooManyRequests, body: `{"error":{"error_code":10002,"error_message":"Insufficient query."}}`, wantErr: "geo lookup failed: 429 Too Many Requests"},
		{name: "error body with ok status", status: http.StatusOK, body: `{"error":{"error_code":10001,"error_message":"Invalid IP address."}}`, wantErr: "Invalid IP address."},
		{name: "error body without message", status: http.StatusOK, body: `{"error":{"error_code":10001}}`, wantErr: "ip2location lookup unsuccessful"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newIP2LocationTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			_, err := client.Lookup(context.Background(), "8.8.8.8")
			if err == nil {
				t.Fatal("expected an error")
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNewIP2LocationDefaultBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		want    string
	}{
		{name: "unset", baseURL: "", want: "https://api.ip2location.io"},
		{name: "config default", baseURL: "https://ipwho.is", want: "https://api.ip2location.io"},
		{name: "custom", baseURL: "https://geo.example.com/", want: "https://geo.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := New(config.Config{GeoIPProvider: "ip2location", GeoIPBaseURL: tt.baseURL})
			if client == nil {
				t.Fatal("expected a client")
			}
			if client.provider != "ip2location" {
				t.Fatalf("unexpected provider: %s", client.provider)
			}
			if client.baseURL != tt.want {
				t.Fatalf("unexpected base URL: %s", client.baseURL)
			}
		})
	}

	client := New(config.Config{GeoIPProvider: "ipwhois", GeoIPBaseURL: "https://ipwho.is"})
	if client.baseURL != "https://ipwho.is" {
		t.Fatalf("ipwhois base URL changed: %s", client.baseURL)
	}
}
