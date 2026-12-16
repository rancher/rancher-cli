package config

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode"

	yamlv3 "gopkg.in/yaml.v3"
)

// configFields has the fields of Config and none of its methods, so
// Config.MarshalJSON encodes the fields without calling itself.
type configFields Config

// MarshalJSON is the JSON form of the fields of Config, with every key kept
// from the file this config was read from added (keptTopLevelKeys). Write
// encodes the config through it, so the YAML of config.yaml has the kept keys.
// A config with no kept keys gives the JSON of its fields alone.
func (c Config) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(configFields(c))
	if err != nil || len(c.unknownKeys) == 0 {
		return b, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	for name, value := range c.unknownKeys {
		if _, ok := fields[name]; !ok {
			fields[name] = value
		}
	}
	return json.Marshal(fields)
}

// knownConfigKeys are the JSON names of the fields of Config, read from the
// struct once, so a field added later is known with no second list to update.
var knownConfigKeys = sync.OnceValue(func() []string {
	var names []string
	for f := range reflect.TypeFor[Config]().Fields() {
		tag, ok := f.Tag.Lookup("json")
		if !f.IsExported() || !ok || tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		names = append(names, name)
	}
	return names
})

// isKnownConfigKey reports whether name is the JSON name of a field of
// Config, in any spelling that differs only in case: the decoder of the body
// reads a key that way.
func isKnownConfigKey(name string) bool {
	return slices.ContainsFunc(knownConfigKeys(), func(known string) bool { return strings.EqualFold(known, name) })
}

// foldedKey is name with each rune replaced by the smallest rune that equals
// it under case folding, so two names are equal under strings.EqualFold when
// their folded keys are equal.
func foldedKey(name string) string {
	return strings.Map(func(r rune) rune {
		smallest := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			smallest = min(smallest, f)
		}
		return smallest
	}, name)
}

// keptTopLevelKeys are the top-level keys of a document that a write keeps,
// with each value as JSON. A key is kept when it is a string scalar, this build
// has no field for it in any spelling that differs only in case, and no other
// top-level key of the document is spelled like it apart from case: the body
// decoder reads such keys as one, so which of them a later version means is
// unknown. A key named "<<" in quotes is never kept: the YAML writer writes it
// without quotes, as a merge key. A value that cannot be kept (keptValue) drops
// its key alone. The result is nil when no key is kept.
func keptTopLevelKeys(entries []documentEntry) map[string]json.RawMessage {
	spellings := map[string]int{}
	for _, e := range entries {
		spellings[foldedKey(e.keyText)]++
	}
	var kept map[string]json.RawMessage
	for _, e := range entries {
		if !e.isString || e.keyText == mergeKeyName || isKnownConfigKey(e.keyText) || spellings[foldedKey(e.keyText)] > 1 {
			continue
		}
		value, ok := keptValue(e.node)
		if !ok {
			continue
		}
		if kept == nil {
			kept = map[string]json.RawMessage{}
		}
		kept[e.keyText] = value
	}
	return kept
}

// mergeKeyName is the key the YAML writer writes without quotes as a merge key.
const mergeKeyName = "<<"

// keptValue is the JSON of a value node of config.yaml, and false when the
// value cannot be kept:
//   - a mapping with a key that is a boolean or a float (1.5, 1.0, 1e3), a
//     key given twice, or two keys with the same text once written (1 and
//     "1"), which JSON has no form for;
//   - a mapping with a key named "<<" in quotes at any depth, which the YAML
//     writer would write as a merge key;
//   - an integer that does not fit 64 bits, which a float cannot hold exactly;
//   - a !!binary value, which would be written as the text it decodes to.
//
// An alias is the value it names, a merge key (<< without quotes) is the keys it
// merges (the decoder expands it before any check here), a timestamp (a value
// or a mapping key) is an RFC 3339 string, an integer mapping key is its text,
// and a number is in its plain form: 1.0 is 1, 0x1F is 31 and -0.0 is 0.
func keptValue(n *yamlv3.Node) (json.RawMessage, bool) {
	var v any
	if err := n.Decode(&v); err != nil || hasMergeKey(v) || holdsScalarThatChanges(n) {
		return nil, false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return b, true
}

// hasMergeKey reports whether a decoded value has a mapping key named "<<" at
// any depth: a quoted key, since the decoder replaces a merge key with the keys
// it merges.
func hasMergeKey(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for key, value := range v {
			if key == mergeKeyName || hasMergeKey(value) {
				return true
			}
		}
	case map[any]any:
		for key, value := range v {
			if key == mergeKeyName || hasMergeKey(value) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, hasMergeKey)
	}
	return false
}

// holdsScalarThatChanges reports whether a node, an alias followed to the node
// it names, holds a scalar that a write cannot keep: a !!binary value, or an
// integer written as text with no tag that does not fit 64 bits, which the
// decoder reads as a float.
func holdsScalarThatChanges(n *yamlv3.Node) bool {
	switch n.Kind {
	case yamlv3.AliasNode:
		return holdsScalarThatChanges(n.Alias)
	case yamlv3.ScalarNode:
		switch n.ShortTag() {
		case "!!binary":
			return true
		case "!!float":
			return n.Style&yamlv3.TaggedStyle == 0 && isIntegerText(n.Value)
		}
		return false
	}
	return slices.ContainsFunc(n.Content, holdsScalarThatChanges)
}

// isIntegerText reports whether s is only the characters of an integer: sign,
// digits and the underscores YAML allows between them.
func isIntegerText(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !strings.ContainsRune("+-_0123456789", r) })
}
