package main

import (
	"dev-support-agent/internal/bootstrap"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/graph"

	"github.com/spf13/cobra"
)

func newBenchmarkCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "benchmark",
		Short: "清理 t_acme 语义缓存并运行两轮并发压测",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			return bootstrap.WithServices(ctx, cfg, func(s bootstrap.Services) error {
				return graph.Benchmark(ctx, s.DB, s.Redis, s.Runner, out)
			})
		},
	}
}
