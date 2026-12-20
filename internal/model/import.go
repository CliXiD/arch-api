package model

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// ImportDocument is one document of a YAML push ([SPEC-yaml-as-code-01]): the nodes and edges one
// team owns in one environment. It mirrors archyaml.Document, which this package can't import.
type ImportDocument struct {
	// Index is the document's 0-based position among the stream's non-empty documents.
	Index       int
	Environment string
	Owner       string
	Nodes       []ImportNode
	Edges       []ImportEdge
	// Invalid marks a document that already failed the offline checks. It is neither checked nor
	// written, its nodes only resolve the edge ends of the other documents, and the import fails.
	Invalid bool
}

// ImportNode is a node of an ImportDocument: the whole desired state of the node.
type ImportNode struct {
	ID          string
	Type        string
	Name        string
	Description string
	Tags        []string
	Attributes  map[string]any
}

// ImportEdge is an edge of an ImportDocument, between two node ids of its environment.
type ImportEdge struct {
	Type       string
	From       string
	To         string
	Attributes map[string]any
}

// ImportItem is a node or edge an import created or updated.
type ImportItem struct {
	Kind string `json:"kind" enum:"node,edge"`
	Key  string `json:"key" doc:"<environment>/<id> for a node, <environment>/<type>/<from>/<to> for an edge."`
}

// ImportSummary is the outcome of an import, also of a dry run.
type ImportSummary struct {
	Created   []ImportItem `json:"created" nullable:"false" doc:"Nodes first, then edges, each ordered by key."`
	Updated   []ImportItem `json:"updated" nullable:"false" doc:"Nodes first, then edges, each ordered by key."`
	Unchanged int          `json:"unchanged" doc:"Number of nodes and edges equal to what is stored."`
	Deleted   []ImportItem `json:"deleted" nullable:"false" doc:"Always empty: the import never deletes."`
}

// ImportError is one failure of an import's database checks. Message is fixed text: it never holds
// a value of the input.
type ImportError struct {
	// Document is the Index of the document.
	Document int
	// Path is the place in the document: `owner`, `nodes[3].type`, `edges[0].from`, ...
	Path    string
	Message string
}

// ImportErrors are the failures of an import's database checks. Import returns them, possibly
// none when only invalid documents failed it, and writes nothing.
type ImportErrors []ImportError

func (e ImportErrors) Error() string {
	parts := make([]string, 0, len(e))
	for _, v := range e {
		parts = append(parts, "document "+strconv.Itoa(v.Document)+": "+v.Path+": "+v.Message)
	}
	return strings.Join(parts, "; ")
}

// Fixed messages of the import checks. None of them holds a value of the input.
const (
	msgUnknownEnvironment = "unknown environment"
	msgNoTeam             = "team does not exist"
	msgNotMember          = "not a member of this team"
	msgUnknownNodeType    = "unknown node type"
	msgUnknownEdgeType    = "unknown edge type"
	msgCannotChange       = "cannot change"
	msgNodeOwner          = "node is owned by a team you are not a member of"
	msgSourceOwner        = "source node is owned by a team you are not a member of"
	msgDuplicateNode      = "duplicate node in the push"
	msgDuplicateEdge      = "duplicate edge in the push"
	msgNoSuchNode         = "no such node in the environment"
	msgSecret             = "looks like a secret"
)

// errDryRun rolls a dry run's transaction back after its checks and writes.
var errDryRun = errors.New("dry run")

type importNodeKey struct{ environment, id string }

type importEdgeKey struct{ environment, typ, from, to string }

func (k importEdgeKey) String() string {
	return k.environment + "/" + k.typ + "/" + k.from + "/" + k.to
}

// importEnd is what an edge end resolves to: a node of the push or a stored node.
type importEnd struct {
	owner string
	// kind is "" when the node's type is unknown.
	kind string
	// stored is true for a node outside the push, whose owner the import does not set.
	stored bool
}

