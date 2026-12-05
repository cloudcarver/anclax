SHELL := /bin/zsh
PROJECT_DIR=$(shell pwd)
ANCLAX_VERSION=$(shell cat VERSION)

# Test timeouts
UT_TIMEOUT ?= 6m
DST_TIMEOUT ?= 90s
SMOKE_TIMEOUT ?= 90s
SMOKE_STRESS_TIMEOUT ?= 220s
CHAOS_TIMEOUT ?= 60m

ANCLAX_TASKCORE_CHAOS_ITERATIONS ?= 200
ANCLAX_TASKCORE_CHAOS_SMOKE_ITERATIONS ?= 10

.PHONY: dev test check-docker ut smoke test-deterministic chaos chaos-smoke taskcore-perf benchmark benchmark-tag-queue formal formal-proof verify-scheduler test-task-clients test-task-client-integration test-sample-e2e


###################################################
### Dev 
###################################################

dev:
	docker-compose up

reload:
	docker-compose restart dev

db:
	psql "postgresql://postgres:postgres@localhost:5432/postgres?sslmode=disable"

prepare-test:
	cd test && uv sync
	GOCACHE=/tmp/go-cache go run ./cmd/anclax bundle-openapi-spec --input api/openapi --output /tmp/anclax-openapi-bundle.yaml
	cd test && uv run openapi-python-client generate --path /tmp/anclax-openapi-bundle.yaml --output-path oapi --overwrite 

python-test: prepare-test
	cd test && uv run main.py

test: check-docker
	$(MAKE) ut
	$(MAKE) test-deterministic
	$(MAKE) smoke
	$(MAKE) chaos-smoke

check-docker:
	@docker version --format '{{.Server.Version}}' >/dev/null

ut:
	@COLOR=ALWAYS go test -race -covermode=atomic -coverprofile=coverage.out -tags ut ./... -timeout $(UT_TIMEOUT)
	@go tool cover -html coverage.out -o coverage.html
	@go tool cover -func coverage.out | fgrep total | awk '{print "Coverage:", $$3}'

smoke: check-docker
	GOCACHE=/tmp/go-cache go run ./cmd/anclax gen
	GOCACHE=/tmp/go-cache go test -tags=smoke ./pkg/taskcore/e2e -run 'TestDSTTaskStoreScenariosSmoke|TestTaskLifecycle(Regressions|Migration)Smoke|TestTaskTagConcurrency(Migration)?Smoke|TestTaskAdmission(Migration)?Smoke|TestBatchedTaskLeaseRenewalSmoke' -count=1 -v -timeout $(SMOKE_TIMEOUT)
	GOCACHE=/tmp/go-cache go test -tags=smoke ./pkg/taskcore/e2e -run '^TestTaskTagQueue(Migration)?Smoke$$' -count=1 -v -timeout $(SMOKE_TIMEOUT)
	GOCACHE=/tmp/go-cache go test -tags=smoke ./pkg/taskcore/e2e -run TestDSTTaskStoreScenariosStressSmoke -count=1 -v -timeout $(SMOKE_STRESS_TIMEOUT)

smoke-worker: smoke

chaos: check-docker
	GOCACHE=/tmp/go-cache ANCLAX_TASKCORE_CHAOS_ITERATIONS=$(ANCLAX_TASKCORE_CHAOS_ITERATIONS) go test -tags=smoke ./pkg/taskcore/chaos -run TestContainerizedTaskcoreChaosSmoke -count=1 -v -timeout $(CHAOS_TIMEOUT)

chaos-smoke: check-docker
	GOCACHE=/tmp/go-cache ANCLAX_TASKCORE_CHAOS_ITERATIONS=$(ANCLAX_TASKCORE_CHAOS_SMOKE_ITERATIONS) go test -tags=smoke ./pkg/taskcore/chaos -run TestContainerizedTaskcoreChaosSmoke -count=1 -v -timeout $(CHAOS_TIMEOUT)

taskcore-perf: check-docker
	GOCACHE=/tmp/go-cache go test -tags=smoke ./pkg/taskcore/e2e -run '^TestTaskTagConcurrencyLoadSmoke$$' -count=1 -v -timeout 10m

benchmark: check-docker
	ANCLAX_SCHEDULING_CAPACITY=1 GOMAXPROCS=$${GOMAXPROCS:-2} go test -tags=smoke ./pkg/taskcore/e2e -run '^TestTaskSchedulingCapacityBenchmark$$' -count=1 -v -timeout 30m

benchmark-tag-queue: check-docker
	ANCLAX_QUEUE_BENCHMARK=1 go test -tags=smoke ./pkg/taskcore/e2e -run '^TestTaskTagQueueEnqueueBenchmark$$' -count=1 -v -timeout 20m

test-deterministic:
	GOCACHE=/tmp/go-cache go run ./cmd/anclax gen
	GOCACHE=/tmp/go-cache go test ./pkg/taskcore/dtmtest -count=1 -v -timeout $(DST_TIMEOUT)

formal:
	python3 formal/check.py

formal-proof:
	python3 formal/prove.py

verify-scheduler:
	python3 formal/verify.py

test-task-clients:
	go test ./pkg/codegen/task ./cmd/anclax

test-task-client-integration:
	uv run --with asyncpg python pkg/codegen/task/clienttests/integration.py
	$(MAKE) test-sample-e2e

test-sample-e2e:
	npm ci --prefix examples/sample
	uv run --with asyncpg go test -race -tags=taskclientintegration ./examples/sample -count=1 -v -timeout 2m

gen:
	sed -i -E '/^replace github\.com\/cloudcarver\/anclax => \.\.\/\.\.\/?$$/d' examples/simple/go.mod
	sed -i -E 's@(github.com/cloudcarver/anclax )v[^ ]+@\1$(ANCLAX_VERSION)@' examples/simple/go.mod
	go run cmd/dev/main.go copy-templates --src examples/simple --dst cmd/anclax/initFiles --exclude .anclax,go.sum,coverage.out,coverage.html,app.yaml,'.env*'
	sed -i -E '/^replace github\.com\/cloudcarver\/anclax => \.\.\/\.\.\/?$$/d' cmd/anclax/initFiles/go.mod.embed
	sed -i -E 's@(github.com/cloudcarver/anclax )v[^ ]+@\1$(ANCLAX_VERSION)@' cmd/anclax/initFiles/go.mod.embed

install: gen
	go install ./cmd/anclax
