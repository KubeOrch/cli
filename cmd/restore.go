package cmd

import (
	"github.com/kubeorch/cli/internal/recovery"
	"github.com/spf13/cobra"
)

func newRestoreCommand() *cobra.Command {
	var o recovery.RestoreOptions
	restore := &cobra.Command{Use: "restore", Short: "Prepare an explicit fresh local recovery target", SilenceUsage: true}
	prepare := &cobra.Command{Use: "prepare", Args: cobra.NoArgs, Short: "Authenticate and restore only into fresh private directories and labelled volumes; leave services stopped", RunE: func(c *cobra.Command, _ []string) error {
		result, err := recovery.Restore(c.Context(), o)
		if err != nil {
			return err
		}
		return recoveryOutput(c, result)
	}}
	prepare.Flags().StringVar(&o.Input, "input", "", "Explicit protected encrypted bundle")
	prepare.Flags().StringVar(&o.KeyFile, "key-file", "", "Explicit protected raw 32-byte backup key")
	prepare.Flags().StringVar(&o.Target, "target", "", "Absent absolute target directory")
	prepare.Flags().StringVar(&o.TargetID, "target-id", "", "Explicit fresh nonzero UUID")
	prepare.Flags().StringVar(&o.ExpectedMongoImage, "expect-mongo-image", "", "Exact source Docker image ID (sha256:...)")
	prepare.Flags().StringVar(&o.DockerHost, "docker-host", "", "Explicit local Docker unix socket or npipe endpoint")
	for _, name := range []string{"input", "key-file", "target", "target-id", "expect-mongo-image", "docker-host"} {
		_ = prepare.MarkFlagRequired(name)
	}
	restore.AddCommand(prepare)
	return restore
}
func init() { rootCmd.AddCommand(newRestoreCommand()) }
