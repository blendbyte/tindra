package api

import (
	"context"
	"encoding/json"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blendbyte/tindra/internal/alerts"
	"github.com/blendbyte/tindra/internal/ingest"
	"github.com/blendbyte/tindra/internal/sourcemaps"
)

func init() {
	// Distroless and other minimal container images lack a system mime.types
	// database, causing http.FileServer to fall back to text/plain for JS/CSS.
	// Register the types we serve explicitly so they are always correct.
	for ext, typ := range map[string]string{
		".js":    "text/javascript; charset=utf-8",
		".mjs":   "text/javascript; charset=utf-8",
		".css":   "text/css; charset=utf-8",
		".woff2": "font/woff2",
		".svg":   "image/svg+xml",
		// Browsers ignore a web app manifest served with another type.
		".webmanifest": "application/manifest+json",
	} {
		if err := mime.AddExtensionType(ext, typ); err != nil {
			panic(err)
		}
	}
}

type router struct {
	tokenTouchMu           sync.Mutex
	tokenTouches           map[string]struct{}
	pool                   *pgxpool.Pool
	buf                    *ingest.Buffer
	txBuf                  *ingest.TransactionBuffer
	logBuf                 *ingest.LogBuffer
	profBuf                *ingest.ProfileBuffer
	encodeProfile          func(string, *ingest.Profile) (ingest.BufferedProfile, error)
	smStore                *sourcemaps.Store
	oauthProviders         []oauthProvider
	ssoOnly                bool
	cookieSecure           bool
	corsOrigin             string
	publicURL              string
	statsAPIKey            string
	billingURL             string
	projectLimit           atomic.Int64
	eventLimit             atomic.Int64
	userLimit              atomic.Int64
	logRowLimit            int
	txRowLimit             int
	evaluator              *alerts.Evaluator
	passthroughClient      *http.Client
	forwarder              *ingest.Forwarder
	projectKeys            *projectKeyCache   // envelope public-key lookups
	monthlyCount           *monthlyCountCache // EVENT_LIMIT checks
	observations           *observationDedup  // setup observation writes
	unknownKeyRL           *rateLimiter       // per-IP budget for invalid DSN keys
	retentionDays          int
	webhookAllowPrivateIPs bool
	requireMFA             bool
	trustedProxies         []*net.IPNet
	loginEmailRL           *rateLimiter
	envelopeRL             *rateLimiter
	cronPingRL             *rateLimiter
	passwordResetActive    atomic.Int32
	startedAt              time.Time
	versionMu              sync.RWMutex
	latestVersion          string
	releaseURL             string
}

// Handle wraps the HTTP handler returned by NewRouter and exposes SetLimits
// for updating plan quotas at runtime without restarting the process.
type Handle struct {
	http.Handler
	ro *router
}

// SetLimits atomically updates the project, event, and user limits.
// Safe to call from any goroutine while the server is running.
func (h *Handle) SetLimits(projectLimit, eventLimit, userLimit int) {
	h.ro.projectLimit.Store(int64(projectLimit))
	h.ro.eventLimit.Store(int64(eventLimit))
	h.ro.userLimit.Store(int64(userLimit))
}

// SetRowLimits stores the per-project row caps for logs and transactions.
// These are read-only after startup so a plain int is sufficient.
// Close drains queued passthrough forwards. Call it after the HTTP server has
// stopped accepting requests.
func (h *Handle) Close(ctx context.Context) error {
	return h.ro.forwarder.Close(ctx)
}

// Passthrough runs a few concurrent upstream deliveries and queues a bounded
// number more; beyond that envelopes are dropped rather than buffered.
const (
	passthroughWorkers   = 4
	passthroughQueueSize = 256
)

func (h *Handle) SetRowLimits(logRowLimit, txRowLimit int) {
	h.ro.logRowLimit = logRowLimit
	h.ro.txRowLimit = txRowLimit
}