// Import upserts the documents' nodes and edges with source `yaml`, in one transaction with one
// change_log row per created or updated item ([SPEC-yaml-as-code-04], [SPEC-editing-history-06]).
// Every check runs before any write; on any failure, or when a document is Invalid, it returns
// ImportErrors and writes nothing. An item equal to what is stored writes nothing and counts as
// unchanged. A dry run does the same and rolls back.
//
// Locks: the push's types are share-locked; then its existing nodes are locked for update and the
// stored edge ends outside it share-locked, each in (environment, id) order; then its existing
// edges are locked for update. Nodes are locked before edges, as DeleteNode does.
func (s *Service) Import(ctx context.Context, a Actor, docs []ImportDocument, dryRun bool) (ImportSummary, error) {
	out := ImportSummary{Created: []ImportItem{}, Updated: []ImportItem{}, Deleted: []ImportItem{}}
	err := s.inTx(ctx, func(q *dbq.Queries) error {
		im, err := loadImport(ctx, q, a, docs)
		if err != nil {
			return err
		}
		if errs := im.check(); len(errs) > 0 || im.invalid {
			// Never a nil error: ImportErrors, possibly empty when only Invalid documents failed.
			return append(ImportErrors{}, errs...)
		}
		if err := im.write(ctx, q, &out); err != nil {
			return err
		}
		if dryRun {
			return errDryRun
		}
		return nil
	})
	if err != nil && !errors.Is(err, errDryRun) {
		return ImportSummary{}, err
	}
	sortItems(out.Created)
	sortItems(out.Updated)
	return out, nil
}

// importRun is the state of one import: the documents and what the database holds for them.
type importRun struct {
	a    Actor
	docs []ImportDocument
	// invalid is true when a document is Invalid.
	invalid bool

	environments map[string]bool
	teams        map[string]bool
	nodeTypes    map[string]importNodeType
	edgeTypes    map[string]importEdgeType
	// nodes are the stored nodes of the push; ends the stored edge ends outside it.
	nodes map[importNodeKey]Node
	ends  map[importNodeKey]importEnd
	edges map[importEdgeKey]dbq.Edge

	// push are the first occurrences of the push's nodes, as edge ends; invalidNodes the nodes of
	// Invalid documents, which only resolve edge ends.
	push         map[importNodeKey]importEnd
	invalidNodes map[importNodeKey]bool
	// first marks the first occurrence of each node and edge, the one that is checked and written.
	firstNode map[[2]int]bool
	firstEdge map[[2]int]bool
}

type importNodeType struct {
	kind   string
	schema map[string]any
}

type importEdgeType struct {
	schema  map[string]any
	allowed []KindPair
}

