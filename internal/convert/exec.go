package convert

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// what we learn from ffprobe before converting
type probeInfo struct {
	duration time.Duration // 0 when unknown (gifs, images...)
	hasVideo bool
	hasAudio bool
	channels int // of the first audio stream
}

// ffprobe once: duration for the progress bar, streams for sanity checks
func probe(ctx context.Context, src, in string) (probeInfo, error) {
	var raw bytes.Buffer
	tail := &tailWriter{}

	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error",
		"-protocol_whitelist", "file",
		"-show_entries", "format=duration:stream=codec_type,channels",
		"-of", "json", "file:"+src)
	cmd.Stdout, cmd.Stderr = &raw, tail
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return probeInfo{}, ctx.Err()
		}
		if errors.Is(err, exec.ErrNotFound) {
			return probeInfo{}, errors.New("ffprobe isn't installed on this server")
		}
		return probeInfo{}, fmt.Errorf("couldn't read that file as .%s (%s)", in, tail.String(filepath.Dir(src)))
	}

	var out struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			CodecType string `json:"codec_type"`
			Channels  int    `json:"channels"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(raw.Bytes(), &out); err != nil {
		return probeInfo{}, errors.New("couldn't make sense of that file")
	}

	var info probeInfo
	// "N/A" fails to parse, which is fine: duration stays 0 = no percentages
	if secs, err := strconv.ParseFloat(out.Format.Duration, 64); err == nil && secs > 0 {
		info.duration = time.Duration(secs * float64(time.Second))
	}
	for _, st := range out.Streams {
		switch st.CodecType {
		case "video":
			info.hasVideo = true
		case "audio":
			if !info.hasAudio {
				info.channels = st.Channels
			}
			info.hasAudio = true
		}
	}
	return info, nil
}

// runFFmpeg does one conversion src -> part, reporting progress as it goes.
// in / out are normalized extensions
func runFFmpeg(ctx context.Context, src, part, in, out string, onProgress func(int)) error {
	info, err := probe(ctx, src, in)
	if err != nil {
		return err
	}

	// audio targets need sound, everything else needs a picture (an image is
	// just a one frame video as far as ffmpeg cares)
	if kinds[out] == audio && !info.hasAudio {
		return errors.New("there's no audio track in that file")
	}
	if kinds[out] != audio && !info.hasVideo {
		return errors.New("there's no video in that file")
	}

	r := recipes[out](source{in: in, channels: info.channels})

	args := cat(
		[]string{"-hide_banner", "-nostdin", "-loglevel", "error", "-y",
			// progress goes to stdout as key=value lines, one block every ~half a second
			"-progress", "pipe:1", "-nostats",
			// local files only, no matter what the input claims to reference
			"-protocol_whitelist", "file",
			"-i", "file:" + src},
		r.args,
		// "file:" keeps a weird path from being read as a protocol or an option
		[]string{"-f", r.muxer, "file:" + part},
	)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.WaitDelay = 3 * time.Second
	tail := &tailWriter{}
	cmd.Stderr = tail
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return errors.New("ffmpeg isn't installed on this server")
		}
		return err
	}

	// out_time_us climbs while it works, so percent = that / total duration.
	// images (and anything without a duration) skip this and jump 0 -> 100
	last := 0
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		v, ok := strings.CutPrefix(sc.Text(), "out_time_us=")
		if !ok || info.duration == 0 {
			continue
		}
		us, err := strconv.ParseInt(v, 10, 64) // "N/A" at the very start, ignored
		if err != nil || us <= 0 {
			continue
		}
		// 99 max, 100 is for when the file is really in place
		p := min(int(float64(us)/float64(info.duration.Microseconds())*100), 99)
		if p > last {
			last = p
			onProgress(p)
		}
	}

	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ffmpeg failed (%s)", tail.String(filepath.Dir(src)))
	}
	return nil
}

// runPlain is for the one-shot helpers (rsvg-convert, imagemagick) that have no progress.
// ext is just for the error message
func runPlain(ctx context.Context, tool, dir string, args []string, ext string) error {
	bin := tool
	if tool == "magick" {
		p, err := lookMagick()
		if err != nil {
			return errors.New("heic conversion needs imagemagick, which isn't installed on this server")
		}
		bin = p
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 3 * time.Second
	tail := &tailWriter{}
	cmd.Stderr = tail

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("%s conversion needs %s, which isn't installed on this server", strings.TrimPrefix(ext, "."), tool)
		}
		return fmt.Errorf("couldn't read that %s file (%s)", strings.TrimPrefix(ext, "."), tail.String(dir))
	}
	return nil
}

// tailWriter keeps the end of whatever is written to it, error output can be huge
// and only the last few lines say what actually went wrong
type tailWriter struct{ buf []byte }

const tailBytes = 2048

func (t *tailWriter) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailBytes {
		t.buf = t.buf[len(t.buf)-tailBytes:]
	}
	return len(p), nil
}

// String gives the last 3 lines, on one line. dir is scrubbed out so errors
// never show server paths to the user
func (t *tailWriter) String(dir string) string {
	text := strings.ReplaceAll(string(t.buf), "file:", "")
	text = strings.ReplaceAll(text, dir+string(filepath.Separator), "")

	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	if len(lines) == 0 {
		return "no details, sorry"
	}
	return strings.Join(lines, "; ")
}
