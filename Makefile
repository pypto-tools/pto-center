GO ?= go

.PHONY: build test demo
build:
	mkdir -p bin
	$(GO) build -o bin/pto-center ./cmd/pto-center
	$(GO) build $(if $(AGENT_VERSION),-ldflags '-X github.com/pypto-tools/pto-center/internal/agent.BuildVersion=$(AGENT_VERSION)') -o bin/pto-agent ./cmd/pto-agent
	$(GO) build $(if $(AGENT_VERSION),-ldflags '-X github.com/pypto-tools/pto-center/internal/buildversion.Release=$(AGENT_VERSION)') -o bin/pto-executor ./cmd/pto-executor

test:
	$(GO) test ./...
	python3 -B -m unittest discover -s tests -p 'test_*.py'
	node --check internal/center/app.js
	node --check internal/center/notices.js
	node --check internal/center/login.js
	node --check internal/center/topology.js
	node --check internal/center/fleet-views.js
	node --check internal/center/workflows.js
	node --check internal/center/publishers.js

demo: build
	bash scripts/demo.sh
