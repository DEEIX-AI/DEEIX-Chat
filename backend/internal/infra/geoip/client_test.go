package geoip

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/config"
)

// Saved from GET https://api.internetdata.io/8.8.8.8 without a key.
const internetDataKeylessAnswer = `{"ip":"8.8.8.8","is_bogon":false,"is_tor":false,"is_relay":false,"is_anycast":true,
"location":{"continent":"NA","continent_name":"North America","country":"US","country_name":"United States",
"timezone":"America/Los_Angeles","currency_code":"USD","currency_name":"Dollar","currency_symbol":"$",
"flag_emoji":"🇺🇸","flag_unicode":"U+1F1FA U+1F1F8"},
"tor":{},"relay":{},
"asn":{"asn":15169,"name":"Google LLC","domain":"google.com","prefix":"8.8.8.0/24","country":"US","rpki_status":"valid"},
"hostname":"dns.google"}`

// Same lookup with the optional location fields a keyed answer carries.
const internetDataKeyedAnswer = `{"ip":"8.8.8.8","is_bogon":false,
"location":{"country":"US","country_name":"United States","timezone":"America/Los_Angeles",
"region":"California","city":"Mountain View","latitude":37.38605,"longitude":-122.08385},
"asn":{"asn":15169,"name":"Google LLC"}}`

func newInternetDataTestClient(t *testing.T, token string, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &Client{
		provider:   "internetdata",
		baseURL:    server.URL,
		token:      token,
		httpClient: server.Client(),
	}
}

func TestLookupInternetDataKeyless(t *testing.T) {
	client := newInternetDataTestClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "8.8.8.8") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("unexpected authorization header: %q", got)
		}
		_, _ = w.Write([]byte(internetDataKeylessAnswer))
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
	if auditCtx.TimezoneName != "America/Los_Angeles" {
		t.Fatalf("unexpected timezone: %s", auditCtx.TimezoneName)
	}
	if auditCtx.RegionName != "" || auditCtx.CityName != "" {
		t.Fatalf("unexpected region or city: %q %q", auditCtx.RegionName, auditCtx.CityName)
	}
	if auditCtx.IPLatitude != nil || auditCtx.IPLongitude != nil {
		t.Fatal("unexpected coordinates")
	}
}

func TestLookupInternetDataWithToken(t *testing.T) {
	client := newInternetDataTestClient(t, "test-key", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("unexpected authorization header: %q", got)
		}
		_, _ = w.Write([]byte(internetDataKeyedAnswer))
	})

	auditCtx, err := client.Lookup(context.Background(), "8.8.8.8")
	if err != nil {
		t.Fatalf("lookup failed: %v", err)
	}
	if auditCtx.RegionName != "California" || auditCtx.CityName != "Mountain View" {
		t.Fatalf("unexpected region or city: %q %q", auditCtx.RegionName, auditCtx.CityName)
	}
	if auditCtx.IPLatitude == nil || auditCtx.IPLongitude == nil {
		t.Fatal("expected coordinates")
	}
	if *auditCtx.IPLatitude != 37.38605 || *auditCtx.IPLongitude != -122.08385 {
		t.Fatalf("unexpected coordinates: %v %v", *auditCtx.IPLatitude, *auditCtx.IPLongitude)
	}
}

func TestLookupInternetDataDropsEmptyCoordinates(t *testing.T) {
	client := newInternetDataTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"is_bogon":false,"location":{"country":"US","latitude":0,"longitude":0}}`))
	})

	auditCtx, err := client.Lookup(context.Background(), "8.8.8.8")
	if err != nil {
		t.Fatalf("lookup failed: %v", err)
	}
	if auditCtx.IPLatitude != nil || auditCtx.IPLongitude != nil {
		t.Fatal("zero coordinates must not be reported")
	}
}

func TestLookupInternetDataErrors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		skipped bool
	}{
		{name: "quota spent", status: http.StatusTooManyRequests, body: `{"error":"quota exceeded"}`},
		{name: "error body", status: http.StatusOK, body: `{"error":"invalid ip"}`},
		{name: "bogon", status: http.StatusOK, body: `{"is_bogon":true,"location":{"country":""}}`, skipped: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newInternetDataTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			_, err := client.Lookup(context.Background(), "8.8.8.8")
			if err == nil {
				t.Fatal("expected an error")
			}
			if errors.Is(err, errLookupSkipped) != tt.skipped {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNewInternetDataDefaultBaseURL(t *testing.T) {
	client := New(config.Config{GeoIPProvider: "internetdata"})
	if client == nil {
		t.Fatal("expected a client")
	}
	if client.baseURL != "https://api.internetdata.io" {
		t.Fatalf("unexpected base URL: %s", client.baseURL)
	}

	client = New(config.Config{GeoIPProvider: "internetdata", GeoIPBaseURL: "https://geo.example.com/"})
	if client.baseURL != "https://geo.example.com" {
		t.Fatalf("unexpected base URL: %s", client.baseURL)
	}
}
