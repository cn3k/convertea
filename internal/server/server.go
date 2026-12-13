// package server is the http layer: routes, json helpers, and the static frontend.
package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"convertea/internal/config"
	"convertea/internal/formats"
	"convertea/internal/jobs"
)

type Server struct {
	cfg  config.Config
	jobs *jobs.Manager
}

// New wires up every route. frontend is the built react app (see web/embed.go).
func New(cfg config.Config, mgr *jobs.Manager, frontend fs.FS) http.Handler {
	s := &Server{cfg: cfg, jobs: mgr}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /api/formats", s.handleFormats)
	mux.HandleFunc("GET /api/config", s.handleConfig)

	mux.HandleFunc("POST /api/jobs", s.handleCreateJob)
	mux.HandleFunc("GET /api/jobs/{id}", s.handleGetJob)
	mux.HandleFunc("GET /api/jobs/{id}/download", s.handleDownload)
	mux.HandleFunc("DELETE /api/jobs/{id}", s.handleDeleteJob)

	// unknown /api/... should be a json 404, not the react app
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "no such endpoint")
	})

	// everything else is the frontend
	mux.Handle("/", spaHandler(frontend))

	return logRequests(mux)
}

// ---- small handlers (these actually work) ----

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// the frontend builds its dropdowns / chips from this, never hardcode formats there
func (s *Server) handleFormats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, formats.All())
}

// limits for the footer + client side checks. keeps the ui honest when you change the env vars
func (s *Server) handleConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int64{
		"maxUploadMB":    s.cfg.MaxUploadBytes / (1024 * 1024),
		"fileTTLMinutes": int64(s.cfg.FileTTL / time.Minute),
	})
}

// ---- job endpoints ----

// the extra mb on top of the upload limit is multipart overhead (boundaries, headers)
const multipartSlack = 1 << 20

// POST /api/jobs   multipart: file + targetFormat   ->  202 {"id": "..."}
func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > s.cfg.MaxUploadBytes+multipartSlack {
		s.fail(w, s.tooBig())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes+multipartSlack)

	// MultipartReader streams, ParseMultipartForm would buffer the whole thing
	mr, err := r.MultipartReader()
	if err != nil {
		s.fail(w, &apiError{http.StatusBadRequest, "expected a multipart upload with a file and a targetFormat"})
		return
	}

	id := jobs.NewID()
	dir := s.jobs.Dir(id)

	// anything we wrote is wiped again unless the job made it into the queue
	queued := false
	defer func() {
		if !queued {
			_ = os.RemoveAll(dir)
		}
	}()

	// the browser sends "file" first and "targetFormat" second, but nothing
	// guarantees that order, so both are handled whichever comes first
	var inExt, inPath, target, name string
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.fail(w, s.uploadErr(err))
			return
		}

		switch part.FormName() {
		case "targetFormat":
			raw, err := io.ReadAll(io.LimitReader(part, 33))
			if err != nil {
				s.fail(w, s.uploadErr(err))
				return
			}
			if len(raw) > 32 {
				s.fail(w, &apiError{http.StatusBadRequest, "that targetFormat is not a format"})
				return
			}
			target = formats.Normalize(strings.TrimSpace(string(raw)))

		case "file":
			if inPath != "" {
				s.fail(w, &apiError{http.StatusBadRequest, "send one file at a time"})
				return
			}
			inExt = formats.Ext(part.FileName())
			// the extension ends up in a file name on disk, so it has to be one of ours
			if !formats.CanRead(inExt) {
				s.fail(w, &apiError{http.StatusBadRequest, fmt.Sprintf("unsupported file type: .%s", inExt)})
				return
			}
			// target already known? then a pointless conversion fails before any byte is saved
			if target != "" && !formats.CanConvert(inExt, target) {
				s.fail(w, &apiError{http.StatusBadRequest, fmt.Sprintf("can't convert .%s to .%s", inExt, target)})
				return
			}
			name = cleanName(part.FileName())
			if inPath, err = s.saveFile(part, dir, inExt); err != nil {
				s.fail(w, err)
				return
			}
		}
	}

	if inPath == "" {
		s.fail(w, &apiError{http.StatusBadRequest, "no file in the upload"})
		return
	}
	if target == "" {
		s.fail(w, &apiError{http.StatusBadRequest, "targetFormat is missing"})
		return
	}
	if !formats.CanConvert(inExt, target) {
		s.fail(w, &apiError{http.StatusBadRequest, fmt.Sprintf("can't convert .%s to .%s", inExt, target)})
		return
	}

	err = s.jobs.Submit(&jobs.Job{
		ID:           id,
		InputPath:    inPath,
		OutputPath:   filepath.Join(dir, "output."+target),
		TargetFormat: target,
		SourceName:   name,
	})
	if errors.Is(err, jobs.ErrQueueFull) {
		w.Header().Set("Retry-After", "30")
		s.fail(w, &apiError{http.StatusServiceUnavailable, "busy right now, try again in a bit"})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}

	queued = true
	writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
}

