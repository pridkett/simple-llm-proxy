package openapi

import (
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

func addGeminiPaths(paths *openapi3.Paths) {
	add := func(method, path, id, summary string, body, stream bool) *openapi3.Operation {
		op := openapi3.NewOperation()
		op.Tags = []string{"Gemini"}
		op.OperationID = "gemini" + id
		op.Summary = summary
		op.Security = &openapi3.SecurityRequirements{{"geminiApiKey": {}}, {bearerAuthName: {}}}
		for _, param := range []string{"model", "id"} {
			if strings.Contains(path, "{"+param+"}") {
				op.AddParameter(openapi3.NewPathParameter(param).WithSchema(openapi3.NewStringSchema()))
			}
		}
		response := openapi3.NewResponse().WithDescription("Native Gemini response").WithJSONSchema(openapi3.NewSchema())
		if stream {
			response.Content["text/event-stream"] = &openapi3.MediaType{Schema: &openapi3.SchemaRef{Value: openapi3.NewStringSchema()}}
		}
		op.Responses = openapi3.NewResponses(openapi3.WithStatus(200, &openapi3.ResponseRef{Value: response}))
		op.Responses.Set("default", &openapi3.ResponseRef{Value: openapi3.NewResponse().WithDescription("Gemini error envelope")})
		if body {
			op.RequestBody = &openapi3.RequestBodyRef{Value: openapi3.NewRequestBody().WithRequired(true).WithJSONSchema(openapi3.NewObjectSchema())}
		}
		path = "/v1beta/" + path
		item := paths.Value(path)
		if item == nil {
			item = &openapi3.PathItem{}
			paths.Set(path, item)
		}
		item.SetOperation(method, op)
		return op
	}
	list := add(http.MethodGet, "models", "ListModels", "List authorized Gemini aliases", false, false)
	list.AddParameter(openapi3.NewQueryParameter("pageSize").WithSchema(openapi3.NewIntegerSchema()))
	list.AddParameter(openapi3.NewQueryParameter("pageToken").WithSchema(openapi3.NewStringSchema()))
	add(http.MethodGet, "models/{model}", "GetModel", "Retrieve Gemini model metadata", false, false)
	for _, method := range []string{"generateContent", "streamGenerateContent", "countTokens", "embedContent", "batchEmbedContents"} {
		op := add(http.MethodPost, "models/{model}:"+method, strings.ToUpper(method[:1])+method[1:], "Call Gemini "+method, true, method == "streamGenerateContent")
		if method == "streamGenerateContent" {
			op.AddParameter(openapi3.NewQueryParameter("alt").WithSchema(openapi3.NewStringSchema().WithEnum("sse", "json")))
		}
	}
	create := add(http.MethodPost, "interactions", "CreateInteraction", "Create or continue a Gemini interaction", true, true)
	create.Description = "Set model or agent to a configured Gemini alias. Set stream to true for native SSE or background to true to poll later."
	get := add(http.MethodGet, "interactions/{id}", "GetInteraction", "Retrieve or resume a Gemini interaction", false, true)
	get.AddParameter(openapi3.NewQueryParameter("include_input").WithSchema(openapi3.NewBoolSchema()))
	get.AddParameter(openapi3.NewQueryParameter("stream").WithSchema(openapi3.NewBoolSchema()))
	get.AddParameter(openapi3.NewQueryParameter("last_event_id").WithSchema(openapi3.NewStringSchema()))
	add(http.MethodPost, "interactions/{id}/cancel", "CancelInteraction", "Cancel a background interaction", false, false)
	del := add(http.MethodDelete, "interactions/{id}", "DeleteInteraction", "Delete a stored Gemini interaction", false, false)
	del.Responses.Set("204", &openapi3.ResponseRef{Value: openapi3.NewResponse().WithDescription("Deleted")})
}
