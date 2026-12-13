package syncapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestReadCertificateOfASelfSignedServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"api":1,"server":"test","login":["password"]}`))
	}))
	defer srv.Close()
	got, e := ReadCertificate(t.Context(), srv.URL)
	if e != nil {
		t.Fatal(e)
	}
	if want := FormatFingerprint(srv.Certificate().Raw); got.Fingerprint != want || got.Trusted {
		t.Fatalf("got %+v, want %s untrusted", got, want)
	}
	// What it read pins the server.
	c, e := New(srv.URL, "", Options{Pin: got.Fingerprint})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := c.Info(t.Context()); e != nil {
		t.Fatalf("pinned to what was read: %v", e)
	}
	if _, e := ReadCertificate(t.Context(), "http://127.0.0.1:1"); e == nil {
		t.Fatal("an http address has no certificate")
	}
}

// Against a real server: NEXTSHELL_E2E_CERT_URL, expecting NEXTSHELL_E2E_CERT_WANT (what its operator sees).
func TestReadCertificateOfARealServer(t *testing.T) {
	u, want := os.Getenv("NEXTSHELL_E2E_CERT_URL"), os.Getenv("NEXTSHELL_E2E_CERT_WANT")
	if u == "" {
		t.Skip("NEXTSHELL_E2E_CERT_URL is not set")
	}
	got, e := ReadCertificate(t.Context(), u)
	if e != nil {
		t.Fatal(e)
	}
	if got.Fingerprint != want {
		t.Fatalf("read %s, the server's operator sees %s", got.Fingerprint, want)
	}
	t.Logf("%s: %s trusted=%v", u, got.Fingerprint, got.Trusted)
}
