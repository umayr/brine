//go:build !linux

package agentcmd

import "github.com/umayr/brine/dill/internal/hostagent"

func configureMonitorMemory(*hostagent.Config, string) {}
