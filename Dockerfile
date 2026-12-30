# syntax=docker/dockerfile:1
# Use AGENT_VARIANT=enabled only when restoring the agent.
ARG AGENT_VARIANT=disabled
FROM golang:1.27.1-bookworm AS build

WORKDIR /src

COPY go.mod go.sum ./

RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux \
    go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /server \
    ./cmd/bot

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /guard-gh ./cmd/gh
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /agent-shell ./cmd/agent-shell
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /ops-reminder ./cmd/ops-reminder

FROM debian:bookworm-slim AS tools

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates curl git bash tar gzip libstdc++6 jq ripgrep bsdextrautils \
    && rm -rf /var/lib/apt/lists/*

RUN mkdir -p /etc/apt/keyrings \
    && curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg \
    && chmod 644 /etc/apt/keyrings/githubcli-archive-keyring.gpg \
    && printf 'deb [arch=%s signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main\n' "$(dpkg --print-architecture)" > /etc/apt/sources.list.d/github-cli.list \
    && apt-get update && apt-get install -y --no-install-recommends gh \
    && rm -rf /var/lib/apt/lists/*

RUN useradd --uid 10001 --create-home bot \
    && mkdir -p /data /workspace/dicoco \
    && chown bot:bot /data

# CI resolves the official latest version on every run. A version that has not
# changed reuses this installation layer without downloading the binary again.
# Manual builds default to the official latest installer behavior.
FROM tools AS opencode
ARG OPENCODE_VERSION=latest
RUN curl -fsSL https://opencode.ai/v2/install -o /tmp/install-opencode.sh \
    && if [ "$OPENCODE_VERSION" = latest ]; then \
         bash /tmp/install-opencode.sh --no-modify-path; \
       else \
         bash /tmp/install-opencode.sh --version "$OPENCODE_VERSION" --no-modify-path; \
       fi \
    && cp /root/.opencode/bin/opencode /usr/local/bin/opencode

FROM tools AS runtime-enabled
RUN mkdir -p /usr/local/libexec && mv /usr/bin/gh /usr/local/libexec/dicoco-gh
COPY --from=build /guard-gh /usr/bin/gh
COPY --from=build /agent-shell /usr/local/libexec/agent-shell
COPY --from=opencode /usr/local/bin/opencode /usr/local/bin/opencode
COPY --from=build /server /server
COPY --from=build /ops-reminder /ops-reminder
COPY --chown=root:root go.mod go.sum /workspace/dicoco/
COPY --chown=root:root cmd /workspace/dicoco/cmd
COPY --chown=root:root internal /workspace/dicoco/internal
COPY --chown=root:root AGENTS.md README.md /workspace/dicoco/

# OpenCode runs for the operations agent only. AGENT_MENTIONS=true lets everyone
# call it by mention in other channels again.
ENV AGENT_ENABLED=true \
    AGENT_MENTIONS=false \
    OPS_AGENT_ENABLED=true \
    AGENT_SHELL=/usr/local/libexec/agent-shell \
    OPENCODE_DIRECTORY=/workspace/dicoco \
    OPENCODE_MODEL=openrouter/~deepseek/deepseek-flash-latest \
    XDG_DATA_HOME=/data/opencode/data \
    XDG_STATE_HOME=/data/opencode/state \
    XDG_CONFIG_HOME=/data/opencode/config \
    XDG_CACHE_HOME=/data/opencode/cache

USER bot
WORKDIR /workspace/dicoco

ENTRYPOINT ["/server"]

# The default image does not install OpenCode or its GitHub CLI tools.
FROM debian:bookworm-slim AS runtime-disabled
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --uid 10001 --create-home bot \
    && mkdir -p /workspace/dicoco
COPY --from=build /server /server
COPY --from=build /ops-reminder /ops-reminder
ENV AGENT_ENABLED=false OPS_AGENT_ENABLED=false
USER bot
WORKDIR /workspace/dicoco
ENTRYPOINT ["/server"]

FROM runtime-disabled AS runtime-ops-only
ENV OPS_AGENT_ENABLED=true

FROM runtime-${AGENT_VARIANT} AS runtime
