package files

import (
	"fmt"
	"strconv"
	"strings"
)

// maxHintLines 限制訊息列出的行號數量。
const maxHintLines = 5

// missingTextHint 說明 old_text 為何找不到，讓模型下一次就能改正，不必重讀檔案猜測。
func missingTextHint(content, oldText string) string {
	if plain, numbered := withoutLineNumbers(oldText); numbered && strings.Contains(content, plain) {
		return "old_text 含有 file_read 加上的「行號與 Tab」；這些不屬於檔案內容，去掉後再試。"
	}
	wanted := strings.Split(strings.Trim(oldText, "\r\n"), "\n")
	for index, line := range wanted {
		wanted[index] = strings.TrimSpace(line)
	}
	if strings.Join(wanted, "") == "" {
		return ""
	}
	// partial 是只有開頭一行相同的位置。
	line, partial := 0, 0
	for rest := content; rest != ""; {
		line++
		current, following, _ := strings.Cut(rest, "\n")
		if strings.TrimSpace(current) == wanted[0] {
			if sameTrimmedLines(rest, wanted) {
				return fmt.Sprintf("第 %d 行起有只差縮排或空白的內容；請用 file_read 確認後，照檔案原文填寫 old_text。", line)
			}
			if partial == 0 && wanted[0] != "" {
				partial = line
			}
		}
		rest = following
	}
	if partial > 0 {
		return fmt.Sprintf("old_text 的第一行出現在第 %d 行，但後面的內容與檔案不同；請重新讀取該處。", partial)
	}
	return "檔案中沒有相近的內容；檔案可能已經變更，請重新讀取後再試。"
}

func sameTrimmedLines(content string, wanted []string) bool {
	for index, want := range wanted {
		line, rest, more := strings.Cut(content, "\n")
		if strings.TrimSpace(line) != want || !more && index < len(wanted)-1 {
			return false
		}
		content = rest
	}
	return true
}

// withoutLineNumbers 去掉每一行開頭的「行號、Tab」；有任何一行不是這個格式就視為一般內容。
func withoutLineNumbers(text string) (string, bool) {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for index, line := range lines {
		number, content, found := strings.Cut(line, "\t")
		if _, err := strconv.ParseUint(number, 10, 32); !found || err != nil {
			return "", false
		}
		lines[index] = content
	}
	return strings.Join(lines, "\n"), true
}

// otherOccurrences 列出沒有替換的相同文字所在行號；行號以修改後的檔案為準。
func otherOccurrences(content, text string, start, count int) string {
	numbers := []string{}
	line := 1 + strings.Count(content[:start], "\n")
	for rest := content[start:]; len(numbers) < min(count, maxHintLines); {
		index := strings.Index(rest, text)
		if index < 0 {
			break
		}
		line += strings.Count(rest[:index], "\n")
		numbers = append(numbers, strconv.Itoa(line))
		line += strings.Count(text, "\n")
		rest = rest[index+len(text):]
	}
	more := ""
	if count > len(numbers) {
		more = " 等"
	}
	return fmt.Sprintf("只替換了第一處；另有 %d 處相同文字沒有修改（第 %s 行%s）。若要改的是其他位置，請在 old_text 加入前後文；全部都要改請用 replace_all。", count, strings.Join(numbers, "、"), more)
}
