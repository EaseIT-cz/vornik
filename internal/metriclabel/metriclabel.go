// Package metriclabel keeps a label of /metrics from growing without limit
// when its value comes from a caller or a model (GitHub #1499). A series is
// never dropped before the daemon restarts, so each new value costs memory for
// good.
package metriclabel

import "sync"

// Other stands for every value past the limit, or not known.
const Other = "other"

// Cap passes the first Max different values and turns the rest into Other.
// It is a backstop: name the known values first where there is a list of them.
type Cap struct {
	Max int // 0 means 1000

	mu   sync.Mutex
	seen map[string]bool
}

// Value returns v, or Other once Max other values came before it.
func (c *Cap) Value(v string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[v] {
		return v
	}
	limit := c.Max
	if limit == 0 {
		limit = 1000
	}
	if len(c.seen) >= limit {
		return Other
	}
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	c.seen[v] = true
	return v
}
