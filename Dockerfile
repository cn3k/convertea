# three stages: build the react app -> build the go binary (frontend embedded) -> tiny runtime image

# 1) frontend
FROM node:22-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

# 2) backend. no cgo, so the binary is fully static
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/embed.go
COPY --from=web /web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/convertea ./cmd/convertea

# 3) runtime: alpine + ffmpeg, that's it
FROM alpine:3.20
# rsvg-convert does svg, imagemagick (+ its heic plugin) does heic. plain ffmpeg can't read either
RUN apk add --no-cache ffmpeg rsvg-convert imagemagick imagemagick-heic ca-certificates \
 && adduser -D -u 10001 convertea \
 && mkdir -p /data && chown convertea /data

COPY --from=build /out/convertea /usr/local/bin/convertea

USER convertea
ENV PORT=8080 DATA_DIR=/data
EXPOSE 8080

# shell form on purpose so $PORT gets expanded
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- "http://127.0.0.1:${PORT}/healthz" >/dev/null || exit 1

ENTRYPOINT ["convertea"]
