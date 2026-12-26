package harness

import (
	"AgenticService/src/domain"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func textDelta(value string) domain.ModelEvent {
	return domain.ModelEvent{Type: domain.ModelEventTextDelta, Delta: value}
}

func thinkingDelta(value string) domain.ModelEvent {
	return domain.ModelEvent{Type: domain.ModelEventThinkingDelta, Delta: value}
}

func toolDelta(index int, value string) domain.ModelEvent {
	return domain.ModelEvent{Type: domain.ModelEventToolCallDelta, Delta: value, ToolCall: &domain.ToolCallDelta{Index: index, ID: fmt.Sprint(index), Name: "file_read"}}
}

func TestDeltaBatcherMergesOnlyRapidDeltas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var sent []string
		batch := deltaBatcher{send: func(event domain.ModelEvent) error {
			mu.Lock()
			defer mu.Unlock()
			target := ""
			if event.ToolCall != nil {
				target = fmt.Sprint(event.ToolCall.Index)
			}
			sent = append(sent, event.Type+target+":"+event.Delta)
			return nil
		}}
		expect := func(step string, want ...string) {
			t.Helper()
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, want) {
				t.Fatalf("%s：%q，應為 %q", step, sent, want)
			}
			sent = nil
		}
		push := func(events ...domain.ModelEvent) {
			t.Helper()
			for _, event := range events {
				if err := batch.push(event); err != nil {
					t.Fatal(err)
				}
			}
		}
		push(textDelta("你"), textDelta("好"), textDelta("，"))
		expect("第一個片段立即送出", "text_delta:你")
		time.Sleep(deltaBatchInterval)
		expect("持續輸出時不靠計時器")
		push(textDelta("我"))
		expect("累積夠久時由後面的片段一起送出", "text_delta:好，我")
		push(textDelta("是"))
		time.Sleep(deltaBatchIdle)
		expect("上游停頓時仍會送出，不必等下一個片段", "text_delta:是")
		time.Sleep(deltaBatchInterval)
		push(textDelta("慢"))
		expect("間隔夠久就不等待", "text_delta:慢")

		push(thinkingDelta("想"), thinkingDelta("法"), toolDelta(0, "{"), toolDelta(0, "}"), toolDelta(1, "{}"), domain.ModelEvent{Type: domain.ModelEventUsage})
		expect("換了目標或遇到其他事件時先送完", "thinking_delta:想法", "tool_call_delta0:{}", "tool_call_delta1:{}", "usage:")

		push(thinkingDelta("甲乙"), thinkingDelta("甲乙"), thinkingDelta("丙"), thinkingDelta("丙丁"))
		expect("重送的思考片段單獨送出", "thinking_delta:甲乙", "thinking_delta:甲乙", "thinking_delta:丙", "thinking_delta:丙丁")

		push(textDelta(strings.Repeat("a", deltaBatchBytes-1)), textDelta("b"))
		expect("大量文字不等待", "text_delta:"+strings.Repeat("a", deltaBatchBytes-1)+"b")

		push(textDelta("尾"), textDelta("端"))
		if err := batch.close(); err != nil {
			t.Fatal(err)
		}
		expect("結束時送完", "text_delta:尾端")
		time.Sleep(time.Second)
		expect("結束後不再送出")
	})
}

// 不同的輸出速度下，片段都不會等太久；持續輸出時，計時器不產生額外的更新。
func TestDeltaBatcherBoundsTheDelay(t *testing.T) {
	for _, pace := range []time.Duration{time.Millisecond, 7 * time.Millisecond, 20 * time.Millisecond, 39 * time.Millisecond, 41 * time.Millisecond, 150 * time.Millisecond} {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex // 計時器在另一個 goroutine 送出。
			var arrived []time.Time
			shown, updates := 0, 0
			var longest time.Duration
			batch := deltaBatcher{send: func(event domain.ModelEvent) error {
				mu.Lock()
				defer mu.Unlock()
				updates++
				for range len(event.Delta) {
					longest = max(longest, time.Since(arrived[shown]))
					shown++
				}
				return nil
			}}
			start := time.Now()
			for range 200 {
				mu.Lock()
				arrived = append(arrived, time.Now())
				mu.Unlock()
				if err := batch.push(textDelta("a")); err != nil {
					t.Fatal(err)
				}
				time.Sleep(pace)
			}
			streaming := time.Since(start)
			mu.Lock()
			if limit := deltaBatchInterval + pace; longest > limit {
				t.Errorf("每 %v 一個片段時等了 %v，應在 %v 以內", pace, longest, limit)
			}
			if most := int(streaming/deltaBatchInterval) + 1; pace < deltaBatchInterval && updates > most {
				t.Errorf("每 %v 一個片段時更新 %d 次，應在 %d 次以內", pace, updates, most)
			}
			mu.Unlock()
			time.Sleep(deltaBatchIdle + deltaBatchInterval)
			synctest.Wait()
			if shown != 200 || longest > deltaBatchIdle+deltaBatchInterval {
				t.Errorf("停頓後顯示 %d 個片段，最久等了 %v", shown, longest)
			}
			if err := batch.close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDeltaBatcherReportsTimerFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure, calls := errors.New("寫入失敗"), 0
		batch := deltaBatcher{send: func(domain.ModelEvent) error {
			if calls++; calls > 1 {
				return failure
			}
			return nil
		}}
		if err := errors.Join(batch.push(textDelta("a")), batch.push(textDelta("b"))); err != nil {
			t.Fatal(err)
		}
		time.Sleep(deltaBatchIdle)
		synctest.Wait()
		if err := batch.push(textDelta("c")); !errors.Is(err, failure) {
			t.Errorf("計時送出的失敗沒有回報：%v", err)
		}
		if err := batch.close(); !errors.Is(err, failure) || calls != 2 {
			t.Errorf("失敗後仍繼續送出：%v，%d 次", err, calls)
		}
	})
}

// 計時器與串流同時送出時，內容不可遺漏、重複或交錯。
func TestDeltaBatcherKeepsContentUnderConcurrency(t *testing.T) {
	var mu sync.Mutex
	var got strings.Builder
	batch := deltaBatcher{send: func(event domain.ModelEvent) error {
		mu.Lock()
		defer mu.Unlock()
		got.WriteString(event.Delta)
		return nil
	}}
	var want strings.Builder
	for index := range 400 {
		value := fmt.Sprintf("%d,", index)
		want.WriteString(value)
		if err := batch.push(textDelta(value)); err != nil {
			t.Fatal(err)
		}
		if index%20 == 0 {
			time.Sleep(3 * time.Millisecond)
		}
	}
	if err := batch.close(); err != nil {
		t.Fatal(err)
	}
	if got.String() != want.String() {
		t.Errorf("內容不一致：%d 位元組，應為 %d", got.Len(), want.Len())
	}
}
