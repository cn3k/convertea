// package config reads everything from env vars. no config files, no flags,
// that way docker / compose / systemd all work the same way.
package config

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type Config struct {
	Port              string        // PORT                 default 7070
	DataDir           string        // DATA_DIR             where uploads + results live (temp stuff only!)
	MaxUploadBytes    int64         // MAX_UPLOAD_MB        per file, default 500
	FileTTL           time.Duration // FILE_TTL_MINUTES     how long files stick around, default 30
	MaxConcurrentJobs int           // MAX_CONCURRENT_JOBS  ffmpeg is hungry, default 2
}

// Load never fails, bad or missing values just fall back to the defaults.
func Load() Config {
	return Config{
		Port:              getenv("PORT", "7070"),
		DataDir:           getenv("DATA_DIR", filepath.Join(os.TempDir(), "convertea")),
		MaxUploadBytes:    int64(getenvInt("MAX_UPLOAD_MB", 500)) * 1024 * 1024,
		FileTTL:           time.Duration(getenvInt("FILE_TTL_MINUTES", 30)) * time.Minute,
		MaxConcurrentJobs: getenvInt("MAX_CONCURRENT_JOBS", 2),
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// only accepts positive ints, anything else -> fallback
func getenvInt(key string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return fallback
}
