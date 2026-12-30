package main

import (
	"dev-support-agent/internal/bootstrap"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/graph"

	"github.com/spf13/cobra"
)

func newEvalCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "eval",
		Short: "清理评估相关缓存并运行评估集，可能创建工单",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			return bootstrap.WithServices(ctx, cfg, func(s bootstrap.Services) error {
				result, err := graph.Evaluate(ctx, s.Redis, s.Runner)
				if err != nil {
					return err
				}
				graph.PrintEvaluation(out, result)
				return nil
			})
		},
	}
}
