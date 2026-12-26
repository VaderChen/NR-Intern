package harness

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"unicode"
)

// maxRestoredFilesListed 是註記最多列出的檔案數；其餘只說明數量，仍要求重新讀取。
const maxRestoredFilesListed = 20

// restoredFilesNote 說明上次執行之後由使用者還原的檔案。對話裡仍留有先前寫入的內容，不說明的話，
// 模型會以為檔案還是那個樣子，或把使用者剛還原的修改再寫回去。
func (r *Runner) restoredFilesNote(ctx context.Context, sessionID string, logger *slog.Logger) string {
	if r.FileHistory == nil {
		return ""
	}
	paths, err := r.FileHistory.TakeRestored(ctx, sessionID)
	if err != nil {
		logger.Warn("restored files are unknown", "error", err)
		return ""
	}
	if len(paths) == 0 {
		return ""
	}
	var note strings.Builder
	note.WriteString("## 使用者還原了檔案\n\n使用者已把下列檔案還原到較早的內容，或移除當時新建的檔案；先前對話中寫入的內容不再是檔案目前的狀態。" +
		"要引用或修改前先重新讀取；使用者沒有要求時，不要把先前的修改寫回。\n")
	for index, path := range paths {
		if index == maxRestoredFilesListed {
			fmt.Fprintf(&note, "\n- 另有 %d 個檔案", len(paths)-index)
			break
		}
		// 檔名可以含換行，不可藉此在註記中加入其他內容。
		note.WriteString("\n- " + strings.Map(func(character rune) rune {
			if unicode.IsControl(character) {
				return '\uFFFD'
			}
			return character
		}, path))
	}
	return note.String()
}
