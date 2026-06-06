# Multistage build → static, distroless, non-root binary.
# CGO off works because modernc.org/sqlite is pure-Go.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /doorman ./cmd/doorman

FROM gcr.io/distroless/static-debian12
COPY --from=build /doorman /doorman
USER 65532:65532
ENTRYPOINT ["/doorman"]
CMD ["run"]
