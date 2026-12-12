package openapi

import (
	"net/http"

	"github.com/getkin/kin-openapi/openapi3"
)

// buildPaths returns all path definitions for the OpenAPI spec.
func buildPaths() *openapi3.Paths {
	paths := openapi3.NewPaths()

	paths.Set("/health", healthPath())
	paths.Set("/v1/chat/completions", chatCompletionsPath())
	paths.Set("/v1/messages", messagesPath())
	paths.Set("/v1/responses", responsesPath())
	paths.Set("/v1/responses/{id}", responseByIDPath())
	paths.Set("/v1/embeddings", embeddingsPath())
	paths.Set("/v1/decisions", decisionsPath(false, "createDecision"))
	paths.Set("/decisions", decisionsPath(false, "createDecisionAlias"))
	paths.Set("/v1/systemone", decisionsPath(true, "createSystemOneDecision"))
	paths.Set("/systemone", decisionsPath(true, "createSystemOneDecisionAlias"))
	paths.Set("/v1/models", modelsPath())
	paths.Set("/v1/completions", completionsPath())
	paths.Set("/admin/status", adminStatusPath())
	paths.Set("/admin/elevenlabs/credits", adminElevenLabsCreditsPath())
	paths.Set("/admin/config", adminConfigPath())
	paths.Set("/admin/logs", adminLogsPath())
	paths.Set("/admin/reload", adminReloadPath())
	paths.Set("/admin/costmap", adminCostMapStatusPath())
	paths.Set("/admin/costmap/reload", adminCostMapReloadPath())
	paths.Set("/admin/costmap/url", adminCostMapSetURLPath())

	addMediaPaths(paths)
	addGeminiPaths(paths)
	addAccountingContract(paths)
	for _, path := range []string{
		"/v1/chat/completions", "/v1/responses", "/v1/messages",
		"/v1beta/models/{model}:generateContent", "/v1beta/models/{model}:streamGenerateContent",
		"/v1/decisions", "/decisions", "/v1/systemone", "/systemone",
	} {
		op := paths.Value(path).Post
		op.AddParameter(openapi3.NewHeaderParameter("X-SLP-Mock-Responses").WithSchema(openapi3.NewStringSchema().WithEnum("false", "true", "must")).WithDescription("Record on a miss with true. Require a per-key recording with must (404 on miss)."))
		op.AddParameter(openapi3.NewHeaderParameter("X-SLP-Mock-Fast").WithSchema(openapi3.NewBoolSchema()).WithDescription("Skip recorded playback delays."))
		op.AddParameter(openapi3.NewHeaderParameter("X-SLP-Mock-Retention-Minutes").WithSchema(openapi3.NewIntegerSchema()).WithDescription("Lifetime of new recordings in minutes. Negative keeps indefinitely, zero skips storage."))
	}
	addKeyIssuancePaths(paths)
	addMockManagementPaths(paths)
	return paths
}

func healthPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Get: &openapi3.Operation{
			Tags:        []string{"Health"},
			Summary:     "Health check",
			Description: "Returns the health status of the proxy server",
			OperationID: "getHealth",
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Healthy"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/HealthResponse",
								},
							},
						},
					},
				}),
			),
		},
	}
}

func chatCompletionsPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Post: &openapi3.Operation{
			Tags:        []string{"Chat"},
			Summary:     "Create chat completion",
			Description: "Creates a model response for the given chat conversation. Supports streaming via Server-Sent Events when stream=true.",
			OperationID: "createChatCompletion",
			Parameters:  openapi3.Parameters{sessionHeaderParameter(), clientUserHeaderParameter()},
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			RequestBody: &openapi3.RequestBodyRef{
				Value: &openapi3.RequestBody{
					Required: true,
					Content: openapi3.Content{
						"application/json": &openapi3.MediaType{
							Schema: &openapi3.SchemaRef{
								Ref: "#/components/schemas/ChatCompletionRequest",
							},
						},
					},
				},
			},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Successful response. When stream=false, returns ChatCompletionResponse. When stream=true, returns Server-Sent Events with StreamChunk objects in format: `data: {json}\\n\\n`, terminated by `data: [DONE]\\n\\n`"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/ChatCompletionResponse",
								},
							},
							"text/event-stream": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/StreamChunk",
								},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusBadRequest, errorResponseRef("Invalid request")),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusNotFound, errorResponseRef("Model not found")),
				openapi3.WithStatus(http.StatusBadGateway, errorResponseRef("Provider error")),
				openapi3.WithStatus(http.StatusServiceUnavailable, errorResponseRef("No healthy deployment available")),
			),
		},
	}
}

