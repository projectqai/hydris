package cli

import (
	"context"
	"crypto/tls"
	"embed"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"

	"github.com/fatih/color"
	"github.com/rs/cors"

	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/pkg/mediaserver"
	"github.com/projectqai/hydris/pkg/version"
	"github.com/projectqai/hydris/view"
	"github.com/projectqai/proto/go/_goconnect"
)

// proxyHandler serves embedded UI static files locally and proxies
// everything else to the remote server. Media sessions are served locally:
// the browser's WebRTC peer connection ends here, and its frames are read
// from the remote's stream API through the tunnel, which the remote's own
// ICE candidates often cannot be reached through.
type proxyHandler struct {
	staticFS   http.FileSystem
	fileServer http.Handler
	proxy      *httputil.ReverseProxy
	sessions   http.Handler
}

func (h *proxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == "/media/session" && h.sessions != nil {
		h.sessions.ServeHTTP(w, r)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.proxy.ServeHTTP(w, r)
		return
	}

	path := r.URL.Path
	if path == "/" {
		path = "/index.html"
	}
	if f, err := h.staticFS.Open(path); err == nil {
		_ = f.Close()
		h.fileServer.ServeHTTP(w, r)
		return
	}

	// No matching static file. Browser navigation gets the SPA shell;
	// everything else (GET API endpoints like /artifacts/) is proxied.
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		r2 := r.Clone(r.Context())
		r2.URL = &url.URL{Path: "/", RawQuery: r.URL.RawQuery}
		h.fileServer.ServeHTTP(w, r2)
		return
	}

	h.proxy.ServeHTTP(w, r)
}

func newProxyHandler(distFS embed.FS, proxy *httputil.ReverseProxy, sessions http.Handler) (*proxyHandler, error) {
	sub, err := fs.Sub(distFS, "apps/foss/build")
	if err != nil {
		return nil, err
	}
	fsys := http.FS(sub)
	return &proxyHandler{
		staticFS:   fsys,
		fileServer: http.FileServer(fsys),
		proxy:      proxy,
		sessions:   sessions,
	}, nil
}

func StartProxyServer(server, wgConfigPath string) (listenAddr string, err error) {
	tunnel, remoteAddr, tunnelLabel, err := goclient.ParseServer(server, wgConfigPath)
	if err != nil {
		return "", err
	}

	// ParseServer returns the address as given, scheme included.
	scheme, hostPort := goclient.SplitServerURL(remoteAddr)
	targetURL := &url.URL{Scheme: "http", Host: hostPort}

	var dialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	if tunnel != nil {
		dialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return tunnel.Dial(ctx, addr)
		}
	}

	transport := &http.Transport{}
	if dialContext != nil {
		transport.DialContext = dialContext
	}

	if scheme == "https" {
		targetURL.Scheme = "https"
		// The node is self-signed. No client cert: one the remote cannot verify
		// makes it deny the connection outright, not fall back to anonymous.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		// A custom TLS config disables the implicit h2 attempt, which gRPC needs.
		transport.ForceAttemptHTTP2 = true
	}

	// SetURL rewrites the outbound Host to the target, unlike the old director:
	// the engine resolves relative camera stream URLs against it (image.go).
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(targetURL)
		},
	}

	webrtcAPI, err := mediaserver.NewWebRTCAPI(nil, nil)
	if err != nil {
		return "", fmt.Errorf("failed to set up WebRTC: %w", err)
	}
	// The media server runs here and reads the remote's API through the
	// tunnel, as the proxy's own identity: the remote's policy decides what
	// it may read.
	remote := &http.Client{Transport: transport}
	remoteAPI := mediaserver.ConnectConn(
		_goconnect.NewWorldServiceClient(remote, targetURL.String()),
		_goconnect.NewStreamServiceClient(remote, targetURL.String()),
	)
	remoteAPI.History = mediaserver.ConnectHistory(_goconnect.NewHistoryServiceClient(remote, targetURL.String()))
	sessions := &mediaserver.SessionServer{
		API:  webrtcAPI,
		Open: func(*http.Request) (*mediaserver.Conn, error) { return remoteAPI, nil },
	}

	handler, err := newProxyHandler(view.Dist, proxy, sessions)
	if err != nil {
		return "", fmt.Errorf("failed to create proxy handler: %w", err)
	}

	corsHandler := cors.New(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"*"},
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return "", fmt.Errorf("failed to listen on port %s: %v", port, err)
	}

	listenAddr = "localhost:" + port

	green := color.New(color.FgGreen)
	cyan := color.New(color.FgCyan)
	bold := color.New(color.Bold)

	fmt.Println()
	_, _ = green.Print("  ➜ ")
	_, _ = bold.Print("Hydris Proxy ")
	fmt.Printf("(%s)", version.Version)
	fmt.Println(" forwarding to:")
	_, _ = green.Print("  ➜ ")
	fmt.Print("Remote:  ")
	_, _ = cyan.Println(remoteAddr)
	if tunnelLabel != "" {
		_, _ = green.Print("  ➜ ")
		fmt.Print("Tunnel:  ")
		_, _ = cyan.Println(tunnelLabel)
	}
	_, _ = green.Print("  ➜ ")
	fmt.Print("Local:   ")
	_, _ = cyan.Printf("http://%s\n", listenAddr)
	fmt.Println()

	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetUnencryptedHTTP2(true)
	httpServer := &http.Server{
		Handler:   corsHandler.Handler(handler),
		Protocols: &protos,
	}
	go func() { _ = httpServer.Serve(listener) }()

	return listenAddr, nil
}
