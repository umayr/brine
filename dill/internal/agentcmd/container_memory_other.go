//go:build !linux

package agentcmd

import "github.com/umayr/dill/internal/hostagent"

func configureMonitorMemory(*hostagent.Config, string) {}
