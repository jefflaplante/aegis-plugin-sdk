// Package schema builds the JSON Schema of a tool's arguments.
//
// Every object refuses properties it does not name, to match the strict
// decoding of the plugin package: a model's typo is reported, not dropped.
package schema

// Object is an object with the given properties. required names the ones
// a call must carry.
func Object(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// None is the schema of a tool that takes no arguments.
func None() map[string]any { return Object(nil) }

// typed is a property of a type; an empty description is left out.
func typed(kind, desc string) map[string]any {
	p := map[string]any{"type": kind}
	if desc != "" {
		p["description"] = desc
	}
	return p
}

// String is a string, or one of enum when any are given. Here and below
// an empty description is left out of the schema.
func String(desc string, enum ...string) map[string]any {
	p := typed("string", desc)
	if len(enum) > 0 {
		p["enum"] = enum
	}
	return p
}

// Integer is a whole number.
func Integer(desc string) map[string]any {
	return typed("integer", desc)
}

// Number is a number.
func Number(desc string) map[string]any {
	return typed("number", desc)
}

// Boolean is true or false.
func Boolean(desc string) map[string]any {
	return typed("boolean", desc)
}

// Array is a list of items.
func Array(desc string, items map[string]any) map[string]any {
	p := typed("array", desc)
	p["items"] = items
	return p
}

// Strings is a list of strings.
func Strings(desc string) map[string]any {
	return Array(desc, map[string]any{"type": "string"})
}

// AnyObject is an object whose fields the description spells out, for a
// body too varied for a schema (a device's sync upload).
func AnyObject(desc string) map[string]any {
	return typed("object", desc)
}

// With returns a copy of a property with more keywords set, such as
// "minimum" or "default".
func With(prop map[string]any, kv ...any) map[string]any {
	out := make(map[string]any, len(prop)+len(kv)/2)
	for k, v := range prop {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}
