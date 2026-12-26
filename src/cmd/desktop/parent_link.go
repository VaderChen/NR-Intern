package main

import (
	"AgenticService/src/desktop/supervisor"
	"io"
	"time"
)

// watchParent 在桌面程式結束或要求停止時關閉回傳的 channel。
//
// 桌面程式以標準輸入與後端相連：啟動時寫入一個標記，之後保持開啟，關閉就代表要求停止。桌面程式當機時系統會
// 自動關閉它，因此不必每秒檢查父程序；Windows 沒有可用的中斷訊號，也靠它通知後端收尾。
// 沒有收到標記（例如標準輸入不可用）時仍每秒檢查父程序。
func watchParent(done <-chan struct{}, input io.Reader, alive func() bool) <-chan struct{} {
	lost := make(chan struct{})
	linked, closed := make(chan struct{}), make(chan struct{})
	go func() {
		data := make([]byte, 1)
		if _, err := io.ReadFull(input, data); err != nil || data[0] != supervisor.LinkMarker {
			return
		}
		close(linked)
		for {
			if _, err := input.Read(data); err != nil {
				close(closed)
				return
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		check, ready := ticker.C, linked
		for {
			select {
			case <-done:
				return
			case <-ready:
				ticker.Stop()
				check, ready = nil, nil
			case <-closed:
				close(lost)
				return
			case <-check:
				if !alive() {
					close(lost)
					return
				}
			}
		}
	}()
	return lost
}
