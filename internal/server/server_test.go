package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"convertea/internal/config"
	"convertea/internal/jobs"
)

func setup(t *testing.T, mutate func(*config.Config), start bool) (*httptest.Server, *jobs.Manager, config.Config) {
	t.Helper()
	cfg := config.Config{DataDir: t.TempDir(), MaxUploadBytes: 5 << 20, FileTTL: time.Minute, MaxConcurrentJobs: 2}
	if mutate != nil {
		mutate(&cfg)
	}
	mgr := jobs.NewManager(cfg)
	if start {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		if err := mgr.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(New(cfg, mgr, fstest.MapFS{"index.html": {Data: []byte("hi")}}))
	t.Cleanup(srv.Close)
	return srv, mgr, cfg
}

func needFFmpeg(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not in PATH", tool)
		}
	}
}

func makeFile(t *testing.T, name string, args ...string) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	out, err := exec.Command("ffmpeg", append(append([]string{"-v", "error", "-y"}, args...), p)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	data, _ := os.ReadFile(p)
	return data
}

// fields in the order given, so both "file first" and "target first" can be tried
type field struct {
	name, filename string
	data           []byte
}

func upload(t *testing.T, srv *httptest.Server, fields ...field) (*http.Response, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		var w io.Writer
		if f.filename != "" {
			w, _ = mw.CreateFormFile(f.name, f.filename)
		} else {
			w, _ = mw.CreateFormField(f.name)
		}
		_, _ = w.Write(f.data)
	}
	_ = mw.Close()
	res, err := http.Post(srv.URL+"/api/jobs", mw.FormDataContentType(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	return res, body
}

func waitDone(t *testing.T, srv *httptest.Server, id string) map[string]any {
	t.Helper()
	for i := 0; i < 600; i++ {
		res, err := http.Get(srv.URL + "/api/jobs/" + id)
		if err != nil {
			t.Fatal(err)
		}
		var j map[string]any
		_ = json.NewDecoder(res.Body).Decode(&j)
		res.Body.Close()
		if j["status"] == "done" || j["status"] == "failed" {
			return j
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("job never finished")
	return nil
}

func TestUploadConvertDownloadDelete(t *testing.T) {
	needFFmpeg(t)
	srv, mgr, cfg := setup(t, nil, true)
	wav := makeFile(t, "a.wav", "-f", "lavfi", "-i", "sine=duration=2")

	// both field orders must work, the browser sends the file first
	orders := map[string][]field{
		"file first":   {{"file", "My \"Holiday\" song.WAV", wav}, {"targetFormat", "", []byte("MP3")}},
		"target first": {{"targetFormat", "", []byte(".mp3")}, {"file", "x.wav", wav}},
	}
	for name, fields := range orders {
		t.Run(name, func(t *testing.T) {
			res, body := upload(t, srv, fields...)
			if res.StatusCode != http.StatusAccepted {
				t.Fatalf("status %d: %v", res.StatusCode, body)
			}
			id := body["id"].(string)
			job := waitDone(t, srv, id)
			if job["status"] != "done" {
				t.Fatalf("job failed: %v", job)
			}
			if _, leaked := job["InputPath"]; leaked {
				t.Error("private fields must not reach the client")
			}

			dl, err := http.Get(srv.URL + "/api/jobs/" + id + "/download")
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(dl.Body)
			dl.Body.Close()
			if dl.StatusCode != 200 || len(data) == 0 || dl.Header.Get("Content-Type") != "audio/mpeg" {
				t.Fatalf("bad download: %d %q %d bytes", dl.StatusCode, dl.Header.Get("Content-Type"), len(data))
			}
			_, params, err := mime.ParseMediaType(dl.Header.Get("Content-Disposition"))
			if err != nil || params["filename"] != job["filename"] || !strings.HasSuffix(params["filename"], ".mp3") {
				t.Errorf("bad disposition %q (%v)", dl.Header.Get("Content-Disposition"), err)
			}
			// downloading twice is fine, the ttl decides when it's gone
			dl2, _ := http.Get(srv.URL + "/api/jobs/" + id + "/download")
			dl2.Body.Close()
			if dl2.StatusCode != 200 {
				t.Error("second download failed")
			}

			// range request
			req, _ := http.NewRequest("GET", srv.URL+"/api/jobs/"+id+"/download", nil)
			req.Header.Set("Range", "bytes=0-9")
			rr, _ := http.DefaultClient.Do(req)
			rr.Body.Close()
			if rr.StatusCode != http.StatusPartialContent {
				t.Errorf("range request gave %d", rr.StatusCode)
			}

			// delete wipes everything, and doing it again is harmless
			for i := 0; i < 2; i++ {
				req, _ = http.NewRequest("DELETE", srv.URL+"/api/jobs/"+id, nil)
				dr, _ := http.DefaultClient.Do(req)
				dr.Body.Close()
				if dr.StatusCode != http.StatusNoContent {
					t.Errorf("delete gave %d", dr.StatusCode)
				}
			}
			if _, err := os.Stat(filepath.Join(cfg.DataDir, id)); err == nil {
				t.Error("files survived the delete")
			}
			gr, _ := http.Get(srv.URL + "/api/jobs/" + id)
			gr.Body.Close()
			if gr.StatusCode != 404 {
				t.Errorf("deleted job still answers %d", gr.StatusCode)
			}
		})
	}
	_ = mgr
}

func TestRejections(t *testing.T) {
	needFFmpeg(t)
	srv, _, cfg := setup(t, func(c *config.Config) { c.MaxUploadBytes = 1 << 20 }, true)
	wav := makeFile(t, "a.wav", "-f", "lavfi", "-i", "sine=duration=1")

	huge := append([]byte("RIFF\x00\x00\x00\x00WAVE"), bytes.Repeat([]byte{0}, 2<<20)...)
	cases := []struct {
		name   string
		fields []field
		status int
		msg    string
	}{
		{"pair that doesn't exist", []field{{"file", "a.wav", wav}, {"targetFormat", "", []byte("mp4")}}, 400, "can't convert"},
		{"same format", []field{{"file", "a.wav", wav}, {"targetFormat", "", []byte("wav")}}, 400, "can't convert"},
		{"pair known before the file", []field{{"targetFormat", "", []byte("mp4")}, {"file", "a.wav", wav}}, 400, "can't convert"},
		{"unknown extension", []field{{"file", "a.exe", wav}, {"targetFormat", "", []byte("mp3")}}, 400, "unsupported"},
		{"no extension", []field{{"file", "a", wav}, {"targetFormat", "", []byte("mp3")}}, 400, "unsupported"},
		{"lying extension", []field{{"file", "a.mp4", []byte("#EXTM3U\nhttp://evil.example/x")}, {"targetFormat", "", []byte("mp3")}}, 400, "doesn't look like"},
		{"empty file", []field{{"file", "a.wav", nil}, {"targetFormat", "", []byte("mp3")}}, 400, "empty"},
		{"no target", []field{{"file", "a.wav", wav}}, 400, "targetFormat"},
		{"no file", []field{{"targetFormat", "", []byte("mp3")}}, 400, "no file"},
		{"absurd target", []field{{"file", "a.wav", wav}, {"targetFormat", "", bytes.Repeat([]byte("a"), 100)}}, 400, "not a format"},
		{"two files", []field{{"file", "a.wav", wav}, {"file", "b.wav", wav}, {"targetFormat", "", []byte("mp3")}}, 400, "one file"},
		{"too big", []field{{"file", "a.wav", huge}, {"targetFormat", "", []byte("mp3")}}, 413, "too big"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, body := upload(t, srv, c.fields...)
			if res.StatusCode != c.status || !strings.Contains(body["error"].(string), c.msg) {
				t.Errorf("want %d containing %q, got %d %v", c.status, c.msg, res.StatusCode, body)
			}
		})
	}

	// not even multipart
	res, _ := http.Post(srv.URL+"/api/jobs", "text/plain", strings.NewReader("hello"))
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Errorf("non multipart upload gave %d", res.StatusCode)
	}

	// every rejected upload must have cleaned up after itself
	entries, _ := os.ReadDir(cfg.DataDir)
	if len(entries) != 0 {
		t.Errorf("rejected uploads left %d folders behind", len(entries))
	}
}

func TestDownloadBeforeDone(t *testing.T) {
	needFFmpeg(t)
	srv, mgr, _ := setup(t, nil, false) // no workers: stays queued forever
	wav := makeFile(t, "a.wav", "-f", "lavfi", "-i", "sine=duration=1")
	_, body := upload(t, srv, field{"file", "a.wav", wav}, field{"targetFormat", "", []byte("mp3")})
	id := body["id"].(string)

	res, _ := http.Get(srv.URL + "/api/jobs/" + id + "/download")
	res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Errorf("want 409 while queued, got %d", res.StatusCode)
	}
	res, _ = http.Get(srv.URL + "/api/jobs/doesnotexist/download")
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Errorf("want 404, got %d", res.StatusCode)
	}
	_ = mgr
}

func TestBusyWhenQueueFull(t *testing.T) {
	needFFmpeg(t)
	srv, _, cfg := setup(t, nil, false)
	wav := makeFile(t, "a.wav", "-f", "lavfi", "-i", "sine=duration=1")

	var last *http.Response
	for i := 0; i < 40; i++ {
		last, _ = upload(t, srv, field{"file", "a.wav", wav}, field{"targetFormat", "", []byte("mp3")})
		if last.StatusCode != http.StatusAccepted {
			break
		}
	}
	if last.StatusCode != http.StatusServiceUnavailable || last.Header.Get("Retry-After") == "" {
		t.Fatalf("expected 503 + Retry-After, got %d", last.StatusCode)
	}
	entries, _ := os.ReadDir(cfg.DataDir)
	if len(entries) != 32 {
		t.Errorf("expected exactly the 32 queued folders, found %d", len(entries))
	}
}

func TestSmallEndpoints(t *testing.T) {
	srv, _, _ := setup(t, nil, false)
	for path, want := range map[string]int{"/healthz": 200, "/api/formats": 200, "/api/config": 200, "/api/nope": 404, "/": 200} {
		res, _ := http.Get(srv.URL + path)
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s -> %d, want %d", path, res.StatusCode, want)
		}
	}
}