// responsesPath documents POST /v1/responses (ADR 010): synchronous, streaming,
// and background create. Only OpenAI-backed model_name entries support it today.
func responsesPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Post: &openapi3.Operation{
			Tags:        []string{"Responses"},
			Summary:     "Create a response",
			Description: "Creates a model response via the OpenAI Responses API. Supports streaming (stream=true) and background/long-running requests (background=true, poll GET /v1/responses/{id} for the result). OpenAI and MiniMax deployments are passed through; other chat providers are reached by translating to chat completions, which is stateless: background, previous_response_id and built-in tools return 400 there.",
			OperationID: "createResponse",
			Parameters:  openapi3.Parameters{sessionHeaderParameter(), clientUserHeaderParameter()},
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			RequestBody: &openapi3.RequestBodyRef{
				Value: &openapi3.RequestBody{
					Required: true,
					Content: openapi3.Content{
						"application/json": &openapi3.MediaType{
							Schema: &openapi3.SchemaRef{Ref: "#/components/schemas/ResponsesRequest"},
						},
					},
				},
			},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Successful response. When background=true, returns immediately with status=queued. When stream=true, returns Server-Sent Events with typed Responses API events."),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{Ref: "#/components/schemas/ResponsesResponse"},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusBadRequest, errorResponseRef("Invalid request, or a feature the routed model cannot serve through translation")),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusNotFound, errorResponseRef("Model not found")),
				openapi3.WithStatus(http.StatusBadGateway, errorResponseRef("Provider error")),
				openapi3.WithStatus(http.StatusServiceUnavailable, errorResponseRef("No healthy deployment available")),
			),
		},
	}
}

// responseByIDPath documents GET/DELETE /v1/responses/{id}: polling and
// cancelling a background job (ADR 010).
func responseByIDPath() *openapi3.PathItem {
	idParam := &openapi3.ParameterRef{
		Value: &openapi3.Parameter{
			Name:        "id",
			In:          "path",
			Required:    true,
			Description: "The response ID returned from a prior create call",
			Schema:      &openapi3.SchemaRef{Value: &openapi3.Schema{Type: &openapi3.Types{"string"}}},
		},
	}

	return &openapi3.PathItem{
		Get: &openapi3.Operation{
			Tags:        []string{"Responses"},
			Summary:     "Retrieve a response",
			Description: "Returns the last known state of a response, including in-progress background jobs. Reads from local storage — does not make an upstream call.",
			OperationID: "getResponse",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Parameters:  openapi3.Parameters{idParam},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("The response's last known state"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{Ref: "#/components/schemas/ResponsesResponse"},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusNotFound, errorResponseRef("Response not found")),
			),
		},
		Delete: &openapi3.Operation{
			Tags:        []string{"Responses"},
			Summary:     "Cancel a background response",
			Description: "Cancels an in-progress background response. A no-op that returns the current state if the response has already reached a terminal status.",
			OperationID: "cancelResponse",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Parameters:  openapi3.Parameters{idParam},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("The response's state after cancellation"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{Ref: "#/components/schemas/ResponsesResponse"},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusBadRequest, errorResponseRef("Model does not support the Responses API")),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusNotFound, errorResponseRef("Response not found")),
				openapi3.WithStatus(http.StatusBadGateway, errorResponseRef("Provider error")),
			),
		},
	}
}

func embeddingsPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Post: &openapi3.Operation{
			Tags:        []string{"Embeddings"},
			Summary:     "Create embeddings",
			Description: "Creates an embedding vector representing the input text",
			OperationID: "createEmbeddings",
			Parameters:  openapi3.Parameters{sessionHeaderParameter(), clientUserHeaderParameter()},
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			RequestBody: &openapi3.RequestBodyRef{
				Value: &openapi3.RequestBody{
					Required: true,
					Content: openapi3.Content{
						"application/json": &openapi3.MediaType{
							Schema: &openapi3.SchemaRef{
								Ref: "#/components/schemas/EmbeddingsRequest",
							},
						},
					},
				},
			},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Successful response"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/EmbeddingsResponse",
								},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusBadRequest, errorResponseRef("Invalid request")),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusNotFound, errorResponseRef("Model not found")),
				openapi3.WithStatus(http.StatusBadGateway, errorResponseRef("Provider error")),
				openapi3.WithStatus(http.StatusServiceUnavailable, errorResponseRef("No healthy deployment available")),
			),
		},
	}
}

func modelsPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Get: &openapi3.Operation{
			Tags:        []string{"Models"},
			Summary:     "List models",
			Description: "Lists the currently available models",
			OperationID: "listModels",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Successful response"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/ModelsResponse",
								},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
			),
		},
	}
}

func completionsPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Post: &openapi3.Operation{
			Tags:        []string{"Completions"},
			Summary:     "Create completion (deprecated — returns 410 Gone)",
			Description: "This endpoint is deprecated and always returns 410 Gone. Use POST /v1/chat/completions instead.",
			OperationID: "createCompletion",
			Deprecated:  true,
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusGone, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Endpoint deprecated. Use POST /v1/chat/completions instead."),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/APIError",
								},
							},
						},
					},
				}),
			),
		},
	}
}

func adminStatusPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Get: &openapi3.Operation{
			Tags:        []string{"Admin"},
			Summary:     "Proxy status",
			Description: "Returns proxy health, uptime, model deployment statuses, and router settings",
			OperationID: "getAdminStatus",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Proxy status"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/AdminStatusResponse",
								},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
			),
		},
	}
}

// adminElevenLabsCreditsPath documents the credit reconciliation report (ADR 027).
func adminElevenLabsCreditsPath() *openapi3.PathItem {
	str, num := openapi3.NewStringSchema, openapi3.NewInt64Schema
	described := func(schema *openapi3.Schema, text string) *openapi3.Schema { schema.Description = text; return schema }
	when := func() *openapi3.Schema { return openapi3.NewDateTimeSchema() }
	subscription := openapi3.NewObjectSchema().
		WithProperty("tier", str()).WithProperty("status", str()).
		WithProperty("credits_used", num()).WithProperty("credits_limit", num()).WithProperty("credits_remaining", num()).
		WithProperty("period_start", when()).WithProperty("period_resets_at", when()).
		WithProperty("refresh_period", str()).
		WithProperty("current_overage", openapi3.NewObjectSchema().WithProperty("amount", str()).WithProperty("currency", str()))
	proxy := openapi3.NewObjectSchema().
		WithProperty("since", when()).WithProperty("calls", num()).WithProperty("credited_calls", num()).
		WithProperty("credits", num()).WithProperty("priced_calls", num()).
		WithProperty("estimated_usd", described(str(), "Decimal USD; sum of the selected costs that are known")).
		WithProperty("share_of_used", described(openapi3.NewFloat64Schema(), "Proxy credits over the account's credits used")).
		WithProperty("records_complete", described(openapi3.NewBoolSchema(), "False when log retention has deleted part of the window"))
	account := openapi3.NewObjectSchema().
		WithProperty("account", described(str(), "el_ + 12 hex digits; a fingerprint that cannot reveal the key")).
		WithProperty("models", openapi3.NewArraySchema().WithItems(str())).
		WithProperty("subscription", subscription).
		WithProperty("error", described(str(), "Why the account meter could not be read")).
		WithProperty("proxy", proxy)
	report := openapi3.NewObjectSchema().
		WithProperty("accounts", openapi3.NewArraySchema().WithItems(account)).
		WithProperty("generated_at", when())
	return &openapi3.PathItem{
		Get: &openapi3.Operation{
			Tags:        []string{"Admin"},
			Summary:     "Reconcile ElevenLabs credits",
			Description: "For each ElevenLabs account among the configured deployments, the account's credit meter next to the credits the proxy recorded since the current period began (ADR 027). Requires an admin session.",
			OperationID: "getAdminElevenLabsCredits",
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{Value: &openapi3.Response{
					Description: strPtr("Credit reconciliation per account"),
					Content:     openapi3.NewContentWithJSONSchema(report),
				}}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusForbidden, errorResponseRef("Admin required")),
			),
		},
	}
}

func adminConfigPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Get: &openapi3.Operation{
			Tags:        []string{"Admin"},
			Summary:     "Current config",
			Description: "Returns the current proxy configuration. Secrets (API keys, master key) are redacted.",
			OperationID: "getAdminConfig",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Sanitized proxy configuration"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/AdminConfigResponse",
								},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
			),
		},
	}
}

func adminLogsPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Get: &openapi3.Operation{
			Tags:        []string{"Admin"},
			Summary:     "Request logs",
			Description: "Returns paginated request logs from the database",
			OperationID: "getAdminLogs",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Parameters: openapi3.Parameters{
				{Value: &openapi3.Parameter{Name: "request_type", In: "query", Description: "Show only decision calls or hide them; omit for all calls", Schema: &openapi3.SchemaRef{Value: openapi3.NewStringSchema().WithEnum("decision", "other")}}},
				{Value: &openapi3.Parameter{
					Name: "session_id", In: "query", Description: "Exact client-supplied session ID; combines with other log filters",
					Schema: sessionIDSchema(),
				}},
				{Value: &openapi3.Parameter{
					Name: "client_user_id", In: "query", Description: "Exact client-supplied end-user ID (X-User-ID); combines with other log filters",
					Schema: clientUserIDSchema(),
				}},
				&openapi3.ParameterRef{
					Value: &openapi3.Parameter{
						Name:        "limit",
						In:          "query",
						Description: "Maximum number of log entries to return (1–500, default 50)",
						Schema: &openapi3.SchemaRef{
							Value: &openapi3.Schema{
								Type:    &openapi3.Types{"integer"},
								Min:     ptr(1),
								Max:     ptr(500),
								Default: 50,
							},
						},
					},
				},
				&openapi3.ParameterRef{
					Value: &openapi3.Parameter{
						Name:        "offset",
						In:          "query",
						Description: "Number of log entries to skip",
						Schema: &openapi3.SchemaRef{
							Value: &openapi3.Schema{
								Type:    &openapi3.Types{"integer"},
								Min:     ptr(0),
								Default: 0,
							},
						},
					},
				},
			},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Paginated request logs"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/AdminLogsResponse",
								},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusInternalServerError, errorResponseRef("Failed to fetch logs")),
			),
		},
	}
}

func adminReloadPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Post: &openapi3.Operation{
			Tags:        []string{"Admin"},
			Summary:     "Reload config",
			Description: "Re-reads the config file from disk and applies changes to model deployments and router settings. Note: changes to master_key, port, and database_url require a server restart.",
			OperationID: "postAdminReload",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Config reloaded successfully"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{
									Ref: "#/components/schemas/ReloadResponse",
								},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusInternalServerError, errorResponseRef("Failed to reload config")),
			),
		},
	}
}

func adminCostMapStatusPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Get: &openapi3.Operation{
			Tags:        []string{"Admin"},
			Summary:     "Cost map status",
			Description: "Returns the current status of the LiteLLM cost/context map cache.",
			OperationID: "getAdminCostMap",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Cost map status"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{Ref: "#/components/schemas/CostMapStatusResponse"},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
			),
		},
	}
}

func adminCostMapReloadPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Post: &openapi3.Operation{
			Tags:        []string{"Admin"},
			Summary:     "Reload cost map",
			Description: "Fetches the cost map from the configured source URL and refreshes the local cache.",
			OperationID: "postAdminCostMapReload",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("Cost map reloaded"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{Ref: "#/components/schemas/CostMapReloadResponse"},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
				openapi3.WithStatus(http.StatusInternalServerError, errorResponseRef("Failed to reload cost map")),
			),
		},
	}
}

func adminCostMapSetURLPath() *openapi3.PathItem {
	return &openapi3.PathItem{
		Put: &openapi3.Operation{
			Tags:        []string{"Admin"},
			Summary:     "Update cost map URL",
			Description: "Changes the source URL used for future cost map reloads. URL changes are in-memory and reset to default on server restart.",
			OperationID: "putAdminCostMapURL",
			Security:    &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
			RequestBody: &openapi3.RequestBodyRef{
				Value: &openapi3.RequestBody{
					Required: true,
					Content: openapi3.Content{
						"application/json": &openapi3.MediaType{
							Schema: &openapi3.SchemaRef{Ref: "#/components/schemas/CostMapURLRequest"},
						},
					},
				},
			},
			Responses: openapi3.NewResponses(
				openapi3.WithStatus(http.StatusOK, &openapi3.ResponseRef{
					Value: &openapi3.Response{
						Description: strPtr("URL updated"),
						Content: openapi3.Content{
							"application/json": &openapi3.MediaType{
								Schema: &openapi3.SchemaRef{Ref: "#/components/schemas/CostMapURLResponse"},
							},
						},
					},
				}),
				openapi3.WithStatus(http.StatusBadRequest, errorResponseRef("Invalid URL")),
				openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication failed")),
			),
		},
	}
}

func errorResponseRef(description string) *openapi3.ResponseRef {
	return &openapi3.ResponseRef{
		Value: &openapi3.Response{
			Description: strPtr(description),
			Content: openapi3.Content{
				"application/json": &openapi3.MediaType{
					Schema: &openapi3.SchemaRef{
						Ref: "#/components/schemas/APIError",
					},
				},
			},
		},
	}
}

func strPtr(s string) *string {
	return &s
}

const bearerAuthName = "bearerAuth"

// buildSecuritySchemes returns the security scheme definitions.
func buildSecuritySchemes() openapi3.SecuritySchemes {
	return openapi3.SecuritySchemes{
		"geminiApiKey":    {Value: &openapi3.SecurityScheme{Type: "apiKey", In: "header", Name: "x-goog-api-key", Description: "Proxy master or application key for the native Gemini API."}},
		"anthropicApiKey": {Value: &openapi3.SecurityScheme{Type: "apiKey", In: "header", Name: "x-api-key", Description: "Proxy master or application key for the Anthropic Messages endpoint."}},
		keyIssuerAuthName: {Value: &openapi3.SecurityScheme{Type: "http", Scheme: "bearer", Description: "Dedicated key issuer credential configured for one application."}},
		bearerAuthName: &openapi3.SecuritySchemeRef{
			Value: &openapi3.SecurityScheme{
				Type:        "http",
				Scheme:      "bearer",
				Description: "API key authentication. Pass your API key as a Bearer token in the Authorization header.",
			},
		},
	}
}

func clientUserHeaderParameter() *openapi3.ParameterRef {
	return &openapi3.ParameterRef{Value: &openapi3.Parameter{
		Name: "X-User-ID", In: "header",
		Description: "End user of the calling application, recorded in request logs and exported as user.id on traces. Attribution only; any key holder can set it.",
		Schema:      clientUserIDSchema(),
	}}
}

func sessionHeaderParameter() *openapi3.ParameterRef {
	return &openapi3.ParameterRef{Value: &openapi3.Parameter{
		Name: "X-Session-ID", In: "header",
		Description: "Group related requests in session logs. Takes precedence over session_id/litellm_session_id in the JSON body or metadata. Independent of routing affinity.",
		Schema:      sessionIDSchema(),
	}}
}
