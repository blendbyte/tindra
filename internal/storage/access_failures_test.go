package storage_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/blendbyte/tindra/internal/storage"
)

// tracedPool returns a pool whose query matching match is cancelled.
func tracedPool(t *testing.T, match string) (*pgxpool.Pool, *cancelGroupingQuery) {
	t.Helper()
	trace := &cancelGroupingQuery{match: match}
	cfg := testPool.Config()
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, trace
}

func TestGetTeam_missingIsNil(t *testing.T) {
	team, err := storage.GetTeam(context.Background(), testPool, uuid.NewString())
	require.NoError(t, err)
	require.Nil(t, team)
}

func TestAccessReadsRejectUnavailableDatabase(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, testPool.Config())
	require.NoError(t, err)
	pool.Close()
	id := uuid.NewString()

	_, err = storage.GetProjectAccess(ctx, pool, id, storage.AccessTeams)
	require.ErrorContains(t, err, "query accessible projects")
	_, err = storage.ListTeams(ctx, pool)
	require.ErrorContains(t, err, "query teams")
	_, err = storage.GetTeam(ctx, pool, id)
	require.ErrorContains(t, err, "get team")
	_, err = storage.CreateTeam(ctx, pool, "team")
	require.ErrorContains(t, err, "insert team")
	_, err = storage.RenameTeam(ctx, pool, id, "team")
	require.ErrorContains(t, err, "rename team")
	_, err = storage.GetProjectTeams(ctx, pool, id)
	require.ErrorContains(t, err, "get project teams")
	_, err = storage.ListProjectTeams(ctx, pool)
	require.ErrorContains(t, err, "query project teams")
	_, err = storage.UpdateIssueAssignee(ctx, pool, id, &id)
	require.ErrorContains(t, err, "check assignee access")
}

// Every way of changing who sees what runs in one transaction. Whichever statement
// fails, the team, its members, the project's teams, the user's access and the alert
// recipients stay exactly as they were.
func TestAccessChangesRollBackOnFailure(t *testing.T) {
	ctx := context.Background()
	purge := []string{"FOR NO KEY UPDATE", "WITH gone AS", "UPDATE alert_rules ar SET enabled", "commit"}
	cases := []struct {
		name   string
		stages []string
		change func(pool *pgxpool.Pool, member *storage.User, team *storage.Team, p *storage.Project) error
	}{
		{"delete the team", append([]string{"begin", "DELETE FROM teams"}, purge...),
			func(pool *pgxpool.Pool, _ *storage.User, team *storage.Team, _ *storage.Project) error {
				_, err := storage.DeleteTeam(ctx, pool, team.ID)
				return err
			}},
		{"remove the member", append([]string{"begin", "SELECT EXISTS (SELECT 1 FROM teams", "DELETE FROM team_members", "INSERT INTO team_members"}, purge...),
			func(pool *pgxpool.Pool, _ *storage.User, team *storage.Team, _ *storage.Project) error {
				_, err := storage.SetTeamMembers(ctx, pool, team.ID, nil)
				return err
			}},
		{"detach the project", append([]string{"begin", "SELECT EXISTS (SELECT 1 FROM projects", "DELETE FROM project_teams", "INSERT INTO project_teams"}, purge...),
			func(pool *pgxpool.Pool, _ *storage.User, _ *storage.Team, p *storage.Project) error {
				_, err := storage.SetProjectTeams(ctx, pool, p.ID, nil)
				return err
			}},
		{"limit the user", append([]string{"begin", "UPDATE users SET project_access"}, purge...),
			func(pool *pgxpool.Pool, member *storage.User, _ *storage.Team, _ *storage.Project) error {
				_, err := storage.SetUserProjectAccess(ctx, pool, member.ID, storage.AccessTeams)
				return err
			}},
	}
	for _, tc := range cases {
		for _, stage := range tc.stages {
			t.Run(tc.name+"/"+stage, func(t *testing.T) {
				// The member sees every project, so limiting them takes them off the
				// global rule; the team change takes them off the project rule.
				member := accessUser(t, storage.AccessAll)
				team := accessTeam(t, member)
				p := teamProject(t, team)
				onProject, err := storage.CreateAlertRule(ctx, testPool, recipientRule([]string{p.ID}, member.ID))
				require.NoError(t, err)
				global, err := storage.CreateAlertRule(ctx, testPool, recipientRule(nil, member.ID))
				require.NoError(t, err)

				pool, trace := tracedPool(t, stage)
				require.Error(t, tc.change(pool, member, team, p))
				require.True(t, trace.hit.Load())

				require.Equal(t, []string{member.ID}, membersOf(t, team))
				teams, err := storage.GetProjectTeams(ctx, testPool, p.ID)
				require.NoError(t, err)
				require.Equal(t, []string{team.ID}, teams.TeamIDs)
				u, err := storage.GetUserByID(ctx, testPool, member.ID)
				require.NoError(t, err)
				require.Equal(t, storage.AccessAll, u.ProjectAccess)
				for _, rule := range []*storage.AlertRule{onProject, global} {
					got, err := storage.GetAlertRule(ctx, testPool, rule.ID)
					require.NoError(t, err)
					require.Equal(t, []string{member.ID}, got.RecipientIDs)
					require.True(t, got.Enabled)
				}
			})
		}
	}
}

