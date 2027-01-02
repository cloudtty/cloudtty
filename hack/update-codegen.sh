#!/usr/bin/env bash

set -o errexit
set -o nounset
set -o pipefail
set -ex

# For all commands, the working directory is the parent directory(repo root).
REPO_ROOT=$(git rev-parse --show-toplevel)
cd "${REPO_ROOT}"

CODEGEN_VERSION=$(go list -mod=mod -m -f '{{.Version}}' k8s.io/code-generator)
export GOBIN="${REPO_ROOT}/bin/code-generator/${CODEGEN_VERSION}"
export KUBE_CODEGEN_TAG="${CODEGEN_VERSION}"
mkdir -p "${GOBIN}"

source "${REPO_ROOT}/vendor/k8s.io/code-generator/kube_codegen.sh"

echo "Generating with register-gen"
GO111MODULE=on go install "k8s.io/code-generator/cmd/register-gen@${CODEGEN_VERSION}"
rm -f "${REPO_ROOT}/pkg/apis/cloudshell/v1alpha1/register.go"
"${GOBIN}/register-gen" \
  --go-header-file "${REPO_ROOT}/hack/boilerplate.go.txt" \
  --output-file register.go \
  github.com/cloudtty/cloudtty/pkg/apis/cloudshell/v1alpha1

kube::codegen::gen_client \
  --with-watch \
  --output-dir "${REPO_ROOT}/pkg/generated" \
  --output-pkg "github.com/cloudtty/cloudtty/pkg/generated" \
  --boilerplate "${REPO_ROOT}/hack/boilerplate.go.txt" \
  "${REPO_ROOT}/pkg/apis"
