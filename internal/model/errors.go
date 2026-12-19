package model

import (
	"errors"
	"strconv"
	"strings"
)

// ErrNotFound means the requested node, edge, type, team or environment does not exist.
var ErrNotFound = errors.New("not found")

// ErrNotEmpty means `seed --sample` found nodes and wrote nothing.
var ErrNotEmpty = errors.New("the database already has nodes")

// ErrConflict means a node, edge, type, team or environment with the same key already exists.
var ErrConflict = errors.New("already exists")

// ErrBuiltin means a built-in type would be deleted or lose an attribute: nothing was changed.
var ErrBuiltin = errors.New("built-in type")

// ErrStale means the If-Match version is not the entity's current version.
var ErrStale = errors.New("version is not current")

// ErrPreconditionRequired means a change request write came without If-Match.
var ErrPreconditionRequired = errors.New("If-Match is required")

// ErrInvalidTransition means a change request's status does not allow the move or the edit.
var ErrInvalidTransition = errors.New("not allowed in the change request's current status")

// ErrDecisionClosed means a change request takes no more decisions: it is not submitted, which
// includes the CAB having decided ([SPEC-change-management-09]).
var ErrDecisionClosed = errors.New("the CAB has decided or the change request is not submitted")

// ValidationError is a bad request parameter. Message is fixed text: it never holds the value.
type ValidationError struct {
	// Location is the parameter, as Huma names it: `query.cursor`.
	Location string
	Message  string
}

func (e *ValidationError) Error() string { return e.Location + ": " + e.Message }

// ValidationErrors are every bad field of one request, ordered by location.
type ValidationErrors []*ValidationError

func (e ValidationErrors) Error() string {
	parts := make([]string, 0, len(e))
	for _, v := range e {
		parts = append(parts, v.Error())
	}
	return strings.Join(parts, "; ")
}

// ForbiddenError means the actor lacks rights on Team: the node's owner, an edge's source node
// owner, or the new owner of a node.
type ForbiddenError struct {
	Team string
}

func (e *ForbiddenError) Error() string { return "node is owned by team " + e.Team }

// ChangeForbiddenError means the actor may not create (Create), close (Close) or otherwise change a
// change request ([SPEC-change-management-03]).
type ChangeForbiddenError struct {
	Create bool
	Close  bool
}

func (e *ChangeForbiddenError) Error() string {
	switch {
	case e.Create:
		return "requires an editor of a team that owns a target, or an admin"
	case e.Close:
		return "requires the requester, an editor of a target's owner team, an admin, or the cab role"
	}
	return "requires the requester, an editor of a target's owner team, or an admin"
}

// ApprovalForbiddenError means the actor may not decide for the approver
// ([SPEC-change-management-08]). Detail is fixed text naming at most the team id.
type ApprovalForbiddenError struct {
	Detail string
}

func (e *ApprovalForbiddenError) Error() string { return e.Detail }

// InUseError means a team still owns nodes, an environment still holds nodes, or nodes or edges
// still use a type: nothing was deleted.
type InUseError struct {
	Count int
}

func (e *InUseError) Error() string { return "in use by " + strconv.Itoa(e.Count) + " nodes or edges" }

// IncompatibleError means a type change would make Count existing nodes or edges of the type fail
// its schema or allowed pairs: nothing was changed.
type IncompatibleError struct {
	Count int
}

func (e *IncompatibleError) Error() string {
	return "would fail " + strconv.Itoa(e.Count) + " existing nodes or edges"
}

// SecretError means attributes look like secrets. It holds the locations only, never a value.
type SecretError struct {
	// Locations are like `body.attributes.db_password` or `body.attributes.urls[1]`.
	Locations []string
}

func (e *SecretError) Error() string {
	return "looks like a secret: " + strings.Join(e.Locations, ", ")
}
