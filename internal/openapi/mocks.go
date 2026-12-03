package openapi

import (
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3gen"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

func addMockManagementPaths(paths *openapi3.Paths) {
	list, err := openapi3gen.NewSchemaRefForValue(struct {
		Mocks   []storage.MockInfo `json:"mocks"`
		HasMore bool               `json:"has_more"`
	}{}, nil)
	if err != nil {
		panic(err)
	}
	detail, err := openapi3gen.NewSchemaRefForValue(storage.Recording{}, nil)
	if err != nil {
		panic(err)
	}
	operation := func(id, summary string, schema *openapi3.SchemaRef) *openapi3.Operation {
		op := openapi3.NewOperation()
		op.OperationID = id
		op.Tags = []string{"Mocks"}
		op.Summary = summary
		op.Security = &openapi3.SecurityRequirements{{bearerAuthName: {}}}
		op.Description = "Requires the owning application key."
		op.Responses = openapi3.NewResponses(openapi3.WithStatus(400, errorResponseRef("Invalid argument")), openapi3.WithStatus(401, errorResponseRef("Authentication required")), openapi3.WithStatus(403, errorResponseRef("Application key required")), openapi3.WithStatus(404, errorResponseRef("Recording unavailable")))
		if schema == nil {
			op.Responses.Set("204", &openapi3.ResponseRef{Value: openapi3.NewResponse().WithDescription("Updated")})
		} else {
			op.Responses.Set("200", &openapi3.ResponseRef{Value: openapi3.NewResponse().WithDescription(summary).WithJSONSchemaRef(schema)})
		}
		return op
	}
	getList := operation("listMocks", "List recording metadata", list)
	getList.AddParameter(openapi3.NewQueryParameter("limit").WithSchema(openapi3.NewIntegerSchema().WithMin(1).WithMax(100).WithDefault(25)))
	getList.AddParameter(openapi3.NewQueryParameter("offset").WithSchema(openapi3.NewIntegerSchema().WithMin(0).WithDefault(0)))
	paths.Set("/v1/mocks", &openapi3.PathItem{Get: getList})
	update := operation("setMockRetention", "Change recording retention", nil)
	input := openapi3.NewObjectSchema().WithProperty("retention_minutes", openapi3.NewInt64Schema()).WithRequired([]string{"retention_minutes"})
	update.RequestBody = &openapi3.RequestBodyRef{Value: openapi3.NewRequestBody().WithRequired(true).WithDescription("Positive minutes from now or a negative value for indefinite retention.").WithJSONSchema(input)}
	item := &openapi3.PathItem{Get: operation("getMock", "Inspect recorded response and flush timing", detail), Patch: update, Delete: operation("deleteMock", "Delete one recording", nil)}
	item.Parameters = openapi3.Parameters{&openapi3.ParameterRef{Value: openapi3.NewPathParameter("mockID").WithSchema(openapi3.NewStringSchema())}}
	paths.Set("/v1/mocks/{mockID}", item)
}
