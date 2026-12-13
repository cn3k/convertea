// package convert is where ffmpeg (and friends) get called. it's the heart of
// the project: Run is the only door in, everything else is the machinery behind it.
package convert

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"convertea/internal/formats"
)

// kind is the broad "what is this thing" bucket. it decides which streams a
// file needs to have, and (together with the target) which recipe gets used.
type kind int

const (
	video kind = iota
	audio
	image
)

// every extension we know, by kind. gif is filed under image, but it is also
// the odd one out: whether it acts like a picture or like a video depends on
// the target, so the recipes in presets.go decide per (in, out) pair
var kinds = map[string]kind{
	"mp4": video, "webm": video, "avi": video, "mov": video, "mkv": video,
	"mp3": audio, "wav": audio, "ogg": audio, "flac": audio, "aac": audio, "m4a": audio,
	"png": image, "jpg": image, "webp": image, "gif": image, "bmp": image,
	"tiff": image, "svg": image, "heic": image,
}

// formats ffmpeg can't read, they first get turned into a png and the normal
// image path takes it from there. each one gets (src, dst) as file names inside dir
var decoders = map[string]struct {
	tool string
	args func(src, dst string) []string
}{
	// rsvg only reads files from the svg's own folder by default, and that
	// folder is the job's private one, so an evil svg can't reach anything else
	"svg": {"rsvg-convert", func(src, dst string) []string {
		return []string{"--format=png", "--output", dst, src}
	}},
	// "heic:" / "png:" pin the format so imagemagick never guesses from content.
	// [0] = first image only (heic files can hold several), -auto-orient because
	// phones store photos sideways + a rotation flag
	"heic": {"magick", func(src, dst string) []string {
		return []string{"heic:" + src + "[0]", "-auto-orient", "png:" + dst}
	}},
}

// Run converts the file at inPath into outPath.
// onProgress gets called with 0-100 while it works (can be called a lot, keep it cheap).
// the formats come from the file extensions, so inPath / outPath must end in the
// real ones (the jobs code names them input.<ext> and output.<ext>).
// cancelling ctx kills whatever is running and returns ctx's error.
func Run(ctx context.Context, inPath, outPath string, onProgress func(percent int)) error {
	if onProgress == nil {
		onProgress = func(int) {}
	}

	in := formats.Normalize(formats.Ext(inPath))
	out := formats.Normalize(formats.Ext(outPath))
	if !formats.CanConvert(in, out) {
		return fmt.Errorf("can't convert .%s to .%s", in, out)
	}

	// absolute paths, so changing working directory for a tool can't break anything
	inPath, err := filepath.Abs(inPath)
	if err != nil {
		return err
	}
	outPath, err = filepath.Abs(outPath)
	if err != nil {
		return err
	}

	// we always write to .part and rename at the very end, a half written
	// file must never look like a finished one. (after a rename this is a no-op)
	part := outPath + ".part"
	defer os.Remove(part)

	onProgress(0)
	src := inPath

	if dec, ok := decoders[in]; ok {
		tmp := outPath + ".src.png"
		defer os.Remove(tmp)

		if err := runPlain(ctx, dec.tool, filepath.Dir(inPath), dec.args(filepath.Base(inPath), filepath.Base(tmp)), "."+in); err != nil {
			return err
		}

		// png out? that's already the result, nothing left for ffmpeg to do
		if out == "png" {
			if err := os.Rename(tmp, part); err != nil {
				return err
			}
			return finish(part, outPath, onProgress)
		}
		src, in = tmp, "png"
	}

	if err := runFFmpeg(ctx, src, part, in, out, onProgress); err != nil {
		return err
	}
	return finish(part, outPath, onProgress)
}

// finish does the .part -> real name swap, plus a sanity check on the way
func finish(part, outPath string, onProgress func(int)) error {
	info, err := os.Stat(part)
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return errors.New("the conversion produced an empty file")
	}
	if err := os.Rename(part, outPath); err != nil {
		return err
	}
	onProgress(100)
	return nil
}

// MissingTools lists the external programs that aren't in PATH. required ones
// break everything, optional ones only break svg / heic.
func MissingTools() (required, optional []string) {
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			required = append(required, name)
		}
	}
	if _, err := exec.LookPath("rsvg-convert"); err != nil {
		optional = append(optional, "rsvg-convert (svg)")
	}
	if _, err := lookMagick(); err != nil {
		optional = append(optional, "imagemagick (heic)")
	}
	return required, optional
}

// imagemagick 7 calls itself "magick", 6 only has "convert"
func lookMagick() (string, error) {
	if p, err := exec.LookPath("magick"); err == nil {
		return p, nil
	}
	return exec.LookPath("convert")
}