func TestCreateConfiguredProject_failureLeavesNoProject(t *testing.T) {
	team := accessTeam(t)
	for _, stage := range []string{"begin", "INSERT INTO projects", "INSERT INTO project_teams", "commit"} {
		t.Run(stage, func(t *testing.T) {
			slug := "failed-" + uuid.NewString()
			pool, trace := tracedPool(t, stage)
			p, err := storage.CreateConfiguredProject(context.Background(), pool, storage.NewProject{Slug: slug, Name: slug, TeamIDs: ids(team)})
			require.Error(t, err)
			require.Nil(t, p)
			require.True(t, trace.hit.Load())
			got, err := storage.GetProjectBySlug(context.Background(), testPool, slug)
			require.NoError(t, err)
			require.Nil(t, got)
		})
	}
}

func TestCreateInviteForTeams_failureLeavesNoInvite(t *testing.T) {
	team := accessTeam(t)
	for _, stage := range []string{"begin", "INSERT INTO user_invites", "INSERT INTO invite_teams", "commit"} {
		t.Run(stage, func(t *testing.T) {
			email := inviteEmail()
			pool, trace := tracedPool(t, stage)
			token, err := storage.CreateInviteForTeams(context.Background(), pool, "", email, "", storage.AccessTeams, ids(team))
			require.Error(t, err)
			require.Empty(t, token)
			require.True(t, trace.hit.Load())
			var n int
			require.NoError(t, testPool.QueryRow(context.Background(), `SELECT count(*) FROM user_invites WHERE email = $1`, email).Scan(&n))
			require.Zero(t, n)
		})
	}
}

// Accepting an invitation to a team, by password or by SSO, creates no account when
// giving it the invitation's access fails.
func TestInviteForTeams_acceptanceFailureCreatesNoAccount(t *testing.T) {
	ctx := context.Background()
	accessUser(t, storage.AccessAll) // so the invited account is not the instance's first
	team := accessTeam(t)
	for _, stage := range []string{"UPDATE users SET project_access", "INSERT INTO team_members"} {
		for _, via := range []string{"password", "sso"} {
			t.Run(via+"/"+stage, func(t *testing.T) {
				email := inviteEmail()
				token, err := storage.CreateInviteForTeams(ctx, testPool, "", email, "", storage.AccessTeams, ids(team))
				require.NoError(t, err)
				pool, trace := tracedPool(t, stage)
				if via == "password" {
					_, _, err = storage.AcceptInviteWithSession(ctx, pool, token, "invitepass1234", "", 0)
				} else {
					_, err = storage.FindOrCreateOAuthUser(ctx, pool, "google", "sub-"+uuid.NewString(), email, true, 0)
				}
				require.Error(t, err)
				require.True(t, trace.hit.Load())
				u, err := storage.GetUserByEmail(ctx, testPool, email)
				require.NoError(t, err)
				require.Nil(t, u)
				require.Empty(t, membersOf(t, team))
			})
		}
	}
}

