package api

// firstUntrustedCF reports whether this is the first time an untrusted
// counterfactual block on taskID is seen (#1073), so it is logged once.
func (s *Server) firstUntrustedCF(taskID string) bool {
	_, seen := s.cfUntrustedLogged.LoadOrStore(taskID, true)
	return !seen
}
