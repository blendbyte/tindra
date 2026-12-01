package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/blendbyte/tindra/internal/storage"
)

// Every team and project-access endpoint answers 500 with no detail when the
// database fails, for the real change and for its dry-run preview alike.
func TestTeamsHandlers_databaseUnavailable(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://unused@localhost:1/unused?sslmode=disable")
	require.NoError(t, err)
	pool.Close()
	ro := &router{pool: pool}
	id := uuid.NewString()
	restricted := context.WithValue(t.Context(), ctxProjectAccess, storage.ProjectAccess{IDs: []string{id}})
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		param   string
		query   string
		body    string
		ctx     context.Context
	}{
		{"list teams", ro.handleListTeams, "", "", "", nil},
		{"create team", ro.handleCreateTeam, "", "", `{"name":"Ops"}`, nil},
		{"rename team", ro.handleRenameTeam, "teamID", "", `{"name":"Ops"}`, nil},
		{"delete team", ro.handleDeleteTeam, "teamID", "", "", nil},
		{"preview delete team", ro.handleDeleteTeam, "teamID", "?dry_run=true", "", nil},
		{"set members", ro.handleSetTeamMembers, "teamID", "", `{"user_ids":[]}`, nil},
		{"preview set members", ro.handleSetTeamMembers, "teamID", "?dry_run=true", `{"user_ids":[]}`, nil},
		{"list project teams", ro.handleListProjectTeams, "", "", "", nil},
		{"get project teams", ro.handleGetProjectTeams, "projectID", "", "", nil},
		{"set project teams", ro.handleSetProjectTeams, "projectID", "", `{"team_ids":[]}`, nil},
		{"preview set project teams", ro.handleSetProjectTeams, "projectID", "?dry_run=true", `{"team_ids":[]}`, nil},
		{"set user access", ro.handleUpdateUserAccess, "userID", "", `{"project_access":"teams"}`, nil},
		{"preview set user access", ro.handleUpdateUserAccess, "userID", "?dry_run=true", `{"project_access":"teams"}`, nil},
		{"delete alert rule", ro.handleDeleteAlertRule, "ruleID", "", "", nil},
		{"release transactions, restricted", ro.handleGetReleaseTransactions, "releaseID", "", "", restricted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tc.ctx
			if ctx == nil {
				ctx = t.Context()
			}
			rc := chi.NewRouteContext()
			if tc.param != "" {
				rc.URLParams.Add(tc.param, id)
			}
			req := httptest.NewRequest(http.MethodPost, "/"+tc.query, strings.NewReader(tc.body))
			req = req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rc))
			rec := httptest.NewRecorder()
			tc.handler(rec, req)
			require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			require.Equal(t, "internal error\n", rec.Body.String())
		})
	}
}

func TestRenameTeam_rejectsInvalidRequests(t *testing.T) {
	ro := &router{}
	for body, want := range map[string]string{
		`not json`:      "bad request\n",
		`{"name":"  "}`: "name is required and must be at most 100 characters\n",
		`{"name":"` + strings.Repeat("x", 101) + `"}`: "name is required and must be at most 100 characters\n",
	} {
		rec := httptest.NewRecorder()
		ro.handleRenameTeam(rec, httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(body)))
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, want, rec.Body.String())
	}
}

// A session whose project access cannot be resolved is refused, never let through
// with no restriction.
func TestSessionAuth_projectAccessFailureIsRefused(t *testing.T) {
	pool := oauthDB(t)
	ctx := t.Context()
	if _, err := storage.CreateUser(ctx, pool, uuid.NewString()+"@first.test", "password-1234"); err != nil {
		t.Fatal(err)
	}
	u, err := storage.CreateUser(ctx, pool, uuid.NewString()+"@restricted.test", "password-1234")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE users SET perm_manage_users=false, perm_manage_projects=false, project_access='teams' WHERE id=$1`, u.ID)
	require.NoError(t, err)
	session, err := storage.CreateSession(ctx, pool, u.ID)
	require.NoError(t, err)

	trace := &cancelDashboardQuery{match: "SELECT DISTINCT pt.project_id"}
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = trace
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer traced.Close()
	ro := &router{pool: traced}
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a session without resolved access reached the handler")
	})
	for name, h := range map[string]http.Handler{"session": ro.requireAuth(next), "session-only": ro.requireSessionAuth(next)} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/projects", nil)
			req.AddCookie(&http.Cookie{Name: "tindra_session", Value: session.Token})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, http.StatusInternalServerError, rec.Code)
			require.Equal(t, "internal error\n", rec.Body.String())
		})
	}
	require.True(t, trace.hit.Load())
}

func TestRequirePerm_unknownPermissionGrantsNothing(t *testing.T) {
	everything := &storage.UserPermissions{ManageProjects: true, ManageUsers: true, ManageAlerts: true, ManageIssues: true}
	ctx := context.WithValue(t.Context(), ctxUserPerms, everything)
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("an unknown permission was granted") })
	for name, h := range map[string]http.Handler{
		"requirePerm":    (&router{}).requirePerm("manage_everything")(next),
		"requireAnyPerm": (&router{}).requireAnyPerm("manage_everything")(next),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
		require.Equal(t, http.StatusForbidden, rec.Code, name)
	}
}

// Blank project ids in a rule are ignored, so they cannot turn a restricted user's
// rule into one that covers every project.
func TestRuleProjectsAllowed_ignoresBlankIDs(t *testing.T) {
	visible := uuid.NewString()
	ctx := context.WithValue(t.Context(), ctxProjectAccess, storage.ProjectAccess{IDs: []string{visible}})
	require.True(t, ruleProjectsAllowed(ctx, []string{" ", visible}))
	require.False(t, ruleProjectsAllowed(ctx, []string{"", " "}))
	require.False(t, ruleProjectsAllowed(ctx, []string{visible, uuid.NewString()}))
}
