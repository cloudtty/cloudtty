#!/usr/bin/env bash
#
# Copyright The CloudTTY Authors.
#
# SPDX-License-Identifier: Apache-2.0

# Verifies that every tracked non-vendored Go file carries the exact license
# header block from hack/boilerplate.go.txt and that the license files exist.

set -o errexit
set -o nounset
set -o pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${REPO_ROOT}"

if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  echo "ERROR: ${BASH_SOURCE[0]} must run inside a git work tree" >&2
  exit 1
fi

SPDX_TAG='SPDX-License-Identifier: Apache-2.0'
COPYRIGHT='Copyright The CloudTTY Authors.'
BOILERPLATE='hack/boilerplate.go.txt'

failed=0

fail() {
  echo "ERROR: $*" >&2
  failed=1
}

# Validate the template itself first so a truncated template cannot silently
# propagate a broken header into every file.
for required in "${SPDX_TAG}" "${COPYRIGHT}" \
  'Licensed under the Apache License, Version 2.0' \
  'limitations under the License.'; do
  if ! grep -qF "${required}" "${BOILERPLATE}"; then
    fail "${BOILERPLATE} is missing required text '${required}'"
  fi
done

# Compare the whole header block rather than individual lines. Scan only files
# in the git index (tracked or staged) so untracked local scratch files do not
# fail local runs. Build tags or markers before the comment block are allowed.
expected_header="$(cat "${BOILERPLATE}")"

count=0
while IFS= read -r file; do
  count=$((count + 1))
  head_block="$(head -c 4096 "${file}")"
  if [[ "${head_block}" != *"${expected_header}"* ]]; then
    fail "${file} does not match the header block in ${BOILERPLATE} near the top of the file"
  fi
done < <(git ls-files -- '*.go' \
  ':(exclude)vendor/*' \
  ':(exclude)bin/*' \
  ':(exclude)testbin/*')

if [[ ${count} -eq 0 ]]; then
  fail "no tracked Go files found; something is wrong with the scan"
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

echo "Verified ${count} tracked Go files and license artifacts."
