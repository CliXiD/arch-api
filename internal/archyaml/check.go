package archyaml

import "github.com/CliXiD/arch-api/internal/model"

// Fixed messages of Check. None of them holds a value of the input.
const (
	msgUnknownNodeType = "unknown node type"
	msgUnknownEdgeType = "unknown edge type"
)

// Check validates parsed documents against the live types: each node's and edge's type id, its
// attributes against the type's attributes_schema ([SPEC-model-03]), and each edge's kind pair
// ([SPEC-model-04]) when both ends are nodes of a known type among the documents of the same
// environment. An end that is not in the documents is no error here: the import resolves it in the
// model ([SPEC-yaml-as-code-07]).
func Check(docs []Document, types model.Types) Errors {
	nodeTypes := make(map[string]model.NodeType, len(types.NodeTypes))
	for _, t := range types.NodeTypes {
		nodeTypes[t.ID] = t
	}
	edgeTypes := make(map[string]model.EdgeType, len(types.EdgeTypes))
	for _, t := range types.EdgeTypes {
		edgeTypes[t.ID] = t
	}
	type nodeKey struct{ environment, id string }
	kinds := map[nodeKey]string{}
	for _, d := range docs {
		for _, n := range d.Nodes {
			if t, ok := nodeTypes[n.Type]; ok {
				kinds[nodeKey{d.Environment, n.ID}] = t.Kind
			}
		}
	}

	var errs Errors
	for i := range docs {
		d := &docs[i]
		addAll := func(prefix string, verrs model.ValidationErrors) {
			for _, v := range verrs {
				errs = append(errs, d.errorAt(translate(prefix, v.Location), v.Message))
			}
		}
		for j, n := range d.Nodes {
			p := joinIndex("nodes", j)
			t, ok := nodeTypes[n.Type]
			if !ok {
				errs = append(errs, d.errorAt(p+".type", msgUnknownNodeType))
				continue
			}
			addAll(p, model.ValidateAttributes(t.AttributesSchema, n.Attributes))
		}
		for j, e := range d.Edges {
			p := joinIndex("edges", j)
			t, ok := edgeTypes[e.Type]
			if !ok {
				errs = append(errs, d.errorAt(p+".type", msgUnknownEdgeType))
				continue
			}
			addAll(p, model.ValidateAttributes(t.AttributesSchema, e.Attributes))
			from, fromOK := kinds[nodeKey{d.Environment, e.From}]
			to, toOK := kinds[nodeKey{d.Environment, e.To}]
			if fromOK && toOK {
				if v := model.CheckKindPair(t.ID, t.Allowed, from, to); v != nil {
					addAll(p, model.ValidationErrors{v})
				}
			}
		}
	}
	return sortErrors(errs)
}
