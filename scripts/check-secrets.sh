#!/usr/bin/env bash
set -euo pipefail

: "${GITLEAKS_IMAGE:?GITLEAKS_IMAGE is required}"

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
git init --quiet --bare "$scratch/repo"
head=$(git rev-parse --verify HEAD)
revisions=("$head")
range=$head
if [[ -n "${BASE_SHA:-}" ]]; then
    base=$(git rev-parse --verify "${BASE_SHA}^{commit}")
    revisions+=("$base")
    range="$base..$head"
fi
# Import Git objects only. A PR's working tree cannot supply scanner configuration.
git --git-dir="$scratch/repo" fetch --quiet --no-tags "$PWD" "${revisions[@]}"
commits=$(git --git-dir="$scratch/repo" rev-list --count "$range")
if [[ "$commits" == 0 ]]; then
    printf 'В диапазоне Gitleaks нет коммитов\n' >&2
    exit 1
fi
printf 'Коммитов в диапазоне Gitleaks: %s\n' "$commits"

docker run --rm --network none --volume "$scratch/repo:/repo:ro" \
    --env GIT_CONFIG_COUNT=1 --env GIT_CONFIG_KEY_0=safe.directory --env GIT_CONFIG_VALUE_0=/repo \
    "$GITLEAKS_IMAGE" git --redact --no-banner --no-color --ignore-gitleaks-allow \
    --log-opts="--diff-merges=first-parent $range" /repo 2>&1 | tee "$scratch/scan.log"
if grep -Eq '(^|[[:space:]])(ERR|FTL)([[:space:]]|$)' "$scratch/scan.log"; then
    printf 'Gitleaks сообщил об ошибке сканирования\n' >&2
    exit 1
fi
