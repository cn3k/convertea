# converTea

a small, self-hostable file converter. drop a file in, pick a format, get a converted file back. your files never leave your own server.

the backend is a single Go binary (standard library only) that drives `ffmpeg`. the frontend is a React + TypeScript app that gets embedded into that binary, so the whole thing ships as one file or one Docker container.

## Preview
![preview](preview/preview.png)

## Features

- video, audio and image conversion (see [supported formats](#supported-formats))
- drag and drop UI with live progress
- no accounts and no database, jobs live in memory
- uploads and results are deleted automatically after 30min
- one static binary, or one small Docker image
- configured entirely through environment variables
- zero third-party Go dependencies

## Quick start

### Docker (recommended)

```bash
git clone https://github.com/cn3k/convertea.git
cd convertea
docker compose up -d --build
```

Then open <http://localhost:8080>.

to change the settings, copy `.env.example` to `.env` and edit it, compose picks it up automatically.

### From source

you need Go 1.22+, Node 20+ and `ffmpeg` (with `ffprobe`) in your `PATH`. svg needs `rsvg-convert` and heic needs `imagemagick` with heic support, everything else works without them (the Docker image has all of it).

```bash
make build
./bin/convertea
```

## Configuration

everything is an environment variable. all of them are optional.

| Variable | Default | What it does |
|---|---|---|
| `PORT` | `8080` | port the server listens on (binary only, with compose use `HOST_PORT`) |
| `DATA_DIR` | `<system temp>/convertea` | where uploads and results are stored. Docker uses `/data` |
| `MAX_UPLOAD_MB` | `500` | biggest file a user can upload (MB) |
| `FILE_TTL_MINUTES` | `30` | how long files are kept before being deleted |
| `MAX_CONCURRENT_JOBS` | `2` | how many conversions run at the same time. `ffmpeg` is hungry, size this to your CPU |

### [!] A note on security

converTea has **no authentication and no rate limiting**. that's fine on a home network, but if you expose it to the internet, users could abuse it - putting an authentication layer in front of it should do the job.

## Supported formats

| Type | From | To |
|---|---|---|
| Video | `.mp4` | `.mp3`, `.gif`, `.webm`, `.avi`, `.mov` |
|  | `.webm` | `.mp4`, `.mp3`, `.gif` |
|  | `.avi` | `.mp4`, `.mp3`, `.webm` |
|  | `.mov` | `.mp4`, `.mp3`, `.webm` |
|  | `.mkv` | `.mp4`, `.mp3`, `.webm` |
| Audio | `.mp3` | `.wav`, `.ogg`, `.flac`, `.aac`, `.m4a` |
|  | `.wav` | `.mp3`, `.ogg`, `.flac`, `.aac`, `.m4a` |
|  | `.ogg` | `.mp3`, `.wav`, `.flac` |
|  | `.flac` | `.mp3`, `.wav`, `.ogg`, `.aac` |
|  | `.aac` | `.mp3`, `.wav`, `.ogg`, `.flac` |
|  | `.m4a` | `.mp3`, `.wav`, `.ogg`, `.flac` |
| Image | `.png` | `.jpg`, `.webp`, `.gif`, `.bmp`, `.tiff` |
|  | `.jpg` / `.jpeg` | `.png`, `.webp`, `.gif`, `.bmp`, `.tiff` |
|  | `.webp` | `.png`, `.jpg`, `.gif`, `.bmp` |
|  | `.gif` | `.mp4`, `.webm`, `.png`, `.webp` |
|  | `.bmp` | `.png`, `.jpg`, `.webp` |
|  | `.tiff` | `.png`, `.jpg`, `.webp` |
|  | `.svg` | `.png`, `.jpg` |
|  | `.heic` | `.png`, `.jpg`, `.webp` |

the table lives in [`internal/formats/formats.go`](internal/formats/formats.go) and the UI reads it from `GET /api/formats`, so that file is the single source of truth.

## Development

```bash
make dev-api    # Go backend on :8080
make dev-web    # Vite on :5173, proxies /api to the backend
```

## License

[MIT](LICENSE).
