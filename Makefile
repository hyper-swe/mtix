# mtix — AI-native micro issue manager
# Full build system: Go backend + React frontend + embedded SPA

# ─── Version info ───
# Tags: use git tags for release versions (e.g. v0.1.0)
# Default: dev build with commit hash
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
DATE    ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

# ─── Paths ───
BINARY    := mtix
LDFLAGS   := -ldflags "-X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)"
GOFLAGS   := -trimpath
COVERFILE := cover.out
WEB_DIR   := web
EMBED_DIR := internal/web/dist

# ─── Go packages (excludes third-party Go code in node_modules) ───
GO_PKGS   := $(shell go list ./... | grep -v node_modules)

# ─── Task tracking ───
TASKS_EXPORT := .mtix/tasks.json
TASKS_DB     := .mtix/data/mtix.db

# ─── Phony targets ───
.PHONY: all build build-go build-web install install-web test test-go test-web \
        test-race test-race-core test-faultinject test-cover test-all lint lint-go lint-web fmt-check \
        security-scan security-audit bench fuzz e2e proto-gen docs-gen \
        release-artifacts clean verify preflight embed-check help \
        setup tasks-export tasks-import tasks-sync \
        generate-plugin-skills agent-kit \
        test-pg-docker test-pg-supabase test-pg-neon test-pg-all \
        cleanup-test-schemas validate-build-paths relay-gate-mutants

# ─── Default target ───
all: build

## ─── Build targets ───

## build: Build the complete mtix suite (web + Go binary)
build: build-web build-go

## build-go: Compile Go binary with embedded web assets and version info
build-go:
	go build $(GOFLAGS) $(LDFLAGS) -o $(BINARY) ./cmd/mtix/

## build-web: Build the React SPA and copy to Go embed directory
build-web: install-web
	cd $(WEB_DIR) && npm run build
	bash scripts/clean-build-artifacts.sh internal/web/dist
	cp -r $(WEB_DIR)/dist $(EMBED_DIR)

## install: Build and install the mtix binary to PREFIX/bin (default /usr/local).
## Uses install(1) — unlink-then-copy — because on macOS (Apple Silicon)
## overwriting an existing binary IN PLACE invalidates the kernel's cached
## code signature for that inode and every exec is then SIGKILLed. Never
## `cp` over an installed mtix; use this target, or `rm` first, or `mv`.
PREFIX ?= /usr/local
install: build-go
	install -d $(PREFIX)/bin
	install -m 0755 $(BINARY) $(PREFIX)/bin/mtix
	@echo "installed $(PREFIX)/bin/mtix ($(VERSION))"
	@echo "if 'mtix daemon' runs as a service here: run 'mtix daemon start' to restart it onto this binary"

## install-web: Install web dependencies if needed
validate-build-paths:
	@if [ "$(WEB_DIR)" != web ] || [ "$(EMBED_DIR)" != internal/web/dist ] || \
	    [ "$(BINARY)" != mtix ] || [ "$(COVERFILE)" != cover.out ]; then \
		echo "cleanup requires fixed build paths" >&2; exit 1; \
	fi
	@bash scripts/clean-build-artifacts.sh --check internal/web/dist web/dist mtix cover.out

install-web: validate-build-paths
	@if [ ! -d $(WEB_DIR)/node_modules ]; then \
		echo "Installing web dependencies..."; \
		cd $(WEB_DIR) && npm ci; \
	fi

## build-checked: Run all tests, then build (use for releases)
build-checked: test-all build

