# Build the bridge binary. The bridge serves browser WebSocket sessions and
# hosts in-process sandbox adapters. One bridge Pod per CloudShell.
FROM golang:1.21.11 AS builder

ENV CGO_ENABLED=0
ENV GOOS=linux

WORKDIR /workspace
COPY go.mod go.mod
COPY go.sum go.sum
COPY vendor/ vendor/
COPY cmd/ cmd/
COPY pkg/ pkg/

RUN go build -mod=vendor -ldflags="-s -w" -a -o bridge ./cmd/bridge && echo "Built bridge for $GOARCH"

# Minimal runtime. The process only needs a CA bundle for backend TLS; use a
# distroless base with root CA.
FROM gcr.io/distroless/base-debian12:nonroot
WORKDIR /
COPY --from=builder /workspace/bridge /bin/bridge
USER 65532:65532
EXPOSE 7681
ENTRYPOINT ["/bin/bridge"]
