package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// storableText refuses a decoded request in which some text holds what
// Postgres cannot store, a NUL character or bytes that are no text, and names
// its field. Unchecked, such a request fails halfway as an internal error.
// tag is the struct tag the field names come from: "json" or "query".
func storableText(v any, tag string) error {
	if field, bad := unstorable(reflect.ValueOf(v), tag, ""); bad {
		return &store.FieldError{Field: field, Msg: "This holds a character that cannot be stored. Type the text again rather than pasting it."}
	}
	return nil
}

// storablePath answers "not found" to every address that holds what storableText
// refuses: nothing here can have such a name or id. It stands in front of all
// routes, for the web and for the tools that call them in-process.
func storablePath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if storableText(r.URL.Path, "") != nil {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// unstorable finds the first text in v that cannot be stored, and the field
// closest to it that has a name.
func unstorable(v reflect.Value, tag, field string) (string, bool) {
	switch v.Kind() {
	case reflect.String:
		return field, strings.ContainsRune(v.String(), 0) || !utf8.ValidString(v.String())
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			return unstorable(v.Elem(), tag, field)
		}
	case reflect.Slice, reflect.Array:
		if raw, ok := v.Interface().(json.RawMessage); ok {
			var decoded any
			if json.Unmarshal(raw, &decoded) != nil {
				return field, false
			}
			return unstorable(reflect.ValueOf(decoded), tag, field)
		}
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return field, false
		}
		for i := range v.Len() {
			if f, bad := unstorable(v.Index(i), tag, field); bad {
				return f, true
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			for _, part := range []reflect.Value{it.Key(), it.Value()} {
				if f, bad := unstorable(part, tag, field); bad {
					return f, true
				}
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			sf := v.Type().Field(i)
			if !sf.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(sf.Tag.Get(tag), ",")
			if name == "" {
				name = field
			}
			if f, bad := unstorable(v.Field(i), tag, name); bad {
				return f, true
			}
		}
	}
	return field, false
}
