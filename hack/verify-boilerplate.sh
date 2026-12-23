#!/usr/bin/env bash

# Verifies that every non-vendored Go file carries the project's license header
# and that the license files are present at the repository root.

set -o errexit
set -o nounset
set -o pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${REPO_ROOT}"

SPDX_TAG='SPDX-License-Identifier: Apache-2.0'
COPYRIGHT='Copyright 2022-2026 The CloudTTY Authors.'
BOILERPLATE='hack/boilerplate.go.txt'

failed=0

fail() {
  echo "ERROR: $*" >&2
  failed=1
}

# The template used by controller-gen must match what we enforce below.
if ! grep -qF "${SPDX_TAG}" "${BOILERPLATE}" || ! grep -qF "${COPYRIGHT}" "${BOILERPLATE}"; then
  fail "${BOILERPLATE} must declare '${SPDX_TAG}' and '${COPYRIGHT}'"
fi

count=0
while IFS= read -r file; do
  count=$((count + 1))
  # Build constraints may precede the license block, so inspect the file head.
  head_block="$(head -n 25 "${file}")"
  if ! grep -qF "${SPDX_TAG}" <<<"${head_block}"; then
    fail "${file} is missing '${SPDX_TAG}' in its header"
  elif ! grep -qF "${COPYRIGHT}" <<<"${head_block}"; then
    fail "${file} is missing '${COPYRIGHT}' in its header"
  fi
done < <(find . -name '*.go' \
  -not -path './vendor/*' \
  -not -path './.git/*' \
  -not -path './bin/*' \
  -not -path './testbin/*' \
  | sort)

if [[ ${count} -eq 0 ]]; then
  fail "no Go files found; something is wrong with the scan"
fi

# License files that must exist at the repository root and in the ttyd subtree.
[[ -s LICENSE ]] || fail "LICENSE is missing or empty"
[[ -s html/LICENSE ]] || fail "html/LICENSE is missing or empty"
grep -q 'Apache License' LICENSE || fail "root LICENSE is not Apache-2.0"
grep -q 'MIT License' html/LICENSE || fail "html/LICENSE is not the ttyd MIT license"

if [[ ${failed} -ne 0 ]]; then
  echo "License verification failed. Add the header from ${BOILERPLATE} to the files listed above." >&2
  exit 1
fi

echo "Verified ${count} Go files and license artifacts."
