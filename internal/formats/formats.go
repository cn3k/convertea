// package formats is the single source of truth for "what can turn into what".
// the frontend reads this through GET /api/formats, so you only edit it here.
package formats

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
)

// input extension -> output extensions.
// adding a format = add it here AND teach internal/convert how to do it.
var conversions = map[string][]string{
	// video
	"mp4":  {"mp3", "gif", "webm", "avi", "mov"},
	"webm": {"mp4", "mp3", "gif"},
	"avi":  {"mp4", "mp3", "webm"},
	"mov":  {"mp4", "mp3", "webm"},
	"mkv":  {"mp4", "mp3", "webm"},

	// audio
	"mp3":  {"wav", "ogg", "flac", "aac", "m4a"},
	"wav":  {"mp3", "ogg", "flac", "aac", "m4a"},
	"ogg":  {"mp3", "wav", "flac"},
	"flac": {"mp3", "wav", "ogg", "aac"},
	"aac":  {"mp3", "wav", "ogg", "flac"},
	"m4a":  {"mp3", "wav", "ogg", "flac"},

	// image
	// heads up: gif is both an image AND a video-ish thing, it needs its own
	// code path in convert (the old js version choked on exactly this)
	"png":  {"jpg", "webp", "gif", "bmp", "tiff"},
	"jpg":  {"png", "webp", "gif", "bmp", "tiff"},
	"jpeg": {"png", "webp", "gif", "bmp", "tiff"},
	"webp": {"png", "jpg", "gif", "bmp"},
	"gif":  {"mp4", "webm", "png", "webp"},
	"bmp":  {"png", "jpg", "webp"},
	"tiff": {"png", "jpg", "webp"},
	"svg":  {"png", "jpg"},
	"heic": {"png", "jpg", "webp"},
}

// All returns a copy so nobody can mutate the table by accident.
func All() map[string][]string {
	out := make(map[string][]string, len(conversions))
	for in, targets := range conversions {
		out[in] = slices.Clone(targets)
	}
	return out
}

// Ext pulls a clean extension out of a filename: "Holiday.MP4" -> "mp4"
func Ext(filename string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
}

// Normalize cleans up a user supplied extension. "jpeg" is just "jpg" to us.
func Normalize(ext string) string {
	ext = strings.ToLower(strings.TrimPrefix(ext, "."))
	if ext == "jpeg" {
		return "jpg"
	}
	return ext
}

// CanConvert is the gatekeeper, call it before touching ffmpeg with anything.
func CanConvert(in, out string) bool {
	return slices.Contains(conversions[strings.ToLower(in)], Normalize(out))
}

// CanRead says whether we accept this extension as an input at all.
func CanRead(ext string) bool {
	_, ok := conversions[strings.ToLower(ext)]
	return ok
}

// mimes is only for the download header. go's built in table is tiny and
// alpine ships no mime.types, so mp3 & friends would come out as octet-stream
var mimes = map[string]string{
	"mp4": "video/mp4", "webm": "video/webm", "avi": "video/x-msvideo", "mov": "video/quicktime",
	"mp3": "audio/mpeg", "wav": "audio/wav", "ogg": "audio/ogg", "flac": "audio/flac",
	"aac": "audio/aac", "m4a": "audio/mp4",
	"png": "image/png", "jpg": "image/jpeg", "gif": "image/gif", "webp": "image/webp",
	"bmp": "image/bmp", "tiff": "image/tiff",
}

// MIME gives the content type for an output extension.
func MIME(ext string) string {
	if m, ok := mimes[Normalize(ext)]; ok {
		return m
	}
	return "application/octet-stream"
}

// SniffLen is how many bytes of a file Sniff wants to look at.
const SniffLen = 4096

// Sniff checks the first bytes of a file against what its extension claims.
// extensions lie, and ffmpeg happily probes whatever you feed it (a fake .mp4
// that is really a playlist is a classic way to make it fetch things), so we
// only let real looking files through.
func Sniff(ext string, head []byte) bool {
	switch Normalize(ext) {
	case "mp4", "mov", "m4a":
		return isoBMFF(head, nil)
	case "heic":
		return isoBMFF(head, [][]byte{
			[]byte("heic"), []byte("heix"), []byte("heim"), []byte("heis"),
			[]byte("hevc"), []byte("hevx"), []byte("hevm"), []byte("hevs"),
			[]byte("mif1"), []byte("msf1"),
		})
	case "webm", "mkv":
		return bytes.HasPrefix(head, []byte{0x1A, 0x45, 0xDF, 0xA3})
	case "avi":
		return riff(head, "AVI ")
	case "wav":
		return riff(head, "WAVE") || (bytes.HasPrefix(head, []byte("RF64")) && len(head) >= 12 && string(head[8:12]) == "WAVE")
	case "webp":
		return riff(head, "WEBP")
	case "mp3":
		// id3 tag, or straight into an mpeg frame (11 bits of sync)
		return bytes.HasPrefix(head, []byte("ID3")) || (len(head) >= 2 && head[0] == 0xFF && head[1]&0xE0 == 0xE0)
	case "aac":
		return bytes.HasPrefix(head, []byte("ID3")) || bytes.HasPrefix(head, []byte("ADIF")) ||
			(len(head) >= 2 && head[0] == 0xFF && head[1]&0xF6 == 0xF0) // adts sync
	case "ogg":
		return bytes.HasPrefix(head, []byte("OggS"))
	case "flac":
		return bytes.HasPrefix(head, []byte("fLaC")) || bytes.HasPrefix(head, []byte("ID3"))
	case "png":
		return bytes.HasPrefix(head, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})
	case "jpg":
		return bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF})
	case "gif":
		return bytes.HasPrefix(head, []byte("GIF87a")) || bytes.HasPrefix(head, []byte("GIF89a"))
	case "bmp":
		return bytes.HasPrefix(head, []byte("BM"))
	case "tiff":
		return bytes.HasPrefix(head, []byte{'I', 'I', 0x2A, 0x00}) || bytes.HasPrefix(head, []byte{'M', 'M', 0x00, 0x2A})
	case "svg":
		// text, so look for the root tag somewhere in the first chunk
		return bytes.Contains(bytes.ToLower(head), []byte("<svg"))
	}
	return false
}

// riff: "RIFF" + 4 size bytes + a form type, shared by avi / wav / webp
func riff(head []byte, form string) bool {
	return len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == form
}

// isoBMFF covers mp4 / mov / m4a / heic: 4 size bytes, then a box name.
// brands (if given) restricts the major brand, that's how heic is told apart from mp4
func isoBMFF(head []byte, brands [][]byte) bool {
	if len(head) < 12 {
		return false
	}
	switch string(head[4:8]) {
	case "ftyp":
		if brands == nil {
			return true
		}
		return slices.ContainsFunc(brands, func(b []byte) bool { return bytes.Equal(head[8:12], b) })
	case "moov", "mdat", "free", "wide", "skip":
		// old quicktime files can start without ftyp
		return brands == nil
	}
	return false
}
