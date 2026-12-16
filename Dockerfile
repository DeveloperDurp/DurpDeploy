# syntax=harbor.durp.info/dockerhub/docker/dockerfile:1
# Multi-stage build for durpdeploy.
# Builder generates templ files, bundles CSS/JS, and compiles a static Go binary.
# Runtime is a minimal Alpine image with a non-root application user and the
# Docker and Podman clients used by the embedded agent.

# Node.js 24.22.3 on Alpine 3.24 retains its bundled license notices.
FROM harbor.durp.info/dockerhub/library/node:24.22.3-alpine3.24@sha256:116b800c3754b440ee0aa3ed2f20f5bf3d99a554bfd9adeea09ea8017f6e85f5 AS node

# Merge requests can supply the static generator and cached Go packages.
FROM scratch AS ci-tools
FROM scratch AS ci-go-cache
FROM scratch AS ci-helm

# Stage 1: Go 1.26.12 Alpine builder, pinned by digest.
FROM harbor.durp.info/dockerhub/library/golang:1.26.12-alpine3.24@sha256:331a6c8bb44067c328e5bf9b1dece056b1583432ece8f14fd160166c12fc98ef AS builder

# Install build tooling (Node/npm for Tailwind/esbuild, make for the Makefile, git
# and ca-certificates for Go module proxy / npm registry HTTPS fetches).
# hadolint ignore=DL3018
RUN apk add --no-cache bash ca-certificates curl git libatomic libstdc++ make
COPY --from=node /usr/local/ /usr/local/
RUN node --version && npm --version

COPY scripts/install_helm_renderer.sh /tmp/install_helm_renderer.sh
COPY --from=ci-helm / /out/helm/
RUN bash /tmp/install_helm_renderer.sh /out/helm

WORKDIR /build

# Match the server's build flags so Go can reuse packages compiled for templ.
COPY go.mod go.sum ./
RUN go mod download
RUN --mount=type=bind,from=ci-tools,target=/ci-tools \
    if [ -x /ci-tools/templ ]; then \
        cp /ci-tools/templ /usr/local/bin/templ; \
    else \
        CGO_ENABLED=0 go build -trimpath -o /usr/local/bin/templ github.com/a-h/templ/cmd/templ; \
    fi

# Copy Node dependency files and install them deterministically before copying
# the full source tree, so node_modules is cached independently of source edits.
COPY package.json package-lock.json ./
RUN npm ci --ignore-scripts

# Copy the full source tree (views, static, migrations, queries, etc.).
COPY . .

ARG BUILD_VERSION=dev
ARG BUILD_COMMIT=unknown
ARG BUILD_NUMBER=unknown
ARG BUILD_MODIFIED=false

# Generate templ files, build CSS/JS bundles + swagger-ui assets, then
# compile the Go binary in the same layer. CGO_ENABLED=0 is required because
# the project uses modernc.org/sqlite, which is pure Go and does not need
# CGO. -w -s strips debug info and the symbol table; -trimpath removes build
# paths.
#
# ponytail: swagger-ui-copy is the only step that materializes
# static/swagger-ui/ (the //go:embed pattern in static/static.go needs the
# files at build time; the directory is .gitignore'd). tailwind-build and
# js-build do not produce it.
# npm ci already installed the locked dependencies above.
RUN --mount=type=bind,from=ci-go-cache,target=/ci-go-cache,rw \
    if [ -d /ci-go-cache/00 ]; then export GOCACHE=/ci-go-cache; fi && \
    templ generate && \
    make -o npm-install tailwind-build js-build swagger-ui-copy && \
    CGO_ENABLED=0 GOOS=linux bash scripts/build_server.sh -trimpath -o /out/durpdeploy && \
    /out/durpdeploy version

# Stage 2: runtime
FROM harbor.durp.info/dockerhub/library/alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

ARG BUILD_VERSION=dev
ARG BUILD_COMMIT=unknown
ARG BUILD_NUMBER=unknown
LABEL org.opencontainers.image.version=$BUILD_VERSION \
      org.opencontainers.image.revision=$BUILD_COMMIT \
      info.durpdeploy.build-number=$BUILD_NUMBER

# Install runtime essentials and socket clients. su-exec changes from the
# short-lived entrypoint identity to the stable non-root application user.
# Override BusyBox and OpenSSL versions shipped in the pinned Alpine base.
# hadolint ignore=DL3018
RUN apk add --no-cache 'bash' 'busybox-binsh>=1.37.0-r32' 'busybox>=1.37.0-r32' \
	'ca-certificates' 'docker-cli' 'git>=2.54.1-r0' 'libcrypto3>=3.5.10-r0' \
	'libssl3>=3.5.10-r0' 'musl-utils>=1.2.5-r4' 'musl>=1.2.5-r4' \
	'podman-remote' 'ssl_client>=1.37.0-r32' 'su-exec' 'tini' && \
	adduser -D -u 10001 durpdeploy && \
	ln -s /usr/bin/podman-remote /usr/bin/podman

# Data directory for the SQLite database and WAL files. Chown to the runtime
# user and declare it a volume so it can be mounted from the host.
WORKDIR /data
RUN mkdir -p /var/lib/durpdeploy/agent-identity && \
	chown durpdeploy:durpdeploy \
		/data /var/lib/durpdeploy/agent-identity && \
	chmod 0700 /data /var/lib/durpdeploy/agent-identity
VOLUME ["/data"]

# Copy the binary from the builder. Keep it owned by root so it cannot be
# tampered with at runtime, and make it world-executable.
COPY --from=builder /out/durpdeploy /usr/local/bin/durpdeploy
COPY --from=builder /out/helm/helm /usr/local/bin/helm
COPY --from=builder /out/helm/helm-LICENSE /usr/share/licenses/helm/LICENSE
COPY .gitlab/licenses/helm-renderer-NOTICES /usr/share/licenses/helm/THIRD-PARTY-NOTICES
COPY LICENSE.go-authors /usr/share/licenses/durpdeploy/LICENSE.go-authors
COPY .gitlab/licenses/git-2.54.1-COPYING /usr/share/licenses/git/COPYING
COPY .gitlab/licenses/tini-0.19.0-LICENSE /usr/share/licenses/tini/LICENSE
COPY .gitlab/licenses/go-difflib-LICENSE /usr/share/licenses/durpdeploy/go-difflib-LICENSE
COPY .gitlab/licenses/gobwas-glob-LICENSE /usr/share/licenses/durpdeploy/gobwas-glob-LICENSE
COPY container-entrypoint.sh /usr/local/bin/container-entrypoint
RUN chmod 0755 /usr/local/bin/durpdeploy /usr/local/bin/container-entrypoint

ENV DURPDEPLOY_EXECUTION_BOUNDARY=service \
	HOME=/home/durpdeploy \
	XDG_CONFIG_HOME=/tmp \
	TMPDIR=/data/tmp
USER 10001:10001

# The application listens on port 8080 (hardcoded in cmd/server/main.go).
EXPOSE 8080 23187

# Use ENTRYPOINT so the binary is the fixed executable for subcommands such as
# `admin create`, `audit prune`, and `secret-key rotate`, as well as the default
# HTTP server.
ENTRYPOINT ["/usr/local/bin/container-entrypoint"]

# Probe the /login endpoint. It returns a 303 redirect when the server is alive,
# which is enough for an orchestrator to consider the container healthy.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["wget", "-q", "-O", "/dev/null", "http://localhost:8080/login"]
