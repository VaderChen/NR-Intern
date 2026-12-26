package bootstrap

import (
	"runtime"
	"testing"
)

func TestProcessorLimit(t *testing.T) {
	for available, want := range map[int]int{1: 1, 2: 2, 4: 4, 6: 4, 8: 4, 10: 5, 12: 6, 16: 8, 64: 8} {
		if got := processorLimit(available); got != want {
			t.Errorf("%d 個處理器的上限 = %d，應為 %d", available, got, want)
		}
	}
}

func TestLimitParallelismRespectsExplicitSetting(t *testing.T) {
	original := runtime.GOMAXPROCS(0)
	defer runtime.GOMAXPROCS(original)
	for _, step := range []struct {
		env  string
		want int
	}{{"", 6}, {"12", 12}} {
		t.Setenv("GOMAXPROCS", step.env)
		runtime.GOMAXPROCS(12)
		LimitParallelism()
		if got := runtime.GOMAXPROCS(0); got != step.want {
			t.Errorf("環境變數 %q：GOMAXPROCS = %d，應為 %d", step.env, got, step.want)
		}
	}
}
