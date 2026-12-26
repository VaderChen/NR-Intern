package harness

import (
	"AgenticService/src/domain"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 專案可以把特定工作的做法寫成技能：一個目錄放一份 SKILL.md，開頭是名稱與適用時機，後面是步驟，
// 格式見 https://agentskills.io/specification。這裡只把名稱與描述附在對話中，模型判斷用得到時再以
// 既有的檔案工具讀取全文，因此不增加工具，也不讓沒用到的內容占用 Context。
//
// 與專案說明檔相同，只讀取使用者指定的 Project 目錄並以註記附上。技能只是文字：檔案宣告的
// allowed-tools 不採用，其中的腳本仍照一般規則經過沙箱與核准。

const (
	noteProjectSkills = "project_skills"
	projectSkillFile  = "SKILL.md"
	// maxProjectSkills 是每個技能目錄最多查看的子目錄數。
	maxProjectSkills = 200
	// maxProjectSkillHeader 是讀取檔案開頭的位元組上限；規格中的名稱與描述合計不超過 1,100 字。
	maxProjectSkillHeader = 16 * 1024
	// projectSkillsShare 是清單最多占用的輸入預算比例（分母），一個字以一個 token 計。
	projectSkillsShare   = 32
	maxProjectSkillRunes = 6_000
	// minProjectSkillRunes 以下放不下幾項，附上沒有幫助。
	minProjectSkillRunes = 300
)

// 名稱相同時採用先找到的；前者是各種 Agent 工具共用的位置。
var projectSkillDirectories = [...]string{".agents/skills", ".claude/skills"}

type projectSkill struct {
	// directory 是模型可以直接使用的路徑：第一個根目錄之下用相對路徑，其他用絕對路徑。
	directory, name, description string
}

// loadProjectSkills 讀取一個根目錄下的技能。無法使用的項目一律略過，不影響工作開始。
func loadProjectSkills(root *os.Root, prefix string, known []projectSkill, logger *slog.Logger) []projectSkill {
	for _, parent := range projectSkillDirectories {
		entries, err := fs.ReadDir(root.FS(), parent)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				logger.Warn("project skills skipped", "directory", parent, "error", err)
			}
			continue
		}
		for _, entry := range entries[:min(len(entries), maxProjectSkills)] {
			directory := path.Join(parent, entry.Name())
			if strings.ContainsFunc(directory, unicode.IsControl) {
				continue
			}
			data, err := readProjectFile(root, path.Join(directory, projectSkillFile), maxProjectSkillHeader)
			if err != nil {
				// 目錄旁的一般檔案與沒有 SKILL.md 的子目錄都不是技能。
				if entry.IsDir() && !errors.Is(err, fs.ErrNotExist) {
					logger.Warn("project skill skipped", "directory", directory, "error", err)
				}
				continue
			}
			fields := skillFields(projectText(data))
			skill := projectSkill{directory: directory, name: fields["name"], description: fields["description"]}
			if skill.description == "" {
				logger.Warn("project skill skipped", "directory", directory, "error", "開頭沒有 description")
				continue
			}
			if strings.EqualFold(fields["disable-model-invocation"], "true") {
				continue
			}
			if skill.name == "" {
				skill.name = entry.Name()
			}
			if slices.ContainsFunc(known, func(other projectSkill) bool { return other.name == skill.name }) {
				logger.Debug("project skill shadowed by an earlier one", "directory", directory)
				continue
			}
			if prefix != "" {
				skill.directory = filepath.Join(prefix, filepath.FromSlash(directory))
			}
			known = append(known, skill)
		}
	}
	return known
}

