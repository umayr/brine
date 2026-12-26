package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeDeps(t *testing.T, deps string) (*DillConfig, error) {
	t.Helper()
	raw := json.RawMessage(`{"services":{"app":{"image":"x","dependsOn":` + deps + `}}}`)
	normalized, meta, err := decodeDependencies(raw)
	if err != nil {
		return nil, err
	}
	var cfg DillConfig
	if err := decodeStrict(normalized, &cfg); err != nil {
		return nil, err
	}
	if m, ok := meta["app"]; ok {
		cfg.Services["app"].Conditions, cfg.Services["app"].Policies = m.conditions, m.policies
	}
	return &cfg, nil
}

func TestDecodeDependenciesReadyIsTheEmptyCondition(t *testing.T) {
	t.Parallel()
	cfg, err := decodeDeps(t, `[{"service":"a","condition":"ready","required":true,"onReplace":"none"},{"service":"b","condition":"started"},{"service":"c","condition":"ready","required":false}]`)
	if err != nil {
		t.Fatal(err)
	}
	svc := cfg.Services["app"]
	if strings.Join(svc.DependsOn, ",") != "a,b,c" || len(svc.Conditions) != 1 || svc.Conditions["b"] != Started || svc.Conditions["a"] != "" {
		t.Fatalf("conditions = %+v depends = %v", svc.Conditions, svc.DependsOn)
	}
	if len(svc.Policies) != 1 || !svc.Policies["c"].Optional {
		t.Fatalf("policies = %+v", svc.Policies)
	}
	// Only ready dependencies: nothing beyond the names, exactly like the old string entries.
	cfg, err = decodeDeps(t, `[{"service":"a","condition":"ready"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if svc := cfg.Services["app"]; len(svc.Conditions) != 0 || len(svc.Policies) != 0 {
		t.Fatalf("ready added metadata: %+v %+v", svc.Conditions, svc.Policies)
	}
	b, err := json.Marshal(cfg.Services["app"])
	if err != nil || !strings.Contains(string(b), `"dependsOn":[{"service":"a","condition":"ready"}]`) {
		t.Fatalf("marshal = %s %v", b, err)
	}
}

func TestDecodeDependenciesRejectsInvalid(t *testing.T) {
	t.Parallel()
	for name, deps := range map[string]string{
		"string entry":      `["a"]`,
		"missing condition": `[{"service":"a"}]`,
		"bad condition":     `[{"service":"a","condition":"up"}]`,
		"bad onReplace":     `[{"service":"a","condition":"ready","onReplace":"x"}]`,
		"duplicate":         `[{"service":"a","condition":"ready"},{"service":"a","condition":"started"}]`,
		"bad name":          `[{"service":"-a","condition":"ready"}]`,
		"unknown field":     `[{"service":"a","condition":"ready","extra":1}]`,
	} {
		if _, err := decodeDeps(t, deps); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
