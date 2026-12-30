package main

import (
	"fmt"

	"dev-support-agent/internal/bootstrap"
	"dev-support-agent/internal/config"
	"dev-support-agent/internal/memory"

	"github.com/spf13/cobra"
)

func newSeedDataCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "seed-data",
		Short: "清理 10 张业务表并写入演示数据",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			db, err := bootstrap.OpenDB(cfg)
			if err != nil {
				return err
			}
			defer db.Close()
			if err = memory.Seed(ctx, db); err != nil {
				return err
			}
			fmt.Fprintln(out, "[seed] 套餐 4、租户 4、用户 8、应用 3、密钥 4、接口 4、错误码 18、调用日志 1261（含剧本 21）、用量 7、账单 7")
			return nil

		},
	}
}
