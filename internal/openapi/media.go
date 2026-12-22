package openapi

import (
	"net/http"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

func addMediaPaths(paths *openapi3.Paths) {
	for _, route := range []struct {
		path, id, summary   string
		requests, responses []string
		status              int
	}{
		{"/v1/images/generations", "generateImage", "Generate images", []string{"application/json"}, []string{"application/json", "text/event-stream"}, http.StatusOK},
		{"/v1/images/edits", "editImage", "Edit images", []string{"application/json", "multipart/form-data"}, []string{"application/json", "text/event-stream"}, http.StatusOK},
		{"/v1/audio/speech", "createSpeech", "Generate speech", []string{"application/json"}, []string{"application/octet-stream", "text/event-stream"}, http.StatusOK},
		{"/v1/audio/transcriptions", "transcribeAudio", "Transcribe a file", []string{"multipart/form-data"}, []string{"application/json", "text/plain", "text/event-stream"}, http.StatusOK},
		{"/v1/audio/translations", "translateAudio", "Translate a file", []string{"multipart/form-data"}, []string{"application/json", "text/plain"}, http.StatusOK},
		{"/v1/realtime/calls", "createRealtimeCall", "Create a WebRTC call (master key)", []string{"multipart/form-data"}, []string{"application/sdp"}, http.StatusCreated},
		{"/v1/realtime/client_secrets", "createRealtimeClientSecret", "Create a WebRTC client secret (master key)", []string{"application/json"}, []string{"application/json"}, http.StatusOK},
	} {
		op := mediaOperation(route.id, route.summary, route.status, route.responses)
		op.Description = "Uses the native OpenAI request and response formats. Set the model to a configured OpenAI alias."
		switch route.id {
		case "generateImage", "editImage":
			op.Description += " A native Gemini image alias accepts a prompt, n=1, response_format=b64_json and size, or aspect_ratio and image_size (1K, 2K, 4K). Optional google_search enables grounding. Gemini images do not stream."
			if route.id == "editImage" {
				op.Description += " For Gemini edits use multipart image or image[] files, or JSON images with base64 image_url data URLs. Supply up to 14 PNG, JPEG or WebP images totaling at most 14 MiB."
			}
		case "createSpeech":
			op.Description += " An ElevenLabs text_to_speech alias is also accepted: voice is an ElevenLabs voice ID, response_format is mp3, opus or pcm, speed is 0.7-1.2, and instructions and stream_format are rejected."
		case "transcribeAudio":
			op.Description += " An ElevenLabs speech_to_text alias is also accepted with file, language, temperature and response_format json or text. Other fields are rejected."
		}
		body := openapi3.NewObjectSchema().WithProperty("model", openapi3.NewStringSchema()).WithRequired([]string{"model"})
		if route.id == "createRealtimeCall" || route.id == "createRealtimeClientSecret" {
			op.Description = "Requires the proxy master key and a configured OpenAI alias in session.model."
			body = openapi3.NewObjectSchema().WithProperty("session", body).WithRequired([]string{"session"})
		}
		if route.id == "createRealtimeCall" {
			body.WithProperty("sdp", openapi3.NewStringSchema()).WithRequired([]string{"session", "sdp"})
		}
		content := openapi3.Content{}
		for _, contentType := range route.requests {
			content[contentType] = &openapi3.MediaType{Schema: &openapi3.SchemaRef{Value: body}}
		}
		op.RequestBody = &openapi3.RequestBodyRef{Value: &openapi3.RequestBody{Required: true, Content: content}}
		paths.Set(route.path, &openapi3.PathItem{Post: op})
	}

	for _, route := range []struct{ path, id, summary string }{
		{"/v1/realtime", "connectRealtime", "Connect to a Realtime conversation or transcription session"},
		{"/v1/realtime/translations", "connectRealtimeTranslation", "Connect to a Realtime translation session"},
	} {
		op := mediaOperation(route.id, route.summary, http.StatusSwitchingProtocols, nil)
		op.Description = "Requires an authenticated WebSocket upgrade. Exchange native OpenAI Realtime events over the upgraded connection."
		op.Parameters = openapi3.Parameters{
			&openapi3.ParameterRef{Value: openapi3.NewQueryParameter("model").WithRequired(true).WithSchema(openapi3.NewStringSchema()).WithDescription("Configured OpenAI model alias")},
		}
		if route.id == "connectRealtime" {
			op.Parameters = append(op.Parameters, &openapi3.ParameterRef{Value: openapi3.NewQueryParameter("intent").WithSchema(openapi3.NewStringSchema().WithEnum("transcription"))})
		}
		paths.Set(route.path, &openapi3.PathItem{Get: op})
	}
	addElevenLabsPaths(paths)
}

func addElevenLabsPaths(paths *openapi3.Paths) {
	sound := openapi3.NewObjectSchema().
		WithProperty("text", openapi3.NewStringSchema()).
		WithProperty("duration_seconds", openapi3.NewFloat64Schema().WithMin(0.5).WithMax(30)).
		WithProperty("loop", openapi3.NewBoolSchema()).
		WithProperty("prompt_influence", openapi3.NewFloat64Schema().WithMin(0).WithMax(1)).
		WithRequired([]string{"model", "text", "duration_seconds"})
	music := openapi3.NewObjectSchema().
		WithProperty("prompt", openapi3.NewStringSchema()).
		WithProperty("music_length_ms", openapi3.NewIntegerSchema().WithMin(3000).WithMax(600000)).
		WithProperty("force_instrumental", openapi3.NewBoolSchema()).
		WithRequired([]string{"model", "prompt", "music_length_ms"})
	for _, route := range []struct {
		path, id, summary, metadataHeader string
		body                              *openapi3.Schema
	}{
		{config.ElevenLabsSoundPath, "generateSoundEffect", "Generate an ElevenLabs sound effect", "character-cost", sound},
		{config.ElevenLabsMusicPath, "generateMusic", "Generate an ElevenLabs music file", "song-id", music},
	} {
		op := mediaOperation(route.id, route.summary, http.StatusOK, []string{"audio/mpeg", "audio/wav", "application/octet-stream"})
		op.Description = "Set model to a configured ElevenLabs alias for this operation. The response is binary audio. Use X-LLM-Accounting-ID to retrieve the final usage record."
		route.body.WithProperty("model", openapi3.NewStringSchema())
		op.RequestBody = &openapi3.RequestBodyRef{Value: openapi3.NewRequestBody().WithRequired(true).WithJSONSchema(route.body)}
		op.Parameters = openapi3.Parameters{
			&openapi3.ParameterRef{Value: openapi3.NewQueryParameter("output_format").WithSchema(openapi3.NewStringSchema())},
		}
		ok := op.Responses.Status(http.StatusOK).Value
		ok.Headers = openapi3.Headers{}
		for _, name := range []string{"X-LLM-Accounting-ID", route.metadataHeader} {
			ok.Headers[name] = &openapi3.HeaderRef{Value: &openapi3.Header{Parameter: openapi3.Parameter{
				Schema: &openapi3.SchemaRef{Value: openapi3.NewStringSchema()},
			}}}
		}
		paths.Set("/v1"+route.path, &openapi3.PathItem{Post: op})
	}
	addElevenLabsSpeechPaths(paths)
}

// elevenLabsVoiceParameter documents the opaque voice_id path token.
func elevenLabsVoiceParameter() *openapi3.ParameterRef {
	return &openapi3.ParameterRef{Value: openapi3.NewPathParameter("voice_id").WithSchema(
		openapi3.NewStringSchema().WithPattern(`^[A-Za-z0-9]{1,64}$`)).WithDescription("ElevenLabs voice ID")}
}

func elevenLabsQueryParameters(names ...string) openapi3.Parameters {
	var params openapi3.Parameters
	for _, name := range names {
		schema := openapi3.NewStringSchema().WithPattern(`^[a-z0-9_]{1,64}$`)
		if name == "enable_logging" {
			schema = openapi3.NewBoolSchema()
		}
		params = append(params, &openapi3.ParameterRef{Value: openapi3.NewQueryParameter(name).WithSchema(schema)})
	}
	return params
}

func elevenLabsResponseHeaders(op *openapi3.Operation, names ...string) {
	ok := op.Responses.Status(http.StatusOK).Value
	ok.Headers = openapi3.Headers{}
	for _, name := range append([]string{"X-LLM-Accounting-ID"}, names...) {
		ok.Headers[name] = &openapi3.HeaderRef{Value: &openapi3.Header{Parameter: openapi3.Parameter{
			Schema: &openapi3.SchemaRef{Value: openapi3.NewStringSchema()},
		}}}
	}
}

func addElevenLabsTranscriptionPath(paths *openapi3.Paths) {
	form := openapi3.NewObjectSchema().
		WithProperty("model", openapi3.NewStringSchema()).
		WithProperty("file", openapi3.NewStringSchema().WithFormat("binary")).
		WithRequired([]string{"model", "file"})
	for _, field := range []string{"language_code", "secondary_language_codes", "numbers_format", "transcript_edit", "tag_audio_events",
		"num_speakers", "timestamps_granularity", "diarize", "diarization_threshold", "additional_formats", "file_format", "temperature",
		"seed", "use_multi_channel", "multichannel_output_style", "entity_detection", "no_verbatim", "detect_speaker_roles",
		"infer_speaker_names", "entity_redaction", "entity_redaction_mode", "keyterms"} {
		form.WithProperty(field, openapi3.NewStringSchema())
	}
	op := mediaOperation("speechToText", "Transcribe audio with ElevenLabs", http.StatusOK, []string{"application/json"})
	op.Description = "Send model (a speech_to_text alias) and other text fields before the file part, which is streamed to ElevenLabs. " +
		"source_url, cloud_storage_url, webhook fields and use_speaker_library are rejected. Uploads are limited to 1 GiB."
	op.RequestBody = &openapi3.RequestBodyRef{Value: &openapi3.RequestBody{Required: true, Content: openapi3.Content{
		"multipart/form-data": &openapi3.MediaType{Schema: &openapi3.SchemaRef{Value: form}},
	}}}
	op.Parameters = elevenLabsQueryParameters("enable_logging")
	op.Responses.Set("413", errorResponseRef("Upload exceeds size limit"))
	elevenLabsResponseHeaders(op, "request-id")
	paths.Set("/v1/speech-to-text", &openapi3.PathItem{Post: op})
}

func addElevenLabsVoiceChangerPaths(paths *openapi3.Paths) {
	for _, route := range []struct{ suffix, id, summary string }{
		{"", "changeVoice", "Change the voice in a recording with ElevenLabs"},
		{"/stream", "streamChangedVoice", "Stream a recording in another ElevenLabs voice"},
	} {
		form := openapi3.NewObjectSchema().
			WithProperty("model", openapi3.NewStringSchema()).
			WithProperty("audio", openapi3.NewStringSchema().WithFormat("binary")).
			WithRequired([]string{"model", "audio"})
		for _, field := range []string{"voice_settings", "seed", "remove_background_noise", "file_format", "voice_changer_mode",
			"pitch_shift_semitones", "accent_strength", "melody_strength", "cadence_strength", "target_accent"} {
			form.WithProperty(field, openapi3.NewStringSchema())
		}
		op := mediaOperation(route.id, route.summary, http.StatusOK, []string{"audio/mpeg", "application/octet-stream"})
		op.Description = "Send model (a voice_changer alias) and other text fields before the audio part, which is streamed to ElevenLabs. Uploads are limited to 1 GiB. Cost is recorded as unknown."
		op.RequestBody = &openapi3.RequestBodyRef{Value: &openapi3.RequestBody{Required: true, Content: openapi3.Content{
			"multipart/form-data": &openapi3.MediaType{Schema: &openapi3.SchemaRef{Value: form}},
		}}}
		op.Parameters = append(openapi3.Parameters{elevenLabsVoiceParameter()}, elevenLabsQueryParameters("output_format", "enable_logging")...)
		op.Responses.Set("413", errorResponseRef("Upload exceeds size limit"))
		elevenLabsResponseHeaders(op, "request-id")
		paths.Set("/v1/voice-changer/{voice_id}"+route.suffix, &openapi3.PathItem{Post: op})
	}
}

func addElevenLabsVoicesPath(paths *openapi3.Paths) {
	text := openapi3.NewStringSchema
	list := func() *openapi3.Schema { return openapi3.NewArraySchema().WithItems(text()) }
	voice := openapi3.NewObjectSchema().
		WithProperty("voice_id", text()).
		WithProperty("name", text()).
		WithProperty("category", text()).
		WithProperty("description", text()).
		WithProperty("labels", openapi3.NewObjectSchema().WithAdditionalProperties(text())).
		WithProperty("preview_url", text()).
		WithProperty("verified_languages", openapi3.NewArraySchema().WithItems(openapi3.NewObjectSchema().
			WithProperty("language", text()).WithProperty("model_id", text()).
			WithProperty("accent", text()).WithProperty("locale", text()))).
		WithRequired([]string{"voice_id", "name"})
	page := openapi3.NewObjectSchema().
		WithProperty("voices", openapi3.NewArraySchema().WithItems(voice)).
		WithProperty("has_more", openapi3.NewBoolSchema()).
		WithProperty("next_page_token", text().WithNullable()).
		WithProperty("total_count", openapi3.NewIntegerSchema()).
		WithRequired([]string{"voices", "has_more", "next_page_token"})
	op := mediaOperation("listVoices", "List ElevenLabs voices", http.StatusOK, []string{"application/json"})
	op.Description = "Searches the voices of the ElevenLabs account behind a text_to_speech or voice_changer alias. " +
		"Takes ElevenLabs' own search parameters and returns the fields needed to choose a voice. No usage is recorded."
	op.Responses.Status(http.StatusOK).Value.Content["application/json"].Schema = &openapi3.SchemaRef{Value: page}
	for _, param := range []struct {
		name, description string
		schema            *openapi3.Schema
	}{
		{"model", "Alias whose account to search. Only needed when the key can use several ElevenLabs accounts.", text()},
		{"search", "Matches name, description, labels and category", text()},
		{"page_size", "Voices per page (ElevenLabs defaults to 10)", openapi3.NewIntegerSchema().WithMin(1).WithMax(100)},
		{"next_page_token", "Token from the previous page", text()},
		{"sort", "", text().WithEnum("created_at_unix", "name")},
		{"sort_direction", "", text().WithEnum("asc", "desc")},
		{"voice_type", "For example personal, community, default, workspace or saved", text()},
		{"category", "For example premade, cloned, generated or professional", text()},
		{"gender", "", text()},
		{"age", "", text()},
		{"accent", "", text()},
		{"language", "Repeatable", list()},
		{"use_cases", "Repeatable", list()},
		{"include_total_count", "", openapi3.NewBoolSchema()},
	} {
		op.Parameters = append(op.Parameters, &openapi3.ParameterRef{
			Value: openapi3.NewQueryParameter(param.name).WithSchema(param.schema).WithDescription(param.description)})
	}
	paths.Set("/v2/voices", &openapi3.PathItem{Get: op})
}

func addElevenLabsVoiceDesignPaths(paths *openapi3.Paths) {
	design := openapi3.NewObjectSchema().
		WithProperty("model", openapi3.NewStringSchema()).
		WithProperty("voice_description", openapi3.NewStringSchema().WithMinLength(20).WithMaxLength(1000)).
		WithProperty("text", openapi3.NewStringSchema()).
		WithProperty("auto_generate_text", openapi3.NewBoolSchema()).
		WithProperty("loudness", openapi3.NewFloat64Schema().WithMin(-1).WithMax(1)).
		WithProperty("seed", openapi3.NewIntegerSchema()).
		WithProperty("guidance_scale", openapi3.NewFloat64Schema()).
		WithProperty("stream_previews", openapi3.NewBoolSchema()).
		WithProperty("should_enhance", openapi3.NewBoolSchema()).
		WithProperty("remixing_session_id", openapi3.NewStringSchema()).
		WithProperty("remixing_session_iteration_id", openapi3.NewStringSchema()).
		WithProperty("quality", openapi3.NewFloat64Schema()).
		WithProperty("reference_audio_base64", openapi3.NewStringSchema()).
		WithProperty("prompt_strength", openapi3.NewFloat64Schema()).
		WithRequired([]string{"model", "voice_description"})
	op := mediaOperation("designVoice", "Design ElevenLabs voice previews", http.StatusOK, []string{"application/json"})
	op.Description = "Set model to a voice_design alias. The response holds base64 audio previews and a generated_voice_id for each. Requests are limited to 8 MiB. Cost is recorded as unknown."
	op.RequestBody = &openapi3.RequestBodyRef{Value: openapi3.NewRequestBody().WithRequired(true).WithJSONSchema(design)}
	op.Parameters = elevenLabsQueryParameters("output_format")
	op.Responses.Set("413", errorResponseRef("Request exceeds size limit"))
	elevenLabsResponseHeaders(op, "request-id")
	paths.Set("/v1/text-to-voice/design", &openapi3.PathItem{Post: op})

	create := openapi3.NewObjectSchema().
		WithProperty("model", openapi3.NewStringSchema()).
		WithProperty("voice_name", openapi3.NewStringSchema()).
		WithProperty("voice_description", openapi3.NewStringSchema()).
		WithProperty("generated_voice_id", openapi3.NewStringSchema()).
		WithProperty("labels", openapi3.NewObjectSchema()).
		WithProperty("played_not_selected_voice_ids", openapi3.NewArraySchema().WithItems(openapi3.NewStringSchema())).
		WithRequired([]string{"model", "voice_name", "voice_description", "generated_voice_id"})
	op = mediaOperation("createDesignedVoice", "Save a designed voice to the ElevenLabs account (master key)", http.StatusOK, []string{"application/json"})
	op.Description = "Requires the proxy master key, because it changes the ElevenLabs account's shared voice library. model names the voice_design alias whose credential is used."
	op.RequestBody = &openapi3.RequestBodyRef{Value: openapi3.NewRequestBody().WithRequired(true).WithJSONSchema(create)}
	elevenLabsResponseHeaders(op, "request-id")
	paths.Set("/v1/text-to-voice", &openapi3.PathItem{Post: op})
}

func addElevenLabsRealtimePaths(paths *openapi3.Paths) {
	for _, route := range []struct {
		path, id, summary, alias string
		voice                    bool
	}{
		{"/v1/speech-to-text/realtime", "connectElevenLabsTranscription", "Connect to ElevenLabs realtime speech to text", "speech_to_text_realtime", false},
		{"/v1/text-to-speech/{voice_id}/stream-input", "connectElevenLabsSpeechInput", "Stream text into ElevenLabs speech over a WebSocket", "text_to_speech", true},
	} {
		op := mediaOperation(route.id, route.summary, http.StatusSwitchingProtocols, nil)
		op.Description = "Requires an authenticated WebSocket upgrade, and a key and pool without spend caps. Exchange native ElevenLabs messages; " +
			"messages carrying xi_api_key, authorization or token fields close the session. Allowlisted ElevenLabs query parameters are forwarded."
		op.Parameters = openapi3.Parameters{&openapi3.ParameterRef{Value: openapi3.NewQueryParameter("model").WithRequired(true).
			WithSchema(openapi3.NewStringSchema()).WithDescription("Configured ElevenLabs " + route.alias + " alias")}}
		if route.voice {
			op.Parameters = append(openapi3.Parameters{elevenLabsVoiceParameter()}, op.Parameters...)
		}
		paths.Set(route.path, &openapi3.PathItem{Get: op})
	}
}

func addElevenLabsSpeechPaths(paths *openapi3.Paths) {
	addElevenLabsTranscriptionPath(paths)
	addElevenLabsRealtimePaths(paths)
	addElevenLabsVoiceDesignPaths(paths)
	addElevenLabsVoiceChangerPaths(paths)
	addElevenLabsVoicesPath(paths)
	for _, route := range []struct {
		suffix, id, summary string
		formats             []string
	}{
		{"", "textToSpeech", "Convert text to ElevenLabs speech", []string{"audio/mpeg", "application/octet-stream"}},
		{"/stream", "streamTextToSpeech", "Stream ElevenLabs speech", []string{"audio/mpeg", "application/octet-stream"}},
		{"/with-timestamps", "textToSpeechWithTimestamps", "Convert text to speech with character timestamps", []string{"application/json"}},
		{"/stream/with-timestamps", "streamTextToSpeechWithTimestamps", "Stream speech chunks with character timestamps", []string{"application/json"}},
	} {
		body := openapi3.NewObjectSchema().
			WithProperty("model", openapi3.NewStringSchema()).
			WithProperty("text", openapi3.NewStringSchema()).
			WithProperty("voice_settings", openapi3.NewObjectSchema()).
			WithProperty("language_code", openapi3.NewStringSchema()).
			WithProperty("seed", openapi3.NewIntegerSchema()).
			WithProperty("previous_text", openapi3.NewStringSchema()).
			WithProperty("next_text", openapi3.NewStringSchema()).
			WithProperty("previous_request_ids", openapi3.NewArraySchema().WithItems(openapi3.NewStringSchema())).
			WithProperty("next_request_ids", openapi3.NewArraySchema().WithItems(openapi3.NewStringSchema())).
			WithProperty("pronunciation_dictionary_locators", openapi3.NewArraySchema().WithItems(openapi3.NewObjectSchema())).
			WithProperty("apply_text_normalization", openapi3.NewStringSchema().WithEnum("auto", "on", "off")).
			WithProperty("apply_language_text_normalization", openapi3.NewBoolSchema()).
			WithProperty("use_pvc_as_ivc", openapi3.NewBoolSchema()).
			WithProperty("audio_effects", openapi3.NewObjectSchema()).
			WithRequired([]string{"model", "text"})
		op := mediaOperation(route.id, route.summary, http.StatusOK, route.formats)
		op.Description = "Set model to a configured ElevenLabs text_to_speech alias. The proxy sets model_id from the alias and forwards the response unchanged. Use X-LLM-Accounting-ID to retrieve usage."
		op.RequestBody = &openapi3.RequestBodyRef{Value: openapi3.NewRequestBody().WithRequired(true).WithJSONSchema(body)}
		op.Parameters = append(openapi3.Parameters{elevenLabsVoiceParameter()}, elevenLabsQueryParameters("output_format", "enable_logging")...)
		op.Responses.Set("413", errorResponseRef("Request exceeds size limit"))
		elevenLabsResponseHeaders(op, "character-cost", "request-id")
		paths.Set("/v1/text-to-speech/{voice_id}"+route.suffix, &openapi3.PathItem{Post: op})
	}
}

func mediaOperation(id, summary string, status int, formats []string) *openapi3.Operation {
	content := openapi3.Content{}
	for _, format := range formats {
		schema := openapi3.NewStringSchema()
		if format == "application/json" {
			schema = openapi3.NewObjectSchema()
		} else if format == "application/octet-stream" || format == "audio/mpeg" || format == "audio/wav" {
			schema = schema.WithFormat("binary")
		}
		content[format] = &openapi3.MediaType{Schema: &openapi3.SchemaRef{Value: schema}}
	}
	return &openapi3.Operation{
		Tags: []string{"Media"}, Summary: summary, OperationID: id,
		Security: &openapi3.SecurityRequirements{{bearerAuthName: []string{}}},
		Responses: openapi3.NewResponses(
			openapi3.WithStatus(status, &openapi3.ResponseRef{Value: &openapi3.Response{Description: strPtr(http.StatusText(status)), Content: content}}),
			openapi3.WithStatus(http.StatusBadRequest, errorResponseRef("Invalid request")),
			openapi3.WithStatus(http.StatusUnauthorized, errorResponseRef("Authentication required")),
			openapi3.WithStatus(http.StatusForbidden, errorResponseRef("Key or model is not allowed")),
			openapi3.WithStatus(http.StatusNotFound, errorResponseRef("Model not found")),
			openapi3.WithStatus(http.StatusTooManyRequests, errorResponseRef("Rate or budget limit reached")),
		),
	}
}
