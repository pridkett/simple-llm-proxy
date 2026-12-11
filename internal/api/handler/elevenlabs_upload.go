package handler

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/model"
)

// elevenLabsUploadLimit caps a whole multipart request (ADR 025 §3).
var elevenLabsUploadLimit int64 = 1 << 30

const (
	// elevenLabsFieldBudget caps all text fields read before the file part.
	elevenLabsFieldBudget = 64 << 10
	// The server's 30-second ReadTimeout would cut off large uploads. The
	// configured write_timeout still bounds the whole exchange.
	elevenLabsUploadReadWindow = time.Hour
)

var (
	errUploadConsumed  = errors.New("upload was already sent upstream")
	errFieldAfterFile  = errors.New("text fields must come before the file part")
	errEmptyUploadFile = errors.New("uploaded file is empty")
)

type uploadField struct{ name, value string }

// elevenLabsUpload is a multipart request read up to its file part. The file is
// streamed upstream once and never spooled to memory or disk.
type elevenLabsUpload struct {
	alias, sessionID string
	fields           []uploadField
	fileField        string
	fileName         string
	file             *multipart.Part
	reader           *multipart.Reader
	consumed         bool
}

// readElevenLabsUpload reads text fields until the file part. "model" names the
// proxy alias and "session_id" is consumed; other fields must be allowlisted.
func readElevenLabsUpload(w http.ResponseWriter, req *http.Request, fileField string, allowed map[string]bool) (*elevenLabsUpload, *model.ProxyError) {
	mediaType, params, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, model.ErrBadRequest("expected multipart/form-data")
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(elevenLabsUploadReadWindow))
	req.Body = http.MaxBytesReader(w, req.Body, elevenLabsUploadLimit)
	u := &elevenLabsUpload{fileField: fileField, sessionID: req.Header.Get("X-Session-ID"), reader: multipart.NewReader(req.Body, params["boundary"])}
	budget := int64(elevenLabsFieldBudget)
	for {
		part, err := u.reader.NextPart()
		if err == io.EOF {
			return nil, model.ErrBadRequest(fileField + " file is required")
		}
		if err != nil {
			return nil, uploadError(err)
		}
		name := part.FormName()
		if part.FileName() != "" || name == fileField {
			if name != fileField {
				return nil, model.ErrBadRequest(fmt.Sprintf("unexpected file field %q", name))
			}
			u.file, u.fileName = part, uploadFileName(part.FileName())
			break
		}
		value, err := io.ReadAll(io.LimitReader(part, budget+1))
		if err != nil {
			return nil, uploadError(err)
		}
		if budget -= int64(len(value)); budget < 0 {
			return nil, &model.ProxyError{StatusCode: http.StatusRequestEntityTooLarge, Message: "multipart text fields exceed size limit", Type: "invalid_request_error"}
		}
		switch {
		case name == "model":
			if u.alias != "" || strings.TrimSpace(string(value)) == "" {
				return nil, model.ErrBadRequest("exactly one model field is required")
			}
			u.alias = string(value)
		case name == "session_id" || name == "litellm_session_id":
			u.sessionID = string(value)
		case allowed[name]:
			u.fields = append(u.fields, uploadField{name, string(value)})
		default:
			return nil, model.ErrBadRequest(fmt.Sprintf("unsupported field %q", name))
		}
	}
	if u.alias == "" {
		return nil, model.ErrBadRequest("model field is required before the file")
	}
	return u, nil
}

func uploadError(err error) *model.ProxyError {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return &model.ProxyError{StatusCode: http.StatusRequestEntityTooLarge, Message: "upload exceeds size limit", Type: "invalid_request_error"}
	}
	if errors.Is(err, errFieldAfterFile) || errors.Is(err, errEmptyUploadFile) {
		return model.ErrBadRequest(err.Error())
	}
	return model.ErrBadRequest("malformed multipart request")
}

// uploadFileName keeps only a short base name; ElevenLabs uses it as a format hint.
func uploadFileName(name string) string {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	if name == "." || name == "/" {
		name = "upload"
	}
	if len(name) > 128 {
		name = name[len(name)-128:]
	}
	return name
}

// open starts streaming the upstream multipart body. It can run once, because
// the client body cannot be replayed. Call the returned finish function after
// the upstream call returns: it stops the copy and reports a client-side error,
// such as an oversized file, as a *model.ProxyError.
func (u *elevenLabsUpload) open(modelID string) (io.Reader, string, func() error, error) {
	if u.consumed {
		return nil, "", nil, errUploadConsumed
	}
	u.consumed = true
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	done := make(chan error, 1)
	go func() {
		err := u.copy(mw, modelID)
		pw.CloseWithError(err)
		done <- err
	}()
	finish := func() error {
		_ = pr.CloseWithError(io.ErrClosedPipe)
		if err := <-done; err != nil && !errors.Is(err, io.ErrClosedPipe) {
			return uploadError(err)
		}
		return nil
	}
	return pr, mw.FormDataContentType(), finish, nil
}

func (u *elevenLabsUpload) copy(mw *multipart.Writer, modelID string) error {
	for _, field := range u.fields {
		if err := mw.WriteField(field.name, field.value); err != nil {
			return err
		}
	}
	if err := mw.WriteField("model_id", modelID); err != nil {
		return err
	}
	file, err := mw.CreateFormFile(u.fileField, u.fileName)
	if err != nil {
		return err
	}
	n, err := io.Copy(file, u.file)
	if err != nil {
		return err
	}
	if n == 0 {
		return errEmptyUploadFile
	}
	if _, err := u.reader.NextPart(); err != io.EOF {
		if err == nil {
			return errFieldAfterFile
		}
		return err
	}
	return mw.Close()
}
