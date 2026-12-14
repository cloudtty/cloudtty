# Build the manager binary
# golang 1.25.7+ fixes CVE-2025-68121 (crypto/tls accepts invalid certificates)
FROM golang:1.26.10 AS builder

ENV CGO_ENABLED=0
ENV GOOS=linux

WORKDIR /workspace
# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum
COPY vendor/ vendor/

# Copy the go source
COPY cmd/ cmd/
COPY pkg/ pkg/

# Build
RUN go build -mod=vendor -ldflags="-s -w" -a -o manager cmd/main.go && echo "Building GOARCH of $GOARCH.."

# Use distroless as minimal base image to package the manager binary
# Refer to https://github.com/GoogleContainerTools/distroless for more details
FROM gcr.io/distroless/base:nonroot
WORKDIR /
COPY --from=builder /workspace/manager /bin/manager
USER 65532:65532
