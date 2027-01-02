# syntax=docker/dockerfile:1
ARG GO_VERSION=1.26
FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
ENV GOTOOLCHAIN=local CGO_ENABLED=0
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
ARG MAIN_PACKAGE=.
RUN --mount=type=cache,target=/root/.cache/go-build \
    test "$(go list -mod=readonly -f '{{.Name}}' "$MAIN_PACKAGE")" = main && \
    go build -mod=readonly -trimpath -o /out/server "$MAIN_PACKAGE"

FROM scratch AS runtime
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/server /server
ENV PORT=8080
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/server"]
