package main

import (
	"encoding/json"
	"testing"
)

func TestSDKInputBudget(t *testing.T) {
	const base = `{"spec":{"replicas":3,"unknownField":"preserved"}}`
	for _, value := range []string{`{"enabled":true}`, `{ "enabled": false }`,
		`null`, `false`, `{}`, `{"enabled":"false"}`, `{"enabled":null}`,
		`{"enabled":false,"extra":true}`, `{"enabled":true,"enabled":false}`} {
		t.Run(value, func(t *testing.T) {
			src := `{"spec":{"podDisruptionBudget":` + value + `,"replicas":3,"unknownField":"preserved"}}`
			raw := json.RawMessage(src)
			got, ok := sdkInput(raw)
			valid := value == `{"enabled":true}` || value == `{ "enabled": false }`
			if ok != valid || (valid && string(got) != base) || string(raw) != src {
				t.Fatal("unexpected PDB validation or fields changed")
			}
		})
	}
}
