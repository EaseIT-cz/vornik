package config

import (
	"reflect"
	"strings"
)

// One walker, two stop rules (docs-publishing-design.md, Amendment
// 2026-12-14, #1118). walkFields holds the field filter every walk shares:
// an exported field with a yaml name that is neither empty nor "-" is a key
// (deny-by-default — an untagged field is internal); pointers are followed,
// and a nil pointer to a struct is walked as its zero value, so a section the
// operator never wrote still enumerates its keys. The walks differ only in
// when a struct field is a leaf.

// WalkLeaves visits every leaf of a config value, depth first, in
// declaration order, with its dotted key. Its callers (provenance, the
// resolved-config dump, config skew, key provenance) want a doc-tagged struct
// as one value, so a leaf is a field whose type is not a struct, or a struct
// that carries a doc tag or for which IsLeafStruct is true.
func WalkLeaves(v reflect.Value, fn func(key string, f reflect.StructField, v reflect.Value)) {
	walkFields(v, "", leavesDescend, false, map[reflect.Type]bool{}, nil, fn)
}

// WalkKeys visits every key of a config value, depth first, in declaration
// order. Unlike WalkLeaves it enters a doc-tagged struct: the doc tag decides
// publication, never descent. With openElements it also enters the element
// struct of a list or map, writing the element as "[]" after the field name
// (mcp.servers[].url); a list or map of non-structs stays one key. When an
// element struct is entered, the container field itself is not emitted, and
// fn receives zero values for the element's fields: the walk is by type, so
// an empty list still yields its element keys. The configuration reference
// and its coverage gate walk with openElements on; UnknownKeys walks with it
// off.
func WalkKeys(v reflect.Value, openElements bool, fn func(key string, f reflect.StructField, v reflect.Value)) {
	walkFields(v, "", keysDescend, openElements, map[reflect.Type]bool{}, nil, fn)
}

// WalkKeysTree is WalkKeys that also reports each section struct and each
// list or map it enters, before that container's keys, with the container's
// own key (without "[]"). The configuration reference uses it to keep a
// documented section's row above the rows of its fields.
func WalkKeysTree(v reflect.Value, openElements bool, enter, fn func(key string, f reflect.StructField, v reflect.Value)) {
	walkFields(v, "", keysDescend, openElements, map[reflect.Type]bool{}, enter, fn)
}

// ElementMarker follows a list or map field's name in a key when the walk
// enters its element struct (mcp.servers[].url).
const ElementMarker = "[]"

// TopLevelKey is the first segment of a dotted key, without an element
// marker: the section a key belongs to.
func TopLevelKey(key string) string {
	return strings.TrimSuffix(strings.SplitN(key, ".", 2)[0], ElementMarker)
}

// leavesDescend is WalkLeaves' rule: enter a section struct with no doc tag.
func leavesDescend(f reflect.StructField, ft reflect.Type) bool {
	return ft.Kind() == reflect.Struct && !IsLeafStruct(ft) && f.Tag.Get("doc") == ""
}

// keysDescend is WalkKeys' rule: enter every section struct, tagged or not.
func keysDescend(_ reflect.StructField, ft reflect.Type) bool {
	return ft.Kind() == reflect.Struct && !IsLeafStruct(ft)
}

// walkFields is the shared walker. path holds the struct types on the
// current path. A field whose type is already on it is emitted as one key
// and not entered again, so no key is lost and a self-referential type
// cannot loop. This guard is new for WalkLeaves too (the old walker had
// none); no type its callers walk today is self-referential.
// enter, when not nil, is called for each container before its keys.
func walkFields(v reflect.Value, prefix string, descend func(reflect.StructField, reflect.Type) bool, openElements bool, path map[reflect.Type]bool, enter, fn func(string, reflect.StructField, reflect.Value)) {
	v = derefZero(v)
	if v.Kind() != reflect.Struct {
		return
	}
	t := v.Type()
	path[t] = true
	defer delete(path, t)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		key := name
		if prefix != "" {
			key = prefix + "." + name
		}
		fv := v.Field(i)
		ft := derefType(f.Type)
		if descend(f, ft) && !path[ft] {
			if enter != nil {
				enter(key, f, fv)
			}
			walkFields(fv, key, descend, openElements, path, enter, fn)
			continue
		}
		if openElements && (ft.Kind() == reflect.Slice || ft.Kind() == reflect.Map) {
			if et := derefType(ft.Elem()); et.Kind() == reflect.Struct && !IsLeafStruct(et) && !path[et] {
				if enter != nil {
					enter(key, f, fv)
				}
				walkFields(reflect.Zero(et), key+ElementMarker, descend, openElements, path, enter, fn)
				continue
			}
		}
		fn(key, f, fv)
	}
}

// derefZero follows pointers on a value, the same rule derefType applies to
// a type; a nil pointer yields the zero value of its element type.
func derefZero(v reflect.Value) reflect.Value {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return reflect.Zero(v.Type().Elem())
		}
		v = v.Elem()
	}
	return v
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// IsLeafStruct reports whether a struct type has no yaml-named exported
// field (e.g. a wrapper around a duration): such a type has nothing to
// recurse into, so every walk treats it as one value.
func IsLeafStruct(t reflect.Type) bool {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if name := strings.Split(f.Tag.Get("yaml"), ",")[0]; name != "" && name != "-" {
			return false
		}
	}
	return true
}
