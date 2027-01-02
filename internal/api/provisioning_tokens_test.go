package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/blendbyte/tindra/internal/ingest"
	"github.com/blendbyte/tindra/internal/storage"
)

// provisioningAllowed is what a provisioning token may call. It repeats the list in
// middleware.go on purpose: widening the token's reach has to be done in both places.
var provisioningAllowed = []string{
	"GET /api/projects/metadata",
	"POST /api/projects",
	"GET /api/teams",
	"POST /api/monitors",
	"POST /api/uptime-monitors",
}

func provisioningToken(t *testing.T) (*storage.APIToken, string) {
	t.Helper()
	tok, plaintext, err := storage.CreateProvisioningToken(t.Context(), testPool, "pipeline "+uuid.NewString(), 90)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = storage.DeleteAPITokenByID(context.Background(), testPool, tok.ID) })
	return tok, plaintext
}

// Walks every registered route, so a new endpoint is closed to provisioning tokens
// until it is listed.
func TestProvisioningToken_onlyReachesProvisioningRoutes(t *testing.T) {
	h := newScopeRouter()
	_, token := provisioningToken(t)
	for _, route := range registeredRoutes(t, h) {
		class := routeClasses[route]
		if class.kind == kPublic || class.kind == kIngest {
			continue
		}
		t.Run(route, func(t *testing.T) {
			method, pattern, _ := strings.Cut(route, " ")
			path := placeholder.ReplaceAllStringFunc(pattern, func(string) string { return uuid.NewString() })
			rec := tokenWriteRequest(h, token, method, path, `{}`)
			if slices.Contains(provisioningAllowed, route) {
				require.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, rec.Code, rec.Body.String())
				return
			}
			// Session-only routes ignore bearer tokens and answer 401.
			require.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, rec.Code, rec.Body.String())
		})
	}
}

