package convert

import "strconv"

// what the recipe for one output format needs to know
type source struct {
	in       string // normalized input extension ("jpeg" is already "jpg")
	channels int    // audio channels of the first audio stream, 0 if none
}

// recipe = the ffmpeg args that sit between "-i input" and the output path
type recipe struct {
	muxer string // -f value. required, because outputs end in .part and ffmpeg can't guess from that
	args  []string
}

// output extension -> how to make it. adding a format = one entry here
// (plus the row in formats.go). the func gets the input so it can adapt,
// that's how gif manages to be two different things
var recipes = map[string]func(s source) recipe{
	// ---- video ----
	"mp4": func(s source) recipe { return h264("mp4", s) },
	"mov": func(s source) recipe { return h264("mov", s) },
	"webm": func(s source) recipe {
		return recipe{"webm", cat(
			videoMaps, vf(s, ""),
			// vp9 + opus, x264/aac inside a webm just errors out
			// -b:v 0 + crf = constant quality. row-mt + cpu-used 4 keep it from crawling
			[]string{"-c:v", "libvpx-vp9", "-crf", "32", "-b:v", "0", "-row-mt", "1",
				"-deadline", "good", "-cpu-used", "4", "-pix_fmt", "yuv420p",
				"-c:a", "libopus", "-b:a", "128k"},
			stereo(s),
		)}
	},
	"avi": func(s source) recipe {
		return recipe{"avi", cat(
			videoMaps, vf(s, even),
			// avi is old, so old codecs: mpeg4 + mp3 plays everywhere
			[]string{"-c:v", "mpeg4", "-q:v", "4", "-vtag", "xvid", "-pix_fmt", "yuv420p",
				"-c:a", "libmp3lame", "-q:a", "4"},
			stereo(s),
		)}
	},

	// ---- audio (always -vn: drops the video of a clip, or the cover art of an mp3) ----
	"mp3":  func(s source) recipe { return audioOut("mp3", s, "-c:a", "libmp3lame", "-q:a", "2") },
	"wav":  func(s source) recipe { return audioOut("wav", s, "-c:a", "pcm_s16le") },
	"ogg":  func(s source) recipe { return audioOut("ogg", s, "-c:a", "libvorbis", "-q:a", "5") },
	"flac": func(s source) recipe { return audioOut("flac", s, "-c:a", "flac") },
	"aac":  func(s source) recipe { return audioOut("adts", s, "-c:a", "aac", "-b:a", "192k") },
	"m4a": func(s source) recipe {
		return audioOut("ipod", s, "-c:a", "aac", "-b:a", "192k", "-movflags", "+faststart")
	},

	// ---- image ----
	"png": func(s source) recipe { return still("-c:v", "png") },
	"jpg": func(s source) recipe {
		// jpg has no transparency, so paint white behind the picture first.
		// -q:v 2 is near visually lossless
		return recipe{"image2", cat(stillArgs, []string{"-vf", flatten + ",format=yuvj420p", "-c:v", "mjpeg", "-q:v", "2"})}
	},
	"bmp":  func(s source) recipe { return still("-c:v", "bmp") },
	"tiff": func(s source) recipe { return still("-c:v", "tiff", "-compression_algo", "deflate") },
	"webp": func(s source) recipe {
		if s.in == "gif" {
			// the one place where a gif stays a gif: animated in, animated out
			return recipe{"webp", cat(videoMap, []string{"-c:v", "libwebp_anim", "-loop", "0", "-quality", "75"})}
		}
		return recipe{"webp", cat(videoMap, []string{"-frames:v", "1", "-c:v", "libwebp", "-quality", "80"})}
	},
	"gif": func(s source) recipe {
		if kinds[s.in] == video {
			// clip -> gif: 15 fps, 480px wide at most (never upscale), then palettegen +
			// paletteuse, without a palette it looks like soup
			return recipe{"gif", cat(videoMap, []string{"-an", "-loop", "0", "-vf",
				"fps=15,scale='min(480,iw)':-1:flags=lanczos," + palette})}
		}
		// a picture -> gif, one frame
		return recipe{"gif", cat(videoMap, []string{"-frames:v", "1", "-vf", palette})}
	},
}

// ---- building blocks ----

// first video stream, plus the first audio stream if there is one (the "?").
// explicit maps keep subtitles, data tracks and extra streams out of the result
var (
	videoMap  = []string{"-map", "0:v:0"}
	videoMaps = cat(videoMap, []string{"-map", "0:a:0?"})
)

// "one picture, written to a single file". -update 1 tells the image muxer
// that the file name isn't a numbered sequence
var stillArgs = []string{"-map", "0:v:0", "-frames:v", "1", "-update", "1"}

// players get grumpy about odd dimensions with yuv420p
const even = "scale=trunc(iw/2)*2:trunc(ih/2)*2"

// white behind transparent pixels: split the frame, paint one copy white, put
// the original back on top
const flatten = "split[fl_a][fl_b];[fl_a]drawbox=c=white:t=fill[fl_c];[fl_c][fl_b]overlay=format=auto"

// a good 256 color palette for the whole clip, then use it
const palette = "split[pl_a][pl_b];[pl_a]palettegen[pl_p];[pl_b][pl_p]paletteuse"

func h264(muxer string, s source) recipe {
	return recipe{muxer, cat(
		videoMaps, vf(s, even),
		[]string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p",
			"-c:a", "aac", "-b:a", "160k", "-movflags", "+faststart"},
	)}
}

func audioOut(muxer string, s source, codec ...string) recipe {
	a := cat([]string{"-vn", "-map", "0:a:0"}, codec)
	// lame and opus choke on 5.1 / 7.1 (mkv movies...), fold those to stereo
	if muxer == "mp3" {
		a = cat(a, stereo(s))
	}
	return recipe{muxer, a}
}

// a single picture, the image muxer takes care of the container
func still(codec ...string) recipe {
	return recipe{"image2", cat(stillArgs, codec)}
}

// the -vf for video targets. gifs can have transparency, which a video can't
// show, so they get flattened first. sizeFilter is "" when nothing is needed
func vf(s source, sizeFilter string) []string {
	f := sizeFilter
	if s.in == "gif" {
		if f != "" {
			f = flatten + "," + f
		} else {
			f = flatten
		}
	}
	if f == "" {
		return nil
	}
	return []string{"-vf", f}
}

func stereo(s source) []string {
	if s.channels > 2 {
		return []string{"-ac", strconv.Itoa(2)}
	}
	return nil
}

// cat glues arg lists together without ever touching the originals
func cat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
