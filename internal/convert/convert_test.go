package convert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"convertea/internal/formats"
)

// these tests drive the real tools, no mocks. missing ffmpeg = skipped, not failed

func needTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not in PATH", tool)
		}
	}
}

func ffmpeg(t *testing.T, args ...string) {
	t.Helper()
	out, err := exec.Command("ffmpeg", append([]string{"-v", "error", "-y"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("making a fixture failed: %v\n%s", err, out)
	}
}

// builds one tiny real file for every input format we claim to support
func fixtures(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	p := func(name string) string { return filepath.Join(dir, name) }

	vid := []string{"-f", "lavfi", "-i", "testsrc=duration=2:size=160x120:rate=15"}
	snd := []string{"-f", "lavfi", "-i", "sine=frequency=440:duration=2"}
	still := []string{"-f", "lavfi", "-i", "testsrc=size=101x77", "-frames:v", "1"}

	ffmpeg(t, append(append(append([]string{}, vid...), snd...), "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", p("f.mp4"))...)
	ffmpeg(t, append(append(append([]string{}, vid...), snd...), "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", p("f.mov"))...)
	ffmpeg(t, append(append(append([]string{}, vid...), snd...), "-c:v", "mpeg4", "-c:a", "libmp3lame", "-shortest", p("f.avi"))...)
	// odd dimensions on purpose, mp4 can't take those
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc=duration=2:size=161x121:rate=15", "-f", "lavfi", "-i", "sine=duration=2",
		"-c:v", "libvpx-vp9", "-deadline", "realtime", "-c:a", "libopus", "-shortest", p("f.webm"))
	// 5.1 audio on purpose, lame can't take that
	ffmpeg(t, append(append(append([]string{}, vid...), snd...), "-af", "aformat=channel_layouts=5.1", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", p("f.mkv"))...)

	ffmpeg(t, append(append([]string{}, snd...), "-c:a", "libmp3lame", p("f.mp3"))...)
	ffmpeg(t, append(append([]string{}, snd...), p("f.wav"))...)
	ffmpeg(t, append(append([]string{}, snd...), "-c:a", "libvorbis", p("f.ogg"))...)
	ffmpeg(t, append(append([]string{}, snd...), "-c:a", "flac", p("f.flac"))...)
	ffmpeg(t, append(append([]string{}, snd...), "-c:a", "aac", "-f", "adts", p("f.aac"))...)
	ffmpeg(t, append(append([]string{}, snd...), "-c:a", "aac", p("f.m4a"))...)

	ffmpeg(t, append(append([]string{}, still...), "-vf", "format=rgba,colorchannelmixer=aa=0.5", p("f.png"))...)
	for _, ext := range []string{"jpg", "webp", "bmp", "tiff"} {
		ffmpeg(t, append(append([]string{}, still...), p("f."+ext))...)
	}
	data, _ := os.ReadFile(p("f.jpg"))
	_ = os.WriteFile(p("f.jpeg"), data, 0o600)
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc=duration=2:size=161x121:rate=10", p("f.gif"))

	_ = os.WriteFile(p("f.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="48"><rect width="64" height="48" fill="teal"/></svg>`), 0o600)
	if _, err := exec.LookPath("heif-enc"); err == nil {
		if out, err := exec.Command("heif-enc", p("f.jpg"), "-o", p("f.heic")).CombinedOutput(); err != nil {
			t.Logf("heif-enc failed, no heic fixture: %v %s", err, out)
		}
	}

	files := map[string]string{}
	for in := range formats.All() {
		if _, err := os.Stat(p("f." + in)); err == nil {
			files[in] = p("f." + in)
		}
	}
	return files
}

type probed struct {
	Streams []struct {
		CodecName string `json:"codec_name"`
		CodecType string `json:"codec_type"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
	} `json:"streams"`
}

func ffprobe(t *testing.T, path string) probed {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,codec_type,width,height", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("output isn't a readable media file: %v", err)
	}
	var p probed
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// the codec each target is supposed to contain
var wantCodec = map[string]string{
	"mp4": "h264", "mov": "h264", "webm": "vp9", "avi": "mpeg4",
	"mp3": "mp3", "wav": "pcm_s16le", "ogg": "vorbis", "flac": "flac", "aac": "aac", "m4a": "aac",
	"png": "png", "jpg": "mjpeg", "webp": "webp", "gif": "gif", "bmp": "bmp", "tiff": "tiff",
}

// every single pair in the formats table has to produce a real file
func TestEveryPair(t *testing.T) {
	needTools(t)
	files := fixtures(t)

	for in, targets := range formats.All() {
		src, ok := files[in]
		if !ok {
			t.Logf("no fixture for .%s, skipping its pairs", in)
			continue
		}
		for _, out := range targets {
			t.Run(in+"_to_"+out, func(t *testing.T) {
				if testing.Short() && (out == "webm" || in == "webm") {
					t.Skip("vp9 is slow")
				}
				dir := t.TempDir()
				// same naming the jobs package uses
				inPath := filepath.Join(dir, "input."+in)
				data, _ := os.ReadFile(src)
				_ = os.WriteFile(inPath, data, 0o600)
				outPath := filepath.Join(dir, "output."+out)

				if err := Run(context.Background(), inPath, outPath, nil); err != nil {
					t.Fatalf("convert failed: %v", err)
				}
				if _, err := os.Stat(outPath + ".part"); err == nil {
					t.Error(".part file was left behind")
				}

				p := ffprobe(t, outPath)
				found := false
				for _, s := range p.Streams {
					if s.CodecName == wantCodec[out] {
						found = true
					}
					if (out == "mp4" || out == "mov") && s.CodecType == "video" && (s.Width%2 != 0 || s.Height%2 != 0) {
						t.Errorf("odd dimensions %dx%d", s.Width, s.Height)
					}
				}
				if !found {
					t.Errorf("no %s stream in the output: %+v", wantCodec[out], p.Streams)
				}

				// clips keep their sound
				if kinds[in] == video && (out == "mp4" || out == "mov" || out == "webm" || out == "avi") {
					hasAudio := false
					for _, s := range p.Streams {
						hasAudio = hasAudio || s.CodecType == "audio"
					}
					if !hasAudio {
						t.Error("the audio track went missing")
					}
				}
			})
		}
	}
}

func TestGifToWebpStaysAnimated(t *testing.T) {
	needTools(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "input.gif")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc=duration=1:size=64x64:rate=10", in)
	out := filepath.Join(dir, "output.webp")
	if err := Run(context.Background(), in, out, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	if !bytes.Contains(data, []byte("ANIM")) {
		t.Error("expected an animated webp")
	}
}

func TestTransparencyBecomesWhiteInJpg(t *testing.T) {
	needTools(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "input.png")
	ffmpeg(t, "-f", "lavfi", "-i", "color=c=black@0:s=64x64:d=1,format=rgba", "-frames:v", "1", in)
	out := filepath.Join(dir, "output.jpg")
	if err := Run(context.Background(), in, out, nil); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(out)
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := img.At(10, 10).RGBA()
	if r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
		t.Errorf("expected white, got %d %d %d", r>>8, g>>8, b>>8)
	}
}

func TestProgressAndCancel(t *testing.T) {
	needTools(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "input.mp4")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc=duration=20:size=320x240:rate=25", "-f", "lavfi", "-i", "sine=duration=20",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-preset", "ultrafast", in)

	t.Run("progress", func(t *testing.T) {
		var mu sync.Mutex
		var seen []int
		out := filepath.Join(dir, "p.webm")
		err := Run(context.Background(), in, out, func(p int) {
			mu.Lock()
			seen = append(seen, p)
			mu.Unlock()
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(seen) < 3 || seen[len(seen)-1] != 100 {
			t.Fatalf("expected a few updates ending in 100, got %v", seen)
		}
		for i := 1; i < len(seen); i++ {
			if seen[i] < seen[i-1] {
				t.Fatalf("progress went backwards: %v", seen)
			}
		}
	})

	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		out := filepath.Join(dir, "c.webm")
		done := make(chan error, 1)
		go func() { done <- Run(ctx, in, out, nil) }()
		time.Sleep(400 * time.Millisecond)
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("ffmpeg didn't stop")
		}
		for _, name := range []string{"c.webm", "c.webm.part"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				t.Errorf("%s should not exist", name)
			}
		}
	})
}

func TestFriendlyErrors(t *testing.T) {
	needTools(t)
	dir := t.TempDir()

	// no sound -> mp3
	silent := filepath.Join(dir, "input.mp4")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc=duration=1:size=64x64", "-pix_fmt", "yuv420p", silent)
	err := Run(context.Background(), silent, filepath.Join(dir, "a.mp3"), nil)
	if err == nil || !strings.Contains(err.Error(), "no audio") {
		t.Errorf("expected a no audio error, got %v", err)
	}

	// garbage pretending to be a video, and no path may leak into the message
	fake := filepath.Join(dir, "fake", "input.mov")
	_ = os.MkdirAll(filepath.Dir(fake), 0o755)
	_ = os.WriteFile(fake, []byte("definitely not a movie"), 0o600)
	err = Run(context.Background(), fake, filepath.Join(dir, "fake", "output.mp4"), nil)
	if err == nil || !strings.Contains(err.Error(), "couldn't read") {
		t.Fatalf("expected a readable error, got %v", err)
	}
	if strings.Contains(err.Error(), dir) {
		t.Errorf("error leaks the server path: %v", err)
	}

	// pair that doesn't exist
	if err := Run(context.Background(), silent, filepath.Join(dir, "x.svg"), nil); err == nil {
		t.Error("mp4 -> svg should be refused")
	}
}
