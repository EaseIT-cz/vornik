package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// splitKeyLists replaces each entry that is a JSON list with the keys in it.
// One environment variable fills one entry, and the Helm chart keeps all its
// keys in one Secret value (GitHub #1565). No key starts with "[". An error
// names the setting and never the value.
func splitKeyLists(setting string, entries []string) ([]string, error) {
	var keys []string
	for _, entry := range entries {
		if !strings.HasPrefix(strings.TrimSpace(entry), "[") {
			keys = append(keys, entry)
			continue
		}
		var list []string
		if json.Unmarshal([]byte(entry), &list) != nil {
			return nil, fmt.Errorf("%s: an entry starts with [ and is not a JSON list of strings", setting)
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("%s: an entry holds an empty list", setting)
		}
		keys = append(keys, list...)
	}
	return keys, nil
}