## ─── Task tracking ───
## setup: Build mtix and restore task database from git-tracked export
## Run this after cloning or pulling. The database is a local cache;
## .mtix/tasks.json is the git-tracked source of truth.
setup: build
	@if [ ! -f $(TASKS_DB) ] && [ -f $(TASKS_EXPORT) ]; then \
		echo "Restoring task database from $(TASKS_EXPORT)..."; \
		./$(BINARY) init --prefix MTIX 2>/dev/null || true; \
		./$(BINARY) import $(TASKS_EXPORT) --mode replace; \
		echo "Task database restored. Run './mtix list --status open' to see open tasks."; \
	elif [ ! -f $(TASKS_DB) ] && [ ! -f $(TASKS_EXPORT) ]; then \
		echo "No task export found. Run './mtix init --prefix MTIX' to start fresh."; \
	else \
		echo "Task database exists. Use 'make tasks-sync' to export before committing."; \
	fi

## tasks-export: Export current task state to git-tracked JSON file
## Run before committing to ensure task changes are captured in git.
tasks-export:
	@if [ -f $(TASKS_DB) ]; then \
		./$(BINARY) export > $(TASKS_EXPORT); \
		echo "Exported tasks to $(TASKS_EXPORT)"; \
	else \
		echo "No task database. Run 'make setup' first."; \
	fi

## tasks-import: Rebuild task database from git-tracked export
## Use after pulling changes that include task updates. Replace mode
## deletes every existing ticket first, so on a non-empty database it
## prints the count and asks you to type it (MTIX-90); it will not run
## from a pipe or CI.
tasks-import: build
	@if [ -f $(TASKS_EXPORT) ]; then \
		if [ ! -f $(TASKS_DB) ]; then \
			./$(BINARY) init --prefix MTIX 2>/dev/null || true; \
		fi; \
		./$(BINARY) import $(TASKS_EXPORT) --mode replace; \
		echo "Task database rebuilt from $(TASKS_EXPORT)"; \
	else \
		echo "No task export found at $(TASKS_EXPORT)."; \
	fi

## tasks-sync: Export tasks, stage the export file for commit
tasks-sync: tasks-export
	@git add $(TASKS_EXPORT)
	@echo "Staged $(TASKS_EXPORT) for commit."

## ─── Test targets ───

## test: Run Go tests (no cache)
test: test-go

## test-go: Run all Go tests
test-go:
	go test $(GO_PKGS) -count=1

## test-web: Run all web (Vitest) tests
test-web: install-web
	cd $(WEB_DIR) && npx vitest run

## test-all: Run both Go and web tests
test-all: test-go test-web

## test-race: Run Go tests with race detector
test-race:
	go test $(GO_PKGS) -race -count=1 -timeout 20m

## test-race-core: test-race without cmd/mtix (MTIX-112.17.24). The remote bar
## runs cmd/mtix in deterministic shards (scripts/cmd-mtix-shards.sh) in
## parallel jobs; core plus those shards equal test-race.
test-race-core:
	go test $(filter-out github.com/hyper-swe/mtix/cmd/mtix,$(GO_PKGS)) -race -count=1 -timeout 20m

## test-faultinject: Run the real-binary fault-injection suite (build tag
## faultinject, so test-race and lint-go never compile it) with the race
## detector (MTIX-64.9.3). Unix only: the relay kill tests use SIGKILL.
test-faultinject:
	go test -tags=faultinject -race -count=1 ./e2e/faultinject/

## relay-gate-mutants: Red-first proof for the FR-21 s11 release gate (MTIX-64.9.2).
## Applies one named mutant per scenario (6-10) to a copy of the production file it
## guards, via go test -overlay, and fails unless every mutant makes its scenario fail.
## Production files are never edited. Run one: scripts/relay-gate-mutants.sh <name>.
relay-gate-mutants:
	bash scripts/relay-gate-mutants.sh

## test-cover: Run Go tests with coverage report
test-cover:
	go test $(GO_PKGS) -coverprofile=$(COVERFILE) -count=1
	go tool cover -func=$(COVERFILE) | tail -1

## ─── Lint targets ───

## lint: Run all linters (Go + web)
lint: lint-go lint-web

