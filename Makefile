# renovate: datasource=go depName=github.com/golangci/golangci-lint/v2
GOLANGCI_LINT_VERSION := v2.16.0
# renovate: datasource=npm depName=@fission-ai/openspec
OPENSPEC_VERSION := 2.3.0
LINTER := $(CURDIR)/.tools/$(GOLANGCI_LINT_VERSION)/golangci-lint

.PHONY: check tools install-hooks docs-check wiki-lint wiki-index wiki-triage wiki-after-archive openspec-check

check: tools
	GOLANGCI_LINT="$(LINTER)" ./scripts/check.sh

tools: $(LINTER)

$(LINTER):
	mkdir -p "$(@D)"
	GOBIN="$(@D)" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

install-hooks:
	@git cat-file -e refs/heads/main:.githooks/pre-push || { echo 'Сначала влейте Git-хуки в main'; exit 1; }
	git config --local core.hooksPath .githooks

docs-check: wiki-lint openspec-check
	python3 -B scripts/wiki-index.py --check

wiki-lint:
	python3 -B scripts/wiki-lint.py

wiki-index:
	python3 -B scripts/wiki-index.py

wiki-triage:
	python3 -B scripts/wiki-triage.py

wiki-after-archive:
	python3 -B scripts/wiki-after-archive.py "$(CHANGE)"

openspec-check:
	test -f openspec/config.yaml
	OPENSPEC_TELEMETRY=0 npx --yes --package @fission-ai/openspec@$(OPENSPEC_VERSION) -- openspec validate --all --strict