// saveFile streams one upload to <dir>/input.<ext>. the client's file name is
// never used on disk. the first bytes are checked before anything is written.
func (s *Server) saveFile(src io.Reader, dir, ext string) (string, error) {
	head := make([]byte, formats.SniffLen)
	n, err := io.ReadFull(src, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", s.uploadErr(err)
	}
	head = head[:n]

	if n == 0 {
		return "", &apiError{http.StatusBadRequest, "that file is empty"}
	}
	// extensions lie, the content has to agree with it
	if !formats.Sniff(ext, head) {
		return "", &apiError{http.StatusBadRequest, fmt.Sprintf("that doesn't look like a real .%s file", ext)}
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Error("could not create job folder", "err", err)
		return "", &apiError{http.StatusInternalServerError, "could not save the upload"}
	}
	path := filepath.Join(dir, "input."+ext)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		slog.Error("could not create the input file", "err", err)
		return "", &apiError{http.StatusInternalServerError, "could not save the upload"}
	}

	// +1 so "exactly at the limit" and "over it" can be told apart
	limit := s.cfg.MaxUploadBytes
	written, copyErr := io.Copy(f, io.LimitReader(io.MultiReader(bytes.NewReader(head), src), limit+1))
	closeErr := f.Close()

	switch {
	case copyErr != nil:
		return "", s.uploadErr(copyErr)
	case closeErr != nil:
		slog.Error("could not finish writing the upload", "err", closeErr)
		return "", &apiError{http.StatusInternalServerError, "could not save the upload"}
	case written > limit:
		return "", s.tooBig()
	}
	return path, nil
}

// turns a read error into something sensible. hitting MaxBytesReader is "too big",
// everything else is the client going away or sending junk
func (s *Server) uploadErr(err error) error {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return s.tooBig()
	}
	return &apiError{http.StatusBadRequest, "the upload got interrupted"}
}

func (s *Server) tooBig() error {
	return &apiError{http.StatusRequestEntityTooLarge, fmt.Sprintf("file is too big (max %d MB)", s.cfg.MaxUploadBytes/(1024*1024))}
}

// cleanName makes the upload's name safe to hand back as a download name:
// no folders, no extension (the target one gets added later), no control chars
func cleanName(filename string) string {
	base := filename[strings.LastIndexAny(filename, `/\`)+1:]
	base = strings.TrimSuffix(base, filepath.Ext(base))
	base = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' {
			return -1
		}
		return r
	}, base)
	base = strings.Trim(base, " .")
	if r := []rune(base); len(r) > 100 {
		base = string(r[:100])
	}
	if base == "" {
		return "converted"
	}
	return base
}

// GET /api/jobs/{id}  ->  the job as json. the frontend polls this.
func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobs.Get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "job not found (it may have expired)")
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// GET /api/jobs/{id}/download  ->  the converted file
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobs.Get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "job not found (it may have expired)")
		return
	}
	if job.Status != jobs.StatusDone {
		writeError(w, http.StatusConflict, "that file isn't ready yet")
		return
	}

	f, err := os.Open(job.OutputPath)
	if err != nil {
		writeError(w, http.StatusNotFound, "that file is gone (it may have expired)")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the file")
		return
	}

	// FormatMediaType escapes odd names properly (quotes, unicode...)
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": job.Filename})
	if disposition == "" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Content-Type", formats.MIME(job.TargetFormat))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")

	// ServeContent brings range requests, so big downloads can resume.
	// the file stays until its ttl runs out, a flaky download can just be retried
	http.ServeContent(w, r, job.Filename, info.ModTime(), f)
}

// DELETE /api/jobs/{id}  ->  204. "i'm done, wipe it" (also cancels a running job)
func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	// unknown ids are fine too, the end result ("it's gone") is the same
	s.jobs.Delete(r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// an error that knows which status code it wants
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

// fail answers with an apiError's own status, anything else is our fault (500)
// and the details only go to the log
func (s *Server) fail(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		writeError(w, ae.status, ae.msg)
		return
	}
	slog.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "something went wrong on our side")
}

// errors always look like {"error": "..."}, the frontend relies on that
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// bare bones access log. swap for something fancier if you run this for real
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "took", time.Since(start).Round(time.Millisecond))
	})
}
