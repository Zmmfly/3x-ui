# Canonical task runner. Mirrors .github/workflows/ci.yml so `make verify`
# reproduces the PR gate locally. Run `make help` for the list.

SHELL := bash
GO_PKGS = $(shell go list ./... | grep -v '/frontend/node_modules/')
FRONTEND = frontend

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  %-14s %s\n", $$1, $$2}'

# go:embed of internal/web/dist needs the dir to exist even when the
# frontend bundle has not been built. CI stubs it the same way.
.PHONY: dist-stub
dist-stub:
	@mkdir -p internal/web/dist && touch internal/web/dist/.gitkeep

.PHONY: gen
gen: ## Regenerate Zod schemas + OpenAPI from Go sources
	cd $(FRONTEND) && npm run gen

.PHONY: gen-check
gen-check: gen ## Fail if generated files are stale
	git diff --exit-code -- frontend/src/generated frontend/public/openapi.json

.PHONY: lint-go
lint-go: dist-stub ## golangci-lint on Go sources
	golangci-lint run

.PHONY: lint-fe
lint-fe: ## oxlint on frontend sources
	cd $(FRONTEND) && npm run lint

.PHONY: audit-fe
audit-fe: ## Audit the frontend's production dependencies (needs the network)
	cd $(FRONTEND) && npm run audit

.PHONY: lint
lint: lint-go lint-fe ## All linters

.PHONY: format-check
format-check: ## oxfmt in check mode on frontend sources
	cd $(FRONTEND) && npm run format:check

.PHONY: typecheck
typecheck: ## tsc --noEmit
	cd $(FRONTEND) && npm run typecheck

.PHONY: test-go
test-go: dist-stub ## Go tests (shuffle, no cache)
	go test -shuffle=on -count=1 $(GO_PKGS)

.PHONY: race
# internal/web/service runs ~10x slower under -race and overruns go test's 10m default.
race: dist-stub ## Go tests with the race detector (needs a C compiler)
	go test -race -shuffle=on -count=1 -timeout 25m $(GO_PKGS)
ifeq ($(shell go env GOOS),linux)
	$(MAKE) xray-chain-race
endif

.PHONY: xray-chain-race
XRAY_E2E_RACE_BIN = $(CURDIR)/.cache/xray-e2e/xray-race$(shell go env GOEXE)
xray-chain-race: dist-stub ## Exercise Linux chained TCP with a race-instrumented packaged Xray
	scripts/build-xray.sh "$(shell go env GOOS)" "$(shell go env GOARCH)" "$(XRAY_E2E_RACE_BIN)" --race
	@set -eo pipefail; log=$$(mktemp); trap 'rm -f "$$log"' EXIT; \
		tests=(TestNativeSOCKSFreedomDialerProxy TestPoolUpstreamTraversesScopedMemberOnly); \
		pattern=$$(IFS='|'; echo "$${tests[*]}"); \
		XRAY_E2E_BINARY="$(XRAY_E2E_RACE_BIN)" go test -race -shuffle=on -count=1 -timeout 10m \
			-run "^($$pattern)$$" -v ./internal/web/service | tee "$$log"; \
		for test in "$${tests[@]}"; do \
			grep -Fq -- "--- PASS: $$test " "$$log" || { echo "Missing race test result for $$test" >&2; exit 1; }; \
		done

.PHONY: xray-e2e-binary
XRAY_E2E_BIN = $(CURDIR)/.cache/xray-e2e/xray$(shell go env GOEXE)
xray-e2e-binary:
	scripts/build-xray.sh "$(shell go env GOOS)" "$(shell go env GOARCH)" "$(XRAY_E2E_BIN)"

.PHONY: node-e2e
# Real panel processes and the pinned Xray core; test-go skips these scenarios.
NODE_E2E_BIN = $(CURDIR)/.cache/node-e2e/x-ui$(shell go env GOEXE)
node-e2e: dist-stub xray-e2e-binary ## Exercise panel APIs, node sync and SOCKS traffic end to end
	go build -o "$(NODE_E2E_BIN)" .
	XUI_NODE_E2E_BINARY="$(NODE_E2E_BIN)" XRAY_E2E_BINARY="$(XRAY_E2E_BIN)" go test -count=1 -timeout 20m -v ./internal/nodee2e/

.PHONY: xray-e2e
# The core pinned in go.mod as a real child process; test-go only runs these as skips.
XRAY_E2E_PKGS = $(shell grep -rl --include='*_test.go' 'Getenv("XRAY_E2E_BINARY")' internal | xargs -n1 dirname | sort -u | sed 's|^|./|')
xray-e2e: dist-stub xray-e2e-binary ## Real-core tests against the xray-core pinned in go.mod
	XRAY_E2E_BINARY="$(XRAY_E2E_BIN)" go test -count=1 -timeout 20m -v $(XRAY_E2E_PKGS)

.PHONY: mtproto-e2e
MTG_E2E_BIN = $(CURDIR)/.cache/mtproto-e2e/mtg$(shell go env GOEXE)
mtproto-e2e: dist-stub xray-e2e-binary ## Test per-client MTProto routing with the packaged sidecar
	scripts/build-mtg.sh "$(shell go env GOOS)" "$(shell go env GOARCH)" "$(MTG_E2E_BIN)"
	MTG_E2E_BINARY="$(MTG_E2E_BIN)" XRAY_E2E_BINARY="$(XRAY_E2E_BIN)" go test -count=1 -run '^TestMTProtoClientEgress$$' -v ./internal/web/service

.PHONY: test-fe
test-fe: ## Frontend tests (vitest)
	cd $(FRONTEND) && npm test

.PHONY: test
test: test-go test-fe ## All tests

.PHONY: vulncheck
vulncheck: dist-stub ## govulncheck
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

.PHONY: docs-openapi-check
docs-openapi-check: ## Fail if the docs OpenAPI spec is not the panel's
	cmp frontend/public/openapi.json docs/public/openapi.json

.PHONY: build-fe
build-fe: ## Build the Vite bundles into internal/web/dist
	cd $(FRONTEND) && npm run build

.PHONY: build
build: build-fe ## Build the frontend then the Go binary
	go build ./...

.PHONY: build-storybook
build-storybook: ## Build the static Storybook (compile-checks all stories)
	cd $(FRONTEND) && npm run build-storybook

# The PR gate. Matches ci.yml: codegen freshness, both linters, the formatter,
# typecheck, both test suites, a full build, the Storybook compile-check and the
# docs spec check. The dependency audit is a separate target: it needs the
# network and a live advisory database, so an unchanged commit could pass today
# and fail tomorrow.
.PHONY: verify
verify: gen-check lint format-check typecheck test build build-storybook docs-openapi-check ## Full local gate (mirrors CI)
	@echo "verify: OK"
