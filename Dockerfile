FROM golang:bookworm AS builder

ENV GOTOOLCHAIN=auto
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

RUN CGO_ENABLED=0 go build -o /out/breaker ./cmd/breaker && \
    CGO_ENABLED=0 go build -o /out/example-infra-mcp ./cmd/example-infra-mcp && \
    CGO_ENABLED=0 go build -o /out/example-notify-mcp ./cmd/example-notify-mcp

FROM debian:bookworm-slim

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates && \
    rm -rf /var/lib/apt/lists/*

COPY --from=builder /out/breaker /usr/local/bin/breaker
COPY --from=builder /out/example-infra-mcp /usr/local/bin/example-infra-mcp
COPY --from=builder /out/example-notify-mcp /usr/local/bin/example-notify-mcp

ENV HOST=0.0.0.0
ENV PORT=3001
EXPOSE 3001

CMD ["breaker", "serve"]
