package subjectstore

// RowEffects shows the law test what DeleteRow says about each table.
func RowEffects() map[string]struct {
	Refused bool
	Why     string
} {
	out := map[string]struct {
		Refused bool
		Why     string
	}{}
	for t, e := range deleteRowEffects {
		out[string(t)] = struct {
			Refused bool
			Why     string
		}{e.refused, e.why}
	}
	return out
}
