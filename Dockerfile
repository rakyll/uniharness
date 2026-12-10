# syntax=docker/dockerfile:1

FROM golang:1.25-bookworm AS builder

WORKDIR /src
COPY go.mod go.sum ./
COPY . .

RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/uniharness ./cmd/uniharness

FROM node:22-bookworm-slim

# Optional agent CLIs installed into the image. Set to 0 to skip.
ARG INSTALL_AGY=1
ARG INSTALL_CLAUDE=1
ARG INSTALL_CODEX=1

RUN apt-get update && apt-get install -y --no-install-recommends \
      bash \
      ca-certificates \
      curl \
      git \
      jq \
      openssh-client \
      ripgrep \
    && rm -rf /var/lib/apt/lists/*

RUN set -eux; \
    pkgs=""; \
    if [ "$INSTALL_CLAUDE" = "1" ]; then pkgs="$pkgs @anthropic-ai/claude-code"; fi; \
    if [ "$INSTALL_CODEX" = "1" ]; then pkgs="$pkgs @openai/codex"; fi; \
    if [ -n "$pkgs" ]; then \
      npm install -g $pkgs; \
      npm cache clean --force; \
    fi

COPY --from=builder /out/uniharness /usr/local/bin/uniharness

# Run as a non-root user (Claude Code also requires non-root for bypass mode).
RUN useradd -m -s /bin/bash uniharness \
    && mkdir -p /workspace /home/uniharness/.uniharness \
    && chown -R uniharness:uniharness /workspace /home/uniharness

USER uniharness
ENV PATH="/home/uniharness/.local/bin:${PATH}"

RUN set -eux; \
    if [ "$INSTALL_AGY" = "1" ]; then \
      curl -fsSL https://antigravity.google/cli/install.sh | bash; \
    fi

WORKDIR /workspace

EXPOSE 7777

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD bash -c 'exec 3<>/dev/tcp/127.0.0.1/7777' || exit 1

# Publish only on loopback from the host (-p 127.0.0.1:7777:7777): the API has no auth.
ENTRYPOINT ["uniharness", "-addr", "0.0.0.0:7777"]