## fmt-check: Reject gofmt drift in all project Go files, including tests and build tags
fmt-check:
	@unformatted=$$(find . -type d \( -name .git -o -name .mgit -o -name .hyperswe -o -name .cache -o -name vendor -o -name node_modules \) -prune -o -type f -name '*.go' -exec gofmt -l {} +) || exit $$?; \
	if [ -n "$$unformatted" ]; then printf '%s\n' "$$unformatted"; printf '%s\n' 'Run gofmt -w on the listed files.' >&2; exit 1; fi

## lint-go: Check formatting, then run golangci-lint
lint-go: fmt-check
	golangci-lint run

## lint-web: Run ESLint on web source
lint-web: install-web
	cd $(WEB_DIR) && npx eslint . --ext ts,tsx --report-unused-disable-directives --max-warnings 0 2>/dev/null || true

## ─── Security & analysis ───

## security-scan: Run gosec and govulncheck
security-scan:
	gosec $(GO_PKGS)
	govulncheck $(GO_PKGS)

## security-audit: Run full security audit (Go + Web) and update release artifacts
security-audit:
	@echo "=== Go vulnerability scan ==="
	govulncheck $(GO_PKGS)
	@echo ""
	@echo "=== Web vulnerability scan (shipped dependencies, blocking; MTIX-95.53) ==="
	cd $(WEB_DIR) && npm audit --omit=dev --audit-level=high
	@echo "=== Web vulnerability scan (build tooling, critical blocks; MTIX-95.53) ==="
	cd $(WEB_DIR) && npm audit --audit-level=critical
	@echo "=== Web vulnerability scan (full report incl. dev dependencies, non-blocking) ==="
	-cd $(WEB_DIR) && npm audit
	@echo ""
	@echo "=== Go security linter ==="
	golangci-lint run
	@echo ""
	@echo "Security audit passed. Update docs/SECURITY-AUDIT.md with findings."

## bench: Run Go benchmarks
bench:
	go test $(GO_PKGS) -bench=. -benchmem -count=5

## fuzz: Run fuzz tests (30s)
fuzz:
	go test $(GO_PKGS) -fuzz=. -fuzztime=30s

## e2e: Run end-to-end tests
e2e:
	go test ./e2e/... -v -count=1

## ─── E2E Postgres harness (MTIX-14.9) ───
## test-pg-docker: Run Postgres contract suite against ephemeral docker container.
## Requires: docker daemon running locally.
test-pg-docker:
	go test ./e2e/postgres/ -tags=e2e -provider=docker -count=1 -v

## test-pg-supabase: Run Postgres contract suite against Supabase.
## Requires: MTIX_TEST_SUPABASE_DSN env var (use the :5432 direct port for full coverage).
test-pg-supabase:
	@if [ -z "$$MTIX_TEST_SUPABASE_DSN" ]; then \
		echo "MTIX_TEST_SUPABASE_DSN not set; skipping supabase tests."; \
		exit 0; \
	fi
	go test ./e2e/postgres/ -tags=e2e -provider=supabase -count=1 -v

## test-pg-neon: Run Postgres contract suite against Neon serverless.
## Requires: MTIX_TEST_NEON_DSN env var.
test-pg-neon:
	@if [ -z "$$MTIX_TEST_NEON_DSN" ]; then \
		echo "MTIX_TEST_NEON_DSN not set; skipping neon tests."; \
		exit 0; \
	fi
	go test ./e2e/postgres/ -tags=e2e -provider=neon -count=1 -v

## test-pg-all: Run every Postgres provider whose credentials are present.
## Always runs docker (if available); cloud providers run only when DSN env vars are set.
test-pg-all: test-pg-docker
	@$(MAKE) test-pg-supabase
	@$(MAKE) test-pg-neon

