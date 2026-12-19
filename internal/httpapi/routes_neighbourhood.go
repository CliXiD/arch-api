package httpapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/CliXiD/arch-api/internal/model"
)

type neighbourhoodInput struct {
	Environment string `path:"environment"`
	ID          string `path:"id"`
	Depth       int    `query:"depth" minimum:"1" maximum:"3" default:"1" doc:"Hops from the node, counted in each direction on its own."`
}

type neighbourhoodOutput struct {
	Body model.Neighbourhood
}

// registerNeighbourhoodRoutes registers the node's neighbourhood ([SPEC-app-focus-view-01]).
func registerNeighbourhoodRoutes(api huma.API, d Deps) {
	fail := modelFailure(d.Logger)

	register(api, huma.Operation{
		OperationID: "get-node-neighbourhood",
		Method:      http.MethodGet,
		Path:        "/api/v1/nodes/{environment}/{id}/neighbourhood",
		Summary:     "A node and the nodes and edges within depth hops of it",
		Tags:        []string{"model"},
		Errors:      []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, Viewer, func(ctx context.Context, in *neighbourhoodInput) (*neighbourhoodOutput, error) {
		out, err := d.Model.Neighbourhood(ctx, in.Environment, in.ID, in.Depth)
		if err != nil {
			return nil, fail(ctx, "get-node-neighbourhood", err)
		}
		return &neighbourhoodOutput{Body: out}, nil
	})
}
