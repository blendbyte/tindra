package api

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/blendbyte/tindra/internal/storage"
)

// realIPFromTrustedProxy sets r.RemoteAddr to the client IP from X-Forwarded-For
// or X-Real-IP, but only when the TCP connection comes from a configured trusted
// proxy CIDR. When trustedProxies is empty, the raw TCP address is always used
// and forwarded headers are ignored entirely.
func realIPFromTrustedProxy(trustedProxies []*net.IPNet) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(trustedProxies) > 0 {
				host, _, err := net.SplitHostPort(r.RemoteAddr)
				if err == nil {
					if ip := net.ParseIP(host); ip != nil && cidrContains(trustedProxies, ip) {
						if clientIP := forwardedClientIP(r.Header, trustedProxies); clientIP != nil {
							r = r.Clone(r.Context())
							r.RemoteAddr = net.JoinHostPort(clientIP.String(), "0")
						}
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// forwardedClientIP walks from the nearest forwarded hop to the first
// untrusted address. Never skip a malformed hop or fall back to another header
// when a supplied chain cannot establish a client address.
func forwardedClientIP(headers http.Header, trustedProxies []*net.IPNet) net.IP {
	if values := headers.Values("X-Forwarded-For"); len(values) > 0 {
		chain := strings.Split(strings.Join(values, ","), ",")
		for i := len(chain) - 1; i >= 0; i-- {
			ip := net.ParseIP(strings.TrimSpace(chain[i]))
			if ip == nil {
				return nil
			}
			if !cidrContains(trustedProxies, ip) {
				return ip
			}
		}
		return nil
	}
	if values := headers.Values("X-Real-IP"); len(values) == 1 {
		return net.ParseIP(strings.TrimSpace(values[0]))
	}
	return nil
}

func cidrContains(cidrs []*net.IPNet, ip net.IP) bool {
	for _, cidr := range cidrs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

func (ro *router) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; worker-src blob: 'self'; object-src 'none'; base-uri 'self'")
		if ro.cookieSecure {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// slogRequestLogger logs each HTTP request at DEBUG level via slog,
// so LOG_LEVEL=warn or higher suppresses request logs entirely.
func slogRequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Scrapes must not wait on the log sink, including with debug logging.
		if r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		ww := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(ww, r)
		slog.Debug("http",
			"method", r.Method,
			"route", routePattern(r),
			"status", ww.status,
			"ms", time.Since(start).Milliseconds(),
		)
	})
}

// routePattern returns the matched chi route (e.g. /api/auth/invite/{token})
// rather than the raw path, which can carry invite and reset tokens or the
// monitor UUIDs that authenticate cron pings.
func routePattern(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil {
		if pattern := rc.RoutePattern(); pattern != "" {
			return pattern
		}
	}
	return "unmatched"
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

// Unwrap lets ResponseController reach connection deadlines through logging.
func (sr *statusRecorder) Unwrap() http.ResponseWriter { return sr.ResponseWriter }

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func corsMiddleware(origin string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Envelope ingestion has its own wildcard CORS policy for browser SDKs
			// on customer sites; the dashboard origin must not replace it.
			if origin == "" || isEnvelopePath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Access-Control-Max-Age", "300")
			h.Set("Vary", "Origin")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// crossOriginProtection rejects state-changing browser requests that come from
// another origin (CSRF). SameSite=Strict cookies already stop cross-site
// requests; this also covers sibling subdomains and login CSRF, where no
// session cookie is involved yet. Non-browser clients (no Sec-Fetch-Site or
// Origin header) are unaffected.
func crossOriginProtection(trustedOrigins ...string) func(http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	// Browser SDKs on customer sites post envelopes cross-origin by design.
	cop.AddInsecureBypassPattern("POST /api/{projectID}/envelope/")
	for _, raw := range trustedOrigins {
		if origin := originOf(raw); origin != "" {
			if err := cop.AddTrustedOrigin(origin); err != nil {
				slog.Warn("ignoring invalid trusted origin", "origin", raw, "err", err)
			}
		}
	}
	return cop.Handler
}

// originOf reduces a configured URL such as PUBLIC_URL to scheme://host[:port].
func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// maxAPIBodyBytes caps JSON request bodies on the dashboard and REST API.
const maxAPIBodyBytes = 1 << 20

// limitAPIBody caps request bodies for every route by default. Envelope
// ingestion and sourcemap uploads enforce their own, larger limits.
func limitAPIBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isEnvelopePath(r.URL.Path) && !isSourcemapUpload(r) {
			r.Body = http.MaxBytesReader(w, r.Body, maxAPIBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// isSourcemapUpload matches POST /api/projects/{projectSlug}/sourcemaps.
func isSourcemapUpload(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/projects/")
	if !ok {
		return false
	}
	slug, ok := strings.CutSuffix(rest, "/sourcemaps")
	return ok && slug != "" && !strings.Contains(slug, "/")
}

// isEnvelopePath matches the Sentry ingestion route /api/{projectID}/envelope/.
func isEnvelopePath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/")
	if !ok {
		return false
	}
	projectID, ok := strings.CutSuffix(rest, "/envelope/")
	return ok && projectID != "" && !strings.Contains(projectID, "/")
}

type ctxKey int

const (
	ctxUserID        ctxKey = 0
	ctxTokenProjID   ctxKey = 1
	ctxUserPerms     ctxKey = 2
	ctxTokenWritable ctxKey = 3
	// ctxProjectAccess holds the storage.ProjectAccess of the caller: the projects a
	// session user may see, or the single project of a bearer token. It is the one
	// value every scope helper in scope.go reads.
	ctxProjectAccess ctxKey = 4
	// ctxAuditToken holds the *storage.AuditToken of a bearer token.
	ctxAuditToken ctxKey = 5
)

// actorFromContext returns the authenticated user ID when the request was
// made via session cookie, or nil when authenticated via Bearer token
// (tokens carry a project scope, not a user identity).
func actorFromContext(ctx context.Context) *string {
	if id, ok := ctx.Value(ctxUserID).(string); ok && id != "" {
		return &id
	}
	return nil
}

// auditTokenFromContext returns the API token that made the request, or nil when
// it was made with a session.
func auditTokenFromContext(ctx context.Context) *storage.AuditToken {
	t, _ := ctx.Value(ctxAuditToken).(*storage.AuditToken)
	return t
}

// provisioningRoutes is everything a provisioning token may call; requireAuth
// answers 403 for any other route. manage_projects alone would allow far more, such
// as creating further tokens (and so outliving its own expiry), deleting projects or
// forwarding their events elsewhere with passthrough_dsn. Reads are limited to what
// finding an existing project, its DSN key and its teams takes: no events or logs.
var provisioningRoutes = map[string]bool{
	"GET /api/projects/metadata":              true,
	"POST /api/projects":                      true,
	"PATCH /api/projects/{projectID}/privacy": true,
	"GET /api/projects/teams":                 true,
	"GET /api/projects/{projectID}/teams":     true,
	"PUT /api/projects/{projectID}/teams":     true,
	"GET /api/teams":                          true,
	"POST /api/monitors":                      true,
	"POST /api/uptime-monitors":               true,
}

// sessionContext adds a session user's identity, permissions and visible projects
// to ctx.
func (ro *router) sessionContext(ctx context.Context, session *storage.SessionIdentity) (context.Context, error) {
	access, err := storage.GetProjectAccess(ctx, ro.pool, session.UserID, session.ProjectAccess)
	if err != nil {
		return nil, err
	}
	perms := session.Permissions
	ctx = context.WithValue(ctx, ctxUserID, session.UserID)
	ctx = context.WithValue(ctx, ctxUserPerms, &perms)
	return context.WithValue(ctx, ctxProjectAccess, access), nil
}

func permsFromContext(ctx context.Context) *storage.UserPermissions {
	if p, ok := ctx.Value(ctxUserPerms).(*storage.UserPermissions); ok {
		return p
	}
	return nil
}

// requireAuth accepts either a valid session cookie or a Bearer API token.
// On success it sets ctxUserID (session) or ctxTokenProjID (token) in context.
func (ro *router) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			plaintext := strings.TrimPrefix(auth, "Bearer ")
			hash := storage.HashAPIToken(plaintext)
			tok, err := storage.GetAPITokenByHash(r.Context(), ro.pool, hash)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if tok != nil {
				if tok.TouchDue {
					ro.touchAPIToken(tok.ID)
				}
				ctx := context.WithValue(r.Context(), ctxTokenProjID, tok.ProjectID)
				ctx = context.WithValue(ctx, ctxTokenWritable, tok.Writable)
				ctx = context.WithValue(ctx, ctxAuditToken, &storage.AuditToken{ID: tok.ID, Name: tok.Name})
				tokenAccess := storage.ProjectAccess{IDs: []string{tok.ProjectID}}
				if tok.ManageProjects {
					// The pattern is known here because requireAuth runs per route, in a group.
					if !provisioningRoutes[r.Method+" "+routePattern(r)] {
						http.Error(w, "forbidden", http.StatusForbidden)
						return
					}
					tokenAccess = storage.ProjectAccess{All: true}
					ctx = context.WithValue(ctx, ctxUserPerms, &storage.UserPermissions{ManageProjects: true})
				}
				ctx = context.WithValue(ctx, ctxProjectAccess, tokenAccess)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}

		cookie, err := r.Cookie("tindra_session")
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="tindra"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		session, err := storage.GetSessionIdentity(r.Context(), ro.pool, cookie.Value)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if session == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="tindra"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !ro.allowMFAEnrollmentRequest(w, r, session) {
			return
		}
		ctx, err := ro.sessionContext(r.Context(), session)
		if err != nil {
			slog.Error("resolve project access", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requireSessionAuth only allows cookie-session auth. Used for endpoints that
// manage API tokens themselves so a token cannot create or revoke other tokens.
func (ro *router) requireSessionAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("tindra_session")
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		session, err := storage.GetSessionIdentity(r.Context(), ro.pool, cookie.Value)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if session == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !ro.allowMFAEnrollmentRequest(w, r, session) {
			return
		}
		ctx, err := ro.sessionContext(r.Context(), session)
		if err != nil {
			slog.Error("resolve project access", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Enrollment sessions can only inspect/update their own account and enroll MFA.
// Check current user state on every request so disabling MFA takes effect at once.
func (ro *router) allowMFAEnrollmentRequest(w http.ResponseWriter, r *http.Request, session *storage.SessionIdentity) bool {
	if !ro.requireMFA || session.MFAEnabled {
		return true
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/me", "PATCH /api/me", "PATCH /api/me/password",
		"POST /api/auth/mfa/setup", "POST /api/auth/mfa/confirm":
		return true
	}
	w.Header().Set("X-Tindra-MFA-Required", "setup")
	http.Error(w, "MFA setup required", http.StatusForbidden)
	return false
}

// requireProjectWrite permits writable tokens for their own project and checks
// the named user permission for sessions. Use only on projectSlug routes.
func (ro *router) requireProjectWrite(perm string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		sessionHandler := ro.requirePerm(perm)(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if projectID, token := r.Context().Value(ctxTokenProjID).(string); token {
				writable, _ := r.Context().Value(ctxTokenWritable).(bool)
				if projectID == "" || !writable {
					http.Error(w, "forbidden", http.StatusForbidden)
					return
				}
				if _, ok := ro.projectFromSlug(w, r); !ok {
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			sessionHandler.ServeHTTP(w, r)
		})
	}
}

// requirePerm enforces a named permission, held by a session user or a provisioning
// token. Project tokens carry no permissions: their writes use requireProjectWrite.
func (ro *router) requirePerm(perm string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := permsFromContext(r.Context())
			if p == nil {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if !hasPerm(p, perm) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// requireAnyPerm is requirePerm for routes open to holders of any of the perms.
func (ro *router) requireAnyPerm(perms ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := permsFromContext(r.Context())
			if p == nil || !slices.ContainsFunc(perms, func(perm string) bool { return hasPerm(p, perm) }) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// hasPerm reports whether p grants the named permission. Unknown names grant nothing.
func hasPerm(p *storage.UserPermissions, perm string) bool {
	switch perm {
	case "manage_projects":
		return p.ManageProjects
	case "manage_users":
		return p.ManageUsers
	case "manage_alerts":
		return p.ManageAlerts
	case "manage_issues":
		return p.ManageIssues
	}
	return false
}

// Last-use writes are best effort. Keep at most four in flight per router and
// one per token; saturated or failed touches can retry on a later request.
func (ro *router) touchAPIToken(id string) {
	ro.tokenTouchMu.Lock()
	if _, active := ro.tokenTouches[id]; active || len(ro.tokenTouches) >= 4 {
		ro.tokenTouchMu.Unlock()
		return
	}
	if ro.tokenTouches == nil {
		ro.tokenTouches = make(map[string]struct{})
	}
	ro.tokenTouches[id] = struct{}{}
	ro.tokenTouchMu.Unlock()
	go func() {
		defer func() { ro.tokenTouchMu.Lock(); delete(ro.tokenTouches, id); ro.tokenTouchMu.Unlock() }()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		storage.TouchAPIToken(ctx, ro.pool, id)
	}()
}
