FROM node:24-bookworm-slim@sha256:115c0283a4266dd3efe6c0cd3841738842d8fd66fb8b4fd2eebbaee2ff7d27b8 AS node
FROM golangci/golangci-lint:v2.8.0@sha256:bebcfa63db7df53e417845ed61e4540519cf74fcba22793cdd174b3415a9e4e2 AS lint
FROM golang:1.25-bookworm@sha256:3b4a11519ad929d1e1d261a12cff056f0c85b735253d7d861346b9c6f8b36437

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git openssh-client python3 rclone unzip \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --shell /bin/bash developer \
    && mkdir -p /home/developer/.cache/go-build /home/developer/go \
        /home/developer/.vscode-server /home/developer/.vscode-server-insiders \
        /home/developer/.codex \
    && chmod 700 /home/developer/.codex \
    && chown -R developer:developer /home/developer
COPY --from=lint /usr/bin/golangci-lint /usr/local/bin/golangci-lint
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
    && node --version && npm --version && npx --version
ENV CODEX_HOME=/home/developer/.codex
ENV GOPATH=/home/developer/go
ENV GOCACHE=/home/developer/.cache/go-build
ENV PATH=/usr/local/go/bin:/home/developer/go/bin:/usr/local/bin:/usr/bin:/bin
USER developer
WORKDIR /workspaces/photo-copy
CMD ["sleep", "infinity"]
