package memory

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/memoryfirewall"
)

// GitHub #1457: when the policies of the notes could not be read (a live daemon
// under load: "context deadline exceeded", 57 times in a day), recall and the
// listings returned every note, also in enforce mode, which promises that a
// blocked note is never returned. Found at: production (the log line; no project
// there uses enforce).
func TestFirewall1457_UnreadablePoliciesWithholdInEnforceOnly(t *testing.T) {
	for _, c := range []struct {
		mode memoryfirewall.EnforcementMode
		want int
	}{
		{memoryfirewall.EnforcementEnforce, 0},
		{memoryfirewall.EnforcementAdvisory, 2},
		{memoryfirewall.EnforcementOff, 2},
	} {
		t.Run(string(c.mode), func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			policies := func() {
				mock.ExpectQuery(regexp.QuoteMeta("FROM project_memory_chunks")).WillReturnError(context.DeadlineExceeded)
			}
			s := NewSearcher(Config{}, NewRepository(db), nil)
			s.SetFirewall(recentAuditFirewall(c.mode))

			policies()
			found := s.applyFirewall(context.Background(), "p1",
				[]SearchResult{{ChunkID: "a"}, {ChunkID: "b"}}, memoryfirewall.RequestContext{})
			require.Len(t, found, c.want, "recall")

			policies()
			listed := s.firewallListedRows(context.Background(), "p1",
				[]RecentChunkRow{{ChunkID: "a"}, {ChunkID: "b"}}, memoryfirewall.RequestContext{})
			require.Len(t, listed, c.want, "listing")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