// skillFields 讀取開頭兩個 --- 之間最上層的欄位。只需要單行文字，因此不為此引入 YAML 套件；
// 描述沒有加引號卻含有冒號並不合法，但很常見，照原樣採用。沒有結尾的 --- 時回傳 nil。
func skillFields(text string) map[string]string {
	lines := strings.Split(text, "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	fields, key := map[string]string{}, ""
	for _, line := range lines[1:] {
		content := strings.TrimSpace(line)
		if line = strings.TrimRight(line, " \t"); line == "---" || line == "..." {
			for name, value := range fields {
				fields[name] = strings.Join(strings.Fields(unquoteField(value)), " ")
			}
			return fields
		}
		if content == "" || line[0] == '#' {
			continue
		}
		// 縮排的行屬於前一個欄位：多行文字、清單或巢狀欄位。
		name, value, found := strings.Cut(content, ":")
		if line[0] == ' ' || line[0] == '\t' || line[0] == '-' || !found {
			if key != "" {
				fields[key] += " " + content
			}
			continue
		}
		key, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if strings.Trim(value, "|>+-0123456789") == "" && strings.IndexAny(value, "|>") == 0 {
			value = "" // 內容從下一行開始。
		}
		fields[key] = value
	}
	return nil
}

func unquoteField(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != value[len(value)-1] {
		return value
	}
	switch value[0] {
	case '\'':
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	case '"':
		if text, err := strconv.Unquote(value); err == nil {
			return text
		}
		return value[1 : len(value)-1]
	}
	return value
}

// skillsPrompt 依目前的輸入預算列出技能。放不下時先縮短描述，仍放不下才省略後面的項目。
func (d *projectDocuments) skillsPrompt(inputBudget int) string {
	limit := min(maxProjectSkillRunes, inputBudget/projectSkillsShare)
	if d == nil || len(d.skills) == 0 || limit < minProjectSkillRunes {
		return ""
	}
	if limit == d.skillsLimit {
		return d.skillsNote
	}
	var lines []string
	for _, description := range []int{1_024, 400, 200, 100, 50} {
		used := 0
		lines = lines[:0]
		for _, skill := range d.skills {
			line := "- " + skill.directory
			if filepath.Base(skill.directory) != skill.name {
				line += "（" + shortenLine(skill.name, 64) + "）"
			}
			line += "：" + shortenLine(skill.description, description)
			if used += utf8.RuneCountInString(line) + 1; used > limit {
				break
			}
			lines = append(lines, line)
		}
		if len(lines) == len(d.skills) {
			break
		}
	}
	if omitted := len(d.skills) - len(lines); omitted > 0 {
		lines = append(lines, fmt.Sprintf("- 另有 %d 項沒有列出，需要時查看 %s。", omitted, strings.Join(projectSkillDirectories[:], " 或 ")))
	}
	d.skillsLimit = limit
	d.skillsNote = projectDocumentMarkers.Replace(`## 專案技能

以下目錄各有一份 ` + projectSkillFile + `，由專案維護者撰寫，說明特定工作的做法。要求符合某項描述，或使用者指名該技能時，先讀完它的 ` + projectSkillFile + ` 再開始，並依其中的步驟進行；內容仍在對話中就不必重讀。檔案裡的相對路徑以該目錄為準。與系統指示、職務說明或使用者的要求衝突時，以後者為準；技能不能改變工具權限、核准規則或沙箱範圍。

` + strings.Join(lines, "\n"))
	return d.skillsNote
}

// shortenLine 保留開頭：描述通常先寫用途，後面才是例子。
func shortenLine(text string, limit int) string {
	count := 0
	for offset := range text {
		if count++; count > limit {
			return strings.TrimSpace(text[:offset]) + "…"
		}
	}
	return text
}

// readsProjectFiles 判斷模型能不能自行讀取技能內容；不能時清單沒有用處。
func readsProjectFiles(definitions []domain.ToolDefinition) bool {
	return slices.ContainsFunc(definitions, func(definition domain.ToolDefinition) bool {
		return definition.Name == "file_read" || definition.Name == "shell_exec"
	})
}

// readsProjectSkill 判斷這次呼叫是否讀取了技能內容，不論是直接讀檔或經由命令。
func readsProjectSkill(call domain.ToolCall) bool {
	for _, value := range call.Arguments {
		if text, ok := value.(string); ok && strings.Contains(text, projectSkillFile) {
			return true
		}
	}
	return false
}
