package cmd

import (
	"context"
	"errors"
	"os"
	"os/signal"

	"github.com/kubeorch/cli/internal/readonlymcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

var mcpCmd = &cobra.Command{
	Use:           "mcp",
	Short:         "Serve scoped read-only KubeOrch tools over MCP stdio",
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(command *cobra.Command, _ []string) error {
		client, err := readonlymcp.ConfigFromEnvironment()
		if err != nil {
			return err
		}
		ctx, cancel := signal.NotifyContext(command.Context(), os.Interrupt)
		defer cancel()
		transport := &mcp.StdioTransport{MaxLineLength: readonlymcp.MaxInputBytes}
		if err = readonlymcp.NewServer(client, version).Run(ctx, transport); err != nil && !errors.Is(err, context.Canceled) {
			return errors.New("MCP stdio session ended with an invalid or oversized protocol message")
		}
		return nil
	},
}

func init() { rootCmd.AddCommand(mcpCmd) }
