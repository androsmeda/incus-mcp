package serve

import (
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/config"
)

// NewServerForTest exposes the configured http.Server to the external tests.
func NewServerForTest(s *mcp.Server, c *config.Config) *http.Server { return newServer(s, c) }
