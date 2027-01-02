# Image URL to use all building/pushing image targets

# VERSION is the version of the binary.
REVISION ?= $(shell git describe --tags --dirty 2>/dev/null)

OPERATOR_IMG ?= ghcr.io/cloudtty/cloudshell-operator:$(REVISION)
TTY_IMG ?= ghcr.io/cloudtty/cloudshell:$(REVISION)
#NOTE: job.yaml.tmpl image should align with above

# Kylin-based cloudshell image (see docker/cloudshell/Dockerfile.kylin)
KYLIN_TTY_IMG ?= ghcr.io/cloudtty/cloudshell-kylin:$(REVISION)

# ENVTEST_K8S_VERSION refers to the version of kubebuilder assets to be downloaded by envtest binary.
ENVTEST_K8S_VERSION = 1.37

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# Setting SHELL to bash allows bash commands to be executed by recipes.
# This is a requirement for 'setup-envtest.sh' in the test target.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk commands is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	$(CONTROLLER_GEN) crd paths=./pkg/apis/... output:crd:dir=./charts/cloudtty/_crds

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./..."

.PHONY: verify-generated
verify-generated: manifests generate verify-codegen ## Verify that generated files are up to date.
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "Generated files are out of date. Run 'make generate manifests codegen' and commit the changes."; \
		git status --short; \
		git diff; \
		exit 1; \
	fi

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: verify-boilerplate
verify-boilerplate: ## Verify SPDX license headers and required license artifacts.
	bash hack/verify-boilerplate.sh

.PHONY: test
test: fmt vet envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) -p path)" go test $$(go list ./... | grep -v /test/e2e) -coverprofile cover.out

##@ Build

.PHONY: build
build: generate fmt vet ## Build manager binary.
	go build -o bin/manager cmd/main.go

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host.
	go run cmd/main.go

.PHONY: release
release: build-chart docker-build docker-push

.PHONY: docker-build
docker-build: test ## Build docker image with the manager.
	docker build -t ${OPERATOR_IMG} . -f docker/operator/Dockerfile
	docker build -t ${TTY_IMG} . -f docker/cloudshell/Dockerfile

.PHONY: docker-build-kylin
docker-build-kylin: ## Build the Kylin-based cloudshell docker image.
	docker build -t ${KYLIN_TTY_IMG} . -f docker/cloudshell/Dockerfile.kylin

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	docker push ${OPERATOR_IMG}
	docker push ${TTY_IMG}

.PHONY: docker-push-kylin
docker-push-kylin: ## Push the Kylin-based cloudshell docker image.
	docker push ${KYLIN_TTY_IMG}
##@ E2E Testing

.PHONY: test-e2e
test-e2e: ## Run e2e tests against an existing kind cluster.
	@command -v kind >/dev/null 2>&1 || { echo "kind is not installed. Please install kind first: https://kind.sigs.k8s.io/"; exit 1; }
	@command -v helm >/dev/null 2>&1 || { echo "helm is not installed. Please install helm first: https://helm.sh/"; exit 1; }
	go test ./test/e2e/ -v -ginkgo.v -timeout 30m

.PHONY: kind-create
kind-create: ## Create a kind cluster for e2e testing.
	kind create cluster --name kind --config test/e2e/kind-config.yaml || true

.PHONY: kind-delete
kind-delete: ## Delete the kind cluster.
	kind delete cluster --name kind

.PHONY: kind-load
kind-load: docker-build ## Build and load images into kind.
	kind load docker-image ${OPERATOR_IMG} --name kind
	kind load docker-image ${TTY_IMG} --name kind

# Local one-shot e2e: create cluster -> build & load images -> run tests
.PHONY: local-e2e-test
local-e2e-test: kind-create kind-load test-e2e ## Run full e2e flow locally.

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: generate-yaml
generate-yaml: kustomize
	$(KUSTOMIZE) build config/crd  > cloud_shell_crd.yaml

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	$(KUSTOMIZE) build config/crd | kubectl apply -f -

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	$(KUSTOMIZE) build config/crd | kubectl delete --ignore-not-found=$(ignore-not-found) -f -

.PHONY: deploy
deploy: manifests kustomize ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	cd config/manager && $(KUSTOMIZE) edit set image controller=${OPERATOR_IMG}
	$(KUSTOMIZE) build config/default | kubectl apply -f -

.PHONY: undeploy
undeploy: ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	$(KUSTOMIZE) build config/default | kubectl delete --ignore-not-found=$(ignore-not-found) -f -

.PHONY: codegen
codegen:
	./hack/update-codegen.sh

.PHONY: verify-codegen
verify-codegen: ## Verify that generated client code is up to date.
	bash hack/verify-codegen.sh

.PHONY: build-chart
build-chart:
	helm package ./charts/cloudtty --dependency-update --destination .  --app-version $(REVISION)

CONTROLLER_TOOLS_VERSION ?= v0.23.0
CONTROLLER_GEN = $(PROJECT_DIR)/bin/controller-gen/$(CONTROLLER_TOOLS_VERSION)/controller-gen
.PHONY: controller-gen
controller-gen: ## Install controller-gen locally if necessary.
	@if [ ! -x "$(CONTROLLER_GEN)" ]; then \
		set -e; \
		echo "Installing controller-gen $(CONTROLLER_TOOLS_VERSION)"; \
		mkdir -p "$(dir $(CONTROLLER_GEN))"; \
		GOBIN="$(dir $(CONTROLLER_GEN))" go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION); \
	fi

KUSTOMIZE = $(shell pwd)/bin/kustomize
.PHONY: kustomize
kustomize: ## Download kustomize locally if necessary.
	$(call go-get-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v3@v3.8.7)

ENVTEST = $(shell pwd)/bin/setup-envtest
.PHONY: envtest
envtest: ## Download envtest-setup locally if necessary.
	$(call go-get-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest@latest)

# go-get-tool will 'go get' any package $2 and install it to $1.
PROJECT_DIR := $(shell dirname $(abspath $(lastword $(MAKEFILE_LIST))))
define go-get-tool
@[ -f $(1) ] || { \
set -e ;\
TMP_DIR=$$(mktemp -d) ;\
cd $$TMP_DIR ;\
go mod init tmp ;\
echo "Downloading $(2)" ;\
GOBIN=$(PROJECT_DIR)/bin go get $(2) ;\
rm -rf $$TMP_DIR ;\
}
endef

.PHONY: helmdoc
helmdoc:
ifeq (, $(shell which readme-generator))
	@{ \
	set -e ;\
	echo 'installing readme-generator-for-helm' ;\
	npm install -g @bitnami/readme-generator-for-helm ;\
	}
endif

helm-doc-gen: helmdoc
	readme-generator -v charts/cloudtty/values.yaml -r charts/cloudtty/README.md
