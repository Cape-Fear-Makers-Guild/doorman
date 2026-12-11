# syntax=docker/dockerfile:1
# Multistage build → static, distroless, non-root binary.
# CGO off works because modernc.org/sqlite is pure-Go.
FROM golang:1.26.12 AS build
WORKDIR /src
# The deps layer below and the final build must agree on these, or the
# compiled deps in GOCACHE won't match and the final build recompiles them.
ENV CGO_ENABLED=0 GOFLAGS=-trimpath
COPY go.mod go.sum ./
# Download and compile the third-party packages in a layer keyed only on
# go.mod/go.sum. Compiling them (modernc.org/sqlite above all) is most of a
# cold build, so a source-only change reuses this layer and just compiles
# doorman's own packages. The list is the binary's direct third-party imports;
# it's only an optimization, so a stale list still builds correctly — a
# missing package just gets compiled in the final step instead. Regenerate:
#   go list -deps -f '{{if not .Standard}}{{if eq .Module.Path "github.com/cfmakers/doorman"}}{{join .Imports "\n"}}{{end}}{{end}}' ./cmd/doorman | sort -u | grep '\.' | grep -v doorman
RUN go mod download && go build \
      github.com/a-h/templ \
      github.com/a-h/templ/runtime \
      github.com/bwmarrin/discordgo \
      github.com/google/uuid \
      github.com/spf13/cobra \
      golang.org/x/oauth2/google \
      google.golang.org/api/admin/directory/v1 \
      google.golang.org/api/gmail/v1 \
      google.golang.org/api/googleapi \
      google.golang.org/api/option \
      modernc.org/sqlite
COPY . .
RUN go build -ldflags="-s -w" -o /doorman ./cmd/doorman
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