// loadImport reads and locks what the checks need, with one query per kind of row.
func loadImport(ctx context.Context, q *dbq.Queries, a Actor, docs []ImportDocument) (*importRun, error) {
	im := &importRun{
		a: a, docs: docs,
		environments: map[string]bool{}, teams: map[string]bool{},
		nodeTypes: map[string]importNodeType{}, edgeTypes: map[string]importEdgeType{},
		nodes: map[importNodeKey]Node{}, ends: map[importNodeKey]importEnd{}, edges: map[importEdgeKey]dbq.Edge{},
		push: map[importNodeKey]importEnd{}, invalidNodes: map[importNodeKey]bool{},
		firstNode: map[[2]int]bool{}, firstEdge: map[[2]int]bool{},
	}
	var envIDs, teamIDs, nodeTypeIDs, edgeTypeIDs []string
	for _, d := range docs {
		if d.Invalid {
			im.invalid = true
			for _, n := range d.Nodes {
				im.invalidNodes[importNodeKey{d.Environment, n.ID}] = true
			}
			continue
		}
		envIDs = append(envIDs, d.Environment)
		teamIDs = append(teamIDs, d.Owner)
		for _, n := range d.Nodes {
			nodeTypeIDs = append(nodeTypeIDs, n.Type)
		}
		for _, e := range d.Edges {
			edgeTypeIDs = append(edgeTypeIDs, e.Type)
		}
	}

	envs, err := q.ImportEnvironments(ctx, unique(envIDs))
	if err != nil {
		return nil, err
	}
	for _, id := range envs {
		im.environments[id] = true
	}
	teams, err := q.ImportTeams(ctx, unique(teamIDs))
	if err != nil {
		return nil, err
	}
	for _, id := range teams {
		im.teams[id] = true
	}
	nts, err := q.ShareImportNodeTypes(ctx, unique(nodeTypeIDs))
	if err != nil {
		return nil, err
	}
	for _, t := range nts {
		schema, err := object(t.AttributesSchema)
		if err != nil {
			return nil, err
		}
		im.nodeTypes[t.ID] = importNodeType{kind: t.Kind, schema: schema}
	}
	ets, err := q.ShareImportEdgeTypes(ctx, unique(edgeTypeIDs))
	if err != nil {
		return nil, err
	}
	for _, t := range ets {
		schema, err := object(t.AttributesSchema)
		if err != nil {
			return nil, err
		}
		allowed := []KindPair{}
		if err := json.Unmarshal(t.Allowed, &allowed); err != nil {
			return nil, errInvalidJSON
		}
		im.edgeTypes[t.ID] = importEdgeType{schema: schema, allowed: allowed}
	}

	// The push's nodes, then the edge ends outside it, then the edges: in that order, so nodes are
	// locked before edges.
	inPush := map[importNodeKey]bool{}
	var nodeEnvs, nodeIDs []string
	for _, d := range im.checked() {
		for _, n := range d.Nodes {
			k := importNodeKey{d.Environment, n.ID}
			if !inPush[k] {
				inPush[k] = true
				nodeEnvs, nodeIDs = append(nodeEnvs, k.environment), append(nodeIDs, k.id)
			}
		}
	}
	rows, err := q.LockImportNodes(ctx, dbq.LockImportNodesParams{Environments: nodeEnvs, Ids: nodeIDs})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		n, err := nodeFrom(dbq.GetNodeRow(r))
		if err != nil {
			return nil, err
		}
		im.nodes[importNodeKey{n.Environment, n.ID}] = n
	}

	seenEnd := map[importNodeKey]bool{}
	var endEnvs, endIDs []string
	var edgeKeys dbq.LockImportEdgesParams
	for _, d := range im.checked() {
		for _, e := range d.Edges {
			for _, id := range []string{e.From, e.To} {
				k := importNodeKey{d.Environment, id}
				if !inPush[k] && !seenEnd[k] {
					seenEnd[k] = true
					endEnvs, endIDs = append(endEnvs, k.environment), append(endIDs, k.id)
				}
			}
			edgeKeys.Environments = append(edgeKeys.Environments, d.Environment)
			edgeKeys.Types = append(edgeKeys.Types, e.Type)
			edgeKeys.FromIds = append(edgeKeys.FromIds, e.From)
			edgeKeys.ToIds = append(edgeKeys.ToIds, e.To)
		}
	}
	ends, err := q.ShareImportNodes(ctx, dbq.ShareImportNodesParams{Environments: endEnvs, Ids: endIDs})
	if err != nil {
		return nil, err
	}
	for _, r := range ends {
		im.ends[importNodeKey{r.Environment, r.ID}] = importEnd{owner: r.Owner, kind: r.Kind, stored: true}
	}
	edges, err := q.LockImportEdges(ctx, edgeKeys)
	if err != nil {
		return nil, err
	}
	for _, r := range edges {
		im.edges[importEdgeKey{r.Environment, r.Type, r.FromID, r.ToID}] = r
	}
	return im, nil
}

// checked are the documents the database checks run on: not Invalid, in a known environment.
func (im *importRun) checked() []*ImportDocument {
	var out []*ImportDocument
	for i := range im.docs {
		d := &im.docs[i]
		if !d.Invalid && im.environments[d.Environment] {
			out = append(out, d)
		}
	}
	return out
}