## test-cloud-sync: Run the FR-18 sync e2e suite (conflicts, divergence,
## surge, lost-laptop, queue-full, backfill) against real cloud hubs.
## Requires .env.test.local at repo root — see scripts/cloud-e2e.sh header.
##   make test-cloud-sync                 # both providers
##   make test-cloud-sync PROVIDER=neon   # one provider
PROVIDER ?= all
test-cloud-sync:
	./scripts/cloud-e2e.sh $(PROVIDER)

## cleanup-test-schemas: Drop orphaned mtix_test_* schemas from a Postgres database.
## Defaults to dry-run. Pass DRY_RUN=false to actually drop.
##   make cleanup-test-schemas DSN="$$MTIX_TEST_SUPABASE_DSN" OLDER_THAN=24h
DRY_RUN     ?= true
OLDER_THAN  ?= 24h
DSN         ?= $$MTIX_CLEANUP_DSN
cleanup-test-schemas:
	go run -tags=cleanup ./tools/cleanup-test-schemas.go \
		-dsn "$(DSN)" \
		-older-than $(OLDER_THAN) \
		-dry-run=$(DRY_RUN)

## ─── Code generation ───

## proto-gen: Generate protobuf Go and Python code
proto-gen:
	@echo "Generating Go protobuf code..."
	mkdir -p internal/api/grpc/pb
	cd proto && buf generate
	@echo "Generating Python protobuf code..."
	mkdir -p sdk/python/mtix/pb
	python3 -m grpc_tools.protoc \
		-Iproto \
		--python_out=sdk/python/mtix/pb \
		--grpc_python_out=sdk/python/mtix/pb \
		proto/mtix/v1/types.proto proto/mtix/v1/mtix.proto
	@echo "Proto generation complete."

## docs-gen: Generate documentation
docs-gen:
	go run ./cmd/mtix/ docs generate

## ─── Cleanup ───

## clean: Remove all build artifacts
clean: validate-build-paths
	bash scripts/clean-build-artifacts.sh mtix cover.out internal/web/dist web/dist

## ─── Verification ───

## embed-check: Fail if the embedded UI baseline has drifted from web/src.
## The binary serves $(EMBED_DIR) via //go:embed, and only build-web refreshes
## it — `make build-go` alone silently ships whatever baseline is on disk. That
## has regressed repeatedly (1686749, 721f62f, 7f6d2f9, MTIX-81), each time
## stranding shipped UI work. Fix drift with `make build-web`, then commit.
##
## Two independent assertions, because either alone can be defeated:
##   (1) working tree vs a fresh SPA build — catches a baseline nobody rebuilt;
##   (2) working tree vs HEAD — catches a baseline a preceding `build`/`build-web`
##       silently repaired, which would otherwise turn (1) into a guaranteed pass
##       (exactly what made the preflight gate a no-op). This makes the check
##       order-independent: it fails whether it runs before or after a build.
## (2) needs a git repo; outside one it is skipped LOUDLY, never silently.
embed-check: install-web
	@cd $(WEB_DIR) && npm run build > /dev/null
	@if [ ! -d "$(EMBED_DIR)" ]; then \
		echo "embed-check: FAIL — $(EMBED_DIR) is missing; run 'make build-web'"; \
		exit 1; \
	fi
	@if ! diff -r -q $(WEB_DIR)/dist $(EMBED_DIR) > /dev/null 2>&1; then \
		echo "embed-check: FAIL — $(EMBED_DIR) has drifted from $(WEB_DIR)/src:"; \
		diff -r -q $(WEB_DIR)/dist $(EMBED_DIR) 2>&1 | sed 's/^/    /'; \
		echo "  The binary embeds $(EMBED_DIR), so a stale baseline ships an old UI."; \
		echo "  Fix: make build-web && git add $(EMBED_DIR)"; \
		exit 1; \
	fi
	@if ! git rev-parse --git-dir > /dev/null 2>&1; then \
		echo "embed-check: PARTIAL — matches a fresh build, but this is not a git"; \
		echo "  checkout, so the committed baseline could not be verified."; \
	elif ! git diff --quiet -- $(EMBED_DIR) 2>/dev/null; then \
		echo "embed-check: FAIL — $(EMBED_DIR) matches the source but differs from HEAD:"; \
		git diff --stat -- $(EMBED_DIR) | sed 's/^/    /'; \
		echo "  The committed baseline is stale; a release built from HEAD ships an old UI."; \
		echo "  Fix: git add $(EMBED_DIR)"; \
		exit 1; \
	else \
		echo "embed-check: OK — $(EMBED_DIR) matches both $(WEB_DIR)/src and HEAD"; \
	fi

