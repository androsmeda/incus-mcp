# Static build, then a distroless image without a shell. Base images are pinned by digest.
FROM golang:1.26.11-alpine@sha256:ecb67f987aa1a57794c91d19ade7ae0209f2f0f5496aaef9e6ae85ddf92d02ab AS build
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
EXPOSE 8000
# The MCP Registry checks this label to confirm the image belongs to the listed server.
LABEL io.modelcontextprotocol.server.name="io.github.androsmeda/incus-mcp"
USER 65532:65532
# WORKDIR after USER creates /state owned by the server user, so the audit log can be written
# without a mounted volume too; VOLUME after it keeps that ownership.
WORKDIR /state
VOLUME /state
ENTRYPOINT ["/usr/local/bin/incus-mcp"]
