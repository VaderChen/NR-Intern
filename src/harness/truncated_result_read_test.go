package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/tools"
	"AgenticService/src/tools/native/results"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

type staticMessages []domain.Message

func (s staticMessages) ListMessages(context.Context, string) ([]domain.Message, error) {
	return s, nil
}
func (s staticMessages) ListRecentMessages(context.Context, string, int) ([]domain.Message, error) {
	return s, nil
}

// 模型只看得到截短後的結果。只照註記給的參數呼叫，就必須能讀回全部省略的內容，
// 而且續讀的結果本身不能再被截短。
func TestTruncatedResultNoteLeadsToTheOmittedPart(t *testing.T) {
	call := regexp.MustCompile(`\{"result_id":.*?\}`)
	for _, limit := range []int{256, 1_024, 24_000} {
		var original strings.Builder
		for index := 0; original.Len() < limit*12; index++ {
			original.WriteString("列 ")
			original.WriteString(strings.Repeat(string(rune('a'+index%26)), 7))
			original.WriteString("；")
		}
		source := domain.Message{ID: "msg_big", Role: "tool", ToolName: "shell_exec", ToolCallID: "call_1", Content: original.String()}
		shaped, changed := shapeToolResults([]domain.Message{source}, limit)
		if !changed {
			t.Fatalf("limit %d: result was not truncated", limit)
		}
		var arguments map[string]any
		if err := json.Unmarshal([]byte(call.FindString(shaped[0].Content)), &arguments); err != nil {
			t.Fatalf("limit %d: note has no usable call: %v\n%s", limit, err, shaped[0].Content)
		}
		head, _, _ := strings.Cut(shaped[0].Content, truncationMarker)
		rebuilt := head
		for range 200 {
			result, err := results.NewReadTool(staticMessages{source}).Execute(context.Background(), tools.Invocation{
				Session: domain.Session{ID: "s"}, Call: domain.ToolCall{ID: "c", Name: domain.ToolResultReadName, Arguments: arguments},
			}, nil)
			if err != nil || result.IsError {
				t.Fatalf("limit %d: read failed: %v %s", limit, err, result.Content)
			}
			page := domain.Message{ID: "msg_page", Role: "tool", ToolName: result.ToolName, Content: result.Content, Metadata: result.Details}
			if _, again := shapeToolResults([]domain.Message{page}, limit); again {
				t.Fatalf("limit %d: the suggested page is itself truncated (%d characters)", limit, utf8.RuneCountInString(result.Content))
			}
			rebuilt += result.Content[:strings.LastIndex(result.Content, "\n[")]
			if arguments["offset"] = result.Details["next_offset"]; arguments["offset"] == utf8.RuneCountInString(source.Content) {
				break
			}
		}
		if rebuilt != source.Content {
			t.Fatalf("limit %d: rebuilt %d bytes, want %d", limit, len(rebuilt), len(source.Content))
		}
	}
}

// 模型要求過大的一頁時，註記必須指回原本的結果與位置，不能變成「續讀的續讀」。
func TestOversizedPagePointsBackToTheSourceResult(t *testing.T) {
	page := domain.Message{
		ID: "msg_page", Role: "tool", ToolName: domain.ToolResultReadName, Content: strings.Repeat("字", 5_000),
		// 紀錄重新載入後數字會是 float64。
		Metadata: map[string]any{"source_result_id": "msg_big", "offset": float64(40_000)},
	}
	shaped, _ := shapeToolResults([]domain.Message{page}, 1_000)
	head, _, _ := strings.Cut(shaped[0].Content, truncationMarker)
	want := 40_000 + utf8.RuneCountInString(head)
	var arguments struct {
		ResultID string `json:"result_id"`
		Offset   int    `json:"offset"`
	}
	if err := json.Unmarshal([]byte(regexp.MustCompile(`\{"result_id":.*?\}`).FindString(shaped[0].Content)), &arguments); err != nil {
		t.Fatal(err)
	}
	if arguments.ResultID != "msg_big" || arguments.Offset != want {
		t.Fatalf("note points to %+v, want msg_big at %d", arguments, want)
	}
}
