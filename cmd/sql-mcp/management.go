package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/longkeyy/sqlx-mcp-server/internal/adminauth"
	"github.com/longkeyy/sqlx-mcp-server/internal/config"
	"github.com/longkeyy/sqlx-mcp-server/internal/instances"
	"github.com/longkeyy/sqlx-mcp-server/internal/routing"
	sqlmcp "github.com/longkeyy/sqlx-mcp-server/internal/server"
	"github.com/longkeyy/sqlx-mcp-server/internal/tokens"
	"github.com/longkeyy/sqlx-mcp-server/internal/webui"
	"github.com/mark3labs/mcp-go/mcp"
)

func runManagedServe(ctx context.Context, cfg *config.AppConfig, logger *log.Logger) int {
	manager, auth, err := openStores(cfg.DataDir, cfg.AuthToken, cfg.Databases)
	if err != nil {
		logger.Printf("Startup error: %v", err)
		return exitRuntime
	}
	defer manager.Close()
	defer auth.Close()
	// The stores have created the data directory, which holds the password file.
	guard, err := adminauth.Load(cfg.AdminToken, cfg.DataDir,
		adminauth.WithLogger(logger),
		adminauth.WithAllowedHosts(cfg.AllowedHosts),
		adminauth.WithMCPToken(cfg.AuthToken))
	if err != nil {
		logger.Printf("Startup error: %v", err)
		return exitRuntime
	}
	if len(cfg.AllowedHosts) > 0 {
		logger.Printf("Allowed hosts: %s (and loopback names)", strings.Join(cfg.AllowedHosts, ", "))
	}
	router, err := newManagedRouter(manager, auth, routing.WithAllowedHosts(cfg.AllowedHosts))
	if err != nil {
		logger.Printf("MCP router: %v", err)
		return exitRuntime
	}
	defer router.Close()
	handler, endStreams := newManagedHandler(manager, auth, router, guard)
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		logger.Printf("cannot listen: %v", err)
		return exitRuntime
	}
	logAdminAccess(logger, guard, listener.Addr(), cfg.DataDir)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	// SSE and Streamable HTTP GET streams only end when their request context
	// does; end them as soon as shutdown starts so draining is prompt.
	srv.RegisterOnShutdown(endStreams)
	logger.Printf("Serving management UI and MCP on http://%s", listener.Addr())
	return serveHTTP(ctx, srv, listener, logger, shutdownTimeout)
}

// openStores opens the instance store and the token store in dataDir, with
// the instances from the environment, and links them. A token can be limited
// only to instances that exist, those from the environment included; creating
// or deleting a stored instance drops the grants held under its ID, so no
// token reaches a new instance before it is granted. On error nothing is left
// open.
func openStores(dataDir, legacyToken string, databases []config.DatabaseConfig) (*instances.Manager, *tokens.Manager, error) {
	manager, err := instances.Open(dataDir)
	if err != nil {
		return nil, nil, fmt.Errorf("management store: %w", err)
	}
	manager.SetExternal(databases)
	auth, err := tokens.Open(dataDir, legacyToken, tokens.WithInstanceIDs(func(ctx context.Context) ([]string, error) {
		configs, err := manager.List(ctx)
		if err != nil {
			return nil, err
		}
		ids := make([]string, len(configs))
		for i, c := range configs {
			ids[i] = c.ID
		}
		return ids, nil
	}))
	if err != nil {
		_ = manager.Close()
		return nil, nil, fmt.Errorf("token store: %w", err)
	}
	manager.SetForget(auth.ForgetInstance)
	return manager, auth, nil
}

// legacyTokenFile is the file that earlier versions generated to hold the admin
// token. Nothing reads it any more.
const legacyTokenFile = "admin-token"

