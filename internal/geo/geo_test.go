package geo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLookupDERP(t *testing.T) {
	c, ok := LookupDERP("sfo", "San Francisco")
	if !ok || c.Lat < 37 || c.Lat > 38 {
		t.Fatalf("expected SFO coord, got (%+v, %v)", c, ok)
	}
	c2, ok := LookupDERP("unknown", "Tokyo")
	if !ok || c2.City != "Tokyo" {
		t.Fatalf("expected name fallback for Tokyo, got (%+v, %v)", c2, ok)
	}
	if _, ok := LookupDERP("hw", "hw-ecs"); ok {
		t.Fatalf("custom DERP should not match official table")
	}
}

func TestExtractIPv4(t *testing.T) {
	if got := ExtractIPv4("yes, 203.0.113.10:28653"); got != "203.0.113.10" {
		t.Fatalf("got %q, want 203.0.113.10", got)
	}
	if got := ExtractIPv4("no"); got != "" {
		t.Fatalf("expected empty for 'no', got %q", got)
	}
	if got := ExtractIPv4("192.168.1.1:1234"); got != "" {
		t.Fatalf("private IP should be ignored, got %q", got)
	}
}

func TestLookupIPFromURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","lat":31.23,"lon":121.47,"city":"Shanghai","countryCode":"CN"}`))
	}))
	defer srv.Close()

	c, err := lookupIPFromURL(context.Background(), srv.URL, "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if c.City != "Shanghai" || c.Lat != 31.23 || c.Lon != 121.47 {
		t.Fatalf("unexpected coord: %+v", c)
	}
}
