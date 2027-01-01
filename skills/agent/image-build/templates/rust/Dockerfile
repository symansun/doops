# syntax=docker/dockerfile:1
ARG RUST_VERSION=1.101
FROM rust:${RUST_VERSION}-slim-bookworm AS build
WORKDIR /src
COPY . .
ARG BINARY
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    test -n "$BINARY" && cargo build --release --locked --bin "$BINARY" && \
    install -Dm755 "target/release/$BINARY" /out/server

FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/server /usr/local/bin/server
ENV PORT=8080
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/server"]
