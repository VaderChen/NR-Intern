package main

import (
	"AgenticService/src/desktop/supervisor"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func closed(channel <-chan struct{}) bool {
	select {
	case <-channel:
		return true
	default:
		return false
	}
}

// 確認連線之後不再檢查父程序；桌面程式關閉連線或當機時，後端立即收到通知。
func TestWatchParentUsesTheLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		done, checks := make(chan struct{}), atomic.Int32{}
		defer close(done)
		lost := watchParent(done, reader, func() bool { checks.Add(1); return true })
		if _, err := writer.Write([]byte{supervisor.LinkMarker}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if synctest.Wait(); closed(lost) || checks.Load() != 0 {
			t.Fatalf("結束 %v，檢查父程序 %d 次", closed(lost), checks.Load())
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if synctest.Wait(); !closed(lost) {
			t.Error("連線關閉後沒有收到通知")
		}
	})
}

// 標準輸入不可用、已關閉或另一端不是桌面程式時，不能因此停止後端，要改為檢查父程序。
func TestWatchParentFallsBackToChecking(t *testing.T) {
	for name, input := range map[string]io.Reader{"已關閉": strings.NewReader(""), "其他內容": strings.NewReader("hello\n"), "讀取失敗": failingReader{}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				done, alive := make(chan struct{}), atomic.Bool{}
				defer close(done)
				alive.Store(true)
				lost := watchParent(done, input, alive.Load)
				time.Sleep(time.Minute)
				if synctest.Wait(); closed(lost) {
					t.Fatal("父程序仍在時停止了後端")
				}
				alive.Store(false)
				time.Sleep(time.Second)
				if synctest.Wait(); !closed(lost) {
					t.Error("父程序消失後沒有收到通知")
				}
			})
		})
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
