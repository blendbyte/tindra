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

	"github.com/blendbyte/tindra/internal/storage"
)

// provisioningAllowed is what a provisioning token may call. It repeats the list in
// middleware.go on purpose: widening the token's reach has to be done in both places.
var provisioningAllowed = []string{
	"GET /api/projects/metadata",
	"POST /api/projects",
	"PATCH /api/projects/{projectID}/privacy",
	"GET /api/projects/teams",
	"GET /api/projects/{projectID}/teams",
	"PUT /api/projects/{projectID}/teams",
	"GET /api/teams",
	"POST /api/monitors",
	"POST /api/uptime-monitors",
}

func provisioningToken(t *testing.T) (*storage.APIToken, string) {
	t.Helper()
	tok, plaintext, err := storage.CreateProvisioningToken(t.Context(), testPool, "pipeline "+uuid.NewString())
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

	rec := tokenWriteRequest(h, token, "POST", "/api/projects", `{"name":"Shop","slug":"`+slug+`","team_ids":["`+team.ID+`"]}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var created storage.Project
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.NotEmpty(t, created.PublicKey)

	// The audit entry is written in the background.
	require.Eventually(t, func() bool {
		var id, name string
		err := testPool.QueryRow(t.Context(), `SELECT actor_token_id, actor_token_name FROM audit_log
			WHERE event_type = 'project.created' AND target_id = $1 AND actor_id IS NULL`, created.ID).Scan(&id, &name)
		return err == nil && id == tok.ID && name == tok.Name
	}, 10*time.Second, 10*time.Millisecond)

	// A second run gets 409, then finds the project, its DSN key and its teams.
	rec = tokenWriteRequest(h, token, "POST", "/api/projects", `{"name":"Shop","slug":"`+slug+`"}`)
	require.Equal(t, http.StatusConflict, rec.Code)
	rec = tokenWriteRequest(h, token, "GET", "/api/projects/metadata", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var projects []storage.ProjectMetadata
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &projects))
	require.Contains(t, projects, storage.ProjectMetadata{ID: created.ID, Slug: slug, Name: "Shop", PublicKey: created.PublicKey})
	rec = tokenWriteRequest(h, token, "GET", "/api/projects/"+created.ID+"/teams", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), team.ID)

	rec = tokenWriteRequest(h, token, "PATCH", "/api/projects/"+created.ID+"/privacy", `{"scrub_fields":["email"]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = tokenWriteRequest(h, token, "POST", "/api/monitors", `{"project_id":"`+created.ID+`","name":"nightly","schedule":"0 3 * * *"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	rec = tokenWriteRequest(h, token, "PUT", "/api/projects/"+created.ID+"/teams", `{"team_ids":[]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestProvisioningToken_doesNotSeePeopleOrAlertRules(t *testing.T) {
	h := tokenHandler()
	_, token := provisioningToken(t)
	team := newTeam(t, testUser.ID)

	rec := tokenWriteRequest(h, token, "GET", "/api/teams", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), team.ID)
	require.NotContains(t, rec.Body.String(), testUser.ID)

	rec = tokenWriteRequest(h, token, "PUT", "/api/projects/"+testProject.ID+"/teams?dry_run=true", `{"team_ids":[]}`)
	require.Equal(t, http.StatusForbidden, rec.Code)
}

func TestProvisioningToken_expired(t *testing.T) {
	tok, token := provisioningToken(t)
	require.WithinDuration(t, time.Now().Add(90*24*time.Hour), tok.ExpiresAt, time.Hour)
	_, err := testPool.Exec(t.Context(), `UPDATE api_tokens SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, tok.ID)
	require.NoError(t, err)
	rec := tokenWriteRequest(tokenHandler(), token, "GET", "/api/projects/metadata", "")
	require.Equal(t, http.StatusUnauthorized, rec.Code)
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
	require.Equal(t, http.StatusForbidden, send(limited, "POST", "/api/tokens", `{"name":"ci","manage_projects":true}`).Code)
	for _, body := range []string{
		`{"name":"ci"}`,
		`{"manage_projects":true}`,
		`{"name":"ci","manage_projects":true,"writable":true}`,
		`{"name":"ci","manage_projects":true,"project_id":"` + testProject.ID + `"}`,
	} {
		require.Equal(t, http.StatusBadRequest, send(authCookie(), "POST", "/api/tokens", body).Code, body)
	}

	rec := send(authCookie(), "POST", "/api/tokens", `{"name":"ci","manage_projects":true}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var created struct {
		Token string           `json:"token"`
		Meta  storage.APIToken `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	t.Cleanup(func() { _, _ = storage.DeleteAPITokenByID(context.Background(), testPool, created.Meta.ID) })
	require.NotEmpty(t, created.Token)
	require.True(t, created.Meta.ManageProjects)
	require.Empty(t, created.Meta.ProjectID)

	rec = send(authCookie(), "GET", "/api/tokens", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), created.Meta.ID)

	path := "/api/tokens/" + created.Meta.ID
	rec = send(authCookie(), "PATCH", path, `{"name":"renamed","manage_projects":true}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "renamed")
	// Neither kind of token turns into the other.
	require.Equal(t, http.StatusNotFound, send(authCookie(), "PATCH", path, `{"name":"x","project_id":"`+testProject.ID+`"}`).Code)
	projectToken, _, err := storage.CreateAPIToken(t.Context(), testPool, testProject.ID, "stays", true)
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, send(authCookie(), "PATCH", "/api/tokens/"+projectToken.ID, `{"name":"x","manage_projects":true}`).Code)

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
		_, err := testPool.Exec(t.Context(), `INSERT INTO api_tokens (name, token_hash, project_id, perm_manage_projects, writable)
			VALUES ('bad', '`+uuid.NewString()+`', `+values+`)`)
		require.ErrorContains(t, err, "api_tokens_project_or_provisioning", values)
	}
}
