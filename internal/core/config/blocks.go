package config

import (
	"strings"

	"go.yaml.in/yaml/v3"
)

// blockWalker walks a plugin block (an output or an action) at every depth.
// It reports duplicate keys, an alias that refers to itself and a block
// that expands past the budget, and it collects every *_env key. Its
// messages never repeat a value from the block, which may be a secret
// written in by mistake.
type blockWalker struct {
	e      *errs
	budget *int
	// lines records the line of each path, and gives errors a line. It is
	// nil when the block is not from a file.
	lines map[string]int
	// stack holds the nodes on the current path, to find alias cycles.
	stack  map[*yaml.Node]bool
	refs   []EnvRef
	failed bool
}

func newBlockWalker(e *errs, budget *int, lines map[string]int) *blockWalker {
	return &blockWalker{e: e, budget: budget, lines: lines, stack: map[*yaml.Node]bool{}}
}

func (w *blockWalker) report(path string, n *yaml.Node, format string, args ...any) {
	line := 0
	if w.lines != nil {
		line = n.Line
	}
	w.e.add(path, line, format, args...)
	w.failed = true
}

// walk returns a copy of n with every alias replaced by what it names.
func (w *blockWalker) walk(n *yaml.Node, path string) *yaml.Node {
	n = resolve(n)
	if w.stack[n] {
		w.report(path, n, "refers to itself through a YAML alias")
		return n
	}
	*w.budget--
	if *w.budget < 0 {
		if *w.budget == -1 {
			w.report(path, n, "the file expands to more than %d values (check its YAML aliases)", maxNodes)
		}
		w.failed = true
		return n
	}
	if w.lines != nil {
		w.lines[path] = n.Line
	}
	w.stack[n] = true
	defer delete(w.stack, n)

	c := *n
	c.Anchor = ""
	c.Content = nil
	switch n.Kind {
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := resolve(n.Content[i])
			if k.Kind != yaml.ScalarNode {
				w.report(path, k, "keys must be strings")
				continue
			}
			kp := field(path, k.Value)
			if seen[k.Value] {
				w.report(kp, k, "duplicate key")
				continue
			}
			seen[k.Value] = true
			v := w.walk(n.Content[i+1], kp)
			if strings.HasSuffix(k.Value, "_env") {
				ref := EnvRef{Path: kp, Key: k.Value}
				if isScalar(v, "!!str") {
					ref.Var = v.Value
				}
				w.refs = append(w.refs, ref)
			}
			kc := *k
			kc.Anchor = ""
			c.Content = append(c.Content, &kc, v)
		}
	case yaml.SequenceNode:
		for i, item := range n.Content {
			c.Content = append(c.Content, w.walk(item, index(path, i)))
		}
	}
	return &c
}

// inspectBlock checks a block from its raw YAML, as Validate sees it, and
// returns its *_env keys. Problems go to e. It reports false when the block
// cannot be inspected.
func inspectBlock(e *errs, path string, b RawBlock) ([]EnvRef, bool) {
	var doc yaml.Node
	// The decoder's own message could quote the block, so it is not shown.
	if err := yaml.Unmarshal(b.Raw, &doc); err != nil || len(doc.Content) == 0 {
		e.add(path, 0, "the plugin block is not valid YAML")
		return nil, false
	}
	root := resolve(doc.Content[0])
	if root.Kind != yaml.MappingNode {
		e.add(path, 0, "the plugin block must be a mapping of keys to values")
		return nil, false
	}
	budget := maxNodes
	w := newBlockWalker(e, &budget, nil)
	root = w.walk(root, path) // the type check must see resolved aliases
	if w.failed {
		return nil, false
	}
	if t := topLevelType(root); t == nil || !isScalar(t, "!!str") || t.Value != b.Type {
		e.add(path, 0, "the type in the plugin block does not match %q", b.Type)
		return nil, false
	}
	return w.refs, true
}
