package harness

import (
	"context"
	"fmt"
	"testing"
)

// 一次 Run 內連續 60 個工具回合，涵蓋 Context 組裝、估算、協定編碼與串流解析。
func BenchmarkToolLoop(b *testing.B) {
	for _, protocol := range []string{"chat", "claude", "responses"} {
		b.Run(protocol, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				server := newPromptCacheServer(b, protocol, func(request int) (string, string) {
					if request > 60 {
						return "", ""
					}
					return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
				})
				runner, session := promptCacheRunner(b, server)
				b.StartTimer()
				if _, err := runner.Run(context.Background(), Input{RunID: "run", Session: session, UserInput: "讀取檔案"}, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
