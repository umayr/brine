package main

import (
	"flag"

	"github.com/umayr/brine/internal/config"
)

func registerMetricsHistoryFlags(flags *flag.FlagSet, cfg *config.Config) {
	flags.BoolVar(&cfg.MetricsHistoryEnabled, "metrics-history-enabled", false, "record each host's CPU, memory and disk once a minute, for the host pages' history charts (read at startup)")
	flags.StringVar(&cfg.MetricsHistoryDir, "metrics-history-dir", "", "existing folder for metrics-history.db (default: the data folder)")
	flags.IntVar(&cfg.MetricsHistoryMaxPages, "metrics-history-max-pages", 0, "drop the oldest samples once metrics-history.db reaches this many 4 KiB pages (default: no limit)")
}