// check runs every database check ([SPEC-yaml-as-code-07]) and returns every failure.
func (im *importRun) check() ImportErrors {
	var errs ImportErrors
	add := func(d *ImportDocument, path, msg string) {
		errs = append(errs, ImportError{Document: d.Index, Path: path, Message: msg})
	}
	addAll := func(d *ImportDocument, prefix string, verrs ValidationErrors) {
		for _, v := range verrs {
			add(d, prefix+"."+strings.TrimPrefix(v.Location, "body."), v.Message)
		}
	}
	addSecrets := func(d *ImportDocument, prefix string, attrs map[string]any) {
		var serr *SecretError
		if errors.As(CheckSecrets(attrs), &serr) {
			for _, loc := range serr.Locations {
				add(d, prefix+"."+strings.TrimPrefix(loc, "body."), msgSecret)
			}
		}
	}

	for i := range im.docs {
		d := &im.docs[i]
		if d.Invalid {
			continue
		}
		if !im.environments[d.Environment] {
			add(d, "environment", msgUnknownEnvironment)
		}
		switch {
		case !im.teams[d.Owner]:
			add(d, "owner", msgNoTeam)
		case im.a.can(d.Owner) != nil:
			add(d, "owner", msgNotMember)
		}
	}

	// Nodes first, so every edge end of the push is known.
	for _, d := range im.checked() {
		for j, n := range d.Nodes {
			p := "nodes[" + strconv.Itoa(j) + "]"
			k := importNodeKey{d.Environment, n.ID}
			if _, dup := im.push[k]; dup {
				add(d, p+".id", msgDuplicateNode)
				continue
			}
			end := importEnd{owner: d.Owner}
			im.firstNode[[2]int{d.Index, j}] = true

			nt, ok := im.nodeTypes[n.Type]
			if !ok {
				add(d, p+".type", msgUnknownNodeType)
			} else {
				end.kind = nt.kind
				addAll(d, p, validateAttributes(nt.schema, attributesOrEmpty(n.Attributes)))
			}
			addSecrets(d, p, n.Attributes)
			im.push[k] = end

			cur, exists := im.nodes[k]
			if !exists {
				continue
			}
			if ok && cur.Type != n.Type {
				add(d, p+".type", msgCannotChange)
			}
			// A move to another team needs rights on the current owner too ([SPEC-identity-access-05]).
			if im.teams[d.Owner] && cur.Owner != d.Owner && im.a.can(cur.Owner) != nil {
				add(d, p, msgNodeOwner)
			}
		}
	}

	seenEdge := map[importEdgeKey]bool{}
	for _, d := range im.checked() {
		for j, e := range d.Edges {
			p := "edges[" + strconv.Itoa(j) + "]"
			k := importEdgeKey{d.Environment, e.Type, e.From, e.To}
			if seenEdge[k] {
				add(d, p, msgDuplicateEdge)
				continue
			}
			seenEdge[k] = true
			im.firstEdge[[2]int{d.Index, j}] = true

			et, typeOK := im.edgeTypes[e.Type]
			if !typeOK {
				add(d, p+".type", msgUnknownEdgeType)
			} else {
				addAll(d, p, validateAttributes(et.schema, attributesOrEmpty(e.Attributes)))
			}
			addSecrets(d, p, e.Attributes)

			from, fromOK := im.end(d.Environment, e.From)
			if !fromOK {
				add(d, p+".from", msgNoSuchNode)
			}
			to, toOK := im.end(d.Environment, e.To)
			if !toOK {
				add(d, p+".to", msgNoSuchNode)
			}
			// The actor needs rights on the source node's owner; any team may own the target
			// ([SPEC-identity-access-05]). A source in the push is owned by its document's owner,
			// whose check is reported at that document's `owner`, so only stored sources are checked
			// here. The document's own owner must be a team for its items to take permission checks.
			if fromOK && from.stored && im.teams[d.Owner] && im.a.can(from.owner) != nil {
				add(d, p+".from", msgSourceOwner)
			}
			if typeOK && fromOK && toOK && from.kind != "" && to.kind != "" {
				if v := checkKindPair(e.Type, et.allowed, from.kind, to.kind); v != nil {
					addAll(d, p, ValidationErrors{v})
				}
			}
		}
	}
	return errs
}

// end resolves an edge end: a node of the push, a stored node, or a node of an Invalid document
// (found, kind unknown).
func (im *importRun) end(environment, id string) (importEnd, bool) {
	k := importNodeKey{environment, id}
	if e, ok := im.push[k]; ok {
		return e, true
	}
	if e, ok := im.ends[k]; ok {
		return e, true
	}
	if im.invalidNodes[k] {
		return importEnd{}, true
	}
	return importEnd{}, false
}

