package tokens

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// tokenPathPrefix starts the routes that carry an MCP token in the URL path:
// /t/<token>/mcp, /t/<token>/db/<id>/sse and so on.
const tokenPathPrefix = "/t/"

type pathPrefixContextKey struct{}

// PathPrefix returns the "/t/<token>" prefix that PathMiddleware removed from
// the request path, escaped as the client sent it, or "" when the request did
// not come in through PathMiddleware. SSE streams announce their message
// endpoint under it, so clients post their messages the way they connected.
func PathPrefix(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	prefix, _ := ctx.Value(pathPrefixContextKey{}).(string)
	return prefix
}

// PathMiddleware serves MCP routes that carry the token in the URL path, for
// clients that can only be given an address: /t/<token>/db/app/mcp reaches
// next as /db/app/mcp. The token is the first segment after /t/,
// percent-encoded where needed. Only that token counts: the Authorization
// header and ?token= are ignored.
//
// A path with no token, or with nothing after it, gets 404. Otherwise the
// token is checked as Middleware checks one: 401 when it is wrong, 503 when
// the store fails, and through during bootstrap. Tool permissions are still
// checked on every call with Authorize(TokenFromContext(ctx), instance, tool),
// and PathPrefix(ctx) returns the prefix.
func (m *Manager) PathMiddleware(next http.Handler) http.Handler {
	if next == nil {
		panic("tokens: PathMiddleware requires a non-nil handler")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix, token, rest, ok := splitTokenPath(r.URL.EscapedPath())
		if !ok {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), queryBudget)
		_, err := m.authenticate(ctx, token)
		cancel()
		if err != nil {
			writeAuthFailure(w, err, true)
			return
		}

		ctx = context.WithValue(withToken(r.Context(), token), pathPrefixContextKey{}, prefix)
		inner := r.WithContext(ctx)
		// Like http.StripPrefix, but on the escaped path, so an escaped
		// token or instance ID keeps its meaning.
		u := *r.URL
		u.Path, _ = url.PathUnescape(rest) // splitTokenPath checked the escaping.
		u.RawPath = rest
		inner.URL = &u
		next.ServeHTTP(w, inner)
	})
}

// splitTokenPath splits the escaped path /t/<token>/<rest> into the prefix
// /t/<token> as sent, the decoded token, and the escaped rest, which starts
// with a slash.
func splitTokenPath(escaped string) (prefix, token, rest string, ok bool) {
	after, found := strings.CutPrefix(escaped, tokenPathPrefix)
	if !found {
		return "", "", "", false
	}
	segment, tail, found := strings.Cut(after, "/")
	if !found {
		return "", "", "", false
	}
	token, err := url.PathUnescape(segment)
	if err != nil {
		return "", "", "", false
	}
	token = strings.TrimSpace(token)
	// A client resolving an announced message endpoint would read "." and
	// ".." as dot segments, even percent-encoded.
	if token == "" || token == "." || token == ".." {
		return "", "", "", false
	}
	rest = "/" + tail
	if _, err := url.PathUnescape(rest); err != nil {
		return "", "", "", false
	}
	return tokenPathPrefix + segment, token, rest, true
}
