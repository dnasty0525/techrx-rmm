VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/dnasty0525/techrx-rmm/internal/agent.Version=$(VERSION) -X github.com/dnasty0525/techrx-rmm/internal/server.Version=$(VERSION)
GO := CGO_ENABLED=0 go
AGENT_TARGETS := windows/amd64 windows/arm64 linux/amd64 linux/arm64 linux/arm darwin/amd64 darwin/arm64
SERVER_TARGETS := linux/amd64 linux/arm64 windows/amd64

.PHONY: all server agents release test clean

all: server agents

# server for the machine you're building on
server:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/rmm-server ./cmd/rmm-server

# every agent; the server serves these from -agents ./dist
agents:
	@mkdir -p dist
	@for t in $(AGENT_TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "agent $$os/$$arch"; \
		GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/rmm-agent-$$os-$$arch$$ext ./cmd/rmm-agent || exit 1; \
	done

# everything that goes on a GitHub release
release: agents
	@for t in $(SERVER_TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "server $$os/$$arch"; \
		GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/rmm-server-$$os-$$arch$$ext ./cmd/rmm-server || exit 1; \
	done
	cd dist && sha256sum rmm-* > SHA256SUMS

test:
	go vet ./... && go test ./...

clean:
	rm -rf bin dist