func TestProvisioningToken_provisionsProject(t *testing.T) {
	h := tokenHandler()
	tok, token := provisioningToken(t)
	team := newTeam(t, testUser.ID)
	slug := "prov-" + uuid.NewString()

	rec := tokenWriteRequest(h, token, "POST", "/api/projects", `{"name":"Shop","slug":"`+slug+`","team_ids":["`+team.ID+`"],
		"scrub_fields":["user.email"],"scrub_patterns":[{"name":"email","builtin":true,"enabled":true}]}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var created storage.Project
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.NotEmpty(t, created.PublicKey)
	stored, err := storage.GetProjectBySlug(t.Context(), testPool, slug)
	require.NoError(t, err)
	require.Equal(t, []string{"user.email"}, stored.ScrubFields)
	require.JSONEq(t, `[{"name":"email","builtin":true,"enabled":true}]`, string(stored.ScrubPatterns))
	teams, err := storage.GetProjectTeams(t.Context(), testPool, created.ID)
	require.NoError(t, err)
	require.Equal(t, []string{team.ID}, teams.TeamIDs)

	requireTokenAudit(t, "project.created", created.ID, tok)

	// A second run gets 409, then finds the project and its DSN key.
	rec = tokenWriteRequest(h, token, "POST", "/api/projects", `{"name":"Shop","slug":"`+slug+`"}`)
	require.Equal(t, http.StatusConflict, rec.Code)
	rec = tokenWriteRequest(h, token, "GET", "/api/projects/metadata", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var projects []storage.ProjectMetadata
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &projects))
	require.Contains(t, projects, storage.ProjectMetadata{ID: created.ID, Slug: slug, Name: "Shop", PublicKey: created.PublicKey})
	rec = tokenWriteRequest(h, token, "POST", "/api/monitors", `{"project_id":"`+created.ID+`","name":"nightly","schedule":"0 3 * * *"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	// Not even a project it created can be changed afterwards.
	rec = tokenWriteRequest(h, token, "PATCH", "/api/projects/"+created.ID+"/privacy", `{"scrub_fields":[]}`)
	require.Equal(t, http.StatusForbidden, rec.Code)
	rec = tokenWriteRequest(h, token, "PUT", "/api/projects/"+created.ID+"/teams", `{"team_ids":[]}`)
	require.Equal(t, http.StatusForbidden, rec.Code)
}

// requireTokenAudit waits for the audit entry, which is written in the background,
// and checks that it names the token.
func requireTokenAudit(t *testing.T, event, targetID string, tok *storage.APIToken) {
	t.Helper()
	require.Eventually(t, func() bool {
		var n int
		err := testPool.QueryRow(t.Context(), `SELECT COUNT(*) FROM audit_log
			WHERE event_type = $1 AND ($2 = '' OR target_id::text = $2) AND actor_id IS NULL
				AND actor_token_id = $3 AND actor_token_name = $4`, event, targetID, tok.ID, tok.Name).Scan(&n)
		return err == nil && n == 1
	}, 10*time.Second, 10*time.Millisecond, event)
}

func TestProvisioningToken_projectScrubsItsFirstEvent(t *testing.T) {
	_, token := provisioningToken(t)
	buf := ingest.NewBuffer(10)
	go buf.Run(t.Context(), testPool)
	h := newHandler(buf)

	slug := "first-event-" + uuid.NewString()
	rec := tokenWriteRequest(h, token, "POST", "/api/projects", `{"name":"Shop","slug":"`+slug+`",
		"scrub_fields":["user.username"],"scrub_patterns":[{"name":"email","builtin":true,"enabled":true}]}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var p storage.Project
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	t.Cleanup(func() { _, _ = testPool.Exec(context.Background(), "DELETE FROM projects WHERE id = $1", p.ID) })

	event := `{"level":"error","message":"no receipt for alice@example.com","user":{"id":"42","username":"alice"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/"+p.ID+"/envelope/",
		strings.NewReader(eventEnvelope(strings.ReplaceAll(uuid.NewString(), "-", ""), event)))
	req.Header.Set("X-Sentry-Auth", sentryAuthHeader(p.PublicKey))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	waitPersisted(t, buf.Stats, 1)

	var stored string
	require.NoError(t, testPool.QueryRow(t.Context(), `SELECT payload::text FROM events WHERE project_id = $1`, p.ID).Scan(&stored))
	require.Contains(t, stored, "no receipt for [Filtered]")
	require.NotContains(t, stored, "alice")
}

// Both routes refuse settings that are invalid or would silently filter nothing, and a
// refused project is not created.
func TestProjectScrubbing_invalid(t *testing.T) {
	h := tokenHandler()
	_, token := provisioningToken(t)
	for name, settings := range map[string]string{
		"not a list":      `"scrub_patterns":"email"`,
		"invalid regex":   `"scrub_patterns":[{"name":"bad","pattern":"(","enabled":true}]`,
		"enabled missing": `"scrub_patterns":[{"name":"email","builtin":true}]`,
		"unknown builtin": `"scrub_patterns":[{"name":"emails","builtin":true,"enabled":true}]`,
		"wrong fields":    `"scrub_fields":"email"`,
	} {
		t.Run(name, func(t *testing.T) {
			slug := "scrub-" + uuid.NewString()
			rec := tokenWriteRequest(h, token, "POST", "/api/projects", `{"name":"x","slug":"`+slug+`",`+settings+`}`)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			p, err := storage.GetProjectBySlug(t.Context(), testPool, slug)
			require.NoError(t, err)
			require.Nil(t, p)

			req := httptest.NewRequest("PATCH", "/api/projects/"+testProject.ID+"/privacy", strings.NewReader(`{`+settings+`}`))
			req.AddCookie(authCookie())
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		})
	}
}

func TestProjectToken_writesNameTheTokenInAuditLog(t *testing.T) {
	h := issuesHandler()
	tok, token, err := storage.CreateAPIToken(t.Context(), testPool, testProject.ID, "automation "+uuid.NewString(), true, 90)
	require.NoError(t, err)
	fp := uuid.NewString()
	a := seedIssueFull(t, fp+"-a", "Audited A")
	b := seedIssueFull(t, fp+"-b", "Audited B")
	c := seedIssueFull(t, fp+"-c", "Audited C")

	base := "/api/projects/" + testProject.Slug + "/issues"
	for _, call := range []struct{ method, path, body, event string }{
		{"PATCH", "/" + a.ID, `{"status":"resolved"}`, "issue.status_changed"},
		{"POST", "/merge", `{"issue_ids":["` + a.ID + `","` + b.ID + `"]}`, "issue.merged"},
		{"POST", "/" + a.ID + "/unmerge", `{"fingerprints":["` + fp + `-b"]}`, "issue.unmerged"},
	} {
		rec := tokenWriteRequest(h, token, call.method, base+call.path, call.body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		requireTokenAudit(t, call.event, a.ID, tok)
	}

	for _, call := range []struct{ tool, args, event, target string }{
		{"update_issue", `{"id":"` + c.ID + `","status":"resolved"}`, "issue.status_changed", c.ID},
		{"bulk_update_issues", `{"ids":["` + c.ID + `"],"status":"open"}`, "issue.bulk_status_changed", ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+call.tool+`","arguments":`+call.args+`}}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotContains(t, rec.Body.String(), `"isError":true`, rec.Body.String())
		requireTokenAudit(t, call.event, call.target, tok)
	}
}

func TestProvisioningToken_doesNotSeePeople(t *testing.T) {
	h := tokenHandler()
	_, token := provisioningToken(t)
	team := newTeam(t, testUser.ID)

	rec := tokenWriteRequest(h, token, "GET", "/api/teams", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), team.ID)
	require.NotContains(t, rec.Body.String(), testUser.ID)
}

func TestProvisioningToken_expired(t *testing.T) {
	tok, token := provisioningToken(t)
	_, err := testPool.Exec(t.Context(), `UPDATE api_tokens SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, tok.ID)
	require.NoError(t, err)
	rec := tokenWriteRequest(tokenHandler(), token, "GET", "/api/projects/metadata", "")
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestCreateToken_expiry(t *testing.T) {
	h := tokenHandler()
	create := func(kind, expiry string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"name":"expiry",`+kind+expiry+`}`))
		req.AddCookie(authCookie())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for kind, route := range map[string]string{
		`"project_id":"` + testProject.ID + `"`: "/api/issues",
		`"create_projects":true`:                "/api/projects/metadata",
	} {
		for expiry, days := range map[string]int{
			``:                       365,
			`,"expires_in_days":90`:  90,
			`,"expires_in_days":365`: 365,
			`,"expires_in_days":0`:   0,
		} {
			rec := create(kind, expiry)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			var created struct {
				Token string           `json:"token"`
				Meta  storage.APIToken `json:"meta"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
			t.Cleanup(func() { _, _ = storage.DeleteAPITokenByID(context.Background(), testPool, created.Meta.ID) })
			if days == 0 {
				require.Nil(t, created.Meta.ExpiresAt, kind)
			} else {
				require.NotNil(t, created.Meta.ExpiresAt, kind+expiry)
				require.WithinDuration(t, time.Now().Add(time.Duration(days)*24*time.Hour), *created.Meta.ExpiresAt, 2*time.Hour, kind+expiry)
			}
			require.Equal(t, http.StatusOK, tokenWriteRequest(h, created.Token, "GET", route, "").Code, kind+expiry)
		}
		for _, expiry := range []string{`-1`, `3651`, `"90"`} {
			require.Equal(t, http.StatusBadRequest, create(kind, `,"expires_in_days":`+expiry).Code, expiry)
		}
	}
}

func TestProvisioningToken_manage(t *testing.T) {
	h := tokenHandler()
	send := func(cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	limited := makeReadOnlyUser(t, uuid.NewString()+"@provisioning.example.com")
	require.Equal(t, http.StatusForbidden, send(limited, "POST", "/api/tokens", `{"name":"ci","create_projects":true}`).Code)
	for _, body := range []string{
		`{"name":"ci"}`,
		`{"create_projects":true}`,
		`{"name":"ci","create_projects":true,"writable":true}`,
		`{"name":"ci","create_projects":true,"project_id":"` + testProject.ID + `"}`,
	} {
		require.Equal(t, http.StatusBadRequest, send(authCookie(), "POST", "/api/tokens", body).Code, body)
	}

	rec := send(authCookie(), "POST", "/api/tokens", `{"name":"ci","create_projects":true}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var created struct {
		Token string           `json:"token"`
		Meta  storage.APIToken `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	t.Cleanup(func() { _, _ = storage.DeleteAPITokenByID(context.Background(), testPool, created.Meta.ID) })
	require.NotEmpty(t, created.Token)
	require.True(t, created.Meta.CreateProjects)
	require.Empty(t, created.Meta.ProjectID)

	rec = send(authCookie(), "GET", "/api/tokens", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), created.Meta.ID)

	path := "/api/tokens/" + created.Meta.ID
	rec = send(authCookie(), "PATCH", path, `{"name":"renamed","create_projects":true}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "renamed")
	// Neither kind of token turns into the other.
	require.Equal(t, http.StatusNotFound, send(authCookie(), "PATCH", path, `{"name":"x","project_id":"`+testProject.ID+`"}`).Code)
	projectToken, _, err := storage.CreateAPIToken(t.Context(), testPool, testProject.ID, "stays", true, 90)
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, send(authCookie(), "PATCH", "/api/tokens/"+projectToken.ID, `{"name":"x","create_projects":true}`).Code)

	require.Equal(t, http.StatusNoContent, send(authCookie(), "DELETE", path, "").Code)
	require.Equal(t, http.StatusUnauthorized, tokenWriteRequest(h, created.Token, "GET", "/api/projects/metadata", "").Code)
}

// The database itself refuses a token that is neither kind or both.
func TestProvisioningToken_constraint(t *testing.T) {
	for _, values := range []string{
		"NULL, FALSE, FALSE",
		"NULL, TRUE, TRUE",
		"'" + testProject.ID + "', TRUE, FALSE",
	} {
		_, err := testPool.Exec(t.Context(), `INSERT INTO api_tokens (name, token_hash, project_id, create_projects, writable)
			VALUES ('bad', '`+uuid.NewString()+`', `+values+`)`)
		require.ErrorContains(t, err, "api_tokens_project_or_provisioning", values)
	}
}
