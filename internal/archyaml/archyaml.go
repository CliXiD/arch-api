// Package archyaml reads and validates team YAML files ([SPEC-yaml-as-code-01]): a stream of
// documents, each the nodes and edges one team owns in one environment. Parse runs the offline
// checks (YAML syntax, the embedded JSON Schema, secrets); Check runs those that need the live
// types (type ids, attribute schemas, kind pairs). The server import and the arch CLI share it
// ([SPEC-yaml-as-code-10]). Every error message is fixed text: it never holds a value of the input.
package archyaml

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// Document is one YAML document of a stream.
type Document struct {
	// Index is the 0-based position of the document among the stream's non-empty documents.
	Index       int
	Version     int
	Environment string
	Owner       string
	// Nodes and Edges are empty when the document has no `nodes` or `edges` key.
	Nodes []Node
	Edges []Edge

	// lines maps a path (`nodes[0].id`) to the 1-based line of its key or array element, and
	// starts maps the path of a mapping ("" for the document) to the line where it starts.
	lines  map[string]int
	starts map[string]int
}

// Node is a node of a document. Its owner is the document's.
type Node struct {
	ID          string
	Type        string
	Name        string
	Description string
	Tags        []string
	Attributes  map[string]any
}

// Edge is an edge of a document, between two node ids of the document's environment.
type Edge struct {
	Type       string
	From       string
	To         string
	Attributes map[string]any
}

// Error is one failure of a document.
type Error struct {
	// Document is the Index of the document.
	Document int
	// Path is the place in the document, like `version`, `nodes[3].attributes.port` or `edges[0].to`;
	// "" is the document itself.
	Path string
	// Line is 1-based in the original stream.
	Line int
	// Message is fixed text: it never holds a value of the input.
	Message string
}

func (e Error) Error() string {
	s := "document " + strconv.Itoa(e.Document) + ", line " + strconv.Itoa(e.Line) + ": "
	if e.Path != "" {
		s += e.Path + ": "
	}
	return s + e.Message
}

// Errors are every failure of a stream, ordered by document, line, then path.
type Errors []Error

func (e Errors) Error() string {
	parts := make([]string, 0, len(e))
	for _, v := range e {
		parts = append(parts, v.Error())
	}
	return strings.Join(parts, "; ")
}

func sortErrors(errs Errors) Errors {
	slices.SortStableFunc(errs, func(a, b Error) int {
		return cmp.Or(cmp.Compare(a.Document, b.Document), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Path, b.Path))
	})
	return errs
}

// errorAt is an Error at path, on the line of its key or element; when the document does not
// hold path (an alias, a missing key), on the line of the closest enclosing path it does hold.
func (d *Document) errorAt(path, msg string) Error {
	return Error{Document: d.Index, Path: path, Line: d.line(path), Message: msg}
}

// Line is the 1-based line of path in the stream: of its key or array element, or, when the
// document does not hold path, of the closest enclosing path it does hold; 0 when unknown. The
// import uses it to place the errors of its database checks.
func (d *Document) Line(path string) int {
	return d.line(path)
}

func (d *Document) line(path string) int {
	for p := path; ; p = parentPath(p) {
		if l, ok := d.lines[p]; ok {
			return l
		}
		if l, ok := d.starts[p]; ok {
			return l
		}
		if p == "" {
			return 0
		}
	}
}

// startLine is the line where the mapping at path starts.
func (d *Document) startLine(path string) int {
	if l, ok := d.starts[path]; ok {
		return l
	}
	return d.line(path)
}

// parentPath drops the last segment of a path: `nodes[0].id` → `nodes[0]` → `nodes` → "".
func parentPath(p string) string {
	i := strings.LastIndexAny(p, ".[")
	if i < 0 {
		return ""
	}
	return p[:i]
}

func joinKey(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func joinIndex(path string, i int) string {
	return path + "[" + strconv.Itoa(i) + "]"
}
