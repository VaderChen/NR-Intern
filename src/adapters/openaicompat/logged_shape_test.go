package openaicompat

import "testing"

// 只組出尾段時，紀錄內容必須與組出整串再截短相同。
func TestLoggedShapeMatchesFullShape(t *testing.T) {
	for _, count := range []int{0, 1, loggedShapeItems - 1, loggedShapeItems, loggedShapeItems + 1, 1_234} {
		messages, items := make([]chatMessage, count), make([]codexInputItem, count)
		for index := range messages {
			// 最短的項目：剛好沒有工具呼叫、角色名稱也最短。
			messages[index].Role = "user"
			if index%9 == 5 {
				messages[index] = chatMessage{Role: "tool", ToolCallID: "call", Content: ""}
			}
		}
		if got, want := recentShape(describeChatMessages(messages, loggedShapeStart(count))), recentShape(DescribeChatMessages(messages)); got != want {
			t.Fatalf("%d 則：%q，應為 %q", count, got, want)
		}
		if got, want := recentShape(describeCodexInput(items, loggedShapeStart(count))), recentShape(DescribeCodexInput(items)); got != want {
			t.Fatalf("%d 項：%q，應為 %q", count, got, want)
		}
	}
}
