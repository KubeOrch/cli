package cmd

import (
	"encoding/json"
	"github.com/kubeorch/cli/internal/recovery"
	"github.com/spf13/cobra"
)

func recoveryOutput(command *cobra.Command, result any) error {
	return json.NewEncoder(command.OutOrStdout()).Encode(result)
}
func newBackupCommand() *cobra.Command {
	backup := &cobra.Command{Use: "backup", Short: "Create or verify an explicit private cold Mongo/config snapshot", SilenceUsage: true}
	var source, key, output string
	create := &cobra.Command{Use: "create", Args: cobra.NoArgs, Short: "Archive one attested clean-stopped local Mongo instance and protected configuration", RunE: func(c *cobra.Command, _ []string) error {
		result, err := recovery.Create(c.Context(), source, key, output)
		if err != nil {
			return err
		}
		return recoveryOutput(c, result)
	}}
	create.Flags().StringVar(&source, "source", "", "Explicit protected recovery-source JSON file")
	create.Flags().StringVar(&key, "key-file", "", "Explicit protected raw 32-byte backup key")
	create.Flags().StringVar(&output, "output", "", "Absent absolute encrypted bundle path")
	for _, name := range []string{"source", "key-file", "output"} {
		_ = create.MarkFlagRequired(name)
	}
	var input, verifyKey string
	verify := &cobra.Command{Use: "verify", Args: cobra.NoArgs, Short: "Authenticate the complete private bundle without restoring it", RunE: func(c *cobra.Command, _ []string) error {
		result, err := recovery.Verify(input, verifyKey)
		if err != nil {
			return err
		}
		return recoveryOutput(c, result)
	}}
	verify.Flags().StringVar(&input, "input", "", "Explicit protected encrypted bundle")
	verify.Flags().StringVar(&verifyKey, "key-file", "", "Explicit protected raw 32-byte backup key")
	_ = verify.MarkFlagRequired("input")
	_ = verify.MarkFlagRequired("key-file")
	backup.AddCommand(create, verify, newBackupScheduleCommand())
	return backup
}
func init() { rootCmd.AddCommand(newBackupCommand()) }
