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

// maxNodes caps how many YAML values one file may expand to, aliases
// counted at every use. It stops a small file from expanding into a huge one.
const maxNodes = 100_000

// Parse reads one YAML config, decodes it strictly and validates it.
//
// Decoding is strict: an unknown key, a duplicate key, a missing required
// key, an explicit null or a value of the wrong type is an error that names
// the field path. The top-level version must be the integer SchemaVersion.
// Settings the file leaves out take the values of DefaultSettings. Parse then
// runs Validate on everything that decoded, so one run reports every
// problem; a field that failed to decode is not reported a second time.
//
// On failure the error is an Errors value that lists every problem found, in
// file order, each with its line.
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
	d := &decoder{failed: map[string]bool{}, lines: map[string]int{}, budget: maxNodes}
	d.decode(root, reflect.ValueOf(cfg).Elem(), "")

	list := d.list
	var verrs Errors
	if err := Validate(cfg); err != nil {
		verrs = err.(Errors)
	}
	for _, e := range verrs {
		if d.covered(e.Path) {
			continue
		}
		if e.Line == 0 {
			e.Line = d.lineFor(e.Path)
		}
		list = append(list, e)
	}
	if len(list) > 0 {
		sortByLine(list)
		return nil, list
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

var (
	durationType  = reflect.TypeFor[time.Duration]()
	rawBlocksType = reflect.TypeFor[[]RawBlock]()
)

// decoder decodes YAML nodes into Go values by reflection, using the yaml
// struct tags, and records every problem with its field path.
type decoder struct {
	errs
	// failed lists the paths that did not decode. Validate errors at or
	// under them are dropped, since they only repeat the decode error.
	failed map[string]bool
	// lines maps each field path seen to its line in the file.
	lines map[string]int
	// budget is how many more values the file may expand to.
	budget int
}

// fail records a decode error and marks path as failed.
func (d *decoder) fail(path string, line int, format string, args ...any) {
	d.add(path, line, format, args...)
	d.failed[path] = true
}

// spend takes one value from the budget, and reports false once it is spent.
func (d *decoder) spend(path string, line int) bool {
	d.budget--
	if d.budget == -1 {
		d.fail(path, line, "the file expands to more than %d values (check its YAML aliases)", maxNodes)
	}
	return d.budget >= 0
}

// covered reports whether path is at or under a path that failed to decode.
// It looks up path and each of its parents, so it costs the path's depth.
func (d *decoder) covered(path string) bool {
	for p := path; p != ""; p = parent(p) {
		if d.failed[p] {
			return true
		}
	}
	return false
}

// lineFor returns the line of path, or of its nearest parent below the top
// level, or 0.
func (d *decoder) lineFor(path string) int {
	for p := path; p != ""; p = parent(p) {
		if l, ok := d.lines[p]; ok {
			return l
		}
	}
	return 0
}

func (d *decoder) decode(n *yaml.Node, v reflect.Value, path string) {
	n = resolve(n)
	if !d.spend(path, n.Line) {
		return
	}
	if path != "" {
		d.lines[path] = n.Line
	}
	if isNull(n) {
		d.fail(path, n.Line, "missing value: give a value or leave the key out")
		return
	}
	if nd, ok := v.Addr().Interface().(nodeDecoder); ok {
		nd.decodeNode(d, n, path)
		return
	}

	if v.Type() == durationType {
		dur, err := time.ParseDuration(n.Value)
		if n.Kind != yaml.ScalarNode || n.Tag != "!!str" || err != nil {
			d.fail(path, n.Line, "must be a duration such as 10s or 5m, got %s", describe(n))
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
			desc := describe(n)
			if v.Type() == rawBlocksType {
				desc = describeKind(n) // a list of plugin blocks may hold a secret
			}
			d.fail(path, n.Line, "must be a list, got %s", desc)
			return
		}
		s := reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content))
		for i, item := range n.Content {
			d.decode(item, s.Index(i), index(path, i))
		}
		v.Set(s)
	case reflect.String:
		if !isScalar(n, "!!str") {
			d.fail(path, n.Line, "must be a string, got %s", describe(n))
			return
		}
		v.SetString(n.Value)
	case reflect.Bool:
		var b bool
		if !isScalar(n, "!!bool") || n.Decode(&b) != nil {
			d.fail(path, n.Line, "must be true or false, got %s", describe(n))
			return
		}
		v.SetBool(b)
	case reflect.Int:
		var i int64
		if !isScalar(n, "!!int") || n.Decode(&i) != nil || v.OverflowInt(i) {
			d.fail(path, n.Line, "must be a whole number, got %s", describe(n))
			return
		}
		v.SetInt(i)
	case reflect.Float64:
		var f float64
		if !isScalar(n, "!!int") && !isScalar(n, "!!float") || n.Decode(&f) != nil {
			d.fail(path, n.Line, "must be a number, got %s", describe(n))
			return
		}
		v.SetFloat(f)
	default:
		panic(fmt.Sprintf("config: no decoder for %s", v.Type()))
	}
}

