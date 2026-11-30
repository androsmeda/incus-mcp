# Static build, then a distroless image without a shell. Base images are pinned by digest.
FROM golang:1.26.10-alpine@sha256:87c65a688975c0b1d4585d204874c45ca78354670e3a5f11368c5a492303d696 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/incus-mcp .

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/incus-mcp /usr/local/bin/incus-mcp
# In a container it serves HTTP. INCUS_MCP_HTTP_TOKEN, INCUS_MCP_HTTP_ALLOWED_HOSTS and the
# connection settings (INCUS_MCP_URL and its certificate files) come from the environment.
ENV INCUS_MCP_TRANSPORT=http \
    INCUS_MCP_HTTP_ADDR=0.0.0.0:8000 \
    INCUS_MCP_STATE_DIR=/state
VOLUME /state
EXPOSE 8000
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/incus-mcp"]