// The first account of an instance administers it, so an invitation that limits it
// to teams is refused instead of creating an administrator who cannot hold that role.
func TestInviteForTeams_firstAccountCannotBeRestricted(t *testing.T) {
	ctx := context.Background()
	truncateUsers(t)
	team := accessTeam(t)
	token, err := storage.CreateInviteForTeams(ctx, testPool, "", inviteEmail(), "", storage.AccessTeams, ids(team))
	require.NoError(t, err)
	_, _, err = storage.AcceptInviteWithSession(ctx, testPool, token, "invitepass1234", "", 0)
	require.ErrorIs(t, err, storage.ErrRestrictedUserPermissions)
	n, err := storage.CountUsers(ctx, testPool)
	require.NoError(t, err)
	require.Zero(t, n)
}

func TestCreateAlertRule_recipientCheckFailureSavesNothing(t *testing.T) {
	ctx := context.Background()
	member := accessUser(t, storage.AccessAll)
	pool, trace := tracedPool(t, "WHERE r.rule_id = $1::uuid AND")
	rule := recipientRule(nil, member.ID)
	_, err := storage.CreateAlertRule(ctx, pool, rule)
	require.ErrorContains(t, err, "check recipients")
	require.True(t, trace.hit.Load())
	var n int
	require.NoError(t, testPool.QueryRow(ctx, `SELECT count(*) FROM alert_rules WHERE name = $1`, rule.Name).Scan(&n))
	require.Zero(t, n)
}

// The people pickers rely on these filters: a project filter keeps the users who see
// every one of the projects, not any of them, and a restricted caller only gets their
// teammates and the users who see everything.
func TestListUsersFiltered(t *testing.T) {
	ctx := context.Background()
	everything := accessUser(t, storage.AccessAll)
	first := accessUser(t, storage.AccessTeams)
	second := accessUser(t, storage.AccessTeams)
	both := accessUser(t, storage.AccessTeams)
	alone := accessUser(t, storage.AccessTeams)
	one := teamProject(t, accessTeam(t, first, both))
	two := teamProject(t, accessTeam(t, second, both))
	fixtures := map[string]string{everything.ID: "everything", first.ID: "first", second.ID: "second", both.ID: "both", alone.ID: "alone"}

	list := func(f storage.UserFilter) []string {
		t.Helper()
		users, err := storage.ListUsersFiltered(ctx, testPool, f)
		require.NoError(t, err)
		var got []string
		for _, u := range users {
			if name, ok := fixtures[u.ID]; ok {
				got = append(got, name)
			}
		}
		return got
	}
	require.ElementsMatch(t, []string{"everything", "first", "second", "both", "alone"}, list(storage.UserFilter{}))
	require.ElementsMatch(t, []string{"everything", "first", "both"}, list(storage.UserFilter{ProjectIDs: []string{one.ID}}))
	require.ElementsMatch(t, []string{"everything", "both"}, list(storage.UserFilter{ProjectIDs: []string{one.ID, two.ID, one.ID}}))
	require.ElementsMatch(t, []string{"everything"}, list(storage.UserFilter{AllAccessOnly: true}))
	require.ElementsMatch(t, []string{"everything", "first", "both"}, list(storage.UserFilter{TeammatesOf: first.ID}))
	require.ElementsMatch(t, []string{"everything", "alone"}, list(storage.UserFilter{TeammatesOf: alone.ID}))
	require.ElementsMatch(t, []string{"everything", "both"}, list(storage.UserFilter{TeammatesOf: first.ID, ProjectIDs: []string{two.ID}}))
}

// An issue can only be assigned to someone who sees its project.
func TestUpdateIssueAssignee_assigneeMustSeeTheProject(t *testing.T) {
	ctx := context.Background()
	member := accessUser(t, storage.AccessTeams)
	outsider := accessUser(t, storage.AccessTeams)
	p := teamProject(t, accessTeam(t, member))
	issue, _, _, err := storage.UpsertIssue(ctx, testPool, p.ID, "fp-"+uuid.NewString(), "Title", "error", "error", "", "", time.Now())
	require.NoError(t, err)

	_, err = storage.UpdateIssueAssignee(ctx, testPool, issue.ID, &outsider.ID)
	require.ErrorIs(t, err, storage.ErrAssigneeCannotSeeProject)
	updated, err := storage.UpdateIssueAssignee(ctx, testPool, issue.ID, &member.ID)
	require.NoError(t, err)
	require.Equal(t, member.ID, *updated.AssigneeID)
}