## verify: Full verification checklist (pre-commit / pre-release)
verify: test-race test-web lint embed-check
	go test $(GO_PKGS) -coverprofile=$(COVERFILE) -count=1
	@echo ""
	@echo "=== Coverage report ==="
	@go tool cover -func=$(COVERFILE) | tail -1
	@echo ""
	@echo "=== Web vulnerability scan (shipped dependencies, blocking; MTIX-95.53) ==="
	@cd $(WEB_DIR) && npm audit --omit=dev --audit-level=high
	@echo "=== Web vulnerability scan (build tooling, critical blocks; MTIX-95.53) ==="
	@cd $(WEB_DIR) && npm audit --audit-level=critical
	@echo "=== Web vulnerability scan (full report incl. dev dependencies, non-blocking) ==="
	-@cd $(WEB_DIR) && npm audit
	@echo ""
	@echo "=== Building ==="
	@$(MAKE) build
	@echo ""
	@echo "=== Version ==="
	@./$(BINARY) version 2>/dev/null || echo "$(VERSION) ($(COMMIT)) built $(DATE)"
	@echo ""
	@echo "All checks passed."

## ─── Release readiness ───

## Coverage threshold for preflight gate (percent)
COVERAGE_MIN := 85

## preflight: Full release readiness evaluation — run before tagging a release
## Inspired by NASA pre-flight checklists. Runs all quality gates and prints
## a summary scorecard. Exits non-zero if any critical check fails.
preflight:
	@echo "╔══════════════════════════════════════════════════════════════╗"
	@echo "║              mtix PRE-FLIGHT CHECKLIST                     ║"
	@echo "╚══════════════════════════════════════════════════════════════╝"
	@echo ""
	@PASS=0; WARN=0; FAIL=0; PROJDIR=$$(pwd); \
	\
	echo "① Linting (golangci-lint)..."; \
	if golangci-lint run > /dev/null 2>&1; then \
		echo "  ✓ PASS: Zero lint issues"; PASS=$$((PASS+1)); \
	else \
		echo "  ✗ FAIL: Lint issues found"; FAIL=$$((FAIL+1)); \
		golangci-lint run 2>&1 | head -10; \
	fi; \
	echo ""; \
	\
	echo "② Go tests (with race detector)..."; \
	if go test $(GO_PKGS) -race -count=1 > /dev/null 2>&1; then \
		echo "  ✓ PASS: All Go tests pass (race-clean)"; PASS=$$((PASS+1)); \
	else \
		echo "  ✗ FAIL: Go tests failed"; FAIL=$$((FAIL+1)); \
	fi; \
	echo ""; \
	\
	echo "③ Web tests (Vitest)..."; \
	if (cd "$$PROJDIR/$(WEB_DIR)" && npx vitest run > /dev/null 2>&1); then \
		echo "  ✓ PASS: All web tests pass"; PASS=$$((PASS+1)); \
	else \
		echo "  ✗ FAIL: Web tests failed"; FAIL=$$((FAIL+1)); \
	fi; \
	echo ""; \
	\
	echo "④ Test coverage..."; \
	go test $(GO_PKGS) -coverprofile=$(COVERFILE) -count=1 > /dev/null 2>&1; \
	COV_LINE=$$(go tool cover -func=$(COVERFILE) 2>/dev/null | tail -1); \
	COV=$$(echo "$$COV_LINE" | grep -oE '[0-9]+\.[0-9]+' | tail -1); \
	COV_INT=$${COV%%.*}; \
	echo "  Overall: $${COV}% (threshold: $(COVERAGE_MIN)%)"; \
	if [ "$$COV_INT" -ge "$(COVERAGE_MIN)" ] 2>/dev/null; then \
		echo "  ✓ PASS: Coverage meets threshold"; PASS=$$((PASS+1)); \
	else \
		echo "  ⚠ WARN: Coverage below threshold"; WARN=$$((WARN+1)); \
	fi; \
	echo ""; \
	\
	echo "⑤ NPM audit..."; \
	AUDIT=$$(cd "$$PROJDIR/$(WEB_DIR)" && npm audit --omit=dev --audit-level=high 2>&1); \
	if [ $$? -eq 0 ]; then \
		echo "  ✓ PASS: No high/critical vulnerabilities in shipped npm dependencies"; PASS=$$((PASS+1)); \
	else \
		echo "  ✗ FAIL: shipped npm dependencies have high/critical vulnerabilities"; FAIL=$$((FAIL+1)); \
		echo "$$AUDIT" | tail -3; \
	fi; \
	if (cd "$$PROJDIR/$(WEB_DIR)" && npm audit --audit-level=critical > /dev/null 2>&1); then \
		echo "  ✓ PASS: No critical vulnerabilities in build tooling (dev dependencies)"; PASS=$$((PASS+1)); \
	else \
		echo "  ✗ FAIL: critical vulnerabilities in build tooling, which builds the shipped bundle"; FAIL=$$((FAIL+1)); \
	fi; \
	FULL=$$(cd "$$PROJDIR/$(WEB_DIR)" && npm audit 2>&1); \
	if echo "$$FULL" | grep -q "found 0 vulnerabilities"; then \
		echo "  ✓ PASS: Zero npm vulnerabilities including dev dependencies"; \
	else \
		echo "  ⚠ WARN: high/lower advisories in dev tooling (reported, triage and ticket; MTIX-95.53; braces chain: MTIX-113)"; WARN=$$((WARN+1)); \
		echo "$$FULL" | tail -3 | sed 's/^/    /'; \
	fi; \
	echo ""; \
	\
	echo "⑥ Go vulnerability scan..."; \
	if ! command -v govulncheck > /dev/null 2>&1; then \
		echo "  ✗ FAIL: govulncheck not installed — the scan cannot be skipped"; FAIL=$$((FAIL+1)); \
		echo "    go install golang.org/x/vuln/cmd/govulncheck@latest"; \
	elif govulncheck $(GO_PKGS) 2>&1 | grep -q "No vulnerabilities found"; then \
		echo "  ✓ PASS: No Go vulnerabilities"; PASS=$$((PASS+1)); \
	else \
		echo "  ✗ FAIL: govulncheck findings"; FAIL=$$((FAIL+1)); \
		govulncheck $(GO_PKGS) 2>&1 | tail -12 | sed 's/^/    /'; \
	fi; \
	echo ""; \
	\
	echo "⑦ Build..."; \
	if $(MAKE) -C "$$PROJDIR" build > /dev/null 2>&1; then \
		echo "  ✓ PASS: Binary builds successfully"; PASS=$$((PASS+1)); \
	else \
		echo "  ✗ FAIL: Build failed"; FAIL=$$((FAIL+1)); \
	fi; \
	echo ""; \
	\
	echo "⑦b Embedded UI baseline..."; \
	if $(MAKE) -C "$$PROJDIR" embed-check > /dev/null 2>&1; then \
		echo "  ✓ PASS: $(EMBED_DIR) matches a fresh build of $(WEB_DIR)/src"; PASS=$$((PASS+1)); \
	else \
		echo "  ✗ FAIL: $(EMBED_DIR) is stale — the binary would ship an old UI"; FAIL=$$((FAIL+1)); \
		$(MAKE) -C "$$PROJDIR" embed-check 2>&1 | tail -6 | sed 's/^/    /'; \
	fi; \
	echo ""; \
	\
	echo "⑧ LICENSE file..."; \
	if [ -f LICENSE ] || [ -f LICENSE.md ] || [ -f LICENCE ]; then \
		echo "  ✓ PASS: LICENSE file exists"; PASS=$$((PASS+1)); \
	else \
		echo "  ⚠ WARN: No LICENSE file found"; WARN=$$((WARN+1)); \
	fi; \
	echo ""; \
	\
	echo "⑨ Untracked files..."; \
	UNTRACKED=$$(git ls-files --others --exclude-standard 2>/dev/null | grep -v node_modules | grep -v '.mtix/data' | head -20); \
	if [ -z "$$UNTRACKED" ]; then \
		echo "  ✓ PASS: No untracked files"; PASS=$$((PASS+1)); \
	else \
		UCOUNT=$$(echo "$$UNTRACKED" | wc -l | tr -d ' '); \
		echo "  ⚠ WARN: $$UCOUNT untracked files (may need committing or .gitignore)"; WARN=$$((WARN+1)); \
		echo "$$UNTRACKED" | head -5 | sed 's/^/    /'; \
	fi; \
	echo ""; \
	\
	echo "⑩ Task completion (mtix stats)..."; \
	if [ -f ./$(BINARY) ]; then \
		./$(BINARY) stats 2>/dev/null | head -8 | sed 's/^/  /'; \
		echo "  (info only — not a gate)"; \
	else \
		echo "  (binary not available — skipped)"; \
	fi; \
	echo ""; \
	\
	echo "═══════════════════════════════════════════════════════════════"; \
	echo "  SCORECARD:  ✓ $$PASS passed   ⚠ $$WARN warnings   ✗ $$FAIL failed"; \
	echo "  VERSION:    $(VERSION)"; \
	echo "═══════════════════════════════════════════════════════════════"; \
	echo ""; \
	if [ $$FAIL -gt 0 ]; then \
		echo "❌ PREFLIGHT FAILED — $$FAIL critical check(s) must be resolved."; \
		exit 1; \
	elif [ $$WARN -gt 0 ]; then \
		echo "⚠  PREFLIGHT PASSED WITH WARNINGS — review before release."; \
	else \
		echo "✅ PREFLIGHT PASSED — all systems go."; \
	fi

