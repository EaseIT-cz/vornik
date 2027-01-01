package executor

import (
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
)

// GitHub #1499: a tool name an agent reports, and a position in a list of its
// output, became a label each, without limit. Found at: review.
func TestMetrics1499_WhatAModelWritesCannotMakeSeriesWithoutLimit(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry())
	e := &Executor{metrics: m, logger: zerolog.Nop()}
	for i := 0; i < 5000; i++ {
		m.RecordToolCalls("p1", map[string]int{fmt.Sprintf("invented_%d", i): 1, "file_read": 1})
	}
	assert.LessOrEqual(t, testutil.CollectAndCount(m.ToolCallsTotal), 1002)
	assert.Equal(t, 5000.0, testutil.ToFloat64(m.ToolCallsTotal.WithLabelValues("p1", "file_read")))

	for i := 0; i < 50; i++ {
		e.recordEnumViolations("coder", []enumViolation{{Path: fmt.Sprintf("$.items[%d].kind", i)}})
	}
	assert.Equal(t, 1, testutil.CollectAndCount(m.OutputEnumViolationTotal))
}
