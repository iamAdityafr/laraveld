package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultHTTPAddr = "127.0.0.1:8765"
	defaultHTTPPath = "/mcp"

	sessionTTL = 30 * time.Minute

	// readHeaderTimeout bounds slow-loris clients; shutdownTimeout is how long
	// in-flight requests get to drain on SIGINT/SIGTERM.
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

// httpOptions is where serveHTTP listens and the bearer token it requires.
type httpOptions struct {
	addr, path string
	// authToken, when set, is required of every client (LARAVELD_TOKEN).
	authToken string
}

// authMiddleware enforces the bearer token want (LARAVELD_TOKEN) when
// configured. When no token is set it is a no-op, preserving the zero-config
// local flow.
func authMiddleware(want string, next http.Handler) http.Handler {
	if want == "" {
		return next
	}

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		got := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		if got == "" {
			got = req.Header.Get("X-Mcp-Token")
		}

		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			writer.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(writer, "unauthorized", http.StatusUnauthorized)

			return
		}

		next.ServeHTTP(writer, req)
	})
}

func ensureLeadingSlash(path string) string {
	if path == "" {
		return defaultHTTPPath
	}

	if !strings.HasPrefix(path, "/") {
		return "/" + path
	}

	return path
}

// serveHTTP runs the MCP server over the SDK's Streamable HTTP transport on a
// single endpoint, with idle-session reaping. The handler exposes request
// headers to tool handlers (header-pinned roots). Shuts down when ctx is
// cancelled. A returned error is ready to log as-is.
func serveHTTP(ctx context.Context, getServer func(*http.Request) *mcp.Server, opts httpOptions) error {
	// The SDK defaults are what we want for everything but the session TTL.
	streamOpts := new(mcp.StreamableHTTPOptions)
	streamOpts.SessionTimeout = sessionTTL

	handler := mcp.NewStreamableHTTPHandler(getServer, streamOpts)

	mux := http.NewServeMux()
	mux.Handle(opts.path, authMiddleware(opts.authToken, handler))
	mux.HandleFunc("/healthz", func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`{"status":"ok"}`))
	})

	// net/http defaults for everything else; only the header timeout differs.
	httpSrv := new(http.Server)
	httpSrv.Addr = opts.addr
	httpSrv.Handler = mux
	httpSrv.ReadHeaderTimeout = readHeaderTimeout

	go func() {
		<-ctx.Done()
		// ctx is already done here; WithoutCancel keeps its values but gives
		// Shutdown its own deadline to drain in-flight requests.
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()

		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	logf("listening on http://%s%s (MCP Streamable HTTP)", opts.addr, opts.path)

	err := httpSrv.ListenAndServe()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("http server error: %w", err)
	}

	return nil
}
