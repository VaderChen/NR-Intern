package tokens

import (
	"AgenticService/src/domain"
	"encoding/json"
	"fmt"
	"hash/maphash"
	"math"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func FuzzRunes(f *testing.F) {
	for _, text := range []string{"", "ascii", "製令 WO-1 狀態", "\xff\xe4\xb8 壞掉的位元組", "é😀𠀀", strings.Repeat("x\x7f\u0080", 200)} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		// 重複後會超過門檻；第二次取得的是記住的結果。
		for _, value := range []string{text, strings.Repeat(text, 1+minRememberedText/max(1, len(text)))} {
			for range 2 {
				if got, want := Runes(value), utf8.RuneCountInString(value); got != want {
					t.Fatalf("字數 %d，預期 %d：%q", got, want, value)
				}
				for _, quoted := range []bool{false, true} {
					if got, want := measureText(value, quoted), countText(value, quoted); got != want {
						t.Fatalf("計數 %+v，預期 %+v：%q", got, want, value)
					}
				}
				encoded, _ := json.Marshal(map[string]any{"內容": value})
				call := domain.ToolCall{Arguments: map[string]any{"內容": value}}
				if got, want := ArgumentRunes(call), utf8.RuneCount(encoded); got != want {
					t.Fatalf("參數字數 %d，預期 %d：%q", got, want, value)
				}
			}
		}
	})
}

// 筆數有上限，仍在使用的內容換代後不會遺失。
func TestRememberedTextSizesAreBounded(t *testing.T) {
	used := strings.Repeat("使用中的內容", 100)
	var wait sync.WaitGroup
	for worker := range 4 {
		wait.Go(func() {
			for index := range 3 * maxRememberedSizes {
				Runes(fmt.Sprintf("%0*d-%d", minRememberedText, index, worker))
				if index%512 == 0 {
					Runes(used)
				}
			}
		})
	}
	wait.Wait()
	textSizes.Lock()
	defer textSizes.Unlock()
	if len(textSizes.recent) > maxRememberedSizes || len(textSizes.older) > maxRememberedSizes {
		t.Fatalf("保留 %d + %d 筆，每代上限 %d", len(textSizes.recent), len(textSizes.older), maxRememberedSizes)
	}
	key := textSizeKey{maphash.String(textSizeSeed, used), len(used), false}
	_, recent := textSizes.recent[key]
	if _, older := textSizes.older[key]; !recent && !older {
		t.Fatal("仍在使用的內容不應被捨棄")
	}
}

// 沿用記住的字數時，估算必須與逐項計算相同；內容換過、或只複製了部分欄位時不可沿用。
func TestRememberedMessageSizes(t *testing.T) {
	counter := NewHeuristicCounter()
	calls := []domain.ToolCall{{Name: "file_write", Arguments: map[string]any{"path": "a", "內容": strings.Repeat("資料 \"x\"", 200)}}, {Name: "plan_get"}, {Name: "x", Arguments: map[string]any{}}}
	message := domain.Message{Role: "assistant", ToolName: "工具", Content: "內容 text é", Reasoning: "思考", ToolCalls: calls,
		Continuation: &domain.ModelContinuation{}, Images: []domain.ImageRef{{Width: 100, Height: 60}}}
	check := func(name string, message domain.Message, known bool) {
		t.Helper()
		if _, found := message.KnownSize(); found != known {
			t.Errorf("%s：沿用 %t", name, found)
		}
		config := counter.normalized()
		want := float64(config.MessageOverhead) + config.weight(message.Content) + config.weight(message.Role) + config.weight(message.ToolName) + float64(message.Continuation.Bytes())/4
		for _, image := range message.Images {
			want += float64((image.Width + 27) / 28 * ((image.Height + 27) / 28))
		}
		for _, call := range message.ToolCalls {
			encoded, _ := json.Marshal(call.Arguments)
			want += float64(config.ToolCallOverhead) + config.weight(call.Name) + config.weight(string(encoded))
		}
		if got := counter.EstimateMessages([]domain.Message{message}); got != int(math.Ceil(want)) {
			t.Errorf("%s：估算 %d，預期 %v", name, got, want)
		}
	}
	check("尚未計算", message, false)
	RememberMessage(&message)
	check("沿用", message, true)
	for name, change := range map[string]func(*domain.Message){
		"正文":    func(m *domain.Message) { m.Content = "內容 text è" },
		"思考":    func(m *domain.Message) { m.Reasoning = "" },
		"角色":    func(m *domain.Message) { m.Role = "user" },
		"工具名稱":  func(m *domain.Message) { m.ToolName = "工作" },
		"呼叫":    func(m *domain.Message) { m.ToolCalls = append([]domain.ToolCall{{Name: "y"}}, calls[1:]...) },
		"呼叫的數量": func(m *domain.Message) { m.ToolCalls = calls[:1] },
	} {
		changed := message
		change(&changed)
		check(name, changed, false)
	}
	check("原本的訊息", message, true)
	// 自訂權重無法精確加總時仍照原本的次序計算。
	custom := &HeuristicCounter{CJKTokensPerRune: 0.7, ASCIITokensPerRune: 0.3, OtherTokensPerRune: 0.1}
	plain := message
	plain.RememberSize(domain.MessageSize{})
	if got, want := custom.EstimateMessages([]domain.Message{message}), custom.EstimateMessages([]domain.Message{plain}); got != want || got == counter.EstimateMessages([]domain.Message{message}) {
		t.Errorf("自訂權重估算 %d，預期 %d", got, want)
	}
}

// PDF 沒有寬高，依頁數估算；低估會讓請求超出模型的容量。
func TestPDFsAreCountedByPage(t *testing.T) {
	counter := NewHeuristicCounter()
	estimate := func(images ...domain.ImageRef) int {
		return counter.EstimateMessages([]domain.Message{{Role: "user", Images: images}})
	}
	pdf := domain.ImageRef{MediaType: domain.PDFMediaType, Pages: 7}
	if got := estimate(pdf) - estimate(); got != 7*pdfPageTokens {
		t.Errorf("7 頁估算為 %d", got)
	}
	pdf.Pages = 0
	if got := estimate(pdf) - estimate(); got != pdfPageTokens {
		t.Errorf("頁數不明時估算為 %d", got)
	}
}
