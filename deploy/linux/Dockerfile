# syntax=docker/dockerfile:1
# Hybrid Linux Server image for `agent-lite serve`:
#   Go control plane (`agent-lite serve`) + Node 22 LTS + `@anthropic-ai/sandbox-runtime`
#   (`bwrap` + `apply-seccomp` BPF + `socat` HTTP/SOCKS5 network-namespace bridge + `ripgrep`).

FROM golang:1.24-bookworm AS builder
WORKDIR /src
COPY app/ ./app/
WORKDIR /src/app
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/agent-lite ./cmd/agent-lite

FROM node:22-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
      bash \
      bubblewrap \
      ca-certificates \
      curl \
      git \
      openssh-client \
      python3 \
      ripgrep \
      socat \
    && rm -rf /var/lib/apt/lists/* \
    && npm install -g --no-audit --no-fund @anthropic-ai/sandbox-runtime@0.0.84 \
    && npm cache clean --force

RUN useradd --system --uid 10001 --create-home --home-dir /home/agentlite --shell /bin/bash agentlite \
    && mkdir -p /data && chown -R agentlite:agentlite /data

COPY --from=builder /out/agent-lite /usr/local/bin/agent-lite

USER agentlite
WORKDIR /home/agentlite
VOLUME ["/data"]
EXPOSE 19880

HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 \
  CMD curl -fsS http://127.0.0.1:19880/v2/info >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/agent-lite", "--data-dir", "/data", "serve"]
CMD ["--listen", ":19880", "--server-shell", "on", "--sandbox-driver", "srt"]
