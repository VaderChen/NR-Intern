package textutil

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

// 重複使用緩衝區的小寫轉換必須與 strings.ToLower 完全一致，否則回報的欄位會偏移。
func TestAppendLowerMatchesStringsToLower(t *testing.T) {
	var buffer []byte
	for _, value := range []string{"", "ABC xyz 123", "製令 WO-01 ÄÖ", "K İ ẞ Σς", "壞掉的\xff\xfe位元組A", "\xe8\xa3", strings.Repeat("Aé", 300), "短"} {
		buffer = AppendLower(buffer[:0], []byte(value))
		if got, want := string(buffer), strings.ToLower(value); got != want {
			t.Errorf("AppendLower(%q) = %q，應為 %q", value, got, want)
		}
	}
}

// 逐一核對所有字元，以及 ASCII、多位元組與不合法內容相鄰時的各種對齊位置。
func TestAppendLowerMatchesEveryRune(t *testing.T) {
	var buffer []byte
	check := func(value []byte) {
		t.Helper()
		if buffer = AppendLower(buffer[:0], value); string(buffer) != strings.ToLower(string(value)) && utf8.Valid(value) {
			t.Fatalf("AppendLower(%q) = %q", value, buffer)
		}
		// strings.ToLower 會原樣保留不合法的位元組，逐字轉換則換成 U+FFFD；與先前的作法一致即可。
		var want []byte
		for _, character := range string(value) {
			want = append(want, strings.ToLower(string(character))...)
		}
		if string(buffer) != string(want) {
			t.Fatalf("AppendLower(%q) = %q，應為 %q", value, buffer, want)
		}
	}
	for character := rune(0); character <= utf8.MaxRune; character++ {
		if utf8.ValidRune(character) {
			check(utf8.AppendRune(nil, character))
		}
	}
	random := rand.New(rand.NewPCG(1, 2))
	pieces := []string{"A", "z", "@", "[", "`", "{", "\x7f", "\x00", "製", "鿿", "　", "É", "K", "😀", "\x80", "\xff", "\xe3", "\xe9\xbf", "ABCDEFGHIJ"}
	for range 20_000 {
		var value []byte
		for range random.IntN(12) {
			value = append(value, pieces[random.IntN(len(pieces))]...)
		}
		check(value)
	}
}
