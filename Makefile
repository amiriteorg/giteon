SHELL := /bin/bash
GITLEAKS ?= gitleaks
SCRIPTS := $(wildcard infra/scripts/*.sh infra/config/postgres/*.sh protocol/ghic/*.sh)

.PHONY: check fmt vet test worker scripts compose monitoring secrets audit lab-up lab-down lab-test lab-load ghic-lock

check: fmt vet test worker scripts compose monitoring secrets

fmt:
	@out=$$(git ls-files '*.go' | xargs gofmt -l); if [ -n "$$out" ]; then echo "run gofmt on:"; echo "$$out"; exit 1; fi

vet:
	go mod verify
	go mod tidy -diff
	go vet ./...
	go vet -tags lab ./...
	go vet -tags lab,load ./tests/lab

test:
	go test -race -count=1 ./...

# The program that turns alerts into email.
worker:
	node --test infra/alert-mail/lib.test.mjs

scripts:
	shellcheck -x $(SCRIPTS)

# Every image must be pinned by digest, and every layout must be valid.
compose:
	@if grep -E '^[A-Z_]+_IMAGE=' infra/images.lock | grep -vE '@sha256:[0-9a-f]{64}$$'; then echo "not pinned by digest"; exit 1; fi
	infra/scripts/lab.sh compose config --quiet
	GITEON_MONITORING=off infra/scripts/lab.sh compose config --quiet
	GITEON_EDGE=off GITEON_ISOLATED=yes infra/scripts/lab.sh compose config --quiet

# Needs a running Docker, because the programs that read the files also check them.
monitoring:
	infra/scripts/check-monitoring.sh

secrets:
	$(GITLEAKS) git . --no-banner --redact

# Needs the network, so it is not part of check.
audit:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

lab-up:
	infra/scripts/lab.sh up

lab-down:
	infra/scripts/lab.sh down

lab-test:
	go test -tags lab -count=1 -timeout 30m -v ./tests/lab/

# How fast the lab is under heavy load, about 20 minutes. Nothing else should run on the machine meanwhile.
lab-load:
	go test -tags lab,load -count=1 -timeout 60m -run '^TestLoad' -v ./tests/lab/

ghic-lock:
	protocol/ghic/lock.sh
