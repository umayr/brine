package settingsfile

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
)

// NotWritten stands for a secret that is kept in Brine: Format writes its line
// as a comment.
const NotWritten = "\x00"

// Format is f as the text of a settings file, formatted as pkl format does. It
// leaves out what f does not name.
func (f *File) Format() string {
	var b strings.Builder
	fmt.Fprintf(&b, "amends %q\n", name)
	v := reflect.ValueOf(f).Elem()
	for i := range v.NumField() {
		if key := key(v.Type().Field(i)); key != "" {
			if text := member(key, v.Field(i), ""); text != "" {
				b.WriteString("\n" + text)
			}
		}
	}
	return b.String()
}

// key is the name of a field in the file, or "".
func key(f reflect.StructField) string {
	if tag := f.Tag.Get("json"); f.IsExported() && tag != "-" {
		return tag
	}
	return ""
}

// member is the lines that give key the value v, or "" for a value that is not
// named: a nil pointer, or else a zero value.
func member(key string, v reflect.Value, indent string) string {
	named := v.Kind() == reflect.Pointer
	if named {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	} else if v.IsZero() {
		return ""
	}
	switch v.Kind() {
	case reflect.Struct, reflect.Map, reflect.Slice:
		inner := body(v, indent+"  ")
		if inner != "" {
			return indent + key + " {\n" + inner + indent + "}\n"
		}
		// An empty list that was asked for.
		if named || v.Kind() == reflect.Map && v.Len() > 0 {
			return indent + key + " {}\n"
		}
		return ""
	}
	if v.Kind() == reflect.String && v.String() == NotWritten {
		return indent + "// " + key + " = \"/path/to/the/file\" // a secret is needed here, and is not exported\n"
	}
	return indent + key + " = " + literal(v) + "\n"
}

// body is the lines between the braces of a struct, a mapping or a listing.
func body(v reflect.Value, indent string) string {
	var b strings.Builder
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if key := key(v.Type().Field(i)); key != "" {
				b.WriteString(member(key, v.Field(i), indent))
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			if one := v.Index(i); one.Kind() == reflect.Struct {
				b.WriteString(indent + "new {\n" + body(one, indent+"  ") + indent + "}\n")
			} else {
				b.WriteString(indent + literal(one) + "\n")
			}
		}
	case reflect.Map:
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return cmp.Compare(a.String(), b.String()) })
		for _, k := range keys {
			entry := indent + "[" + literal(k) + "] {"
			if inner := body(v.MapIndex(k), indent+"  "); inner != "" {
				entry += "\n" + inner + indent
			}
			b.WriteString(entry + "}\n")
		}
	}
	return b.String()
}

var escapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)

func literal(v reflect.Value) string {
	if s, ok := v.Interface().(Seconds); ok {
		d := s.Duration()
		for _, unit := range []struct {
			size time.Duration
			name string
		}{{24 * time.Hour, "d"}, {time.Hour, "h"}, {time.Minute, "min"}} {
			if d%unit.size == 0 {
				return fmt.Sprintf("%d.%s", d/unit.size, unit.name)
			}
		}
		return fmt.Sprintf("%d.s", d/time.Second)
	}
	if v.Kind() == reflect.String {
		return `"` + escapes.Replace(v.String()) + `"`
	}
	return fmt.Sprint(v.Interface())
}

// Names are the keys of a section's entries, in order.
func Names[V any](section map[string]V) []string { return slices.Sorted(maps.Keys(section)) }
