.PHONY: up up-deps down logs build build-web build-go run dev seed test bench lint clean tidy

BINARY := bin/tersewire

up:
	docker compose up -d

up-deps:
	docker compose up -d postgres redis

down:
	docker compose down

logs:
	docker compose logs -f

tidy:
	go mod tidy

build-web:
	cd web && pnpm install && pnpm run build

build-go:
	@mkdir -p bin
	CGO_ENABLED=0 go build -tags embedweb -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/tersewire

build: build-web build-go

run: build
	./$(BINARY)

dev:
	go run ./cmd/tersewire

seed:
	go run ./cmd/seed

test:
	go test -race -count=1 ./...

bench:
	go test -race -bench=. -benchmem ./internal/snowflake/...

lint:
	go vet ./...
	cd web && pnpm run typecheck

clean:
	rm -rf bin web/dist data/media