// decodeStruct decodes a mapping into a struct by its yaml tags. A tag with
// the "required" option names a key the mapping must hold.
func (d *decoder) decodeStruct(n *yaml.Node, v reflect.Value, path string) {
	type fieldInfo struct {
		index    int
		required bool
	}
	fields := map[string]fieldInfo{}
	var names []string
	t := v.Type()
	for i := range t.NumField() {
		name, opts, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			fields[name] = fieldInfo{index: i, required: opts == "required"}
			names = append(names, name)
		}
	}
	seen := map[string]bool{}
	ok := d.mapping(n, path, func(key string, k, val *yaml.Node) {
		f, ok := fields[key]
		if !ok {
			d.fail(field(path, key), k.Line, "unknown field")
			return
		}
		seen[key] = true
		d.decode(val, v.Field(f.index), field(path, key))
	})
	if !ok {
		return
	}
	for _, name := range names {
		if fields[name].required && !seen[name] {
			d.fail(field(path, name), n.Line, "required")
		}
	}
}

// mapping checks that n is a mapping with string keys and no duplicates, and
// calls fn for each entry. It reports false when n is not a mapping.
func (d *decoder) mapping(n *yaml.Node, path string, fn func(key string, k, v *yaml.Node)) bool {
	if n.Kind != yaml.MappingNode {
		d.fail(path, n.Line, "must be a mapping of keys to values, got %s", describe(n))
		return false
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := resolve(n.Content[i])
		if !isScalar(k, "!!str") {
			d.fail(path, k.Line, "keys must be strings, got %s", describe(k))
			continue
		}
		if seen[k.Value] {
			d.fail(field(path, k.Value), k.Line, "duplicate key")
			continue
		}
		seen[k.Value] = true
		fn(k.Value, k, n.Content[i+1])
	}
	return true
}

func (ls *Levels) decodeNode(d *decoder, n *yaml.Node, path string) {
	var out Levels
	d.mapping(n, path, func(key string, k, v *yaml.Node) {
		name := LevelName(key)
		if name.Rank() == 0 {
			d.fail(field(path, key), k.Line, "unknown level, the levels are %s", levelList())
			return
		}
		l := Level{Name: name}
		d.decode(v, reflect.ValueOf(&l).Elem(), field(path, key))
		out = append(out, l)
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name.Rank() < out[j].Name.Rank() })
	*ls = out
}

// sourcesPath is the path of the sources list: its entries may also be a
// bare name.
const sourcesPath = "sources"

func (b *RawBlock) decodeNode(d *decoder, n *yaml.Node, path string) {
	if parent(path) == sourcesPath && n.Kind == yaml.ScalarNode {
		decodeBareSource(d, b, n, path)
		return
	}
	if parent(path) == sourcesPath && n.Kind != yaml.MappingNode {
		d.fail(path, n.Line, "must be a source name or a mapping with a type key, got %s", describeKind(n))
		return
	}
	if n.Kind != yaml.MappingNode {
		d.fail(path, n.Line, "must be a mapping of keys to values, got %s", describeKind(n))
		return
	}
	// Walk the block as written: duplicate keys and alias problems are
	// reported at their own path and line, and aliases are expanded so the
	// block re-encoded on its own is complete.
	w := newBlockWalker(&d.errs, &d.budget, d.lines)
	expanded := w.walk(n, path)
	if w.failed {
		d.failed[path] = true
		return
	}
	typ := topLevelType(expanded)
	if typ == nil {
		d.fail(field(path, "type"), n.Line, "required: the plugin name")
		return
	}
	if !isScalar(typ, "!!str") || typ.Value == "" {
		d.fail(field(path, "type"), typ.Line, "must be a plugin name, got %s", describeKind(typ))
		return
	}
	raw, err := yaml.Marshal(expanded)
	if err != nil {
		d.fail(path, n.Line, "cannot keep the plugin block")
		return
	}
	*b = RawBlock{Type: typ.Value, Raw: raw}
}

// decodeBareSource decodes a source written as a name, such as "- hwmon".
func decodeBareSource(d *decoder, b *RawBlock, n *yaml.Node, path string) {
	if !isScalar(n, "!!str") || n.Value == "" {
		d.fail(path, n.Line, "must be a source name or a mapping with a type key, got %s", describeKind(n))
		return
	}
	*b = RawBlock{Type: n.Value}
}

// topLevelType returns the value of the type key of a mapping, or nil.
func topLevelType(n *yaml.Node) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == "type" {
			return n.Content[i+1]
		}
	}
	return nil
}

// resolve follows an alias to the node it names.
func resolve(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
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

// describeKind names only the kind of a node, never its value. Messages
// about plugin blocks use it, since a block may hold a secret written in by
// mistake.
func describeKind(n *yaml.Node) string {
	switch {
	case n.Kind == yaml.MappingNode:
		return "a mapping"
	case n.Kind == yaml.SequenceNode:
		return "a list"
	case n.Tag == "!!null":
		return "nothing"
	case n.Tag == "!!str":
		return "a string"
	case n.Tag == "!!int", n.Tag == "!!float":
		return "a number"
	case n.Tag == "!!bool":
		return "true or false"
	}
	return "a value tagged " + n.Tag
}

func levelList() string {
	names := make([]string, len(LevelOrder))
	for i, l := range LevelOrder {
		names[i] = string(l)
	}
	return strings.Join(names, ", ")
}

// sortByLine orders errors by line, keeping those with no line last and the
// order of equal lines.
func sortByLine(list Errors) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i].Line, list[j].Line
		if a == 0 || b == 0 {
			return a != 0 && b == 0
		}
		return a < b
	})
}

// finite reports whether f is a usable number.
func finite(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}
