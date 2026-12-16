package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Parse reads one YAML config, decodes it strictly and validates it.
//
// Decoding is strict: an unknown key, a duplicate key or a value of the wrong
// type is an error that names the field path. The top-level version must be
// the integer SchemaVersion. Settings the file leaves out take the values of
// DefaultSettings. After decoding, Parse runs Validate.
//
// On failure the error is an Errors value that lists every problem found.
func Parse(r io.Reader) (*Config, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, Errors{{Message: "the file is empty"}}
		}
		return nil, Errors{{Message: strings.TrimPrefix(err.Error(), "yaml: ")}}
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, Errors{{Message: "the file must hold one YAML document", Line: extra.Line}}
	}

	root := resolve(doc.Content[0])
	if root.Kind != yaml.MappingNode {
		return nil, Errors{{Message: "the file must be a mapping of keys to values", Line: root.Line}}
	}
	if err := checkVersion(root); err != nil {
		return nil, Errors{err}
	}

	cfg := &Config{Settings: DefaultSettings()}
	d := &decoder{}
	d.decode(root, reflect.ValueOf(cfg).Elem(), "")
	if err := d.err(); err != nil {
		return nil, err
	}
	if err := Validate(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// checkVersion applies the version gate before anything else is decoded, so
// a file of another version reports that and nothing else.
func checkVersion(root *yaml.Node) *ValidationError {
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "version" {
			continue
		}
		v := resolve(root.Content[i+1])
		if v.Kind != yaml.ScalarNode || v.Tag != "!!int" {
			return &ValidationError{Path: "version", Line: v.Line,
				Message: fmt.Sprintf("must be the integer %d, got %s", SchemaVersion, describe(v))}
		}
		n, err := strconv.ParseInt(v.Value, 0, 64)
		if err != nil || n != SchemaVersion {
			return &ValidationError{Path: "version", Line: v.Line,
				Message: fmt.Sprintf("unsupported version %s, this build reads version %d", v.Value, SchemaVersion)}
		}
		return nil
	}
	return &ValidationError{Path: "version", Line: root.Line,
		Message: fmt.Sprintf("required: the file must start with version: %d", SchemaVersion)}
}

// nodeDecoder is a type that decodes itself from a YAML node.
type nodeDecoder interface {
	decodeNode(d *decoder, n *yaml.Node, path string)
}

var durationType = reflect.TypeFor[time.Duration]()

// decoder decodes YAML nodes into Go values by reflection, using the yaml
// struct tags, and records every problem with its field path.
type decoder struct{ errs }

func (d *decoder) decode(n *yaml.Node, v reflect.Value, path string) {
	n = resolve(n)
	if nd, ok := v.Addr().Interface().(nodeDecoder); ok {
		nd.decodeNode(d, n, path)
		return
	}
	if isNull(n) {
		switch v.Kind() {
		case reflect.Struct, reflect.Slice:
			return // leave the zero value or the default
		default:
			d.add(path, n.Line, "missing value")
			return
		}
	}

	if v.Type() == durationType {
		dur, err := time.ParseDuration(n.Value)
		if n.Kind != yaml.ScalarNode || n.Tag != "!!str" || err != nil {
			d.add(path, n.Line, "must be a duration such as 10s or 5m, got %s", describe(n))
			return
		}
		v.SetInt(int64(dur))
		return
	}

	switch v.Kind() {
	case reflect.Struct:
		d.decodeStruct(n, v, path)
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			d.add(path, n.Line, "must be a list, got %s", describe(n))
			return
		}
		s := reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content))
		for i, item := range n.Content {
			d.decode(item, s.Index(i), index(path, i))
		}
		v.Set(s)
	case reflect.String:
		if !isScalar(n, "!!str") {
			d.add(path, n.Line, "must be a string, got %s", describe(n))
			return
		}
		v.SetString(n.Value)
	case reflect.Bool:
		var b bool
		if !isScalar(n, "!!bool") || n.Decode(&b) != nil {
			d.add(path, n.Line, "must be true or false, got %s", describe(n))
			return
		}
		v.SetBool(b)
	case reflect.Int:
		var i int64
		if !isScalar(n, "!!int") || n.Decode(&i) != nil || v.OverflowInt(i) {
			d.add(path, n.Line, "must be a whole number, got %s", describe(n))
			return
		}
		v.SetInt(i)
	case reflect.Float64:
		var f float64
		if !isScalar(n, "!!int") && !isScalar(n, "!!float") || n.Decode(&f) != nil {
			d.add(path, n.Line, "must be a number, got %s", describe(n))
			return
		}
		v.SetFloat(f)
	default:
		panic(fmt.Sprintf("config: no decoder for %s", v.Type()))
	}
}

