package handler

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// Keep inline uploads bounded before allocating the base64 request.
const (
	maxReferenceBytes = 14 << 20
	maxReferences     = 14
)

func geminiImageRequest(input mediaBody, edit bool) (provider.ImageRequest, error) {
	var out provider.ImageRequest
	fields := input.fields
	if form := input.form; form != nil {
		if !edit {
			return out, fmt.Errorf("expected application/json for image generation")
		}
		fields = make(map[string]json.RawMessage)
		for key, values := range form.Value {
			if len(values) != 1 || key == "images" {
				return out, fmt.Errorf("expected one value for %s and image files as image or image[]", key)
			}
			switch key {
			case "stream", "n", "google_search":
				fields[key] = json.RawMessage(values[0])
			default:
				fields[key], _ = json.Marshal(values[0])
			}
		}
	}

	var size string
	for key, raw := range fields {
		switch key {
		case "model":
			continue
		case "prompt":
			if json.Unmarshal(raw, &out.Prompt) != nil {
				return out, fmt.Errorf("prompt must be a string")
			}
		case "size":
			if json.Unmarshal(raw, &size) != nil {
				return out, fmt.Errorf("size must be a string")
			}
		case "aspect_ratio":
			if json.Unmarshal(raw, &out.AspectRatio) != nil || !slices.Contains([]string{"1:1", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}, out.AspectRatio) {
				return out, fmt.Errorf("unsupported Gemini aspect_ratio")
			}
		case "image_size":
			if json.Unmarshal(raw, &out.ImageSize) != nil || !slices.Contains([]string{"1K", "2K", "4K"}, out.ImageSize) {
				return out, fmt.Errorf("image_size must be 1K, 2K or 4K")
			}
		case "google_search":
			if string(raw) != "true" && string(raw) != "false" {
				return out, fmt.Errorf("google_search must be a boolean")
			}
			out.GoogleSearch = string(raw) == "true"
		case "n":
			if string(raw) != "1" {
				return out, fmt.Errorf("Gemini images support n=1")
			}
		case "stream":
			if string(raw) != "false" {
				return out, fmt.Errorf("Gemini images do not support streaming")
			}
		case "response_format":
			if string(raw) != `"b64_json"` {
				return out, fmt.Errorf("Gemini images require response_format b64_json")
			}
		case "quality", "background", "moderation":
			if string(raw) != `"auto"` {
				return out, fmt.Errorf("Gemini images support only auto for %s", key)
			}
		case "images":
			if !edit {
				return out, fmt.Errorf("reference images require /v1/images/edits")
			}
		default:
			return out, fmt.Errorf("%s is not supported for Gemini images", key)
		}
	}
	if strings.TrimSpace(out.Prompt) == "" {
		return out, fmt.Errorf("prompt is required")
	}
	if size != "" && size != "auto" {
		if out.ImageSize != "" || out.AspectRatio != "" {
			return out, fmt.Errorf("use size or image_size/aspect_ratio, not both")
		}
		// Gemini offers resolution tiers. Non-square sizes select the
		// corresponding aspect ratio, not an exact pixel count.
		switch size {
		case "1024x1024":
			out.AspectRatio, out.ImageSize = "1:1", "1K"
		case "2048x2048":
			out.AspectRatio, out.ImageSize = "1:1", "2K"
		case "4096x4096":
			out.AspectRatio, out.ImageSize = "1:1", "4K"
		case "1536x1024":
			out.AspectRatio, out.ImageSize = "3:2", "1K"
		case "1024x1536":
			out.AspectRatio, out.ImageSize = "2:3", "1K"
		default:
			return out, fmt.Errorf("unsupported Gemini size, use aspect_ratio and image_size")
		}
	}
	if !edit {
		return out, nil
	}
	var err error
	out.Images, err = geminiReferences(input)
	return out, err
}

func geminiReferences(input mediaBody) ([][]byte, error) {
	var images [][]byte
	remaining := int64(maxReferenceBytes)
	add := func(r io.Reader, declared string) error {
		data, err := io.ReadAll(io.LimitReader(r, remaining+1))
		if err != nil {
			return fmt.Errorf("invalid image data")
		}
		remaining -= int64(len(data))
		if remaining < 0 {
			return fmt.Errorf("Gemini reference images exceed 14 MiB combined")
		}
		actual := http.DetectContentType(data)
		if !slices.Contains([]string{"image/png", "image/jpeg", "image/webp"}, actual) || (declared != "" && declared != actual) {
			return fmt.Errorf("expected PNG, JPEG or WebP image data")
		}
		images = append(images, data)
		return nil
	}
	if form := input.form; form != nil {
		if len(form.File) != 1 {
			return nil, fmt.Errorf("supply image or image[] files only, without a mask")
		}
		for key, files := range form.File {
			if (key != "image" && key != "image[]") || len(files) > maxReferences {
				return nil, fmt.Errorf("expected up to 14 image or image[] files")
			}
			for _, header := range files {
				f, err := header.Open()
				if err != nil {
					return nil, fmt.Errorf("could not open image upload")
				}
				err = add(f, "")
				f.Close()
				if err != nil {
					return nil, err
				}
			}
		}
	} else {
		var refs []map[string]string
		if json.Unmarshal(input.fields["images"], &refs) != nil || len(refs) > maxReferences {
			return nil, fmt.Errorf("expected up to 14 images with image_url data URLs")
		}
		for _, ref := range refs {
			header, encoded, ok := strings.Cut(ref["image_url"], ",")
			if len(ref) != 1 || !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
				return nil, fmt.Errorf("image_url must be a base64 image data URL")
			}
			mime := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
			if err := add(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)), mime); err != nil {
				return nil, err
			}
		}
	}
	if len(images) == 0 {
		return nil, fmt.Errorf("image edits require a reference image")
	}
	return images, nil
}
