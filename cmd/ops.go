package cmd

import (
	"encoding/json"
	"github.com/kubeorch/cli/internal/opsprobe"
	"github.com/spf13/cobra"
)

func newOpsCommand() *cobra.Command {
	ops := &cobra.Command{Use: "ops", Short: "Run explicit local operating evidence checks", SilenceUsage: true}
	var plan, directory, metrics string
	probe := &cobra.Command{Use: "probe", Args: cobra.NoArgs, Short: "Run fixed bounded unauthenticated Core/UI probes and record local transitions", RunE: func(c *cobra.Command, _ []string) error {
		report, err := opsprobe.Run(c.Context(), plan, directory, metrics)
		if err != nil {
			return err
		}
		return json.NewEncoder(c.OutOrStdout()).Encode(report)
	}}
	probe.Flags().StringVar(&plan, "plan", "", "Explicit protected monitoring plan JSON")
	probe.Flags().StringVar(&directory, "state", "", "Absolute private tool-owned state directory")
	probe.Flags().StringVar(&metrics, "metrics-file", "", "Optional fixed STATE/metrics.prom protected textfile output")
	_ = probe.MarkFlagRequired("plan")
	_ = probe.MarkFlagRequired("state")
	var validatePlan string
	validate := &cobra.Command{Use: "validate", Args: cobra.NoArgs, Short: "Validate the explicit monitoring plan and trust files without HTTP", RunE: func(c *cobra.Command, _ []string) error {
		proof, err := opsprobe.Validate(validatePlan)
		if err != nil {
			return err
		}
		return json.NewEncoder(c.OutOrStdout()).Encode(proof)
	}}
	validate.Flags().StringVar(&validatePlan, "plan", "", "Explicit protected monitoring plan JSON")
	_ = validate.MarkFlagRequired("plan")
	probe.AddCommand(validate)
	ops.AddCommand(probe)
	return ops
}
func init() { rootCmd.AddCommand(newOpsCommand()) }
