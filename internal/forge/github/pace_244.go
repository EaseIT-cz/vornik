package github

// GitHub #244: the installation gate moved to internal/forge (pace_244.go,
// GitHub #1133); the inline-comment fallback counter stays here, as only
// GitHub posts inline review comments today.

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var forgeInlineComments = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "vornik", Name: "forge_inline_comments_total",
	Help: "Reviews whose inline comments GitHub refused, posted again body only (fallback) (GitHub #244).",
}, []string{"outcome"})
