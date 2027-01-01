package memory

// HybridStatements1633 returns the three hybrid statements by the number of
// parameters each takes, for the plan test of GitHub #1633.
func (r *Repository) HybridStatements1633(projectID string) map[int]string {
	return map[int]string{
		5: r.hybridSearchSQL(projectID),
		8: r.hybridSearchTemporalSQL(projectID, ScopeFilter{}.sql(7)),
		9: r.hybridSearchWithEpochsSQL(projectID, ScopeFilter{}.sql(8)),
	}
}
