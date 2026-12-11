# renovate: datasource=go depName=github.com/golangci/golangci-lint/v2
GOLANGCI_LINT_VERSION := v2.16.0
LINTER := $(CURDIR)/.tools/$(GOLANGCI_LINT_VERSION)/golangci-lint

.PHONY: check tools install-hooks

check: tools
	GOLANGCI_LINT="$(LINTER)" ./scripts/check.sh

tools: $(LINTER)

$(LINTER):
	mkdir -p "$(@D)"
	GOBIN="$(@D)" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

install-hooks:
	@git cat-file -e refs/heads/main:.githooks/pre-push || { echo 'Сначала влейте Git-хуки в main'; exit 1; }
	git config --local core.hooksPath .githooks