// write upserts the checked items, nodes before edges, each with its change_log row.
func (im *importRun) write(ctx context.Context, q *dbq.Queries, out *ImportSummary) error {
	for _, d := range im.checked() {
		for j, n := range d.Nodes {
			if !im.firstNode[[2]int{d.Index, j}] {
				continue
			}
			k := importNodeKey{d.Environment, n.ID}
			next := Node{
				Environment: d.Environment, ID: n.ID, Kind: im.nodeTypes[n.Type].kind, Type: n.Type, Name: n.Name,
				Description: n.Description, Owner: d.Owner, Attributes: attributesOrEmpty(n.Attributes),
				Tags: tags(n.Tags), Source: sourceYAML,
			}
			item := ImportItem{Kind: entityNode, Key: nodeKey(next)}
			attrJSON, err := json.Marshal(next.Attributes)
			if err != nil {
				return err
			}
			cur, exists := im.nodes[k]
			if !exists {
				row, err := q.CreateNode(ctx, dbq.CreateNodeParams{
					Environment: next.Environment, ID: next.ID, Type: next.Type, Name: next.Name,
					Description: next.Description, Owner: next.Owner, Attributes: attrJSON, Tags: next.Tags,
					Source: sourceYAML,
				})
				if err != nil {
					return err
				}
				next.CreatedAt, next.UpdatedAt, next.Version = row.CreatedAt.UTC(), row.UpdatedAt.UTC(), int(row.Version)
				out.Created = append(out.Created, item)
				if err := record(ctx, q, im.a, sourceYAML, entityNode, item.Key, actionCreate, nil, next); err != nil {
					return err
				}
				continue
			}
			if same, err := sameNode(cur, next); err != nil {
				return err
			} else if same {
				out.Unchanged++
				continue
			}
			row, err := q.UpdateNode(ctx, dbq.UpdateNodeParams{
				Environment: next.Environment, ID: next.ID, Name: next.Name, Description: next.Description,
				Owner: next.Owner, Attributes: attrJSON, Tags: next.Tags, Source: sourceYAML,
			})
			if err != nil {
				return err
			}
			next.CreatedAt, next.UpdatedAt, next.Version = cur.CreatedAt, row.UpdatedAt.UTC(), int(row.Version)
			out.Updated = append(out.Updated, item)
			if err := record(ctx, q, im.a, sourceYAML, entityNode, item.Key, actionUpdate, cur, next); err != nil {
				return err
			}
		}
	}

	for _, d := range im.checked() {
		for j, e := range d.Edges {
			if !im.firstEdge[[2]int{d.Index, j}] {
				continue
			}
			k := importEdgeKey{d.Environment, e.Type, e.From, e.To}
			attrs := attributesOrEmpty(e.Attributes)
			item := ImportItem{Kind: entityEdge, Key: k.String()}
			attrJSON, err := json.Marshal(attrs)
			if err != nil {
				return err
			}
			r, exists := im.edges[k]
			if !exists {
				row, err := q.CreateEdge(ctx, dbq.CreateEdgeParams{
					Environment: d.Environment, Type: e.Type, FromID: e.From, ToID: e.To, Attributes: attrJSON,
					Source: sourceYAML,
				})
				if err != nil {
					return err
				}
				next := Edge{
					UID: row.Uid.String(), Environment: d.Environment, Type: e.Type, From: e.From, To: e.To,
					Attributes: attrs, Source: sourceYAML, CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
					Version: int(row.Version),
				}
				out.Created = append(out.Created, item)
				if err := record(ctx, q, im.a, sourceYAML, entityEdge, next.UID, actionCreate, nil, next); err != nil {
					return err
				}
				continue
			}
			cur, err := edgeFrom(r)
			if err != nil {
				return err
			}
			if same, err := sameJSON(cur.Attributes, attrs); err != nil {
				return err
			} else if same {
				out.Unchanged++
				continue
			}
			row, err := q.UpdateEdge(ctx, dbq.UpdateEdgeParams{Uid: uuid.MustParse(cur.UID), Attributes: attrJSON, Source: sourceYAML})
			if err != nil {
				return err
			}
			next := cur
			next.Attributes, next.Source, next.UpdatedAt, next.Version = attrs, sourceYAML, row.UpdatedAt.UTC(), int(row.Version)
			out.Updated = append(out.Updated, item)
			if err := record(ctx, q, im.a, sourceYAML, entityEdge, cur.UID, actionUpdate, cur, next); err != nil {
				return err
			}
		}
	}
	return nil
}

// sortItems orders nodes before edges, each by key.
func sortItems(items []ImportItem) {
	slices.SortFunc(items, func(a, b ImportItem) int {
		return cmp.Or(cmp.Compare(itemRank(a.Kind), itemRank(b.Kind)), strings.Compare(a.Key, b.Key))
	})
}

func itemRank(kind string) int {
	if kind == entityNode {
		return 0
	}
	return 1
}

// unique returns the distinct values of ids, never nil, so the query gets an empty array.
func unique(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	out = slices.Compact(out)
	if out == nil {
		return []string{}
	}
	return out
}
