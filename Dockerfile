# Multistage build → static, distroless, non-root binary.
# CGO off works because modernc.org/sqlite is pure-Go.
FROM golang:1.26.2 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /doorman ./cmd/doorman
# Pre-create /data owned by the nonroot user: the final stage has no shell to
# chown it, and Docker seeds a fresh named volume's ownership from whatever
# already exists at the mount point in the image.
RUN mkdir -p /data && chown 65532:65532 /data

FROM gcr.io/distroless/static-debian12
COPY --from=build /doorman /doorman
COPY --from=build --chown=65532:65532 /data /data
USER 65532:65532
ENTRYPOINT ["/doorman"]
CMD ["serve"]
