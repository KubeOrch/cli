package cmd

import (
	"github.com/kubeorch/cli/internal/recovery"
	"github.com/spf13/cobra"
)

func newBackupScheduleCommand() *cobra.Command {
	schedule := &cobra.Command{Use: "schedule", Short: "Validate or run one explicitly enabled cold-backup schedule; install no OS task"}
	for _, run := range []bool{false, true} {
		enabled := run
		var file string
		name := "validate"
		if run {
			name = "run-once"
		}
		command := &cobra.Command{Use: name, Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			var result recovery.ScheduleResult
			var err error
			if enabled {
				result, err = recovery.RunOnce(c.Context(), file)
			} else {
				result, err = recovery.ValidateSchedule(file)
			}
			if err != nil {
				return err
			}
			return recoveryOutput(c, result)
		}}
		command.Flags().StringVar(&file, "schedule", "", "Explicit protected schedule JSON file")
		_ = command.MarkFlagRequired("schedule")
		schedule.AddCommand(command)
	}
	return schedule
}
