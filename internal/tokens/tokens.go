// Package tokens provides persistent API token management and per-tool,
// per-instance authorization for HTTP transports.
//
// Tokens are stored as SHA-256 digests inside tokens.sqlite in the configured
// data directory; the plaintext secret is returned only once when it is
// created. A token reaches every instance, or only the instances it was
// created for. The package has no dependency on the router, MCP server or
// instance registry: callers pass WithInstanceIDs to Open, mount Middleware()
// around transport HTTP handlers, and PathMiddleware() under /t/ for the token
// in the path, mount Handler() on the management API outside both, call
// Authorize(tokens.TokenFromContext(ctx), instance, toolName) before every
// tool call, Scope to filter instances, and ForgetInstance when an instance
// is created or deleted.
package tokens

import (
	"context"
	"errors"
)

var (
	// ErrUnauthorized reports a missing, unknown or revoked credential.
	ErrUnauthorized = errors.New("tokens: unauthorized")
	// ErrForbidden reports an authenticated credential that may not invoke the
	// requested tool (for example, execute without allow_execute).
	ErrForbidden = errors.New("tokens: forbidden")
	// ErrConflict reports that an instance named by a new token was deleted or
	// created again while the token was being created. Nothing was stored, and
	// the request may be repeated.
	ErrConflict = errors.New("tokens: an instance changed while the token was created")
	// ErrClosed reports that the manager was closed and can no longer serve
	// requests. Authorization fails closed in that state.
	ErrClosed = errors.New("tokens: manager closed")
)

type tokenContextKey struct{}

// TokenFromContext returns the credential stored by Middleware. It returns an
// empty string when the context is nil, has no credential, or the credential
// was stored as empty (anonymous bootstrap access).
func TokenFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	token, _ := ctx.Value(tokenContextKey{}).(string)
	return token
}

func withToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, tokenContextKey{}, token)
}
