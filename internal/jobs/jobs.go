// package jobs keeps track of conversions: who's queued, who's running, who's done.
// everything lives in memory on purpose. restart = jobs gone, and the janitor
// wipes the leftover files. no database for a converter, that'd be silly.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"convertea/internal/config"
	"convertea/internal/convert"
)

type Status string

const (
	StatusQueued  Status = "queued"
	StatusRunning Status = "running"
	StatusDone    Status = "done"
	StatusFailed  Status = "failed"
)

// Job is what the frontend sees (json tags) plus some private bookkeeping.
type Job struct {
	ID       string `json:"id"`
	Status   Status `json:"status"`
	Progress int    `json:"progress"`           // 0-100, only meaningful while running
	Filename string `json:"filename,omitempty"` // download name, set when done
	Size     int64  `json:"size,omitempty"`     // bytes, set when done
	Error    string `json:"error,omitempty"`    // set when failed

	// server side only, never sent to the client
	InputPath    string    `json:"-"`
	OutputPath   string    `json:"-"`
	TargetFormat string    `json:"-"`
	SourceName   string    `json:"-"` // the upload's name without extension, becomes the download name
	CreatedAt    time.Time `json:"-"`
	ExpiresAt    time.Time `json:"-"`
}

// how many jobs can wait for a free worker. past that, Submit says no
const queueSize = 32

// how often the janitor looks for expired jobs
const janitorEvery = time.Minute

// ErrQueueFull is what Submit answers when the waiting room is full.
var ErrQueueFull = errors.New("the queue is full")

// a job's own context, so DELETE can stop exactly one conversion
type live struct {
	ctx    context.Context
	cancel context.CancelFunc
}

type Manager struct {
	cfg   config.Config
	mu    sync.RWMutex
	jobs  map[string]*Job
	lives map[string]live
	queue chan string     // ids waiting for a worker
	root  context.Context // set by Start, every job context hangs off it
}

func NewManager(cfg config.Config) *Manager {
	return &Manager{
		cfg:   cfg,
		jobs:  make(map[string]*Job),
		lives: make(map[string]live),
		queue: make(chan string, queueSize),
		root:  context.Background(),
	}
}

// Dir is the private folder of a job, everything it owns lives in there.
func (m *Manager) Dir(id string) string {
	return filepath.Join(m.cfg.DataDir, id)
}

// NewID gives a random unguessable id. the id is the only "auth" on a download
// link, so no counters and no uuid v1 please.
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Start prepares the data dir and boots the workers + janitor.
// returns when setup is done, background stuff stops when ctx is cancelled.
func (m *Manager) Start(ctx context.Context) error {
	if err := os.MkdirAll(m.cfg.DataDir, 0o755); err != nil {
		return err
	}
	m.root = ctx

	// jobs live in memory, so anything on disk right now is left over from a
	// crash / restart and nobody can ever download it
	m.sweepOrphans()

	for range m.cfg.MaxConcurrentJobs {
		go m.worker(ctx)
	}
	go m.janitor(ctx)
	return nil
}

// only touches folders named like our job ids (32 hex chars). DATA_DIR is meant
// to be throwaway, but if someone points it at something real we still don't wipe it
func (m *Manager) sweepOrphans() {
	entries, err := os.ReadDir(m.cfg.DataDir)
	if err != nil {
		slog.Warn("could not scan the data dir", "err", err)
		return
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() && looksLikeID(e.Name()) {
			if err := os.RemoveAll(filepath.Join(m.cfg.DataDir, e.Name())); err == nil {
				removed++
			}
		}
	}
	if removed > 0 {
		slog.Info("cleaned up leftovers from a previous run", "folders", removed)
	}
}

func looksLikeID(name string) bool {
	if len(name) != 32 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

func (m *Manager) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-m.queue:
			m.run(id)
		}
	}
}

// run is one job from "picked up" to "done / failed"
func (m *Manager) run(id string) {
	m.mu.Lock()
	j, ok := m.jobs[id]
	lv := m.lives[id]
	if !ok || lv.ctx.Err() != nil {
		// deleted (or cancelled) while it was waiting in the queue
		m.mu.Unlock()
		return
	}
	j.Status = StatusRunning
	in, out := j.InputPath, j.OutputPath
	m.mu.Unlock()

	err := convert.Run(lv.ctx, in, out, func(p int) { m.setProgress(id, p) })
	m.finish(id, err)
}

