package camera

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A camera on the local network serving a self-signed certificate is
// reachable; a public address would still be verified.
func TestLocalNetworkSkipsCertVerification(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "snapshot")
	}))
	defer srv.Close()

	resp, err := httpGet(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("self-signed local server: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "snapshot" {
		t.Fatalf("body %q", body)
	}

	for ip, local := range map[string]bool{
		"127.0.0.1": true, "192.168.11.179": true, "10.1.2.3": true, "172.16.0.1": true,
		"169.254.1.1": true, "fe80::1": true, "fd00::1": true, "::1": true,
		"8.8.8.8": false, "172.32.0.1": false, "2001:4860::8888": false,
	} {
		if got := localNetwork(net.ParseIP(ip)); got != local {
			t.Errorf("localNetwork(%s) = %v, want %v", ip, got, local)
		}
	}
}