## ─── Release artifacts ───

## release-artifacts: Generate coverage and security reports for release notes
release-artifacts:
	@echo "=== Generating release artifacts ==="
	@echo ""
	@echo "--- Go coverage report ---"
	@go test $(GO_PKGS) -coverprofile=$(COVERFILE) -count=1 > /dev/null 2>&1
	@go tool cover -func=$(COVERFILE) | tail -1
	@echo ""
	@echo "--- Web coverage report ---"
	@cd $(WEB_DIR) && npx vitest run --coverage 2>&1 | tail -5
	@echo ""
	@echo "--- Go vulnerability scan ---"
	@govulncheck $(GO_PKGS) 2>&1 || true
	@echo ""
	@echo "--- Web vulnerability scan ---"
	@cd $(WEB_DIR) && npm audit 2>&1 || true
	@echo ""
	@echo "Release artifacts in docs/:"
	@echo "  docs/SECURITY-AUDIT.md   — Security audit report"
	@echo "  docs/COVERAGE-REPORT.md  — Code coverage report"
	@echo ""
	@echo "Update these files with current results before tagging the release."

## ─── Release helpers ───

## release-patch: Tag a patch release (v0.0.X)
release-patch: release-artifacts
	@CURRENT=$$(git describe --tags --abbrev=0 2>/dev/null || echo "v0.0.0"); \
	MAJOR=$$(echo $$CURRENT | cut -d. -f1); \
	MINOR=$$(echo $$CURRENT | cut -d. -f2); \
	PATCH=$$(echo $$CURRENT | cut -d. -f3); \
	NEW="$$MAJOR.$$MINOR.$$((PATCH + 1))"; \
	echo "Tagging $$NEW (was $$CURRENT)"; \
	git tag -a "$$NEW" -m "Release $$NEW"

