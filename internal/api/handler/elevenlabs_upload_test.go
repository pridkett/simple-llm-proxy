package handler

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/model"
)

func multipartRequest(t *testing.T, build func(*multipart.Writer)) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	build(mw)
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/speech-to-text", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestElevenLabsUploadStreamsOnceWithinLimits(t *testing.T) {
	allowed := map[string]bool{"language_code": true}
	req := multipartRequest(t, func(mw *multipart.Writer) {
		_ = mw.WriteField("model", "scribe")
		_ = mw.WriteField("session_id", "run-1")
		_ = mw.WriteField("language_code", "en")
		file, _ := mw.CreateFormFile("file", `C:\recordings\..\visit.wav`)
		_, _ = file.Write([]byte("RIFFaudio"))
	})
	upload, perr := readElevenLabsUpload(httptest.NewRecorder(), req, "file", allowed)
	if perr != nil {
		t.Fatal(perr)
	}
	if upload.alias != "scribe" || upload.sessionID != "run-1" || upload.fileName != "visit.wav" {
		t.Fatalf("upload = %+v", upload)
	}
	body, contentType, finish, err := upload.open("scribe_v3")
	if err != nil {
		t.Fatal(err)
	}
	sent, _ := io.ReadAll(body)
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(bytes.NewReader(sent), strings.TrimPrefix(contentType, "multipart/form-data; boundary=")).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	if form.Value["model_id"][0] != "scribe_v3" || form.Value["language_code"][0] != "en" ||
		form.Value["model"] != nil || form.Value["session_id"] != nil || form.File["file"][0].Filename != "visit.wav" {
		t.Fatalf("upstream form = %v / %v", form.Value, form.File)
	}
	if _, _, _, err := upload.open("scribe_v3"); err != errUploadConsumed {
		t.Fatalf("second open = %v", err)
	}
}

func TestElevenLabsUploadRejections(t *testing.T) {
	allowed := map[string]bool{"language_code": true}
	for _, tc := range []struct {
		name   string
		build  func(*multipart.Writer)
		status int
	}{
		{"no file", func(mw *multipart.Writer) { _ = mw.WriteField("model", "scribe") }, 400},
		{"model after file", func(mw *multipart.Writer) {
			f, _ := mw.CreateFormFile("file", "a.wav")
			_, _ = f.Write([]byte("x"))
			_ = mw.WriteField("model", "scribe")
		}, 400},
		{"URL source", func(mw *multipart.Writer) {
			_ = mw.WriteField("model", "scribe")
			_ = mw.WriteField("source_url", "http://169.254.169.254/")
		}, 400},
		{"client model_id", func(mw *multipart.Writer) {
			_ = mw.WriteField("model", "scribe")
			_ = mw.WriteField("model_id", "scribe_v2_medical")
		}, 400},
		{"other file field", func(mw *multipart.Writer) {
			_ = mw.WriteField("model", "scribe")
			f, _ := mw.CreateFormFile("audio", "a.wav")
			_, _ = f.Write([]byte("x"))
		}, 400},
		{"oversized text fields", func(mw *multipart.Writer) {
			_ = mw.WriteField("model", "scribe")
			_ = mw.WriteField("language_code", strings.Repeat("a", elevenLabsFieldBudget))
		}, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := readElevenLabsUpload(httptest.NewRecorder(), multipartRequest(t, tc.build), "file", allowed)
			if perr == nil || perr.StatusCode != tc.status {
				t.Fatalf("error = %+v, want %d", perr, tc.status)
			}
		})
	}
	streamed := []struct {
		name   string
		build  func(*multipart.Writer)
		status int
	}{
		{"field after file", func(mw *multipart.Writer) {
			_ = mw.WriteField("model", "scribe")
			f, _ := mw.CreateFormFile("file", "a.wav")
			_, _ = f.Write([]byte("audio"))
			_ = mw.WriteField("language_code", "en")
		}, 400},
		{"empty file", func(mw *multipart.Writer) {
			_ = mw.WriteField("model", "scribe")
			_, _ = mw.CreateFormFile("file", "a.wav")
		}, 400},
		{"file over the limit", func(mw *multipart.Writer) {
			_ = mw.WriteField("model", "scribe")
			f, _ := mw.CreateFormFile("file", "a.wav")
			_, _ = f.Write(bytes.Repeat([]byte("a"), 4096))
		}, 413},
	}
	limit := elevenLabsUploadLimit
	elevenLabsUploadLimit = 2048
	defer func() { elevenLabsUploadLimit = limit }()
	for _, tc := range streamed {
		t.Run(tc.name, func(t *testing.T) {
			upload, perr := readElevenLabsUpload(httptest.NewRecorder(), multipartRequest(t, tc.build), "file", allowed)
			if perr != nil {
				t.Fatal(perr)
			}
			body, _, finish, _ := upload.open("scribe_v3")
			_, _ = io.Copy(io.Discard, body)
			err := finish()
			if got := uploadStatus(err); got != tc.status {
				t.Fatalf("status = %d, want %d (%v)", got, tc.status, err)
			}
		})
	}
}

func uploadStatus(err error) int {
	if perr, ok := err.(*model.ProxyError); ok {
		return perr.StatusCode
	}
	return 0
}
