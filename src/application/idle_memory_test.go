package application

import "testing"

// 只有在沒有任何 Run 執行、服務也還沒關閉時才歸還記憶體；不同 Run 陸續結束時只安排一次。
func TestIdleMemoryWaitsForEveryRun(t *testing.T) {
	released := 0
	service := &Service{active: map[string]activeRun{}, freeMemory: func() { released++ }}
	for _, id := range []string{"run_a", "run_b"} {
		service.active[id] = activeRun{cancel: func() {}}
	}
	service.clearActive("run_a")
	if service.idleMemory != nil {
		t.Fatal("還有 Run 在執行就安排歸還")
	}
	service.releaseIdleMemory()
	service.clearActive("run_b")
	timer := service.idleMemory
	if timer == nil || released != 0 {
		t.Fatalf("最後一個 Run 結束後應安排歸還，且尚未執行（%d）", released)
	}
	defer timer.Stop()
	service.clearActive("run_b")
	service.releaseIdleMemory()
	if released != 1 {
		t.Fatalf("歸還 %d 次，預期 1", released)
	}
	// 等待期間又開始新的 Run。
	service.active["run_c"] = activeRun{cancel: func() {}}
	service.releaseIdleMemory()
	service.clearActive("run_c")
	if released != 1 || service.idleMemory != timer {
		t.Fatal("執行中不應歸還，並應沿用同一個計時器")
	}
	service.closed = true
	service.releaseIdleMemory()
	if released != 1 {
		t.Fatal("關閉後不應再歸還")
	}
}
