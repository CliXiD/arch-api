package archyaml

import (
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

// msgTooManyAliases is the fixed message of CheckExpansion.
const msgTooManyAliases = "too many aliases"

// CheckExpansion guards Parse against alias bombs ("billion laughs"): a few hundred bytes of nested
// anchors and aliases that expand to billions of values, which decoding and the checks would walk.
// It counts each document's values as Parse would see them, an alias counting as the size of its
// anchor's value, and fails a document whose expanded count exceeds its own number of values by
// more than budget. A document without aliases never fails. The error is at the document ("" path)
// on the line where it starts. Invalid YAML is left to Parse.
func CheckExpansion(src []byte, budget int) Errors {
	file, err := parser.ParseBytes(src, 0)
	if err != nil {
		return nil
	}
	var errs Errors
	index := 0
	for _, f := range file.Docs {
		if f.Body == nil {
			continue
		}
		if _, null := f.Body.(*ast.NullNode); null {
			continue
		}
		plain := &expansion{anchors: map[string]int{}, limit: -1}
		plain.count(f.Body, false)
		c := &expansion{anchors: map[string]int{}, limit: plain.total + budget}
		if c.count(f.Body, true); c.total > c.limit {
			line := 0
			if tok := f.Body.GetToken(); tok != nil {
				line = tok.Position.Line
			}
			errs = append(errs, Error{Document: index, Line: line, Message: msgTooManyAliases})
		}
		index++
	}
	return errs
}

// expansion counts the values under a node. With aliases on, an alias adds the size of its
// anchor's value; otherwise it is one value. Counting stops once total passes limit (-1: none).
type expansion struct {
	anchors map[string]int
	total   int
	limit   int
}

func (c *expansion) over() bool { return c.limit >= 0 && c.total > c.limit }

// count adds the values under n to total and returns how many it added.
func (c *expansion) count(n ast.Node, aliases bool) int {
	if n == nil || c.over() {
		return 0
	}
	start := c.total
	switch t := n.(type) {
	case *ast.TagNode:
		c.count(t.Value, aliases)
	case *ast.AnchorNode:
		size := c.count(t.Value, aliases)
		if t.Name != nil && t.Name.GetToken() != nil {
			c.anchors[t.Name.GetToken().Value] = size
		}
	case *ast.AliasNode:
		size := 1
		if aliases && t.Value != nil && t.Value.GetToken() != nil {
			if s, ok := c.anchors[t.Value.GetToken().Value]; ok {
				size = s
			}
		}
		c.total += size
	case *ast.MappingNode:
		c.total++
		for _, mv := range t.Values {
			c.count(mv, aliases)
		}
	case *ast.MappingValueNode:
		c.count(t.Key, aliases)
		c.count(t.Value, aliases)
	case *ast.SequenceNode:
		c.total++
		for _, v := range t.Values {
			c.count(v, aliases)
		}
	default:
		c.total++
	}
	return c.total - start
}
