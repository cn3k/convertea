package jobs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"convertea/internal/config"
)

func testManager(t *testing.T, workers int) *Manager {
	t.Helper()
	return NewManager(config.Config{DataDir: t.TempDir(), FileTTL: time.Minute, MaxConcurrentJobs: workers})
}

func needFFmpeg(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not in PATH", tool)
		}
	}
}

// a real job on disk, laid out exactly like the upload handler does it
func newJob(t *testing.T, m *Manager, ext, target string, src ...string) *Job {
	t.Helper()
	id := NewID()
	dir := m.Dir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(dir, "input."+ext)
	if len(src) == 0 {
		_ = os.WriteFile(in, []byte("whatever"), 0o600)
	} else {
		data, _ := os.ReadFile(src[0])
		_ = os.WriteFile(in, data, 0o600)
	}
	return &Job{ID: id, InputPath: in, OutputPath: filepath.Join(dir, "output."+target), TargetFormat: target, SourceName: "holiday"}
}

func waitFor(t *testing.T, m *Manager, id string, want Status) Job {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := m.Get(id); ok && j.Status == want {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	j, _ := m.Get(id)
	t.Fatalf("job never reached %q, last seen: %+v", want, j)
	return Job{}
}

func makeVideo(t *testing.T, path string, secs string) {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc=duration="+secs+":size=320x240:rate=25",
		"-f", "lavfi", "-i", "sine=duration="+secs, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestJobRunsToDone(t *testing.T) {
	needFFmpeg(t)
	m := testManager(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(t.TempDir(), "clip.mp4")
	makeVideo(t, src, "1")
	j := newJob(t, m, "mp4", "mp3", src)
	if err := m.Submit(j); err != nil {
		t.Fatal(err)
	}

	done := waitFor(t, m, j.ID, StatusDone)
	if done.Filename != "holiday.mp3" || done.Size == 0 || done.Progress != 100 {
		t.Errorf("unexpected finished job: %+v", done)
	}
	if _, err := os.Stat(j.InputPath); err == nil {
		t.Error("the upload should be gone once the result exists")
	}
	if _, err := os.Stat(j.OutputPath); err != nil {
		t.Error("result is missing")
	}
	if !done.ExpiresAt.After(time.Now().Add(30 * time.Second)) {
		t.Error("the ttl clock should restart when the job finishes")
	}

	// expired -> janitor takes the job and its folder
	m.mu.Lock()
	m.jobs[j.ID].ExpiresAt = time.Now().Add(-time.Second)
	m.mu.Unlock()
	m.sweepExpired()
	if _, ok := m.Get(j.ID); ok {
		t.Error("expired job is still around")
	}
	if _, err := os.Stat(m.Dir(j.ID)); err == nil {
		t.Error("expired job's files are still around")
	}
}

func TestFailedJobIsReadableAndCleaned(t *testing.T) {
	needFFmpeg(t)
	m := testManager(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = m.Start(ctx)

	j := newJob(t, m, "mp4", "webm") // "whatever" is not a video
	_ = m.Submit(j)
	failed := waitFor(t, m, j.ID, StatusFailed)
	if !strings.Contains(failed.Error, "couldn't read") {
		t.Errorf("error should be readable, got %q", failed.Error)
	}
	if _, err := os.Stat(m.Dir(j.ID)); err == nil {
		t.Error("failed job should not keep files")
	}
}

func TestQueueFull(t *testing.T) {
	m := testManager(t, 1) // no Start = no workers, so nothing ever leaves the queue
	for i := 0; i < queueSize; i++ {
		if err := m.Submit(newJob(t, m, "mp4", "mp3")); err != nil {
			t.Fatalf("submit %d: %v", i, err)
		}
	}
	extra := newJob(t, m, "mp4", "mp3")
	if err := m.Submit(extra); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull, got %v", err)
	}
	if _, ok := m.Get(extra.ID); ok {
		t.Error("a rejected job must not stay registered")
	}
}

func TestDeleteStopsRunningJob(t *testing.T) {
	needFFmpeg(t)
	m := testManager(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = m.Start(ctx)

	src := filepath.Join(t.TempDir(), "long.mp4")
	makeVideo(t, src, "30")
	j := newJob(t, m, "mp4", "webm", src)
	_ = m.Submit(j)
	waitFor(t, m, j.ID, StatusRunning)
	time.Sleep(500 * time.Millisecond) // let ffmpeg really get going

	m.Delete(j.ID)
	if _, ok := m.Get(j.ID); ok {
		t.Error("job should be gone")
	}

	// the worker must be free again: a second job has to be picked up
	quick := filepath.Join(t.TempDir(), "quick.mp4")
	makeVideo(t, quick, "1")
	j2 := newJob(t, m, "mp4", "mp3", quick)
	_ = m.Submit(j2)
	waitFor(t, m, j2.ID, StatusDone)

	if _, err := os.Stat(m.Dir(j.ID)); err == nil {
		t.Error("deleted job left files behind (even after ffmpeg died)")
	}
}

func TestDeleteQueuedAndUnknown(t *testing.T) {
	m := testManager(t, 1)
	j := newJob(t, m, "mp4", "mp3")
	_ = m.Submit(j)
	m.Delete(j.ID)
	m.Delete("nope") // no panic, no fuss
	if _, err := os.Stat(m.Dir(j.ID)); err == nil {
		t.Error("files of a deleted queued job are still there")
	}
}

func TestStartSweepsOnlyJobFolders(t *testing.T) {
	m := testManager(t, 1)
	leftover := m.Dir(NewID())
	_ = os.MkdirAll(leftover, 0o755)
	keep := filepath.Join(m.cfg.DataDir, "important-stuff")
	_ = os.MkdirAll(keep, 0o755)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = m.Start(ctx)

	if _, err := os.Stat(leftover); err == nil {
		t.Error("leftover job folder survived the startup sweep")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("the sweep deleted something that isn't ours")
	}
}
