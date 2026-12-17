package cinderline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CL-648: the files go in one multipart/form-data request to the issue,
// each a part files[] with its name and type; 201 is success.
func TestAddAttachments(t *testing.T) {
	dir := t.TempDir()
	shot, log := filepath.Join(dir, "on-disk.png"), filepath.Join(dir, "on-disk")
	if err := os.WriteFile(shot, []byte("PNG"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("lines"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &server{status: []int{201}}
	c := s.client(t)
	c.Instance = "k3J9x0Qa2LmZ"
	if err := c.AddAttachments(context.Background(), "CSR-1.2", []Upload{{Name: "shot.png", Path: shot}, {Name: "log", Path: log}}); err != nil {
		t.Fatal(err)
	}
	if s.paths[0] != "POST /api/runner/v2/issues/CSR-1.2/attachments" {
		t.Errorf("request %s", s.paths[0])
	}
	if s.header.Get("Authorization") != "Bearer runner-token" || s.header.Get("Cinderline-Runner-Version") != "1.2.3" || s.header.Get("Cinderline-Runner-Instance") != c.Instance {
		t.Errorf("headers %v", s.header)
	}
	typ, params, err := mime.ParseMediaType(s.header.Get("Content-Type"))
	if err != nil || typ != "multipart/form-data" {
		t.Fatalf("Content-Type %q: %v", s.header.Get("Content-Type"), err)
	}
	r := multipart.NewReader(strings.NewReader(s.bodies[0]), params["boundary"])
	var got []string
	for p, err := r.NextPart(); err == nil; p, err = r.NextPart() {
		b, _ := io.ReadAll(p)
		got = append(got, p.FormName()+" "+p.FileName()+" "+p.Header.Get("Content-Type")+" "+string(b))
	}
	want := []string{"files[] shot.png image/png PNG", "files[] log application/octet-stream lines"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("parts\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A refusal is an APIError with the app's message; a file the runner cannot
// read sends nothing.
func TestAddAttachmentsErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(path, []byte("PNG"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &server{status: []int{422}, body: `{"message":"At most 5 files per issue."}`}
	c := s.client(t)
	err := c.AddAttachments(context.Background(), "CSR-1", []Upload{{Name: "a.png", Path: path}})
	var api *APIError
	if !errors.As(err, &api) || api.StatusCode != 422 || api.Message != "At most 5 files per issue." || Unavailable(err) {
		t.Errorf("err = %v", err)
	}
	if err := c.AddAttachments(context.Background(), "CSR-1", []Upload{{Name: "gone.png", Path: path + ".gone"}}); err == nil || len(s.paths) != 1 {
		t.Errorf("err = %v after %d requests; want an error and no request", err, len(s.paths))
	}
}

// Decision 2026-12-16-outbox-upload-retry: an upload is tried again only
// when the request surely did not arrive: a failed dial, a 503, a 429. A
// timeout, a reset connection in mid-request, or a 502/504 may have been
// stored by the app, so it is not.
func TestUploadRetryable(t *testing.T) {
	dialErr := &url.Error{Op: "Post", URL: "u", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"503", &APIError{StatusCode: 503}, true},
		{"429", &APIError{StatusCode: 429}, true},
		{"dial failed", fmt.Errorf("addAttachments: %w", dialErr), true},
		{"502", &APIError{StatusCode: 502}, false},
		{"504", &APIError{StatusCode: 504}, false},
		{"500", &APIError{StatusCode: 500}, false},
		{"408", &APIError{StatusCode: 408}, false},
		{"422", &APIError{StatusCode: 422}, false},
		{"timeout", &url.Error{Op: "Post", URL: "u", Err: context.DeadlineExceeded}, false},
		{"client timeout", fmt.Errorf("addAttachments: %w", &url.Error{Op: "Post", URL: "u", Err: errors.New("Client.Timeout exceeded while awaiting headers")}), false},
		{"reset in mid-request", &url.Error{Op: "Post", URL: "u", Err: io.EOF}, false},
		{"write reset", fmt.Errorf("addAttachments: %w", &url.Error{Op: "Post", URL: "u", Err: &net.OpError{Op: "write", Net: "tcp", Err: errors.New("connection reset by peer")}}), false},
		{"no error", nil, false},
	} {
		if got := UploadRetryable(tc.err); got != tc.want {
			t.Errorf("%s: UploadRetryable(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

// A real dial failure, as Go's HTTP client shapes it, is retryable.
func TestUploadRetryableOnARefusedConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	base := srv.URL
	srv.Close()
	path := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(path, []byte("PNG"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := New(base, "t", "1")
	c.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	err := c.AddAttachments(context.Background(), "CSR-1", []Upload{{Name: "a.png", Path: path}})
	if err == nil {
		t.Fatal("no error on a refused connection")
	}
	if !UploadRetryable(err) {
		t.Errorf("UploadRetryable(%v) = false; want a refused connection retryable", err)
	}
}
