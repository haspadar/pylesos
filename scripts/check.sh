#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
: "${GOLANGCI_LINT:?Запустите make check}"

# Удаляем предыдущий отчёт, чтобы отказ не оставлял видимость свежего покрытия
rm -rf .coverage
"$GOLANGCI_LINT" config verify

unformatted=$(
    git ls-files --cached --others --exclude-standard --deduplicate -z -- '*.go' |
        while IFS= read -r -d '' file; do
            if [[ -f "$file" ]]; then
                printf './%s\0' "$file"
            fi
        done |
        xargs -0 gofmt -l
)
if [[ -n "$unformatted" ]]; then
    printf 'Требуется gofmt:\n%s\n' "$unformatted" >&2
    exit 1
fi

build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT
go build -mod=readonly -o "$build/pylesos" .

"$GOLANGCI_LINT" run ./...
mkdir -p .coverage
go test -mod=readonly -race -shuffle=on -covermode=atomic -coverpkg=./... -coverprofile=.coverage/coverage.out ./...
go tool cover -func=.coverage/coverage.out
go tool cover -html=.coverage/coverage.out -o .coverage/coverage.html

# Оба файла обязательны и для локального отчёта, и для артефакта CI
test -s .coverage/coverage.out
test -s .coverage/coverage.html
