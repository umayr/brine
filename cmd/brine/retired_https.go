package main

import (
	"flag"
	"fmt"
	"log"
	"slices"
)

// The HTTPS target path was removed: hosts pair with Brine's own agent. Its
// settings are ignored with a line in the log, so a Brine started with them
// still starts; the commands that only made sense for it fail instead, since
// accepting them would suggest they did something.
var (
	retiredHTTPSSettings = []string{
		"remote-enabled", "remote-deploy-credentials", "remote-timeout",
		"restart-metadata-enabled", "restart-metadata-dir", "restart-metadata-key-file",
		"restart-metadata-store-id", "restart-metadata-max-bytes", "restart-metadata-max-operations",
		"restart-metadata-enrollment",
	}
	retiredHTTPSCommands = []string{"init-remote-registry", "remote-deploy-binding"}
)

type retiredHTTPSFlags struct {
	flags *flag.FlagSet
	set   []string
}

// retiredValue accepts any value, once or repeatedly, and keeps none.
type retiredValue struct {
	name   string
	r      *retiredHTTPSFlags
	isBool bool
}

func (v *retiredValue) String() string { return "" }
func (v *retiredValue) Set(string) error {
	if !slices.Contains(v.r.set, v.name) {
		v.r.set = append(v.r.set, v.name)
	}
	return nil
}
func (v *retiredValue) IsBoolFlag() bool { return v.isBool }

func registerRetiredHTTPSFlags(flags *flag.FlagSet) *retiredHTTPSFlags {
	r := &retiredHTTPSFlags{flags: flags}
	for _, name := range retiredHTTPSSettings {
		isBool := name == "remote-enabled" || name == "restart-metadata-enabled"
		flags.Var(&retiredValue{name: name, r: r, isBool: isBool}, name, "ignored and will be removed: HTTPS targets were removed; pair hosts with Brine's agent")
	}
	for _, name := range retiredHTTPSCommands {
		isBool := name == "init-remote-registry"
		flags.Var(&retiredValue{name: name, r: r, isBool: isBool}, name, "removed with HTTPS targets")
	}
	return r
}

// check runs after Parse: it fails on a removed command and logs each ignored
// setting once.
func (r *retiredHTTPSFlags) check() error {
	for _, name := range r.set {
		if slices.Contains(retiredHTTPSCommands, name) {
			return fmt.Errorf("--%s was removed with HTTPS targets: hosts pair with Brine's own agent from the Hosts page; the old registry is left as it is", name)
		}
	}
	for _, name := range r.set {
		log.Printf("--%s is ignored and will be removed: HTTPS targets were removed; pair hosts with Brine's own agent from the Hosts page", name)
	}
	return nil
}
