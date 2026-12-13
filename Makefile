# handy shortcuts, nothing magic in here

.PHONY: web build run dev-api dev-web vet docker clean

# builds the react app into web/dist (the go binary embeds that folder)
web:
	cd web && npm ci && npm run build

# one self-contained binary in bin/
build: web
	go build -trimpath -ldflags="-s -w" -o bin/convertea ./cmd/convertea

run: build
	./bin/convertea

# hacking? run these two in separate terminals, the vite dev server proxies /api to the backend
dev-api:
	go run ./cmd/convertea

dev-web:
	cd web && npm install && npm run dev

# paths are spelled out on purpose: `./...` would wander into web/node_modules
vet:
	go vet ./cmd/... ./internal/... ./web

docker:
	docker compose up -d --build

clean:
	rm -rf bin
	find web/dist -mindepth 1 ! -name .gitkeep -delete
