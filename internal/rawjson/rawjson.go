// Package rawjson edits a JSON object one level deep while leaving the bytes of every value
// it does not touch exactly as received. encoding/json would compact and HTML-escape them.
package rawjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"
)

// Object is a JSON object whose values keep their original bytes.
type Object map[string]json.RawMessage

func Parse(raw []byte) (Object, error) {
	var o Object
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, err
	}
	if o == nil {
		return nil, errors.New("not a JSON object")
	}
	return o, nil
}

// Encode writes the object with keys sorted and values untouched.
func (o Object) Encode() []byte {
	keys := make([]string, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out bytes.Buffer
	out.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(Marshal(k))
		out.WriteByte(':')
		out.Write(o[k])
	}
	out.WriteByte('}')
	return out.Bytes()
}

// Model is the request's top-level "model" string, or "".
func (o Object) Model() string { return o.String("model") }

// String is the string at key, or "" if it is missing or not a string.
func (o Object) String(key string) string {
	var s string
	json.Unmarshal(o[key], &s)
	return s
}

// Array is the elements of the array at key, or nil if it is missing or not an array.
func (o Object) Array(key string) []json.RawMessage {
	var items []json.RawMessage
	if len(o[key]) == 0 || json.Unmarshal(o[key], &items) != nil {
		return nil
	}
	return items
}

// EncodeArray joins already-encoded elements into an array.
func EncodeArray(items []json.RawMessage) []byte {
	var out bytes.Buffer
	out.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(item)
	}
	out.WriteByte(']')
	return out.Bytes()
}

// Marshal encodes a value without HTML escaping.
func Marshal(v any) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(out.Bytes(), "\n")
}
