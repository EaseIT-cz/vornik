package mcp

import (
	"context"
	"sync"
)

// ImageSink collects a tool result's image items for a caller that asked for
// them (web_screenshot, GitHub #1059, design 2026-12-10-scraper-web-screenshot
// §3). The executors between the API handler and the manager pass text only;
// the sink rides in the context, so every layer (egress check, ingress scan,
// project fence) stays in the path unchanged. A context without a sink drops
// image items, as before.
type ImageSink struct {
	mu     sync.Mutex
	images []ContentItem
}

type imageSinkKey struct{}

// WithImageSink returns ctx carrying s.
func WithImageSink(ctx context.Context, s *ImageSink) context.Context {
	return context.WithValue(ctx, imageSinkKey{}, s)
}

// Images returns the collected image items in result order.
func (s *ImageSink) Images() []ContentItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ContentItem(nil), s.images...)
}

// CollectImages appends result's image items to the context's sink, if any.
func CollectImages(ctx context.Context, result *ToolResult) {
	s, _ := ctx.Value(imageSinkKey{}).(*ImageSink)
	if s == nil || result == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range result.Content {
		if c.Type == "image" {
			s.images = append(s.images, c)
		}
	}
}