// Config holds what NewRouter needs. Zero values are safe for tests: no
// limits, no rate limiting and no optional integrations.
type Config struct {
	Pool         *pgxpool.Pool
	Events       *ingest.Buffer
	Transactions *ingest.TransactionBuffer
	Logs         *ingest.LogBuffer
	Profiles     *ingest.ProfileBuffer
	Sourcemaps   *sourcemaps.Store
	// OAuthProviders comes from LoadOAuthProviders.
	OAuthProviders []oauthProvider

	CookieSecure bool
	CORSOrigin   string
	PublicURL    string
	StatsAPIKey  string
	BillingURL   string

	RetentionDays     int
	ProjectLimit      int
	EventLimit        int
	UserLimit         int
	RateLimitLogin    int
	RateLimitEnvelope int

	Evaluator              *alerts.Evaluator
	WebhookAllowPrivateIPs bool
	RequireMFA             bool
	TrustedProxies         []*net.IPNet
}

func NewRouter(cfg Config) *Handle {
	ro := &router{
		pool:                   cfg.Pool,
		buf:                    cfg.Events,
		txBuf:                  cfg.Transactions,
		logBuf:                 cfg.Logs,
		smStore:                cfg.Sourcemaps,
		oauthProviders:         cfg.OAuthProviders,
		ssoOnly:                oauthConfigured(),
		cookieSecure:           cfg.CookieSecure,
		corsOrigin:             cfg.CORSOrigin,
		publicURL:              cfg.PublicURL,
		profBuf:                cfg.Profiles,
		encodeProfile:          ingest.NewBufferedProfile,
		statsAPIKey:            cfg.StatsAPIKey,
		billingURL:             cfg.BillingURL,
		retentionDays:          cfg.RetentionDays,
		evaluator:              cfg.Evaluator,
		passthroughClient:      alerts.NewWebhookClient(cfg.WebhookAllowPrivateIPs),
		webhookAllowPrivateIPs: cfg.WebhookAllowPrivateIPs,
		requireMFA:             cfg.RequireMFA,
		trustedProxies:         cfg.TrustedProxies,
		startedAt:              time.Now().UTC(),
	}
	ro.projectLimit.Store(int64(cfg.ProjectLimit))
	ro.eventLimit.Store(int64(cfg.EventLimit))
	ro.userLimit.Store(int64(cfg.UserLimit))

	loginRL := newRateLimiter(cfg.RateLimitLogin, 15*time.Minute)
	resetRL := newRateLimiter(cfg.RateLimitLogin, 15*time.Minute)
	pushRotateRL := newRateLimiter(30, 15*time.Minute)
	// Re-confirmations get their own budget so users behind one address do not
	// use up each other's sign-ins. Guessing is limited per session as well.
	reauthIPRL := newRateLimiter(cfg.RateLimitLogin, 15*time.Minute)
	ro.forwarder = ingest.NewForwarder(ro.passthroughClient, passthroughWorkers, passthroughQueueSize)
	ro.projectKeys = newProjectKeyCache(10_000)
	ro.monthlyCount = &monthlyCountCache{}
	ro.observations = newObservationDedup()
	ro.unknownKeyRL = newRateLimiter(60, time.Minute)
	ro.unknownKeyRL.maxKeys = 100_000
	ro.envelopeRL = newRateLimiter(cfg.RateLimitEnvelope, time.Minute)
	ro.loginEmailRL = newRateLimiter(cfg.RateLimitLogin, 15*time.Minute)
	ro.cronPingRL = newRateLimiter(5, time.Minute)
	// Monitor IDs come from the URL, so cap how many distinct keys an attacker
	// can make the limiter remember.
	ro.cronPingRL.maxKeys = 100_000

	r := chi.NewRouter()
	r.Use(realIPFromTrustedProxy(ro.trustedProxies))
	r.Use(corsMiddleware(ro.corsOrigin))
	r.Use(limitAPIBody)
	r.Use(crossOriginProtection(ro.publicURL, ro.corsOrigin))
	r.Use(ro.securityHeaders)
	r.Use(slogRequestLogger)
	r.Use(middleware.Recoverer)
	r.Use(investigationContext)

	r.Get("/healthz", ro.healthz)
	r.Get("/metrics", ro.handleIngestionMetrics)
	r.Get("/assets/email-logo.png", ro.handleEmailLogo)

	// Envelope ingestion authenticates and rate-limits by the public key's project.
	r.Options("/api/{projectID}/envelope/", ro.handleEnvelopeCORS)
	r.Post("/api/{projectID}/envelope/", ro.handleEnvelope)

	authBody := limitAuthBody(authBodyReadTimeout)
	r.With(authBody, loginRL.limitByIP()).Post("/api/auth/login", ro.handleLogin)
	r.With(authBody).Post("/api/auth/logout", ro.handleLogout)
	r.With(authBody, loginRL.limitByIP()).Post("/api/auth/mfa/verify", ro.handleMFAVerify)

	// Invite accept - public, no auth required.
	r.With(authBody).Get("/api/auth/invite/{token}", ro.handleGetInvite)
	r.With(authBody).Post("/api/auth/invite/{token}/accept", ro.handleAcceptInvite)

	// Password reset - public, no auth required.
	r.With(authBody, resetRL.limitByIP()).Get("/api/auth/password-reset/{token}", ro.handleGetPasswordReset)
	r.With(authBody, resetRL.limitByIP()).Post("/api/auth/password-reset/{token}", ro.handleDoPasswordReset)

	// Web Push subscription rotation, sent by the service worker without a
	// session; the old subscription's auth secret authenticates it.
	// Two endpoints of up to 2048 bytes each do not fit the 4 KB auth limit.
	r.With(limitBody(16<<10, authBodyReadTimeout), pushRotateRL.limitByIP()).Post("/api/push/rotate", ro.handleRotatePushSubscription)
	// The VAPID public key is public by design; the worker needs it then too.
	r.Get("/api/push/config", ro.handleGetPushConfig)

	// Public config (no auth needed).
	r.Get("/api/config", ro.handleGetConfig)

	// OAuth/OIDC - no prior auth needed.
	r.With(authBody).Get("/api/auth/providers", ro.handleListProviders)
	r.With(authBody).Get("/api/auth/{provider}/redirect", ro.handleOAuthRedirect)
	r.With(authBody).Get("/api/auth/{provider}/callback", ro.handleOAuthCallback)

	// Stats endpoint - authenticated by STATS_API_KEY bearer token, no session required.
	r.Get("/api/stats", ro.handleGetStats)

	// Bearer token or session cookie accepted for data-read/write routes.
	r.Group(func(r chi.Router) {
		r.Use(ro.requireAuth)

		// Global (cross-project) endpoints used by the SPA.
		r.Get("/api/settings", ro.handleGetSettings)
		r.Get("/api/me", ro.handleGetMe)
		r.Patch("/api/me", ro.handleUpdateMe)
		r.Get("/api/users", ro.handleListUsers)
		r.Get("/api/projects", ro.handleListProjects)
		r.Get("/api/projects/metadata", ro.handleListProjectMetadata)
		r.Get("/api/environments", ro.handleEnvironments)
		r.Get("/api/projects/stats", ro.handleGetProjectStats)
		r.Get("/api/projects/performance", ro.handleGetProjectPerformance)
		r.Get("/api/setup-status", ro.handleSetupProjects)
		r.With(ro.requirePerm("manage_projects")).Post("/api/projects", ro.handleCreateProject)
		r.Get("/api/projects/{projectID}/quota", ro.handleGetProjectQuota)
		r.With(ro.requirePerm("manage_projects")).Patch("/api/projects/{projectID}", ro.handleUpdateProject)
		r.With(ro.requirePerm("manage_projects")).Patch("/api/projects/{projectID}/privacy", ro.handleUpdateProjectPrivacy)
		r.With(ro.requirePerm("manage_projects")).Delete("/api/projects/{projectID}", ro.handleDeleteProject)
		// Which teams a project belongs to. Their members see it, and so does every user
		// with access to all projects, so these links cannot lock anyone out.
		r.With(ro.requirePerm("manage_projects")).Get("/api/projects/teams", ro.handleListProjectTeams)
		projectTeams := r.With(ro.requirePerm("manage_projects"), requireUUIDParams("projectID"))
		projectTeams.Get("/api/projects/{projectID}/teams", ro.handleGetProjectTeams)
		projectTeams.Put("/api/projects/{projectID}/teams", ro.handleSetProjectTeams)
		r.Get("/api/app-users", ro.handleListAppUsers)
		r.Get("/api/issues", ro.handleListAllIssues)
		r.Get("/api/issues/overview", ro.handleDashboardIssues)
		r.Get("/api/issues/attention", ro.handleAttentionIssues)
		r.Get("/api/issues/export", ro.handleExportIssues)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}", ro.handleGetIssueGlobal)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}/events/histogram", ro.handleGetIssueHistogram)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}/events", ro.handleListEventsForIssue)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}/events/latest", ro.handleGetLatestEventGlobal)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}/trace", ro.handleGetIssueTrace)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}/tags", ro.handleGetIssueTags)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}/history", ro.handleGetIssueHistory)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}/perf-events", ro.handleListPerfEvents)
		r.With(ro.issueRefParam).Get("/api/issues/{issueID}/comments", ro.handleListComments)
		r.Get("/api/transactions", ro.handleListAllTransactions)
		r.Get("/api/transactions/summaries", ro.handleListTransactionSummaries)
		r.Get("/api/transactions/timeseries", ro.handleTransactionTimeseries)
		r.Get("/api/transactions/counts", ro.handleTransactionCounts)
		r.Get("/api/transactions/{txID}", ro.handleGetTransactionGlobal)
		r.Get("/api/transactions/{txID}/spans", ro.handleGetSpansGlobal)
		r.Get("/api/transactions/{txID}/errors", ro.handleGetTransactionErrors)
		r.Get("/api/transactions/{txID}/flamegraph", ro.handleGetTransactionFlameGraph)
		r.Get("/api/spans/db", ro.handleSpanSummaries("db"))
		r.Get("/api/spans/db/timeseries", ro.handleSpanTimeseries("db"))
		r.Get("/api/spans/cache", ro.handleSpanSummaries("cache"))
		r.Get("/api/spans/cache/timeseries", ro.handleSpanTimeseries("cache"))
		r.Get("/api/spans/jobs", ro.handleSpanSummaries("job"))
		r.Get("/api/spans/jobs/timeseries", ro.handleSpanTimeseries("job"))
		r.Get("/api/spans/samples", ro.handleSpanSamples)
		r.Get("/api/vitals", ro.handleGetWebVitals)
		r.Get("/api/vitals/pages", ro.handleGetWebVitalsPages)
		r.Get("/api/tokens", ro.handleListAllTokens)

		// manage_projects: token write operations (a token grants project-scoped write access,
		// so creating or revoking one is equivalent to granting/removing that access).
		r.With(ro.requirePerm("manage_projects")).Post("/api/tokens", ro.handleCreateTokenGlobal)
		r.With(ro.requirePerm("manage_projects")).Patch("/api/tokens/{tokenID}", ro.handleUpdateTokenGlobal)
		r.With(ro.requirePerm("manage_projects")).Delete("/api/tokens/{tokenID}", ro.handleDeleteTokenGlobal)
		r.Get("/api/logs/count", ro.handleCountLogs)
		r.Get("/api/logs", ro.handleListLogs)
		r.Get("/api/releases", ro.handleListReleases)
		r.Get("/api/releases/metadata", ro.handleListReleaseMetadata)
		r.Get("/api/releases/health", ro.handleRecentReleaseHealth)
		r.Get("/api/releases/{releaseID}", ro.handleGetRelease)
		r.Get("/api/releases/{releaseID}/issues", ro.handleGetReleaseIssues)
		r.Get("/api/releases/{releaseID}/transactions", ro.handleGetReleaseTransactions)
		r.With(ro.requirePerm("manage_users")).Get("/api/audit", ro.handleListAuditLog)
		r.With(ro.requirePerm("manage_projects")).Get("/api/instance/health", ro.handleGetInstanceHealth)
		r.With(ro.requirePerm("manage_projects")).Get("/api/instance/ingestion", ro.handleIngestionStatus)

		r.Get("/api/projects/{projectSlug}/issues", ro.handleListIssues)
		r.Get("/api/projects/{projectSlug}/issues/{issueID}", ro.handleGetIssue)
		r.Get("/api/projects/{projectSlug}/issues/{issueID}/fingerprints", ro.handleGetIssueFingerprints)
		r.Get("/api/projects/{projectSlug}/issues/{issueID}/events/latest", ro.handleGetLatestEvent)

		// Register /stats before /{txID} so chi's literal match takes priority.
		r.Get("/api/projects/{projectSlug}/transactions", ro.handleListTransactions)
		r.Get("/api/projects/{projectSlug}/transactions/stats", ro.handleTransactionStats)
		r.Get("/api/projects/{projectSlug}/transactions/{txID}", ro.handleGetTransaction)

		r.Get("/api/projects/{projectSlug}/sourcemaps", ro.handleListSourcemaps)
		r.Get("/api/projects/{projectSlug}/setup-status", ro.handleSetupStatus)
		r.Post("/api/projects/{projectSlug}/setup-checks", ro.handleStartSetupCheck)
		r.Get("/api/projects/{projectSlug}/setup-sourcemaps", ro.handleVerifySetupSourcemaps)

		// Comments are open to all authenticated users.
		r.With(ro.issueRefParam).Post("/api/issues/{issueID}/comments", ro.handleCreateComment)
		r.Put("/api/comments/{commentID}", ro.handleUpdateComment)
		r.Delete("/api/comments/{commentID}", ro.handleDeleteComment)

		// manage_issues: write operations on issues.
		r.With(ro.requirePerm("manage_issues")).Patch("/api/issues/bulk", ro.handleBulkUpdateIssues)
		r.With(ro.requirePerm("manage_issues"), ro.issueRefParam).Patch("/api/issues/{issueID}", ro.handleUpdateIssueGlobal)
		r.With(ro.requireProjectWrite("manage_issues")).Patch("/api/projects/{projectSlug}/issues/{issueID}", ro.handleUpdateIssue)
		r.With(ro.requireProjectWrite("manage_issues")).Post("/api/projects/{projectSlug}/issues/merge", ro.handleMergeIssues)
		r.With(ro.requireProjectWrite("manage_issues")).Post("/api/projects/{projectSlug}/issues/{issueID}/unmerge", ro.handleUnmergeIssue)

		// Source-map writes allow scoped writable tokens or manage_projects sessions.
		r.With(ro.requireProjectWrite("manage_projects")).Post("/api/projects/{projectSlug}/sourcemaps", ro.handleUploadSourcemap)
		r.With(ro.requireProjectWrite("manage_projects")).Delete("/api/projects/{projectSlug}/sourcemaps/{smID}", ro.handleDeleteSourcemap)

		// manage_users: invite management, user deletion, permission management, and admin user actions.
		r.With(ro.requirePerm("manage_users")).Post("/api/invites", ro.handleCreateInvite)
		r.With(ro.requirePerm("manage_users")).Get("/api/invites", ro.handleListInvites)
		r.With(ro.requirePerm("manage_users")).Delete("/api/invites/{id}", ro.handleRevokeInvite)
		r.With(ro.requirePerm("manage_users")).Delete("/api/users/{userID}", ro.handleDeleteUser)
		r.With(ro.requirePerm("manage_users")).Put("/api/users/{userID}/permissions", ro.handleUpdateUserPermissions)
		r.With(ro.requirePerm("manage_users"), requireUUIDParams("userID")).Put("/api/users/{userID}/access", ro.handleUpdateUserAccess)
		r.With(ro.requirePerm("manage_users")).Delete("/api/users/{userID}/mfa", ro.handleAdminDisableMFA)
		r.With(ro.requirePerm("manage_users")).Put("/api/users/{userID}/password", ro.handleAdminSetPassword)
		r.With(ro.requirePerm("manage_users")).Post("/api/users/{userID}/password-reset", ro.handleAdminSendPasswordReset)

		// Teams. Listing is also open to manage_projects, which picks teams when editing a
		// project's teams; changing them needs manage_users.
		r.With(ro.requireAnyPerm("manage_users", "manage_projects")).Get("/api/teams", ro.handleListTeams)
		teamAdmin := r.With(ro.requirePerm("manage_users"))
		teamAdmin.Post("/api/teams", ro.handleCreateTeam)
		teamByID := teamAdmin.With(requireUUIDParams("teamID"))
		teamByID.Patch("/api/teams/{teamID}", ro.handleRenameTeam)
		teamByID.Delete("/api/teams/{teamID}", ro.handleDeleteTeam)
		teamByID.Put("/api/teams/{teamID}/members", ro.handleSetTeamMembers)

		// MCP (Model Context Protocol) - Streamable HTTP transport.
		r.Post("/mcp", ro.handleMCP)
	})

	// Session-only: password and MFA management cannot be done via Bearer token.
	// Token management (/api/tokens) is closed to every bearer token: project tokens hold
	// no permission, and it is not among the provisioningRoutes.
	r.Group(func(r chi.Router) {
		r.Use(ro.requireSessionAuth)

		r.With(authBody, reauthIPRL.limitByIP()).Patch("/api/me/password", ro.handleChangePassword)

		r.With(authBody, loginRL.limitByIP()).Post("/api/auth/mfa/setup", ro.handleMFASetup)
		r.With(authBody, loginRL.limitByIP()).Post("/api/auth/mfa/confirm", ro.handleMFAConfirm)
		r.With(authBody, reauthIPRL.limitByIP()).Delete("/api/auth/mfa", ro.handleMFADisable)

		// Web Push devices belong to a person, so bearer tokens cannot manage them.
		r.Get("/api/push/subscriptions", ro.handleListPushSubscriptions)
		r.Post("/api/push/subscriptions", ro.handleCreatePushSubscription)
		r.Post("/api/push/subscriptions/unsubscribe", ro.handleUnsubscribePush)
		pushDevice := r.With(requireUUIDParams("subscriptionID"))
		pushDevice.Delete("/api/push/subscriptions/{subscriptionID}", ro.handleDeletePushSubscription)
		pushDevice.Post("/api/push/subscriptions/{subscriptionID}/test", ro.handleTestPushSubscription)
	})

	// Alert rules - session or Bearer, top-level (not scoped to a single project).
	r.Group(func(r chi.Router) {
		r.Use(ro.requireAuth)

		r.Get("/api/alert-rules", ro.handleListAlertRules)
		r.Get("/api/alert-rules/{ruleID}", ro.handleGetAlertRule)
		r.Get("/api/alert-rules/{ruleID}/firings", ro.handleListAlertFirings)

		// manage_alerts: write operations.
		r.With(ro.requirePerm("manage_alerts")).Post("/api/alert-rules", ro.handleCreateAlertRule)
		r.With(ro.requirePerm("manage_alerts")).Patch("/api/alert-rules/{ruleID}", ro.handleUpdateAlertRule)
		r.With(ro.requirePerm("manage_alerts")).Delete("/api/alert-rules/{ruleID}", ro.handleDeleteAlertRule)
		r.With(ro.requirePerm("manage_alerts")).Post("/api/alert-rules/{ruleID}/test", ro.handleTestAlertRule)
	})

	// Cron monitor ingest - public, auth is by knowing the monitor UUID.
	// Accepts GET and POST so shell scripts can use curl without -X POST.
	// Rate-limited per monitor ID to prevent alert suppression via ping flooding.
	// Malformed IDs are rejected before they reach the limiter or the database,
	// and bodies are small and read under a deadline since these routes are public.
	cronRL := ro.cronPingRL.limitBy(func(r *http.Request) string {
		return chi.URLParam(r, "monitorID")
	})
	cronBody := limitBody(maxCronBodyBytes, authBodyReadTimeout)
	cron := r.With(requireUUIDParams("monitorID"), cronRL, cronBody)
	cron.Get("/api/cron/{monitorID}", ro.handleCronPing)
	cron.Post("/api/cron/{monitorID}", ro.handleCronPing)
	cron.Post("/api/cron/{monitorID}/checkins/", ro.handleCronCheckinStart)
	cron.With(requireUUIDParams("checkinID")).Put("/api/cron/{monitorID}/checkins/{checkinID}/", ro.handleCronCheckinFinish)
	// Oh Dear / Spatie laravel-schedule-monitor compatibility.
	cron.Post("/api/cron/{monitorID}/starting", ro.handleOhDearStarting)
	cron.Post("/api/cron/{monitorID}/finished", ro.handleOhDearFinished)
	cron.Post("/api/cron/{monitorID}/failed", ro.handleOhDearFailed)

	// Cron monitor CRUD - authenticated.
	r.Group(func(r chi.Router) {
		r.Use(ro.requireAuth)
		r.Get("/api/monitors", ro.handleListMonitors)
		r.Get("/api/monitors/{monitorID}", ro.handleGetMonitor)
		r.Get("/api/monitors/{monitorID}/checkins", ro.handleListCheckins)
		r.With(ro.requirePerm("manage_projects")).Post("/api/monitors", ro.handleCreateMonitor)
		r.With(ro.requirePerm("manage_projects")).Patch("/api/monitors/{monitorID}", ro.handleUpdateMonitor)
		r.With(ro.requirePerm("manage_projects")).Delete("/api/monitors/{monitorID}", ro.handleDeleteMonitor)
	})

	// Uptime monitor CRUD - authenticated.
	r.Group(func(r chi.Router) {
		r.Use(ro.requireAuth)
		r.Get("/api/uptime-monitors", ro.handleListUptimeMonitors)
		r.Get("/api/uptime-monitors/{monitorID}", ro.handleGetUptimeMonitor)
		r.Get("/api/uptime-monitors/{monitorID}/checks", ro.handleListUptimeChecks)
		r.Get("/api/uptime-monitors/{monitorID}/stats", ro.handleGetUptimeStats)
		r.With(ro.requirePerm("manage_projects")).Post("/api/uptime-monitors", ro.handleCreateUptimeMonitor)
		r.With(ro.requirePerm("manage_projects")).Patch("/api/uptime-monitors/{monitorID}", ro.handleUpdateUptimeMonitor)
		r.With(ro.requirePerm("manage_projects")).Delete("/api/uptime-monitors/{monitorID}", ro.handleDeleteUptimeMonitor)
	})

	// MCP OAuth discovery endpoints: must be registered before the SPA catch-all so
	// clients get JSON instead of index.html when probing for OAuth metadata.
	// MCP tokens come from Settings, not an OAuth flow: answer discovery with a
	// JSON 404 instead of the SPA's HTML.
	r.Get("/.well-known/*", handleWellKnownNotFound)
	// Only POST carries MCP messages; older clients probe GET and DELETE.
	r.Get("/mcp", ro.handleMCPMethodNotAllowed)
	r.Delete("/mcp", ro.handleMCPMethodNotAllowed)

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		// Unknown API paths are errors, not app routes. Answering them with the
		// SPA's index.html gave API clients a 200 HTML page, which apiFetch
		// then read as an empty response.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		embeddedAssets().ServeHTTP(w, r)
	})

	return &Handle{Handler: r, ro: ro}
}

func (ro *router) healthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (ro *router) handleEmailLogo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(alerts.LogoPNG)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
