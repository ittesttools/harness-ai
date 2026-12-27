package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"harness/internal/mcpserver"
)

func init() { services["mcp"] = (*cli).mcp }

// mcp serve un agente su stdio. Il token arriva dall'ambiente: negli argomenti
// lo vedrebbero gli altri processi.
func (c *cli) mcp(ctx context.Context, o options) error {
	if len(o.args) != 0 {
		return errUsage
	}
	port, err := o.number("port", defaultPort)
	if err != nil {
		return err
	}
	token := os.Getenv("HARNESS_TOKEN")
	if token == "" {
		return errors.New("manca HARNESS_TOKEN: crea un accesso con `harness tokens add NOME --scope read,run`")
	}
	client, err := mcpserver.New(fmt.Sprintf("http://127.0.0.1:%d", port), token)
	if err != nil {
		return err
	}
	return mcpserver.Server(client, version).Run(ctx, &mcp.StdioTransport{})
}
