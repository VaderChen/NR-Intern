package bootstrap

import (
	"AgenticService/src/domain"
	"context"
	"testing"
)

// 工具定義在執行期間沿用；不必重啟就生效的設定變更後，每個工具的契約都必須與直接以新設定啟動時相同。
// 失敗代表有工具的定義隨設定改變，卻沒有實作 tools.VariableDefinition。
func TestReusedDefinitionsFollowServiceSettings(t *testing.T) {
	changed := buildTestRuntime(t, newFakeProvider(t), true, false)
	contracts := func(runtime *Runtime) map[string]string {
		t.Helper()
		session := domain.Session{PermissionProfile: "elevated"}
		values := map[string]string{}
		for _, name := range runtime.NativeTools.ListToolNames() {
			definition, err := runtime.NativeTools.ResolveDefinition(context.Background(), session, name)
			if err != nil {
				continue
			}
			values[name] = definition.ContractID
		}
		return values
	}
	apply := func(runtime *Runtime, on bool) {
		t.Helper()
		if _, err := runtime.UpdateServiceSettings(context.Background(), domain.UpdateServiceSettingsInput{
			ServiceName: "test", MemorySpace: &on, HTTPFetchEnabled: &on, HTTPFetchAllowPrivateNetworks: &on,
		}); err != nil {
			t.Fatal(err)
		}
	}
	remembered := map[string]bool{}
	for _, on := range []bool{true, false, true} {
		// 先讀取一次舊設定的定義，確認之後不會沿用。
		contracts(changed)
		apply(changed, on)
		fresh := buildTestRuntime(t, newFakeProvider(t), true, false)
		apply(fresh, on)
		got, want := contracts(changed), contracts(fresh)
		if len(got) < 15 || len(got) != len(want) {
			t.Fatalf("可用工具 %d 與 %d 個", len(got), len(want))
		}
		for name, contract := range want {
			if got[name] != contract {
				t.Errorf("%s 沿用了變更前的定義", name)
			}
		}
		remembered[got["memory_remember"]] = true
	}
	if len(remembered) != 2 {
		t.Fatalf("回憶空間開關應改變記憶工具的說明，實際有 %d 種", len(remembered))
	}
}
