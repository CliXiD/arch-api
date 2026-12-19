package archyaml

import (
	"errors"
	"math"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"

	"github.com/CliXiD/arch-api/internal/model"
)

// Fixed messages of Parse. None of them holds a value of the input.
const (
	msgInvalidYAML = "invalid YAML"
	msgSecret      = "looks like a secret"
)

// Parse splits src into its YAML documents and runs the offline checks on each: the embedded JSON
// Schema, then the secret checks of every node's and edge's attributes ([SPEC-model-10]). Empty
// documents, like the one after a trailing `---`, are skipped. It returns every document it could
// decode, also when some fail, and every failure.
func Parse(src []byte) ([]Document, Errors) {
	file, err := parser.ParseBytes(src, 0)
	if err != nil {
		line := errorLine(err)
		return nil, Errors{{Document: documentAt(src, line), Line: line, Message: msgInvalidYAML}}
	}

	var docs []Document
	var errs Errors
	index := 0
	for _, f := range file.Docs {
		if f.Body == nil {
			continue
		}
		var raw any
		if err := yaml.NodeToValue(f.Body, &raw); err != nil {
			errs = append(errs, Error{Document: index, Line: errorLine(err), Message: msgInvalidYAML})
			index++
			continue
		}
		if raw == nil {
			continue
		}
		raw = normalize(raw)

		d := Document{Index: index, lines: map[string]int{}, starts: map[string]int{}}
		index++
		d.index(f.Body, "")
		errs = append(errs, d.validateSchema(raw)...)
		d.decode(raw)
		errs = append(errs, d.checkSecrets()...)
		docs = append(docs, d)
	}
	return docs, sortErrors(errs)
}

// errorLine is the line the YAML parser or decoder reports, never its message or source excerpt.
func errorLine(err error) int {
	var yerr yaml.Error
	if errors.As(err, &yerr) && yerr.GetToken() != nil {
		return yerr.GetToken().Position.Line
	}
	return 0
}

// documentAt is the index of the document holding line, counting the `---` separators before it
// that follow some content; a leading `---` starts the first document.
func documentAt(src []byte, line int) int {
	index, content := 0, false
	for i, l := range strings.Split(string(src), "\n") {
		if i+1 >= line {
			break
		}
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "---"):
			if content {
				index++
				content = false
			}
			if strings.TrimSpace(strings.TrimPrefix(l, "---")) != "" {
				content = true
			}
		case t != "" && !strings.HasPrefix(t, "#") && !strings.HasPrefix(l, "%") && t != "...":
			content = true
		}
	}
	return index
}

// normalize turns decoded YAML into JSON values: every number a float64, as a JSON request body
// decodes, so the schema and the attribute checks see what the API sees. A value with no JSON
// equivalent (NaN, infinity, binary) becomes nil, which the schema rejects.
func normalize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, item := range t {
			t[k] = normalize(item)
		}
		return t
	case []any:
		for i, item := range t {
			t[i] = normalize(item)
		}
		return t
	case string, bool, nil:
		return t
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return nil
		}
		return t
	case float32:
		return normalize(float64(t))
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case uint64:
		return float64(t)
	}
	return nil
}

// index records the line of every key and array element under n, and where each mapping starts.
func (d *Document) index(n ast.Node, path string) {
	switch t := n.(type) {
	case *ast.TagNode:
		d.index(t.Value, path)
	case *ast.AnchorNode:
		d.index(t.Value, path)
	case *ast.MappingNode:
		d.starts[path] = t.GetToken().Position.Line
		for _, mv := range t.Values {
			d.indexEntry(mv, path)
		}
	case *ast.MappingValueNode:
		d.starts[path] = t.GetToken().Position.Line
		d.indexEntry(t, path)
	case *ast.SequenceNode:
		d.starts[path] = t.GetToken().Position.Line
		for i, item := range t.Values {
			p := joinIndex(path, i)
			d.lines[p] = item.GetToken().Position.Line
			d.index(item, p)
		}
	}
}

func (d *Document) indexEntry(mv *ast.MappingValueNode, path string) {
	tok := mv.Key.GetToken()
	if tok == nil {
		return
	}
	p := joinKey(path, tok.Value)
	d.lines[p] = tok.Position.Line
	d.index(mv.Value, p)
}

// decode fills the document from its decoded value. Values of the wrong type, which the schema
// has already reported, are left zero; a missing `nodes` or `edges` is an empty list.
func (d *Document) decode(raw any) {
	m, _ := raw.(map[string]any)
	if v, ok := m["version"].(float64); ok && v == math.Trunc(v) && math.Abs(v) < math.MaxInt32 {
		d.Version = int(v)
	}
	d.Environment, _ = m["environment"].(string)
	d.Owner, _ = m["owner"].(string)

	nodes, _ := m["nodes"].([]any)
	d.Nodes = make([]Node, 0, len(nodes))
	for _, item := range nodes {
		n, _ := item.(map[string]any)
		node := Node{Tags: []string{}}
		node.ID, _ = n["id"].(string)
		node.Type, _ = n["type"].(string)
		node.Name, _ = n["name"].(string)
		node.Description, _ = n["description"].(string)
		tags, _ := n["tags"].([]any)
		for _, tag := range tags {
			if s, ok := tag.(string); ok {
				node.Tags = append(node.Tags, s)
			}
		}
		node.Attributes = attributes(n["attributes"])
		d.Nodes = append(d.Nodes, node)
	}

	edges, _ := m["edges"].([]any)
	d.Edges = make([]Edge, 0, len(edges))
	for _, item := range edges {
		e, _ := item.(map[string]any)
		edge := Edge{}
		edge.Type, _ = e["type"].(string)
		edge.From, _ = e["from"].(string)
		edge.To, _ = e["to"].(string)
		edge.Attributes = attributes(e["attributes"])
		d.Edges = append(d.Edges, edge)
	}
}

// attributes is the attributes object, or an empty one when absent or not an object.
func attributes(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// checkSecrets runs model.CheckSecrets on every node's and edge's attributes.
func (d *Document) checkSecrets() Errors {
	var errs Errors
	check := func(prefix string, attrs map[string]any) {
		var serr *model.SecretError
		if errors.As(model.CheckSecrets(attrs), &serr) {
			for _, loc := range serr.Locations {
				errs = append(errs, d.errorAt(translate(prefix, loc), msgSecret))
			}
		}
	}
	for i, n := range d.Nodes {
		check(joinIndex("nodes", i), n.Attributes)
	}
	for i, e := range d.Edges {
		check(joinIndex("edges", i), e.Attributes)
	}
	return errs
}

// translate turns a location of the model checks (`body.attributes.port`, `body.from`) into a path
// of the document under prefix (`nodes[2].attributes.port`, `edges[0].from`).
func translate(prefix, location string) string {
	return prefix + "." + strings.TrimPrefix(location, "body.")
}
