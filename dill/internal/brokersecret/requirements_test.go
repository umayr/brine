package brokersecret

import (
	"bytes"
	"encoding/json"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/digestkey"
	"strings"
	"testing"
)

func TestDescribeBoundedMetadataAndConfigIdentity(t *testing.T) {
	cfg := &config.DillConfig{Name: "app", Engine: "docker", Secrets: []config.SecretRequirement{{Name: "password"}}, Services: map[string]*config.Service{"api": {Image: "fixture", Environment: map[string]string{"TOKEN": "synthetic-source-value"}, Secrets: []config.SecretGrant{{Name: "password", Target: "/run/secrets/password", Mode: 0400}}}}}
	first, err := Describe(cfg, "app")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(first)
	if strings.Contains(string(raw), "synthetic-source-value") {
		t.Fatal("configuration value leaked")
	}
	cfg.Services["api"].Image = "changed"
	next, err := Describe(cfg, "app")
	if err != nil || first.ConfigDigest == next.ConfigDigest {
		t.Fatal("config identity not bound")
	}
	cfg.Secrets = append(cfg.Secrets, config.SecretRequirement{Name: "unused"})
	if _, err := Describe(cfg, "app"); err == nil {
		t.Fatal("unused secret may be acquired")
	}
}

func TestConfigDigestFollowsAgentKey(t *testing.T) {
	t.Cleanup(func() { digestkey.Set(nil) })
	cfg := &config.DillConfig{Engine: "docker", Services: map[string]*config.Service{"web": {Image: "synthetic:1", Environment: map[string]string{"DB_PASSWORD": "SENTINEL-CONFIG-44be"}}}}
	describe := func(key byte) string {
		digestkey.Set(nil)
		if key != 0 {
			digestkey.Set(bytes.Repeat([]byte{key}, digestkey.Size))
		}
		r, err := Describe(cfg, "demo")
		if err != nil || !r.Valid() {
			t.Fatal(err)
		}
		return r.ConfigDigest
	}
	if plain := describe(0); describe(1) == plain || describe(1) != describe(1) || describe(1) == describe(2) {
		t.Fatal("config digest is not keyed per agent")
	}
}
