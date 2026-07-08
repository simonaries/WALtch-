# WALtch Makefile. Standard targets: build, test, docker-test, docker-test-h2, docker-test-s3.

GO          ?= go
BINARY      := waltch
VERSION     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BUILD_TIME  ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS     := -s -w \
               -X waltch/pkg/version.Version=$(VERSION) \
               -X waltch/pkg/version.BuildCommit=$(VERSION) \
               -X waltch/pkg/version.BuildTime=$(BUILD_TIME)
DOCKER_COMPOSE := docker compose -f tests/docker-compose.yml

.PHONY: all build test vet fmt docker-test docker-test-h2 docker-test-s3 clean install docker-build run-server

all: build

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) .

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

install: build
	install -m 0755 $(BINARY) $(DESTDIR)/usr/local/bin/waltch

# --- Docker integration tests ---

# Bring up the test stack (MySQL, H2, MinIO) and wait for healthchecks.
docker-up:
	$(DOCKER_COMPOSE) up -d
	@echo "Waiting for MySQL to be healthy..."
	@for i in $$(seq 1 60); do \
	  if $(DOCKER_COMPOSE) ps mysql | grep -q "healthy"; then echo "MySQL ready"; break; fi; \
	  sleep 2; \
	done

docker-down:
	$(DOCKER_COMPOSE) down -v

# MySQL E2E: full backup -> verify -> restore to fresh DB, using local storage.
docker-test: build docker-up
	./tests/scripts/e2e-mysql-local.sh

# H2 E2E: full backup -> restore to fresh DB, using local storage.
docker-test-h2: build docker-up
	./tests/scripts/e2e-h2-local.sh

# S3 E2E: full backup to MinIO and verify.
docker-test-s3: build docker-up
	./tests/scripts/e2e-mysql-s3.sh

# Build the runtime Docker image.
docker-build:
	docker build -t waltch:$(VERSION) .

# Convenience: run the monitoring server locally.
run-server: build
	./$(BINARY) server --config config.yaml --address :9090

clean:
	rm -f $(BINARY)
	rm -rf tests/run local-backups s3-backups
