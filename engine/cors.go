package engine

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// corsOriginsEnv lists more origins whose pages may use the API, comma
// separated, as scheme://host[:port]; "*" lets any.
const corsOriginsEnv = "HYDRIS_CORS_ORIGINS"

// corsOrigin says whether a page of another origin may use the node's API
// from a browser: a page on this machine (localhost, any port: the UI's dev
// server), or one extra lists. Others' requests may still arrive, but their
// responses cannot be read, and anything beyond a simple request (a JSON
// or RPC POST) is refused at the preflight. The UI the node serves is of
// its own origin and needs none of this; the apps send no Origin, except
// for the map, which the Android app draws in a web view of file:// whose
// requests carry Origin: null. Any page may therefore read the offline map
// (readsOfflineMap).
func corsOrigin(extra []string) func(r *http.Request, origin string) bool {
	allowed := map[string]bool{}
	for _, o := range extra {
		if o = strings.TrimRight(strings.TrimSpace(o), "/"); o != "" {
			allowed[o] = true
		}
	}
	return func(r *http.Request, origin string) bool {
		if allowed["*"] || allowed[origin] || readsOfflineMap(r) {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return false
		}
		host := u.Hostname()
		if host == "localhost" {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
}

// readsOfflineMap says whether r reads, or is the preflight of a read of, an
// offline basemap tile or its glyphs: what the map needs and nothing more.
// Whether the request is allowed at all is still policy's to say.
func readsOfflineMap(r *http.Request) bool {
	method := r.Method
	if method == http.MethodOptions {
		method = r.Header.Get("Access-Control-Request-Method")
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	return strings.HasPrefix(r.URL.Path, "/tiles/") || strings.HasPrefix(r.URL.Path, "/glyphs/")
}

// corsOriginsFromEnv is what HYDRIS_CORS_ORIGINS lists.
func corsOriginsFromEnv() []string {
	return strings.Split(os.Getenv(corsOriginsEnv), ",")
}
