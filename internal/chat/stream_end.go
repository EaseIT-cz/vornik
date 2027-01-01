package chat

import (
	"fmt"
	"io"
)

// errStreamCut is a stream that closed in good order before the provider said
// that the answer is complete. What came is a part of an answer, never the
// answer (GitHub #1381 and #1827).
func errStreamCut() error {
	return fmt.Errorf("%w: stream ended early: %w", ErrRequestFailed, io.ErrUnexpectedEOF)
}

// callsToRun drops the tool calls of an answer the provider stopped for its
// content: the model did not finish it, so what it asked for is not to be run.
func callsToRun(finish string, calls []ToolCall) []ToolCall {
	if finish == "content_filter" {
		return nil
	}
	return calls
}
