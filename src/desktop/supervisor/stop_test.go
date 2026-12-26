package supervisor

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"testing"
	"time"
)

// 測試程式以這個環境變數扮演後端：忽略中斷訊號，只認得標準輸入關閉，等同 Windows 的情況。
const childEnvironment = "NR_SUPERVISOR_TEST_LISTEN"

func TestMain(m *testing.M) {
	address := os.Getenv(childEnvironment)
	if address == "" {
		os.Exit(m.Run())
	}
	signal.Ignore(os.Interrupt)
	go func() {
		_ = http.ListenAndServe(address, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(http.StatusOK) }))
	}()
	input := bufio.NewReader(os.Stdin)
	if marker, err := input.ReadByte(); err != nil || marker != LinkMarker {
		os.Exit(3)
	}
	_, _ = io.Copy(io.Discard, input)
	_, _ = os.Stdout.WriteString("正常收尾\n")
	os.Exit(0)
}

// 停止後端時必須能自行收尾，不能等到逾時再強制結束。
func TestStopReachesABackendThatIgnoresSignals(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := New(Config{BackendURL: "http://" + address, Executable: executable, Environment: []string{childEnvironment + "=" + address}, StopTimeout: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	for round := range 2 { // 停止後可以再次啟動。
		if err := manager.Start(ctx); err != nil {
			t.Fatalf("第 %d 次啟動：%v\n%s", round, err, manager.Logs())
		}
		started := time.Now()
		if err := manager.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed > 10*time.Second {
			t.Errorf("停止花了 %v，表示後端被強制結束", elapsed)
		}
		if got := strings.Count(manager.Logs(), "正常收尾"); got != round+1 {
			t.Errorf("第 %d 次停止後，正常收尾 %d 次", round, got)
		}
	}
}
