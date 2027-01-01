package registry

import (
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// pruneLeftOut drops from node, the encoding of v, the struct fields that say
// nothing: a zero that reads back the same when it is left out. The Go type
// decides, so a new setting needs no entry here (GitHub #1432):
//
//   - a pointer that is set stays, zero or not. A *bool exists because "left
//     out" and "false" differ;
//   - a map keeps every entry: in a JSON Schema, a `when` condition or an
//     environment, a key with a zero value is a statement;
//   - any other zero goes. No list or map setting of the registry gives
//     "empty" a meaning of its own.
func pruneLeftOut(node *yaml.Node, v reflect.Value) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	switch {
	case v.Kind() == reflect.Slice && node.Kind == yaml.SequenceNode:
		for i, c := range node.Content {
			pruneLeftOut(c, v.Index(i))
		}
	case v.Kind() == reflect.Map && node.Kind == yaml.MappingNode:
		for i := 0; i < len(node.Content); i += 2 {
			key := reflect.ValueOf(node.Content[i].Value)
			if entry := v.MapIndex(key.Convert(v.Type().Key())); entry.IsValid() {
				pruneLeftOut(node.Content[i+1], entry)
			}
		}
	case v.Kind() == reflect.Struct && node.Kind == yaml.MappingNode:
		kept := node.Content[:0]
		for i := 0; i < len(node.Content); i += 2 {
			k, child := node.Content[i], node.Content[i+1]
			if f := fieldByYAMLKey(v, k.Value); f.IsValid() {
				pruneLeftOut(child, f)
				chosen := f.Kind() == reflect.Pointer && !f.IsNil()
				if !chosen && isZeroValueNode(child) {
					continue
				}
			}
			kept = append(kept, k, child)
		}
		node.Content = kept
	}
}

// fieldByYAMLKey is the field of struct v that yaml writes under key, invalid
// when there is none.
func fieldByYAMLKey(v reflect.Value, key string) reflect.Value {
	for i := 0; i < v.NumField(); i++ {
		f := v.Type().Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		if f.IsExported() && name == key {
			return v.Field(i)
		}
	}
	return reflect.Value{}
}
