package harness

import (
	"math/rand"
	"reflect"
	"strconv"
	"testing"

	"AgenticService/src/domain"
)

// 判斷為完整的歷史，重建後必須與原本完全相同；反之則有改動。同一批呼叫的 ID 重複時一律重建，不在此限。
func TestIntactToolCallPairsNeedNoRebuild(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	intact := 0
	for range 20_000 {
		var messages []sequencedMessage
		repeated := false
		add := func(message domain.Message) {
			messages = append(messages, sequencedMessage{Sequence: int64(len(messages) + 1), Message: message})
		}
		for range 1 + random.Intn(4) {
			switch random.Intn(3) {
			case 0:
				add(domain.Message{Role: "user", Content: "問題"})
			case 1:
				add(domain.Message{Role: "Assistant", Content: "回答"})
			default:
				count := 1 + random.Intn(3)
				call := domain.Message{Role: "assistant"}
				for index := range count {
					id := strconv.Itoa(index)
					if random.Intn(12) == 0 {
						id = []string{"", " ", "0"}[random.Intn(3)]
					}
					repeated = repeated || hasToolCall(call.ToolCalls, id)
					call.ToolCalls = append(call.ToolCalls, domain.ToolCall{ID: id, Name: "file_read"})
				}
				add(call)
				for _, index := range random.Perm(count) {
					id := strconv.Itoa(index)
					switch random.Intn(20) {
					case 0:
						continue
					case 1:
						id = "9"
					case 2:
						add(domain.Message{Role: "tool", ToolCallID: id})
					case 3:
						add(domain.Message{Role: "user", Content: "插入"})
					}
					add(domain.Message{Role: "tool", ToolCallID: id, Content: "結果"})
				}
			}
		}
		same := reflect.DeepEqual(rebuildToolCallPairs(messages), messages)
		if got := toolCallPairsIntact(messages); got && !same || !got && same && !repeated {
			t.Fatalf("判斷為完整=%v，重建後相同=%v：%+v", got, same, messages)
		}
		if same {
			intact++
		}
	}
	if intact < 2_000 || intact > 18_000 {
		t.Fatalf("樣本沒有涵蓋兩種情況：%d", intact)
	}
}

func TestIntactHistoryIsNotCopied(t *testing.T) {
	messages := []sequencedMessage{
		{Message: domain.Message{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: "a"}, {ID: "b"}}}},
		{Message: domain.Message{Role: "tool", ToolCallID: "b"}}, {Message: domain.Message{Role: "tool", ToolCallID: "a"}},
	}
	if allocations := testing.AllocsPerRun(20, func() { repairToolCallPairs(messages) }); allocations != 0 {
		t.Fatalf("完整的歷史仍配置 %.0f 次", allocations)
	}
}
