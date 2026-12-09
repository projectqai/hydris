package engine

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Pages on this machine may use the API from a browser, and those listed;
// other sites may not.
func TestCORSOrigin(t *testing.T) {
	allow := corsOrigin([]string{" http://192.168.1.20:8081/ ", ""})
	r := httptest.NewRequest(http.MethodPost, "/world.WorldService/ListEntities", nil)
	for origin, want := range map[string]bool{
		"http://localhost:8081":      true,
		"https://localhost":          true,
		"http://127.0.0.1:19006":     true,
		"http://[::1]:8081":          true,
		"http://192.168.1.20:8081":   true,
		"http://192.168.1.20:8082":   false,
		"https://example.com":        false,
		"http://localhost.evil.com":  false,
		"http://127.0.0.1.evil.com":  false,
		"null":                       false,
		"file://":                    false,
		"chrome-extension://abcdefg": false,
	} {
		if got := allow(r, origin); got != want {
			t.Errorf("%s: allowed %v, want %v", origin, got, want)
		}
	}
	if !corsOrigin([]string{"*"})(r, "https://example.com") {
		t.Error(`"*" does not let any origin`)
	}
}

// Any page may read offline basemap tiles and their glyphs, the Android map's
// file:// web view (Origin: null) among them, and only read them.
func TestCORSOrigin_OfflineMap(t *testing.T) {
	allow := corsOrigin(nil)
	for _, c := range []struct {
		method, path, preflight string
		want                    bool
	}{
		{"GET", "/tiles/tileset.1/3/4/2.pbf", "", true},
		{"HEAD", "/tiles/tileset.1/3/4/2.pbf", "", true},
		{"GET", "/glyphs/Noto%20Sans%20Regular/0-255.pbf", "", true},
		{"OPTIONS", "/tiles/tileset.1/3/4/2.pbf", "GET", true},
		{"POST", "/tiles/tileset.1/3/4/2.pbf", "", false},
		{"OPTIONS", "/tiles/tileset.1/3/4/2.pbf", "POST", false},
		{"OPTIONS", "/tiles/tileset.1/3/4/2.pbf", "", false},
		{"GET", "/map/layer.1/3/4/2", "", false},
		{"GET", "/artifacts/tileset.1", "", false},
		{"GET", "/tilesets", "", false},
	} {
		r := httptest.NewRequest(c.method, "http://localhost:50051"+c.path, nil)
		if c.preflight != "" {
			r.Header.Set("Access-Control-Request-Method", c.preflight)
		}
		for _, origin := range []string{"null", "file://", "https://example.com"} {
			if got := allow(r, origin); got != c.want {
				t.Errorf("%s %s (preflight %q) from %s: allowed %v, want %v", c.method, c.path, c.preflight, origin, got, c.want)
			}
		}
	}
}