// logAdminAccess says how the management UI is signed in to, and warns when the
// way it is left open or the file left behind by an earlier version may surprise
// the operator. It never logs a password, a token or a hash.
func logAdminAccess(logger *log.Logger, guard *adminauth.Guard, listening net.Addr, dataDir string) {
	if guard.HasAdminToken() {
		logger.Printf("Admin token: from ADMIN_TOKEN or --admin-token")
	}
	state, problem := guard.Password()
	switch {
	case state == adminauth.PasswordSet:
		logger.Printf("Admin password: set (%s)", guard.PasswordPath())
	case state == adminauth.PasswordUnusable:
		logger.Printf("Warning: %v; signing in with the password is refused until it is fixed. To forget the password, run: "+
			"sql-mcp admin reset-password --data-dir %q", problem, filepath.Dir(guard.PasswordPath()))
	case guard.HasAdminToken():
		logger.Printf("Admin password: none; the management UI signs in with ADMIN_TOKEN")
	default:
		logger.Printf("Admin password: not set yet; the first visitor to open the management UI chooses it")
	}

	open := guard.SetupOpen()
	if tcp, ok := listening.(*net.TCPAddr); open && !(ok && tcp.IP.IsLoopback()) {
		logger.Printf("Warning: no admin password is set and the server listens on %s: whoever opens the management UI first "+
			"chooses the password and then controls the server; set ADMIN_TOKEN, or open the UI now and choose the password yourself", listening)
	}
	if legacy := filepath.Join(dataDir, legacyTokenFile); fileExists(legacy) {
		if open {
			logger.Printf("Warning: %s is not read any more and its token opens nothing: the first visitor to open the management UI chooses a password instead", legacy)
		} else {
			logger.Printf("%s is not read any more and its token opens nothing; you can delete it", legacy)
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// newManagedRouter builds the MCP router over the instance manager. Every tool
// call is authorized against the token store, for its target instance, using
// the credential that the HTTP middleware put in the request context; the
// token's scope also decides which instances list_instances shows and which
// fixed endpoints open. SSE streams opened under /t/<token> announce their
// message endpoint under the same prefix. The extra options come after these
// and apply to every route the router serves.
func newManagedRouter(manager *instances.Manager, auth *tokens.Manager, extra ...routing.Option) (*routing.Router, error) {
	options := []routing.Option{
		routing.WithAuthorizer(func(ctx context.Context, instance, tool string) error {
			return auth.Authorize(tokens.TokenFromContext(ctx), instance, tool)
		}),
		routing.WithScope(func(ctx context.Context) (func(string) bool, error) {
			scope, err := auth.Scope(tokens.TokenFromContext(ctx))
			if err != nil {
				return nil, err
			}
			return scope.Allows, nil
		}),
		routing.WithBasePath(func(r *http.Request) string {
			return tokens.PathPrefix(r.Context())
		}),
	}
	return routing.New(manager, append(options, extra...)...)
}

// newManagedHandler assembles every route `serve` exposes. It also returns the
// function to call when shutdown starts: it cancels the GET requests in
// flight, which ends the long-lived streams.
//
// /healthz and the UI files need no credentials: liveness probes must work,
// and neither exposes data. Every /api route, including the 404 for unknown
// ones, needs the admin token or a session, in the Authorization header, except
// the three that sign in (see adminauth.Guard.Register). The MCP routes need an
// MCP token, in the Authorization header, in ?token= or in the path:
// /t/<token>/ followed by an MCP route. Neither kind of token opens the other's
// routes.
func newManagedHandler(manager *instances.Manager, auth *tokens.Manager, router *routing.Router, guard *adminauth.Guard) (http.Handler, func()) {
	api := http.NewServeMux()
	api.Handle("/api/tokens", auth.Handler())
	api.Handle("/api/tokens/", auth.Handler())
	admin := manager.Handler()
	api.Handle("/api/connection/test", admin)
	api.Handle("/api/connection/test/", admin)
	api.Handle("/api/settings", admin)
	api.Handle("/api/settings/", admin)
	api.Handle("/api/instances", admin)
	api.Handle("/api/instances/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/instances/"), "/")
		if len(parts) >= 2 && parts[1] == "objects" {
			serveMetadata(w, r, router, parts)
			return
		}
		admin.ServeHTTP(w, r)
	}))
	api.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { writeJSONError(w, 404, "unknown API endpoint") })

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthzHandler)
	guard.Register(mux, api)
	mux.Handle("/api/", guard.Middleware(api))
	protected := auth.Middleware(router)
	for _, path := range []string{"/mcp", "/sse", "/message", "/db/"} {
		mux.Handle(path, protected)
	}
	// Behind the token in the path comes the router alone, so /t/<token>/
	// opens no /api route and no UI file.
	pathTokens := auth.PathMiddleware(router)
	// The mux also sends the escaped spelling /%74/ here, which
	// PathMiddleware refuses.
	mux.Handle("/t/", pathTokens)
	mux.Handle("/", webui.Handler())
	streams := newStreamShutdown()
	return streams.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Paths under /t/ skip the mux: it would redirect a path holding //,
		// . or .. to its cleaned form before the token is checked, escaping
		// an encoded token a second time on the way. Such a path is no MCP
		// route, so PathMiddleware and the router refuse it.
		if strings.HasPrefix(r.URL.EscapedPath(), "/t/") {
			pathTokens.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})), streams.end
}

func serveMetadata(w http.ResponseWriter, r *http.Request, router *routing.Router, parts []string) {
	if r.Method != http.MethodGet {
		writeJSONError(w, 405, "method not allowed")
		return
	}
	tool := "list_objects"
	args := map[string]any{}
	if len(parts) == 3 && parts[2] == "describe" {
		tool = "describe_object"
	} else if len(parts) != 2 {
		writeJSONError(w, 404, "not found")
		return
	}
	for key, values := range r.URL.Query() {
		if len(values) != 1 {
			writeJSONError(w, 400, "duplicate query parameter")
			return
		}
		value := values[0]
		switch key {
		case "page_size":
			n, err := strconv.Atoi(value)
			if err != nil {
				writeJSONError(w, 400, "invalid page_size")
				return
			}
			args[key] = n
		case "group_shards":
			b, err := strconv.ParseBool(value)
			if err != nil {
				writeJSONError(w, 400, "invalid group_shards")
				return
			}
			args[key] = b
		case "type", "pattern", "cursor", "group_id", "object_name", "object_type":
			args[key] = value
		default:
			writeJSONError(w, 400, "unknown metadata parameter")
			return
		}
	}
	result, err := router.CallMetadata(r.Context(), parts[0], tool, args)
	for _, safe := range []error{sqlmcp.ErrMetadataInvisible, sqlmcp.ErrMetadataPermission, sqlmcp.ErrMetadataQuery} {
		if errors.Is(err, safe) {
			writeJSONError(w, http.StatusBadRequest, safe.Error())
			return
		}
	}
	if err != nil || result == nil {
		writeJSONError(w, 503, "metadata unavailable")
		return
	}
	if result.IsError {
		writeJSONError(w, 400, "metadata request failed; check instance and parameters")
		return
	}
	for _, content := range result.Content {
		if text, ok := content.(mcp.TextContent); ok {
			if !json.Valid([]byte(text.Text)) {
				break
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprint(w, text.Text)
			return
		}
	}
	writeJSONError(w, 500, "invalid metadata response")
}