func (d *decoder) decodeStruct(n *yaml.Node, v reflect.Value, path string) {
	fields := map[string]int{}
	t := v.Type()
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			fields[name] = i
		}
	}
	d.mapping(n, path, func(key string, k, val *yaml.Node) {
		i, ok := fields[key]
		if !ok {
			d.add(field(path, key), k.Line, "unknown field")
			return
		}
		d.decode(val, v.Field(i), field(path, key))
	})
}

// mapping checks that n is a mapping with string keys and no duplicates, and
// calls fn for each entry.
func (d *decoder) mapping(n *yaml.Node, path string, fn func(key string, k, v *yaml.Node)) {
	if n.Kind != yaml.MappingNode {
		d.add(path, n.Line, "must be a mapping of keys to values, got %s", describe(n))
		return
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := resolve(n.Content[i])
		if !isScalar(k, "!!str") {
			d.add(path, k.Line, "keys must be strings, got %s", describe(k))
			continue
		}
		if seen[k.Value] {
			d.add(field(path, k.Value), k.Line, "duplicate key")
			continue
		}
		seen[k.Value] = true
		fn(k.Value, k, n.Content[i+1])
	}
}

func (ls *Levels) decodeNode(d *decoder, n *yaml.Node, path string) {
	if isNull(n) {
		return
	}
	var out Levels
	d.mapping(n, path, func(key string, k, v *yaml.Node) {
		name := LevelName(key)
		if name.Rank() == 0 {
			d.add(field(path, key), k.Line, "unknown level, the levels are %s", levelList())
			return
		}
		l := Level{Name: name}
		d.decode(v, reflect.ValueOf(&l).Elem(), field(path, key))
		out = append(out, l)
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name.Rank() < out[j].Name.Rank() })
	*ls = out
}

func (b *RawBlock) decodeNode(d *decoder, n *yaml.Node, path string) {
	typ := ""
	hasType := false
	d.mapping(n, path, func(key string, _, v *yaml.Node) {
		if key != "type" {
			return
		}
		hasType = true
		v = resolve(v)
		if !isScalar(v, "!!str") || v.Value == "" {
			d.add(field(path, "type"), v.Line, "must be a plugin name, got %s", describe(v))
			return
		}
		typ = v.Value
	})
	if n.Kind != yaml.MappingNode {
		return
	}
	if !hasType {
		d.add(field(path, "type"), n.Line, "required: the plugin name")
		return
	}
	raw, err := yaml.Marshal(expand(n))
	if err != nil {
		d.add(path, n.Line, "cannot keep block: %v", err)
		return
	}
	*b = RawBlock{Type: typ, Raw: raw}
}

// resolve follows an alias to the node it names.
func resolve(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// expand returns a copy of n with every alias replaced by what it names, so
// a block re-encoded on its own is complete.
func expand(n *yaml.Node) *yaml.Node {
	n = resolve(n)
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = expand(child)
	}
	return &c
}

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

func isScalar(n *yaml.Node, tag string) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == tag
}

// describe names what a node holds, for error messages.
func describe(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	}
	switch n.Tag {
	case "!!null":
		return "nothing"
	case "!!str":
		return fmt.Sprintf("the string %q", n.Value)
	case "!!int", "!!float":
		return "the number " + n.Value
	case "!!bool":
		return n.Value
	}
	return n.Value
}

func levelList() string {
	names := make([]string, len(LevelOrder))
	for i, l := range LevelOrder {
		names[i] = string(l)
	}
	return strings.Join(names, ", ")
}

// finite reports whether f is a usable number.
func finite(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}