// callback for convert.Run, runs a lot so it only ever moves forward
func (m *Manager) setProgress(id string, p int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok && j.Status == StatusRunning && p > j.Progress {
		j.Progress = p
	}
}

func (m *Manager) finish(id string, err error) {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if lv, has := m.lives[id]; has {
		lv.cancel() // frees the context
		delete(m.lives, id)
	}
	if !ok {
		// deleted while running. Delete already removed the files, but ffmpeg
		// might have written one last thing while it was dying
		m.mu.Unlock()
		_ = os.RemoveAll(m.Dir(id))
		return
	}

	// the clock restarts now, a long conversion shouldn't eat the time the
	// user gets to download the result
	j.ExpiresAt = time.Now().Add(m.cfg.FileTTL)

	if err != nil {
		j.Status = StatusFailed
		j.Error = err.Error()
		if errors.Is(err, context.Canceled) {
			j.Error = "cancelled"
		}
		m.mu.Unlock()
		slog.Warn("job failed", "id", id, "err", err)
		// nothing worth keeping
		_ = os.RemoveAll(m.Dir(id))
		return
	}

	j.Status = StatusDone
	j.Progress = 100
	j.Filename = j.SourceName + "." + j.TargetFormat
	if info, statErr := os.Stat(j.OutputPath); statErr == nil {
		j.Size = info.Size()
	}
	in := j.InputPath
	m.mu.Unlock()

	// the upload did its job, free the disk space right away
	_ = os.Remove(in)
}

// the janitor drops jobs once their time is up and deletes their files
func (m *Manager) janitor(ctx context.Context) {
	t := time.NewTicker(janitorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.sweepExpired()
		}
	}
}

func (m *Manager) sweepExpired() {
	now := time.Now()
	var expired []string

	m.mu.RLock()
	for id, j := range m.jobs {
		// running jobs are left alone, their clock restarts when they finish
		if j.Status != StatusRunning && now.After(j.ExpiresAt) {
			expired = append(expired, id)
		}
	}
	m.mu.RUnlock()

	for _, id := range expired {
		m.Delete(id)
	}
	if len(expired) > 0 {
		slog.Info("expired jobs removed", "count", len(expired))
	}
}

// Submit registers the job and puts it in the queue. when the queue is full it
// says ErrQueueFull right away (better a clear "busy, try later" than a hanging
// request), and the job is not kept. the caller still owns the files in that case.
func (m *Manager) Submit(j *Job) error {
	j.Status = StatusQueued
	j.Progress = 0
	m.Add(j)

	ctx, cancel := context.WithCancel(m.root)
	m.mu.Lock()
	m.lives[j.ID] = live{ctx, cancel}
	m.mu.Unlock()

	select {
	case m.queue <- j.ID:
		return nil
	default:
	}

	m.mu.Lock()
	delete(m.jobs, j.ID)
	delete(m.lives, j.ID)
	m.mu.Unlock()
	cancel()
	return ErrQueueFull
}

// Add registers a job. it just stores it, Submit is what also queues it.
func (m *Manager) Add(j *Job) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j.CreatedAt = time.Now()
	j.ExpiresAt = j.CreatedAt.Add(m.cfg.FileTTL)
	m.jobs[j.ID] = j
}

// Get returns a copy so callers can't race with the workers.
func (m *Manager) Get(id string) (Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	j, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return *j, true
}

// Delete forgets a job: stops it if it's running and removes its files.
// unknown ids are fine, it just does nothing.
func (m *Manager) Delete(id string) {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if lv, has := m.lives[id]; has {
		lv.cancel() // kills ffmpeg if it's mid conversion
		delete(m.lives, id)
	}
	delete(m.jobs, id)
	m.mu.Unlock()

	if ok {
		// the folder name comes from the job we stored, never from the request
		_ = os.RemoveAll(m.Dir(j.ID))
	}
}
