package digest

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blendbyte/tindra/internal/storage"
)

// failOnce cancels the first query that contains match.
type failOnce struct {
	match string
	hit   atomic.Bool
}

func (f *failOnce) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, f.match) && f.hit.CompareAndSwap(false, true) {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx
	}
	return ctx
}

func (*failOnce) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A failure while preparing one user's digest skips that user only: everyone else
// still gets theirs, and the skipped user is not marked as sent, so a later run
// retries them. A user without a name is greeted by their email address.
func TestWorker_sendToUsers_failureSkipsOnlyThatUser(t *testing.T) {
	for _, tc := range []struct{ name, match string }{
		{"project access", "SELECT DISTINCT pt.project_id"},
		{"report", "WITH bounds AS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truncateAll(t)
			p := seedProject(t, "wr-failure", "Failure Project")
			seedEvent(t, p.ID, time.Now().UTC().AddDate(0, 0, -1))
			ctx := context.Background()
			newUser := func(email, access string) string {
				t.Helper()
				var id string
				if err := testPool.QueryRow(ctx, `INSERT INTO users (email, name, password_hash, project_access)
					VALUES ($1, '', 'x', $2) RETURNING id`, email, access).Scan(&id); err != nil {
					t.Fatalf("create user: %v", err)
				}
				t.Cleanup(func() { testPool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id) })
				return id
			}
			// The restricted user comes first, so their lookup or report is what fails.
			restricted := newUser("digest-failure-restricted@example.com", storage.AccessTeams)
			newUser("digest-failure-all@example.com", storage.AccessAll)
			team, err := storage.CreateTeam(ctx, testPool, "digest failure team")
			if err != nil {
				t.Fatalf("create team: %v", err)
			}
			t.Cleanup(func() { storage.DeleteTeam(context.Background(), testPool, team.ID) })
			if _, err := storage.SetTeamMembers(ctx, testPool, team.ID, []string{restricted}); err != nil {
				t.Fatalf("set members: %v", err)
			}
			// The restricted user sees a strict subset, so the two need separate reports.
			other := seedProject(t, "wr-failure-other", "Other Failure Project")
			if _, err := storage.SetProjectTeams(ctx, testPool, other.ID, []string{team.ID}); err != nil {
				t.Fatalf("set project teams: %v", err)
			}

			trace := &failOnce{match: tc.match}
			cfg := testPool.Config()
			cfg.ConnConfig.Tracer = trace
			pool, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatalf("pool: %v", err)
			}
			defer pool.Close()

			users, err := storage.ListDigestDueUsers(ctx, testPool, true)
			if err != nil {
				t.Fatalf("list digest users: %v", err)
			}
			sender := &mockEmailSender{}
			NewWorker(pool, sender, "https://example.com").sendToUsers(ctx, users)

			if !trace.hit.Load() {
				t.Fatalf("the %s query never ran", tc.name)
			}
			if len(sender.messages) != 1 || sender.messages[0].To != "digest-failure-all@example.com" {
				t.Fatalf("expected one digest, to the all-access user, got %+v", sender.messages)
			}
			if !strings.Contains(sender.messages[0].Subject, "digest-failure-all@example.com") {
				t.Errorf("a user without a name is greeted by email, got subject %q", sender.messages[0].Subject)
			}
			var sentAt *time.Time
			if err := testPool.QueryRow(ctx, `SELECT digest_last_sent_at FROM users WHERE id = $1`, restricted).Scan(&sentAt); err != nil {
				t.Fatalf("read digest_last_sent_at: %v", err)
			}
			if sentAt != nil {
				t.Errorf("the skipped user must not be marked as sent")
			}
		})
	}
}
