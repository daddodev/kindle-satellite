# The renderer: Chromium plus the Go program that streams the page.
FROM golang:1.26-alpine3.23 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /renderer ./cmd/renderer

FROM alpine:3.23
# Noto covers Latin, Greek and Cyrillic; the emoji font keeps emoji from
# rendering as boxes.
RUN apk add --no-cache chromium font-noto font-noto-emoji tzdata ca-certificates
COPY --from=build /renderer /usr/local/bin/renderer
USER 1000:1000
ENV HOME=/tmp
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/renderer"]
CMD ["-config", "/etc/renderer/renderer.yaml"]
