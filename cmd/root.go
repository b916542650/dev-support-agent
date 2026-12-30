package main

import (
	"context"
	"io"

	"github.com/spf13/cobra"
)

func run(ctx context.Context, args []string, out io.Writer) error {
	web := newWebCommand()
	root := &cobra.Command{
		Use:           "dev-support-agent",
		Short:         "DevSupport 命令行工具，无参数时启动 HTTP 服务",
		Args:          cobra.NoArgs,
		RunE:          web.RunE,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(web, newInitDBCommand(), newSeedDataCommand(), newLoadDataCommand(), newEvalCommand(), newBenchmarkCommand())
	root.SetArgs(append([]string{}, args...))
	root.SetOut(out)
	return root.ExecuteContext(ctx)
}
