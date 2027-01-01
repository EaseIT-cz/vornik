package api

import (
	"fmt"
	"reflect"
	"strings"

	"vornik.io/vornik/internal/config"
)

// unbilledModelSettings are settings named like a model that never cause a
// billed call, each with its reason.
var unbilledModelSettings = map[string]string{
	"voice.stt.model": "a path to a local whisper model file",
}

// modelSettings returns every daemon setting that names a model to call, with
// its value ("" when unset), read from the config's own structure: a setting
// added later is examined without a list to extend (GitHub #1272; the fixed
// list it replaces had missed 20). A setting names a model when its last part
// is "model" or ends in "_model"; model_fallbacks names one in each value.
func modelSettings(cfg *config.Config) map[string]string {
	refs := map[string]string{}
	addModelSettings(refs, "", reflect.ValueOf(cfg))
	return refs
}

func addModelSettings(refs map[string]string, prefix string, section reflect.Value) {
	config.WalkKeys(section, false, func(key string, _ reflect.StructField, v reflect.Value) {
		key = prefix + key
		name := key[strings.LastIndex(key, ".")+1:]
		switch v.Kind() {
		case reflect.String:
			if _, unbilled := unbilledModelSettings[key]; !unbilled && (name == "model" || strings.HasSuffix(name, "_model")) {
				refs[key] = v.String()
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				addModelSettings(refs, fmt.Sprintf("%s[%d].", key, i), v.Index(i))
			}
		case reflect.Map:
			for _, k := range v.MapKeys() {
				if e := v.MapIndex(k); e.Kind() == reflect.String && name == "model_fallbacks" {
					refs[key+"."+k.String()] = e.String()
				} else {
					addModelSettings(refs, key+"."+fmt.Sprint(k)+".", e)
				}
			}
		}
	})
}