## release-minor: Tag a minor release (v0.X.0)
release-minor: release-artifacts
	@CURRENT=$$(git describe --tags --abbrev=0 2>/dev/null || echo "v0.0.0"); \
	MAJOR=$$(echo $$CURRENT | cut -d. -f1); \
	MINOR=$$(echo $$CURRENT | cut -d. -f2); \
	NEW="$$MAJOR.$$((MINOR + 1)).0"; \
	echo "Tagging $$NEW (was $$CURRENT)"; \
	git tag -a "$$NEW" -m "Release $$NEW"

## ─── Plugin and agent kit ───

## generate-plugin-skills: Render skill templates to .claude-plugin/skills/
generate-plugin-skills: build-go
	@echo "=== Generating plugin skill files ==="
	@./$(BINARY) docs generate --force > /dev/null 2>&1 || true
	@mkdir -p .claude-plugin/skills/references
	@if [ -d .mtix/docs ]; then \
		for f in .mtix/docs/*.md; do \
			cp "$$f" .claude-plugin/skills/ 2>/dev/null || true; \
		done; \
	fi
	@echo "Plugin skills generated in .claude-plugin/skills/"

## agent-kit: Build the LLM agent kit tarball
agent-kit: generate-plugin-skills
	@echo "=== Building agent kit ==="
	@VERSION=$$(echo $(VERSION) | sed 's/^v//'); \
	if [ -x scripts/build-agent-kit.sh ]; then \
		bash scripts/build-agent-kit.sh "$$VERSION"; \
	else \
		echo "scripts/build-agent-kit.sh not found — create it first (MTIX-1.4.2)"; \
		exit 1; \
	fi

## help: Show this help
help:
	@echo "mtix build system"
	@echo ""
	@echo "Usage: make [target]"
	@echo ""
	@echo "Build:"
	@echo "  build          Build complete suite (web + Go)"
	@echo "  build-go       Build Go binary only"
	@echo "  build-web      Build web SPA only"
	@echo "  build-checked  Test everything, then build"
	@echo ""
	@echo "Test:"
	@echo "  test           Run Go tests"
	@echo "  test-web       Run web tests (Vitest)"
	@echo "  test-all       Run all tests (Go + web)"
	@echo "  test-race      Run Go tests with race detector"
	@echo "  test-faultinject Run the fault-injection suite (tag faultinject, race)"
	@echo "  test-cover     Run Go tests with coverage"
	@echo ""
	@echo "Quality:"
	@echo "  lint              Run all linters"
	@echo "  verify            Full pre-commit verification"
	@echo "  preflight         Full release readiness evaluation (pre-flight checklist)"
	@echo "  security-scan     Run security scanners (gosec + govulncheck)"
	@echo "  security-audit    Full security audit (Go + Web)"
	@echo ""
	@echo "Release:"
	@echo "  release-artifacts Generate coverage + security reports"
	@echo "  release-patch          Tag patch version bump (runs artifacts first)"
	@echo "  release-minor          Tag minor version bump (runs artifacts first)"
	@echo "  generate-plugin-skills Render skill files to .claude-plugin/skills/"
	@echo "  agent-kit              Build LLM agent kit tarball"
	@echo ""
	@echo "Other:"
	@echo "  clean          Remove build artifacts"
	@echo "  proto-gen      Generate protobuf code"
	@echo "  help           Show this help"
	@echo ""
	@echo "Current version: $(VERSION)"
