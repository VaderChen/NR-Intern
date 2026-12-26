package application

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// referenceSnippet 逐字比對，用來驗證以位元組位置計算的版本。
func referenceSnippet(text, needle string) (string, bool) {
	runes, wanted, lower := []rune(text), []rune(needle), []rune(strings.ToLower(text))
	for index := 0; index+len(wanted) <= len(lower); index++ {
		if string(lower[index:index+len(wanted)]) != needle {
			continue
		}
		start, end := max(index-80, 0), min(index+len(wanted)+160, len(runes))
		prefix, suffix := "", ""
		if start > 0 {
			prefix = "…"
		}
		if end < len(runes) {
			suffix = "…"
		}
		return prefix + strings.TrimSpace(string(runes[start:end])) + suffix, true
	}
	return "", false
}

func TestSearchSnippetMatchesReference(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 5))
	alphabet := []rune("aAbB 中文İKς🙂\nẞ")
	draw := func(length int) string {
		letters := make([]rune, length)
		for index := range letters {
			letters[index] = alphabet[random.IntN(len(alphabet))]
		}
		return string(letters)
	}
	found := 0
	for range 5000 {
		text, needle := draw(random.IntN(400)), strings.ToLower(draw(1+random.IntN(4)))
		got, ok := searchSnippet(text, needle)
		want, wantOK := referenceSnippet(text, needle)
		if got != want || ok != wantOK {
			t.Fatalf("在 %q 找 %q：\n got %q %v\nwant %q %v", text, needle, got, ok, want, wantOK)
		}
		if ok {
			found++
		}
	}
	if found < 500 {
		t.Fatalf("只有 %d 組找得到，測試沒有意義", found)
	}
}
