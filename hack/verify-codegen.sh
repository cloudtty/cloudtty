#!/usr/bin/env bash

set -o errexit
set -o nounset
set -o pipefail

SCRIPT_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
DIFFROOT="${SCRIPT_ROOT}/pkg"
TMP_ROOT=$(mktemp -d "${SCRIPT_ROOT}/.codegen-verify.XXXXXX")
TMP_DIFFROOT="${TMP_ROOT}/pkg"

cleanup() {
  if [[ -d "${TMP_DIFFROOT}" ]]; then
    rm -rf "${DIFFROOT}"
    cp -a "${TMP_DIFFROOT}" "${DIFFROOT}"
  fi
  rm -rf "${TMP_ROOT}"
}
trap cleanup EXIT

cp -a "${DIFFROOT}" "${TMP_DIFFROOT}"

bash "${SCRIPT_ROOT}/hack/update-codegen.sh"
echo "diffing ${DIFFROOT} against freshly generated codegen"
ret=0
diff -Naupr "${TMP_DIFFROOT}" "${DIFFROOT}" || ret=$?
if [[ $ret -eq 0 ]]; then
  echo "${DIFFROOT} up to date."
else
  echo "${DIFFROOT} is out of date. Please run hack/update-codegen.sh"
  exit 1
fi
