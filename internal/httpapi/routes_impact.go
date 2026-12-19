package httpapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/CliXiD/arch-api/internal/model"
)

type impactInput struct {
	Environment string   `path:"environment"`
	ID          string   `path:"id"`
	Direction   string   `query:"direction" enum:"up,down,both" default:"both" doc:"Which lists to compute; the other one is empty."`
	MaxDepth    int      `query:"max_depth" minimum:"1" maximum:"10" doc:"Drop nodes farther than this; absent is unlimited."`
	EdgeTypes   []string `query:"edge_types" nullable:"false" doc:"Edge types to follow, comma-separated; absent is every type. Unknown gives 422; owned_by is never followed."`
}

type impactOutput struct {
	Body model.Impact
}

// registerImpactRoutes registers the impact query ([SPEC-impact-analysis-01]).
func registerImpactRoutes(api huma.API, d Deps) {
	fail := modelFailure(d.Logger)

	register(api, huma.Operation{
		OperationID: "get-impact",
		Method:      http.MethodGet,
		Path:        "/api/v1/impact/{environment}/{id}",
		Summary:     "The nodes that reach a node (upstream) and that it reaches (downstream)",
		Tags:        []string{"model"},
		Errors:      []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, Viewer, func(ctx context.Context, in *impactInput) (*impactOutput, error) {
		out, err := d.Model.Impact(ctx, model.ImpactQuery{
			Environment: in.Environment, ID: in.ID, Direction: in.Direction, MaxDepth: in.MaxDepth, EdgeTypes: in.EdgeTypes,
		})
		if err != nil {
			return nil, fail(ctx, "get-impact", err)
		}
		return &impactOutput{Body: out}, nil
	})
}
