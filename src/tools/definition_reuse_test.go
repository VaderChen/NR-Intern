package tools

import (
	"AgenticService/src/domain"
	"context"
	"reflect"
	"testing"
)

type versionedTool struct {
	definitionCountingTool
	version string
}

func (t *versionedTool) DefinitionVersion() string { return t.version }

// 沿用定義時，結果必須與每次重建相同；宣告會改變的工具在版本不同時更新，其他工具只建立一次。
func TestRegistryReusesDeclaredDefinitions(t *testing.T) {
	schema := func() map[string]any {
		return map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}}
	}
	fixed := &definitionCountingTool{stubTool: stubTool{definition: domain.ToolDefinition{Name: "fixed", ReadOnly: true, InputSchema: schema()}}}
	variable := &versionedTool{definitionCountingTool: definitionCountingTool{stubTool: stubTool{definition: domain.ToolDefinition{Name: "variable", Description: "初始", InputSchema: schema()}}}, version: "1"}
	elevated := elevatedTool()
	reused, err := NewRegistry(RegistryConfig{ReuseDefinitions: true, AllowElevated: true, Permissions: trustedPolicy()}, fixed, variable, elevated)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := NewRegistry(RegistryConfig{AllowElevated: true, Permissions: trustedPolicy()}, fixed, variable, elevated)
	if err != nil {
		t.Fatal(err)
	}
	ctx, trusted := context.Background(), sessionWithProfile("trusted")
	compare := func() []domain.ToolDefinition {
		t.Helper()
		for _, profile := range []string{"default", "trusted"} {
			session := sessionWithProfile(profile)
			got, _ := reused.Definitions(ctx, session)
			want, _ := rebuilt.Definitions(ctx, session)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(reused.Catalog(&session), rebuilt.Catalog(&session)) {
				t.Fatalf("%s：沿用的定義與重建結果不同", profile)
			}
		}
		values, _ := reused.Definitions(ctx, trusted)
		return values
	}
	before := compare()
	// 呼叫端改動自己的那一份，不能影響之後的結果。
	before[0].InputSchema["extra"], before[0].Description = true, "改動"
	compare()

	fixed.definitions = 0
	for range 3 {
		if _, err := reused.Definitions(ctx, trusted); err != nil {
			t.Fatal(err)
		}
	}
	if fixed.definitions != 0 {
		t.Fatalf("固定的定義仍重建 %d 次", fixed.definitions)
	}

	stale, err := reused.ResolveDefinition(ctx, trusted, "variable")
	if err != nil {
		t.Fatal(err)
	}
	variable.definition.Description, variable.version = "更新", "2"
	compare()
	result, err := reused.Execute(ctx, trusted, domain.ToolCall{ID: "call", Name: "variable", ExpectedContractID: stale.ContractID}, nil)
	if err != nil || !result.IsError || variable.calls != 0 {
		t.Fatalf("舊契約仍被派送：%+v %v", result, err)
	}
}
