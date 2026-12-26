package main

import (
	"flag"

	"github.com/umayr/brine/internal/config"
)

func registerMetricsHistoryFlags(flags *flag.FlagSet, cfg *config.Config) {
	flags.BoolVar(&cfg.MetricsHistoryEnabled, "metrics-history-enabled", false, "record each host's CPU, memory and disk once a minute, for the host pages' history charts (default: on, switched in Settings)")
	flags.StringVar(&cfg.MetricsHistoryDir, "metrics-history-dir", "", "existing folder for metrics-history.db (default: the data folder)")
	flags.IntVar(&cfg.MetricsHistoryMaxPages, "metrics-history-max-pages", 0, "stop recording while metrics-history.db is at this many 4 KiB pages (default: no limit)")
}
