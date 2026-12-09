package web

import (
	"reflect"
	"strconv"
	"strings"
)

// validationPath preserves static field names and slice indices. Map entry errors
// use the collection's [*] path so request-derived keys cannot enter flashes.
func validationPath(value reflect.Value, namespace string) string {
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		value = value.Elem()
	}
	if name := value.Type().Name(); name != "" {
		namespace = strings.TrimPrefix(namespace, name+".")
	}
	path := ""
	for namespace != "" {
		for value.IsValid() && (value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface) {
			value = value.Elem()
		}
		if !value.IsValid() {
			return path
		}
		switch value.Kind() {
		case reflect.Map:
			return path + "[*]"
		case reflect.Slice, reflect.Array:
			end := strings.IndexByte(namespace, ']')
			if !strings.HasPrefix(namespace, "[") || end < 0 {
				return path
			}
			index, err := strconv.Atoi(namespace[1:end])
			if err != nil || index < 0 || index >= value.Len() {
				return path
			}
			path += namespace[:end+1]
			namespace = strings.TrimPrefix(namespace[end+1:], ".")
			value = value.Index(index)
		case reflect.Struct:
			end := strings.IndexAny(namespace, ".[")
			if end < 0 {
				end = len(namespace)
			}
			field, ok := value.Type().FieldByName(namespace[:end])
			if !ok {
				return path
			}
			if path != "" {
				path += "."
			}
			path += validationField(field)
			value = value.FieldByIndex(field.Index)
			namespace = strings.TrimPrefix(namespace[end:], ".")
		default:
			return path
		}
	}
	return path
}
