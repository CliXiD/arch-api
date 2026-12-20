package archyaml

import (
	"bytes"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
)

// Encode writes docs as a YAML stream that Parse reads back to the same values
// ([SPEC-yaml-as-code-09]): the documents in order, separated by `---`, none for an empty slice.
// Keys come in a fixed order: version, environment, owner, nodes, edges; a node's id, type, name,
// description, tags, attributes; an edge's type, from, to, attributes; attribute keys sorted byte
// by byte. `nodes` and `edges` are always written; an empty description, tags or attributes is
// left out. Every string the library would not read back unchanged is written double-quoted. Its
// errors never hold a value of docs.
func Encode(docs []Document) ([]byte, error) {
	var out bytes.Buffer
	e := encoder{plain: map[string]bool{}, plainKeys: map[string]bool{}}
	for i, d := range docs {
		b, err := yaml.MarshalWithOptions(e.document(d), yaml.IndentSequence(true))
		if err != nil {
			return nil, errEncode
		}
		if i > 0 {
			out.WriteString("---\n")
		}
		out.Write(b)
	}
	return out.Bytes(), nil
}

// errEncode is the only error of Encode: the library's own errors may quote the value.
var errEncode = errors.New("archyaml: cannot encode document")

// encoder remembers which strings the library writes in a way it reads back unchanged.
type encoder struct {
	plain     map[string]bool
	plainKeys map[string]bool
}

func (e encoder) document(d Document) yaml.MapSlice {
	nodes := make([]any, 0, len(d.Nodes))
	for _, n := range d.Nodes {
		node := yaml.MapSlice{{Key: "id", Value: e.str(n.ID)}, {Key: "type", Value: e.str(n.Type)}, {Key: "name", Value: e.str(n.Name)}}
		if n.Description != "" {
			node = append(node, yaml.MapItem{Key: "description", Value: e.str(n.Description)})
		}
		if len(n.Tags) > 0 {
			tags := make([]any, 0, len(n.Tags))
			for _, t := range n.Tags {
				tags = append(tags, e.str(t))
			}
			node = append(node, yaml.MapItem{Key: "tags", Value: tags})
		}
		if len(n.Attributes) > 0 {
			node = append(node, yaml.MapItem{Key: "attributes", Value: e.attributes(n.Attributes)})
		}
		nodes = append(nodes, node)
	}
	edges := make([]any, 0, len(d.Edges))
	for _, ed := range d.Edges {
		edge := yaml.MapSlice{{Key: "type", Value: e.str(ed.Type)}, {Key: "from", Value: e.str(ed.From)}, {Key: "to", Value: e.str(ed.To)}}
		if len(ed.Attributes) > 0 {
			edge = append(edge, yaml.MapItem{Key: "attributes", Value: e.attributes(ed.Attributes)})
		}
		edges = append(edges, edge)
	}
	return yaml.MapSlice{
		{Key: "version", Value: 1},
		{Key: "environment", Value: e.str(d.Environment)},
		{Key: "owner", Value: e.str(d.Owner)},
		{Key: "nodes", Value: nodes},
		{Key: "edges", Value: edges},
	}
}

// attributes is m with its keys sorted byte by byte: the library sorts a map's keys that way. When
// a key would not read back unchanged, the whole mapping is written in flow style with every key
// and string double-quoted.
func (e encoder) attributes(m map[string]any) any {
	out := make(map[any]any, len(m))
	plain := true
	for k, v := range m {
		plain = plain && e.plainKey(k)
		out[k] = e.value(v)
	}
	if plain {
		return out
	}
	return flowMapping(out)
}

// value is an attribute value, or an item of one, as decoded from JSON.
func (e encoder) value(v any) any {
	switch t := v.(type) {
	case string:
		return e.str(t)
	case float64:
		return number(t)
	case []any:
		out := make([]any, 0, len(t))
		for _, item := range t {
			out = append(out, e.value(item))
		}
		return out
	}
	return v
}

// str is s as the library writes it when that reads back unchanged, double-quoted otherwise.
func (e encoder) str(s string) any {
	ok, seen := e.plain[s]
	if !seen {
		ok = readsBack(yaml.MapSlice{{Key: "v", Value: s}, {Key: "l", Value: []string{s}}}, func(m map[string]any) bool {
			l, _ := m["l"].([]any)
			return m["v"] == s && len(l) == 1 && l[0] == s
		})
		e.plain[s] = ok
	}
	if ok {
		return s
	}
	return quoted(s)
}

// plainKey reports whether the library writes s as a mapping key that reads back unchanged.
func (e encoder) plainKey(s string) bool {
	ok, seen := e.plainKeys[s]
	if !seen {
		ok = readsBack(yaml.MapSlice{{Key: s, Value: "v"}}, func(m map[string]any) bool {
			return len(m) == 1 && m[s] == "v"
		})
		e.plainKeys[s] = ok
	}
	return ok
}

// readsBack reports whether v, encoded by the library, decodes to a value same accepts.
func readsBack(v yaml.MapSlice, same func(map[string]any) bool) bool {
	b, err := yaml.MarshalWithOptions(v, yaml.IndentSequence(true))
	if err != nil {
		return false
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		return false
	}
	return same(m)
}

// quoted is a string written as a double-quoted scalar, whose escapes the YAML parser reads back.
type quoted string

// MarshalYAML makes quoted a yaml.BytesMarshaler.
func (q quoted) MarshalYAML() ([]byte, error) {
	return []byte(strconv.Quote(string(q))), nil
}

// number writes an integral value as an integer, and keeps an exponent readable as a float: the
// parser reads `1e+21` as a string but `1.0e+21` as a number.
func number(f float64) any {
	if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
		return int64(f)
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if i := strings.IndexByte(s, 'e'); i >= 0 && !strings.Contains(s[:i], ".") {
		return rawNumber(s[:i] + ".0" + s[i:])
	}
	return f
}

// flowMapping is a mapping written on one line, `{"key": "value", ...}`, keys sorted byte by byte.
type flowMapping map[any]any

// MarshalYAML makes flowMapping a yaml.BytesMarshaler.
func (f flowMapping) MarshalYAML() ([]byte, error) {
	b, err := yaml.MarshalWithOptions(map[any]any(f), yaml.JSON())
	return bytes.TrimSuffix(b, []byte("\n")), err
}

// rawNumber is a number written as is.
type rawNumber string

// MarshalYAML makes rawNumber a yaml.BytesMarshaler.
func (n rawNumber) MarshalYAML() ([]byte, error) {
	return []byte(n), nil
}
