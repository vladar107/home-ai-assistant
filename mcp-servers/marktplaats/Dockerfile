# syntax=docker/dockerfile:1.7

# Upstream publishes no image, so this builds its source at one reviewed commit. Bump UPSTREAM_SHA
# and UPSTREAM_SHA256 together, in their own commit, after reading the upstream diff.
ARG PYTHON_IMAGE=python:3.12-slim-trixie@sha256:df5f432ededef71dda688441d1e57f631b2427541ac6cce5cf65da41745d3f76

FROM ghcr.io/astral-sh/uv:0.13.17@sha256:8378047194bd6f361220fb1a9af9cebb3f348ae967f2c7d5997d47fc3dd64fe9 AS uv

FROM ${PYTHON_IMAGE} AS build
ARG UPSTREAM_SHA=98632c94d4973dab5bca53b8af5c8fd9715e7af5
ARG UPSTREAM_SHA256=af5b2cc5699071c90938bb37bda8e4a5ec25cf5823a1dda4aea846993d0427b2
ADD --checksum=sha256:${UPSTREAM_SHA256} \
    https://github.com/jasp-nerd/marktplaats-mcp/archive/${UPSTREAM_SHA}.tar.gz /tmp/upstream.tar.gz
WORKDIR /app
RUN tar -xzf /tmp/upstream.tar.gz --strip-components=1 -C /app
COPY --from=uv /uv /bin/uv
# Only the hash-locked wheels are installed. The project itself is copied as source below, so no
# build backend, which the lock file does not pin, ever runs.
ENV UV_COMPILE_BYTECODE=1 UV_LINK_MODE=copy UV_PYTHON_DOWNLOADS=0 UV_NO_BUILD=1
RUN uv sync --frozen --no-dev --no-install-project

FROM ${PYTHON_IMAGE}
COPY --from=build /app/.venv /app/.venv
COPY --from=build /app/src/marktplaats_mcp /app/src/marktplaats_mcp
RUN useradd --no-create-home --uid 1000 mcp
ENV PATH=/app/.venv/bin:$PATH \
    PYTHONPATH=/app/src \
    PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    MALLOC_ARENA_MAX=2
USER mcp
EXPOSE 8000
CMD ["python", "-m", "marktplaats_mcp.server"]
