package api

import (
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
)

// GitHub #1108 item 12 (2026.12.3 audit, review 6255): a ceiling argument
// that is not a number passed the daemon's check untouched and reached the
// scraper, whose schema error does not name the ceiling. The daemon now
// refuses it, naming the argument.
func TestScreenshot_ANonNumericCeilingIsRefusedByName_1108Item12(t *testing.T) {
	c := config.ScreenshotCeilingsConfig{}.Effective()
	for _, args := range []string{
		`{"url":"https://e.com/","max_edge_px":"9999"}`,
		`{"url":"https://e.com/","max_bytes":true}`,
		`{"url":"https://e.com/","max_tiles":null}`,
		`{"url":"https://e.com/","max_tiles":[1]}`,
	} {
		_, _, err := prepareScreenshotArgs(args, c)
		require.ErrorContains(t, err, "must be a number", args)
	}
	_, _, err := prepareScreenshotArgs(`{"url":"https://e.com/","max_tiles":1}`, c)
	require.NoError(t, err)
}
