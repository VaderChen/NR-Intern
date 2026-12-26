# AI Agent 架構

## 目標

本系統是從舊智慧問答概念重新建立的新 AI Agent，不維持舊 API、問題拆解流程或舊工具相容性。舊程式只作為行為與資料來源參考。

核心要求如下：

- 後端是可獨立啟動的 HTTP API，不依賴桌面前端。
- Browser、任意 HTTP Client 與桌面程式都使用同一套 API。
- 桌面程式可以連接外部後端，或啟動、停止、重啟自己擁有的後端子程序。
- Agent 採 Harness 工作迴圈；簡單任務不強制規劃，長任務則可建立結構化計畫並逐步驗證。
- Agent 原生工具使用 Go 實作，不依賴 `grep`、`find`、`diff`、`ssh` 等本機外部指令。
- Provider Router 以相同介面承載 OpenAI-compatible Chat Completions 與 OpenAI Codex Responses；認證與協定差異留在 adapter／bootstrap 邊界。
- 主系統可作為 MCP Client，連接本機 stdio、舊版 SSE 或遠端 Streamable HTTP Server，再把工具納入既有 Harness 權限與稽核流程。
- 管理層級固定為 `Workspace → Project → Session`，不同前端可同時操作不同 Workspace。

設計參考 `pi` 的 Agent Loop：模型輸出工具呼叫時執行工具，將結果加入訊息，再進入下一回合；沒有工具呼叫時完成回覆。參考來源：[pi agent package](https://github.com/earendil-works/pi/tree/main/packages/agent)。

## 最終目錄邊界

所有新程式均直接放在 `src/` 下，不再增加 `src/aiagent/` 包裝層。

```text
src/
├── cmd/
│   ├── server/                 # 可獨立執行的 HTTP 後端
│   ├── desktop/                # 本機控制器與 HTML UI 啟動程式
│   └── release/                # 跨平台發行建置與 SHA-256 manifest
├── domain/                     # Agent、Session、Plan、Run、Message、ToolCall、Event
├── ports/                      # Model、ToolRuntime、Repository、AgentEngine
├── harness/                    # Agent 工作迴圈、長任務計畫與完成度閘門
├── agents/harness/             # Harness Runner 的具體 AgentEngine adapter
├── memory/                     # 長期記憶 scope、召回與提示注入
├── tokens/                     # 不依賴 Provider tokenizer 的 token 估算
├── modelrouter/                # Provider ID → ports.Model adapter 路由
├── providerauth/               # ChatGPT／Codex OAuth PKCE、loopback callback 與 Token 保存
├── mcpclient/                  # stdio／SSE／Streamable HTTP MCP Client 與遠端工具轉接
├── netpass/                    # 選用的 NetPassClient 子程序與反向代理狀態
├── application/                # use case、Agent registry、run/session 協調與排程執行器；不依賴具體 Harness
├── adapters/
│   ├── openaicompat/           # 目前已實作的 Provider adapter
│   └── filestore/              # Workspace、Project、Session、Plan、Run、排程與記憶持久化
├── tools/
│   ├── registry.go             # 原生工具註冊、權限與統一執行入口
│   └── native/
│       ├── internal/toolutil/  # 參數、workspace 路徑與輸出限制
│       ├── files/              # directory 與 file read/search/compare/write/edit
│       ├── documents/          # PDF、DOCX、XLSX、PPTX 讀寫、範本、驗證、字型與視覺渲染
│       ├── plans/              # plan_get/create/step_update 計畫控制工具
│       ├── shell/              # shell_exec、背景命令（shell_job）與 OS platform adapter
│       ├── ssh/                # Go SSH client
│       ├── network/            # http_fetch 與外部網路邊界
│       ├── results/            # tool_result_read 續讀已截短的工具結果
│       └── memories/           # memory_search/remember/forget
├── transport/httpapi/          # REST、SSE、驗證、CORS、Problem JSON
├── bootstrap/                  # 設定與 dependency composition root
├── desktop/
│   ├── supervisor/             # 後端程序生命週期與紀錄
│   ├── httpui/                 # 本機 UI server 與後端 reverse proxy
│   ├── screencapture/          # 系統擷取介面與圖像剪貼簿 adapter
│   └── launcher/               # 跨平台開啟 Browser
└── web/console/                # 內嵌 HTML/CSS/JavaScript
```

新增 Provider 類型時，在 `adapters/<provider>/` 實作 `ports.Model`，並只在 bootstrap 工廠註冊 type；Workspace、Harness 與 HTTP 不依賴個別 Provider。新增 Agent 工具放在 `tools/native/<類別>`，Harness、HTTP 與前端都不直接 import 個別工具。

### 套件相依規則

`src` 下各套件允許 import 的內部套件是白名單，由 `src/internal/layering/layering_test.go` 的
`rules` 表定義，`go test ./src/...` 會一併檢查。下表是摘要，以測試內的規則表為準。

| 套件 | 允許依賴的內部套件 |
|---|---|
| `domain` | 無 |
| `ports` | `domain` |
| `internal/*`、`schemaargs`、`providerauth`、`netpass`、`web/console` | 無 |
| `tokens`、`approval`、`question` | `domain` |
| `memory` | `domain`、`ports`、`internal/*` |
| `modelrouter` | `domain`、`ports` |
| `harness` | `domain`、`ports`、`memory`、`tokens`、`internal/*` |
| `agents/harness` | `domain`、`ports`、`harness` |
| `application` | `domain`、`ports`、`internal/*` |
| `adapters/*` | `domain`、`ports`、`internal/*`、`providerauth` |
| `mcpclient` | `domain`、`ports`、`internal/*`、`schemaargs` |
| `tools` | `domain`、`ports`、`internal/*`、`schemaargs` |
| `tools/native/*` | `domain`、`ports`、`tools`、`tools/native/internal/*`（`memories` 另可依賴 `memory`） |
| `transport/httpapi` | `domain`、`ports`、`application` |
| `bootstrap` | 後端全部套件；不得依賴 `desktop`、`web`、`cmd` |
| `desktop/*` | `desktop/*`、`internal/*`、`web/console` |
| `cmd/server`、`cmd/desktop` | `bootstrap`（`cmd/desktop` 另可依賴 `desktop/*`） |

由此得到的幾條邊界：

- `tools` 聚合層不認識 MCP Client 實作，只依賴自己定義的 `tools.RemoteToolSource` 介面；
  `mcpclient.Manager` 由 bootstrap 注入。
- `desktop` 只透過 HTTP 與後端溝通，不 import `domain` 或任何後端套件。
- 個別原生工具（`tools/native/<類別>`）之間不互相 import，共用程式放在 `tools/native/internal`。

檢查的範圍與限制：

- 直接解析原始碼的 import，因此其他作業系統專用的檔案（`*_windows.go` 等）也會被檢查。
- 只檢查非測試檔；測試為了整合驗證可以跨層。
- 新增套件時必須在規則表宣告它屬於哪一層，否則測試失敗；規則沒有對應任何套件時也會失敗。
- 放寬規則等同修改架構，應與本節一併更新。

`application.Service` 的方法依職責分散在同套件的多個檔案：`service.go`（型別與建構）、
`service_sessions.go`、`service_projects.go`、`service_providers.go`、`service_runs.go`、
`service_run_execution.go`、`service_session_gate.go`。

## Harness 工作迴圈

```text
收到使用者訊息
  → 寫入 append-only session transcript
  → 讀取 Session 計畫；長任務可由模型建立計畫
  → 經 Provider Router 呼叫模型（含目前可用工具 schema）
  → 有 tool_calls？
      ├─ 是：分組執行原生工具 → 依原順序寫入 tool result → 下一回合
      └─ 否：寫入 assistant final message → 完成 run
```

主要事件：

- `run.started` / `run.completed` / `run.failed` / `run.canceled`
- `agent.start` / `agent.end`
- `turn.start` / `turn.end`
- `message.start` / `message.delta` / `message.end`
- `message.thinking_delta`：模型 reasoning 內容的增量；只保留在目前 Run 記憶體，重播與重新載入 transcript 不還原
- `tool_call.delta`：工具參數的串流片段，帶 `index`、`tool_call_id` 與 `tool_name`；不同工具呼叫的片段不會合併
- `turn.usage`：Provider 回報的 token 使用量
- `tool.execution.start` / `tool.execution.update` / `tool.execution.end`
- `run.budget_exceeded`：Run 達到回合、wall-clock、token 或工具呼叫上限後正常收尾
- `run.approval_required` / `run.approval_resolved`：高風險工具的人工審核生命週期

同一個 session 採 single-writer gate，避免兩個 run 同時寫入同一份 transcript。不同 session 可並行。

Harness 的回合與操作收尾另有共用保險：中途事件失敗或取消時，補齊尚未結束的
`turn_finished`；模型或其他同步依賴發生 panic 時，保存脫敏失敗狀態，再交由 Application
既有 panic 邊界處理。`operation_finished` 先嘗試保存，再發送 `agent.end`；終態寫入失敗
不得先宣告成功。這些保險仍仰賴儲存與事件實作遵守 context，不能保證程序被強制中止時完成收尾。

### Session 計畫

計畫是 Session 內的獨立持久化有序佇列，不是 Prompt 文字或一般聊天訊息。使用者可從
Console 建立多份計畫、收合步驟與拖曳排序，Agent 遇到多步驟長任務時也可使用
`plan_create` 新增。兩者讀寫同一個 `PlanRepository`，因此切換對話、重新載入前端或後端
重啟都不會遺失進度。舊版單計畫 JSON 會在下一次寫入時自動升級為 version 2 集合格式。

`lock_plans=true` 時，每個 Session 最多只有第一份未完成計畫為 `active`，後續均為 `queued`；
active 完成或刪除後，Repository 會自動啟用下一份。`lock_plans=false`（預設）時，未完成計畫
可以同時為 `active`，Agent 可在不同計畫間切換；這不會取消同一 Session 的 Run single-writer
限制，跨 Session 才能平行執行 Run。兩種模式都要求排序列表完整且不重複；
已有步驟進度的 active 計畫不能被移到其他未完成計畫後面，避免 UI 顯示順序與 Agent 實際執行
順序分裂。

### 工具錯誤訊息

工具的錯誤訊息是模型唯一的回饋來源，因此要同時說出**收到什麼、正確的意思是什麼、
這次該怎麼填**。只說「不合法」的話，模型只能猜著重試，於是每次呼叫都要先失敗一輪。

三個實測案例：`ResolvePathInRoots` 把「檔案不存在」回報成「不在沙箱內」，
Agent 因此一再改寫路徑大小寫；`file_read` 的 `end_line` 沒說明是絕對行號，
模型連續三次把它當成「要讀幾行」（`start_line=400, end_line=170`）；`plan_step_update`
的狀態轉移只說「不能從 X 改成 Y」，沒說可以改成什麼，於是模型換一個同樣不通的值
再試——實測反覆出現 `in_progress → completed`（跳過 verifying）、`pending → verifying`
（跳過 in_progress）與重送同一個狀態。三者都不是模型的理解力問題，是訊息把它導向錯的方向。

步驟轉移的錯誤現在會附上生命週期與下一步該送什麼。這一則不只是好不好用的問題：
LOOP 用步驟指紋有沒有變來判斷「這一次有沒有推進」，步驟轉不動就會被判成空轉而提早停止。

### 計畫 LOOP（重複執行）

LOOP 要解決的是「Agent 跑一半就忘了」，不是自動化便利。反覆叫 Agent「繼續」的典型失敗不是
它停下來，而是它繼續得很起勁卻在做別的事：忘記原始目標、每輪重新鋪陳一次計畫、沒有證據
就宣告完成。這些看起來都像在工作。因此設計原則是——**任務的真相在計畫裡，不在模型的
記憶裡**，而每一項限制都指向這句話：

- **`plan_loop_interrupt` 一律保底放進工具集。** LOOP 期間 Agent 唯一能踩的煞車就是它，
  而使用者的 allowlist 幾乎不會列到。發佈過一版是關著的：LOOP 跑得起來，Agent 卻沒有工具
  可以中止，「可以隨時打斷」這個前提整個不成立，而輪數還是一輪一輪照花。因此它同時列在
  精簡集合、預設 allowlist 與 `ensurePlanningTools` 的保底清單裡。
- **一次 = 一個 Run。** 不做成「一個 Run 內跑很多次」：核准、取消、Context 整理、
  `hasActiveSession` 都以一次 Run 為單位。編排在 application 層，掛在 `executeRun` 的 defer
  上（排在 `clearActive` 之後執行，下一輪才通過 `hasActiveSession`），作法比照排程執行器。
- **每輪輸入由後端從儲存重新組裝**（`domain.PlanRoundBrief`）：目標逐字、每個步驟的狀態與
  證據、第 N 輪／共 M 輪。不沿用模型上一輪的說法——複述是走鐘的傳染途徑，第 3 輪照著第 2
  輪的複述工作，就跟原始目標無關了。唯一的例外是中斷時留下的交接內容。
- **次數不是步驟。** 這裡的命名是踩過坑換來的。功能原本叫「多輪執行」、計數叫「第 N 輪」，
  而「輪」正是使用者領域裡表示「反覆掃過同一批問題」的字（例如輸入法演算法的「五輪修正」）。
  兩者撞字，Agent 於是把計畫的 5 個步驟命名成「第 1～5 輪」。
  中間一度改用**禁止那種命名**來擋，結果誤傷了使用者自己的用語——那個「五輪」本來就出自
  使用者的提示，Agent 並沒有理解錯。禁止規則已經移除。
  現在改為**避開撞字**：對外一律稱 LOOP，計數說「第 N 次／共 M 次」。
  `plan_create` 的說明改為交代兩段式分工——先照工作本身的結構規劃內容，
  次數是計畫建立之後由使用者設定的另一個階段，與步驟數無關。
- **完成需區分驗收來源。** 步驟要 `completed` 必須提供文字 `evidence`；有提供
  `evidence_tool_call_ids` 時，後端查閱目前 Session 的工具紀錄，確認結果成功、非計畫工具、
  非略過／未知結果，且發生於該步驟進入 `verifying` 之後；保存結果 SHA-256 與時間。
  驗證在目前的 Run 內開始時，只讀取這個 Run 的紀錄；從更早的 Run 開始時從頭讀取。
  證據集合中最新的結果不能早於之後可能改變狀態的工具操作。這保證證據來源與時序，
  不代表能自動判定任意自然語言驗收條件。未提供工具證據時沿用 `agent_confirmation`，
  明確表示 Agent 自行判斷，不是工具驗證或人工驗收。模型工具不提供、也拒絕
  `user_confirmation`；人工驗收只能來自受信任的管理 API。模型與使用者仍須確認成果。
  全部步驟 `completed` 才算完成；結束時含有 `skipped` 則為 `partial`，不是完整完成。
- **LOOP 期間禁止 `plan_create`。** 這是走鐘最直接的路徑：開一個新計畫，LOOP 會很開心地繼續
  跑，跑的卻是另一個任務、次數還在算。步驟仍可用 `plan_step_update` 調整。
- **次數是預算。** `Round` 記的是「已開始」而非已完成——中斷的那一次照樣計入，
  否則反覆中斷再續跑就能無限延長。上限只有使用者能設，硬上限 20。
- **空轉以步驟指紋判定**（`PlanStepFingerprint`，只看狀態與證據）：改寫標題不算推進，
  「我來確認一下」寫得再長也不是。連續 2 次沒推進即停止，並說明是空轉而非完成。

`plan_loop_interrupt` 讓 Agent **立刻**中止當前這一次（真的取消該 Run），同時寫入
`PlanCheckpoint`：輪次、進行中的步驟、以及它自述做到哪裡。中止會留下寫到一半的計畫——
這不是要避免的問題，而是要正式記錄的東西，有了它中斷才等於「隨時可以再開始」。續跑從
中斷的下一次接續，並把交接內容逐字帶回。

LOOP 啟動、續跑、停止與 Run 啟動共用 `startMu`：輪數與 `RoundRunID` 在工作 goroutine
啟動前完成持久化，不在 Run 啟動後回寫舊計畫快照。`PlanRepository.Mutate` 將最新計畫的
讀取、步驟更新／LOOP 轉移與寫回放在同一把儲存鎖下。停止／中斷先保存狀態再取消 Run；
送出失敗會保存暫停狀態，保存或取消失敗會回報／記錄錯誤，不宣稱續跑成功。
上游模型明確拒答時保留待完成步驟並暫停 LOOP，不以完成度追問或新一輪自動重送。
供應商安全機制的拒答通常沒有正文，此時由 Harness 寫入可見的說明（含供應商提供的原因與可行作法），
同樣不進入空回答重試。對話若保留被拒的內容，後續要求通常也會被拒，因此說明會建議切換模型後重新提問，或另開新對話。

啟動時先恢復 Run 終態，再檢查沒有 worker 的 active LOOP：保留已開始次數、步驟與交接內容，
轉為可由使用者續跑的 `paused`；不自動重送中斷的工具。控制 API 也會重做這項檢查，避免
一次啟動修復失敗後永遠無法操作。計畫暫存檔與目的檔位於同一目錄，RAM 計畫不經一般磁碟。

啟動與續跑都只有使用者能發起；Agent 只能中斷。允許它自行啟動等於讓它決定開始無人看管地
花錢，與 Approval 機制的整個前提衝突。輪次狀態存在 `Plan.Loop` 上而非 Run metadata：
存在計畫上根本沒有偽造路徑，而且跟著 `PlanRepository` 的 `ProjectRoots` 路由，
記憶體隔離專案自動比照辦理。

每一步由 Domain 強制依序轉移：`pending → in_progress → verifying → completed`。只有目前
步驟可開始；進入 `completed` 前必須已在 `verifying`，並提供實際工具檢查所得的
`evidence` 及可查證的 `evidence_tool_call_ids`。舊的 `verifying` 若缺少驗證起點，須先標記
`blocked` 再重新開始查證；不回填或偽造歷史證據。受阻時可標記 `blocked` 並保留原因。只要計畫仍有未完成且未受阻的步驟，
Harness 就會攔截模型過早產生的 final answer，要求繼續執行與驗證；攔截次數有上限，
避免 Provider 不遵循工具協定時形成無限迴圈。

## 工具供應階段

Session 有 `shell_exec` 時，每個 Run 從「系統工具優先階段」開始，本輪公開：

- **唯讀工具**（`file_read`、`directory_list`、`file_search`、`file_compare`、
  `memory_search`、`tool_result_read` 與文件檢視等），仍受工具集設定與檢索結果限制。
- `shell_exec`，以及 Harness 計畫控制工具與已連線的 MCP 工具。`shell_job` 隨 `shell_exec` 提供；視窗在 16K 以下時，這次 Run 啟動過背景命令後才公開。
- `document_create`、`document_convert`；擴充工具集允許時也包含 `document_edit`。
- `file_write`（原始碼原樣寫入）與已啟用的 `file_edit`；`file_write` 納入精簡工具集並列為檢索核心工具，避免網頁需求只取得文件產生器，仍與管理者 allowlist 取交集。
- `wait_for`／`ssh_wait` 只有已啟用且由檢索帶入時才公開，不屬於固定核心工具。

其他寫入型內建工具（例如建立目錄）與 `ssh_exec` 仍維持 Shell 優先：需要這類
副作用時先用 `shell_exec` 實際執行，Shell 真正執行失敗後才由備援階段公開完整目錄。人工拒絕、
Approval 中斷或 loop guard 都不算 Shell 失敗，不能藉此解鎖。

固定指示不隨階段改變：Shell 失敗後的處理方式以註記附加，下一個 Run 再註明已不適用，因為指令失敗很常見，
改寫固定指示會讓整段歷史重算兩次。備援公開過的工具在同一個對話內繼續公開（只存在記憶體，保留 1 小時）；
每個 Run 仍從系統工具優先階段開始，權限、allowlist 與 Approval 規則不變。

文件產出、轉換與編輯可直接使用專門工具，避免先尋找 Shell 套件或自行改用不符需求的格式。
較大的文件 schema 由工具檢索控制；其他文件副作用工具仍依原有階段規則供應。

產出流程依用途分流，不只依副檔名：HTML 文字報告可用 `document_create`，其文字與表格仍以
`html.EscapeString` 跳脫；HTML 網頁、互動遊戲及其他原始碼使用 `file_write.content` 原樣寫入，
不套文件模板、不預先轉成 HTML entities。公開工具不改變既有 Sandbox、allowlist 或 Approval
檢查。Office／PDF 才使用 `document_validate`／`document_render`；HTML 等文字格式使用
`file_read` 或對應格式檢查能力，寫檔成功不等同互動功能已驗證。

唯讀工具提前公開是刻意的取捨：先前它們要等一次 Shell 失敗才解鎖，等於每個「讀檔案、盤點目錄」
的需求都固定多花一輪跑一個註定失敗的命令卻沒有任何產出。唯讀工具沒有副作用，提前公開不會
放寬權限邊界；原生高權限工具仍須 elevated profile 與人工 Approval，MCP 唯讀例外則只在管理者
信任 Server 的 `readOnlyHint` 時成立。階段提示也會列出本輪可直接呼叫的 MCP 工具名稱，避免模型
誤以為 MCP 要等到備援階段才能用而先花一輪描述計畫。

計畫工具屬於 Harness 控制工具，在系統工具優先與內建備援階段都可使用；實際檔案、系統或
外部狀態仍由當輪公開的工作工具處理。只有計畫工具的回合不消耗 autonomous work-tool
turn 配額，但仍受整體 `max_turns` 與已啟用的 `max_tool_calls` 限制。

Harness 另有結構化重複操作防護：同一 Run 中，沒有後續資源變更的相同成功副作用不自動重做。
`atomic-replace` 資源的內容變更不再累計「成功太多次」停止門檻；更新資源後會淘汰舊成功指紋，
允許正常修正或回復。重複操作／失敗觸發收斂時停止新的副作用，仍保留唯讀工具供查證。
判定使用契約、參數與執行結果，不分析自然語言。
沒有明確目標檔案的呼叫（Shell、MCP 等）無法分辨是修改還是查看狀態：相同的呼叫第一次重複時不執行，
但只說明原因，其他工具照常可用；再重複一次才停止新的副作用。以檔案工具變更過檔案後，相同的 Shell 指令
可以再執行（例如重跑測試）；遠端與 MCP 操作不受本機檔案影響，不適用。
停止副作用時，執行端一律只接受唯讀工具。上游能重用提示開頭時，目錄維持不變，只以註記說明
寫入工具不會執行：移除與下一個 Run 加回各會讓整段歷史重新計算一次。模型仍呼叫寫入工具達 3 次才從目錄移除；
其他情況維持直接移除。`turn.start` 的 `available_tools` 只列出實際可執行的工具。

唯讀工具、`find_tools` 與目前不存在的工具不受上述防護限制，另以 `stalledCalls` 計數：工具與參數都相同、
錯誤也相同的失敗累計 4 次時附註提醒換做法，10 次時停止工具並進入無工具收尾；任何工具成功就重新計算，
執行 1 秒以上才失敗的呼叫視為等待外部狀態，不計入。除此之外，整體回合預算耗盡才進入無工具收尾。

失敗防護區分操作策略與內容修正：一般錯誤以工具、目標與控制參數辨識；錯誤指向
`cell_updates`、`blocks` 等內容欄位時，另把內容摘要加入 attempt key，避免把真正修正後的
輸入誤判成同一次失敗。同一工具對同一資源累計四次相同錯誤時仍會攔截後續嘗試，要求改變做法；
這不是繞過工具驗證、強制完成計畫或自動重做已成功的副作用。

### Run budget

Session 執行中可更新模型名稱與 Thinking（單獨或一起）。Application 先保存設定，再以加鎖的
`RunModelSelection` 通知該 Session 的活動 Run；不同欄位合併，各欄位保留最後值。
Thinking 的空字串明確表示切回自動，與未修改不同。
Harness 在回合邊界、組裝上下文前取用，保留既有工具結果及 Run 預算，
不取消當前請求或重做工具。`run.model_changed` 記錄套用回合，`turn.start`
附帶實際 Provider／模型，前端不把切換前的用量歸給新模型。
若 Run 已完成且沒有下一回合，Session 的新設定供下次工作使用。
原 Run 的模型欄位仍表示建立時的選擇，逐回合變化以事件及分模型用量為準。

每個 Run 可受 `max_turns`、`max_wall_clock_seconds`、`max_tokens` 與
`max_tool_calls` 限制。`max_tokens` 與 `max_tool_calls` 設為 `0` 時不限制，預設採此模式，
避免長任務因累計用量提前停止；兩者仍可從系統管理或設定檔重新啟用限制。
`max_wall_clock_seconds` 保留正整數上限，並可在系統管理調整。wall-clock 使用可取消的
context，會中止仍在等待的模型或工具。主模型、Context 摘要與摘要備援共用 token 帳本，
包含僅在串流或失敗前回報的 usage；送出前檢查剩餘額度，串流期間以固定字元區塊估算輸出，
避免網路分包造成逐片進位超計。usage 缺失時的估算只用於預算煞車，不冒充精確計費；
串流取消也不能保證上游立刻停止計費。
管理設定只套用到之後開始的 Run，執行中的 Run 保留啟動時快照。

達到已啟用的上限不是系統錯誤：Run 以 `completed` 收尾，`result.budget_exceeded` 與
`metadata.termination=budget_exceeded` 說明終止原因，並保留最後一則 assistant 訊息。

如果上限觸發時仍有尚未執行的 tool call，Harness 會寫入帶
`metadata.synthesized=true` 的 budget 工具結果。這些結果不代表工具曾執行，目的在於
避免正常的預算收尾破壞 assistant/tool 配對協定。

模型看不到這些上限，因此快用完時由 Harness 以註記提醒；下一個 Run 會註明提醒已不適用：

- 剩 5 個回合，或時間、token、工具呼叫用到九成時，各提醒一次先做最重要的部分，並停在可以接續的狀態。
- 最後一個回合要求模型不再呼叫工具，改以文字說明已完成與未完成的部分。這時不再進行計畫或工具失敗的
  完成度追問，因為已沒有下一回合可以修正：回答直接交給使用者；計畫未完成時仍以 `budget_exceeded` 收尾，
  未解決的工具失敗仍列在完成狀態裡。
- `max_turns` 小於 10 時不附加回合提醒。

### Run／Session 用量與成本

Harness 會在每輪 Provider 回報 usage 時累加 input、output 與 total token；Run 收尾時由
Application 保存一次 `Run.Usage` 快照，即使 Run 失敗或取消，也保留錯誤前已收到的用量。
重試會建立新的 Run 並保留原 Run，因此每個 Run 的統計彼此獨立，不會因重試或重新讀取重複計算。
`Run.Usage.by_model` 包含主模型與摘要模型的實際回報分項，成本逐模型計算，不把摘要套用主模型價格。
彙總只累計分項一次；分項與總量不一致時不猜測成本，沒有價格的部分也不冒充零成本。

Session 的 `Usage` 不寫入 `session.json`，而是每次由獨立的精簡用量快照即時彙總，並依
Provider／Model 提供 `by_model` 明細。`model_prices` 設定以 Provider ID 與模型名稱索引，
單價單位為每百萬 token 的 USD；沒有對應價格時只回傳 token，不提供估算金額。歷史 Run 的
估算成本在收尾時保存，日後調整價格表不會改寫既有紀錄。

Console 標題列顯示 Session 累計 token，以 K／M 縮寫並在 tooltip 提供精確值；沒有成本時隱藏
金額與分隔符號。重新提問不退還已消耗的 token，不能用累計用量推算當前上下文占比。

`runs.json` v2 的 `usage` 以 Run ID 保存 Session 歸屬與 token／成本，不包含提示或結果本文。
同一 Run 重複 Save 只覆寫快照；明細淘汰不扣除累計值，刪除 Session 才一起移除。
只更新狀態而省略 usage 時沿用既有快照，Run 的 Session 歸屬不可改寫；取消收尾以 Provider
最後回傳的用量為準，不因重新讀取較早的狀態而丟失。附件 ID 與時間／結果指標在 Repository
讀寫邊界複製，避免呼叫端未經 Save 就修改已保存的欄位。
Run、用量與淘汰清單以同一候選狀態提交，寫入失敗時全部回復。隔離 Session 的用量只留在記憶體。
一個 Run 會儲存三次以上，因此每次只把改變的那一筆附加到 `runs-journal.jsonl`（`run_journal.go`），累積 512 KB、
刪除 Session 或正常關閉時才併回 `runs.json`。異動檔第一行記下所依據的 `runs.json` 的 `revision`，不相符就整份忽略；
沒有換行結尾的最後一行是未寫完的儲存，該 Run 維持前一個狀態；其他無法解析的內容與 `runs.json` 損毀相同，啟動時回報錯誤。
執行中異動檔被外部移除或改動時改為重寫整份。舊版本會忽略 `revision`，但不認得異動檔：非正常結束後直接改用舊版本，
會看不到尚未併回的變更。
已結束的 Run 不在記憶體保留提問與結果全文（`run_content.go`），單筆查詢、列出與匯出時才依記住的位置從檔案讀取，
並核對 Run ID；檔案被外部改動時回報錯誤，不會回傳別的 Run 的內容，狀態與用量仍可使用。只需要狀態時使用
`ports.RunStateLister`，不讀取全文。思考內容與續接狀態不寫入 Run 紀錄；前者在目前程序結束前仍可讀取。
檔案逐筆編碼寫出、逐筆讀回，每筆一行，不在記憶體組出整份內容；欄位與先前的縮排格式相同，
新舊版本可互相讀取。
升級可遷移仍存在的 Run，但無法補回舊版本已淘汰的用量；估算仍不是 Provider 的帳務總帳。

### Human-in-the-loop Approval

`RequiresPermission` 的原生工具在實際執行前會建立 durable approval request，Run 狀態改為
`waiting_approval`。前端以 `POST /api/v1/runs/{run_id}/decision` 傳送 `approve` 或
`deny`；拒絕會成為帶理由的 tool observation，模型仍會進入下一輪調整做法，不會把
整個 Run 標成 failed。

核准時可另外傳送 `permanent=true`。Application 會先把核准狀態持久化到目前 Session，
再喚醒 Harness；同一 Run 的後續工具與日後該 Session 的 Run 都會略過逐次審核。這個
狀態不放在一般 Session 更新輸入中，因此 Client 無法在沒有 pending approval 時自行提權。

先前結果未知的相同副作用例外：必須逐次人工核准，`one_time_only=true`，前端禁用永久選項，
後端也拒絕永久授權，既有 Session 授權不能略過。核准僅接受本次重試的重複副作用風險，
不會抹除先前未知紀錄，也不代表系統能保證恰好執行一次。

等待期間 Harness goroutine 只等待決策，不持有實體 session gate。Application 仍保留該
Session 對原 Run 的邏輯預約，因此其他已排隊 Run 不會插入尚未完成的 assistant/tool
協定區段。決策完成後原 Run 先重新取得 gate，才寫入 resolved 事件與工具結果。
核准與問答協調器的取消會主動喚醒等待者；同一請求僅允許一名等待者與一次決策。
決策在等待者取走前仍保留佔用，舊等待者收尾只移除原請求實例，不影響重建的請求。
若 context 已取消，不採用已排入佇列但尚未消費的核准或答案。

### 工具分組執行

同一回合的 tool call 會切成群組：連續的 read-only 工具（`file_read`、`file_search`、
`file_compare`、`directory_list`、`document_inspect`、`document_read`、`document_compare`、`document_validate`、
`document_fonts`、`memory_search`、`tool_result_read`）在同一群組內並行執行，其餘工具各自成組依序執行。

只有「連續」的 read-only 呼叫可以並行：`[read, write, read]` 之中兩個 read 隔著一個 write，
併發執行會讓第二個 read 讀到不確定的狀態。工具定義裡沒有的名稱一律視為非 read-only。
單一群組最多同時執行 8 個。

開始事件與結果寫入都依原本的 tool_calls 順序進行，因此 transcript 與事件流的順序不受併發影響。
`tool.execution.update` 經過序列化後才送出，因為下游的 durable event log 以遞增 sequence 寫入，
不可併發呼叫。**`BeforeTool` 與 `AfterTool` hook 因此必須是併發安全的。**
每個工具呼叫在自身 goroutine 設置 panic 邊界，避免並行工具異常越過 Run 外層攔截。
派送前異常記為 `not_dispatched`，派送後（包含結果 hook）異常記為 `outcome_unknown`，
仍循正常工具結果路徑保存；日誌只記 panic 型別，不輸出 panic 值。此邊界不攔截工具自行
建立之其他 goroutine 的 panic，也無法處理程序遭強制終止或記憶體耗盡。
Shell 未派送或結果未知不啟用備援工具階段；只有確認失敗才可作為備援解鎖依據。

每個 Run 開始時由原始紀錄恢復未確認操作。`Runner.toolAudits` 記住每個對話讀到的位置與累積狀態（只有呼叫摘要，
不含參數或結果），下一個 Run 只讀取新增的紀錄；接續前先核對上次最後一筆的序號與 ID，不符就從頭讀取。
程式啟動後的第一個 Run、超過 1 小時沒有使用的對話仍會完整讀取一次。讀取失敗時不更新狀態，Run 照舊拒絕開始。

工具執行完成後的結果寫入使用不受取消影響的 context：工具可能已經產生副作用，結果不能因為
`CancelRun` 而消失；Run 狀態則會先立即標記為 `canceled`，讓 UI 不必等待底層工具收尾。未
執行的 tool call 不會留下假成功。整批工具返回後，先依序保存所有已知結果與 `tool_finished`，
再發送結果事件；某筆寫入失敗仍嘗試保存同批其餘結果，最後回報彙總錯誤。整批共用 10 秒
收尾 context，不因逐筆失敗重設期限。派送前失敗明確保存 `not_dispatched`；展示 hook
執行前先確立執行狀態，不得抹除 `not_dispatched`／`unknown`／`failed` 或等待輸入狀態，
也不得撤銷既有錯誤與停止訊號。已保存 assistant 呼叫、但尚未進入執行群組的其餘呼叫，
在取消、事件中斷或早退時整批補上 `not_dispatched`；不以此覆蓋已派送卻保存失敗的結果。
預算耗盡時亦先保存所有未派送結果，再送出展示事件。派送意圖保存後會再次檢查取消，
只有有效的 `approve` 決策能通過需要人工核准的路徑。這是有界的盡力保存，
不是整批磁碟交易；永久 I/O 故障、儲存實作不配合 context 或程序中止仍可能留下未知結果。

工具輸出在 transcript 只存一份，位於 `tool` 訊息。`tool_finished` 只記錄狀態、耗時、`is_error`、
`result_bytes` 與同批訊息的 `message_id`；較早的紀錄仍帶完整 `result`，照常可讀。工具訊息的 `message.start`
只帶識別資訊，完整內容在 `message.end` 與 `tool.execution.end`。模型回覆的不透明續接狀態（`continuation`）只存在
transcript，不放進事件與 Run 結果；組出下一次請求時只從 transcript 讀取。Shell 與 SSH 的 `details` 不再重複
`stdout`／`stderr`（SSH 等待中斷時的 `last_stdout`／`last_stderr` 亦同），改為輸出總量 `stdout_bytes`／
`stderr_bytes`；文字本身在結果的 `content`。MCP 的 `structured_content` 仍保留。

Run 建立與 HTTP request 生命週期分離：`POST` 先回傳 durable queued Run，背景 worker 使用後端持有的 context 繼續執行。所有 event 先 append 到 `runs/events/<run-id>.jsonl`，再通知目前的 SSE 訂閱者；訂閱通知只負責喚醒，Client 一律依最後 sequence 從 durable log 取資料，因此通知合併或短暫離線不會形成事件缺口。

事件一律立即寫入檔案，但只有帶獨有內容的事件會逐筆等待落盤（fsync）。串流片段（`message.delta`、
`message.thinking_delta`、`tool_call.delta`、`tool.execution.update`）的完整內容會由後續的
`message.end` 或 `tool.execution.end` 再記錄一次；`agent.start`、`agent.end`、`turn.start`、`turn.end`、
`message.start`、`turn.usage` 只是標記或重複的數字，`agent.progress` 與 `tools.retrieved` 是當下的狀態提示；`tool.execution.start`、`tool.execution.end` 以及使用者與
工具訊息的 `message.end`，內容都已先寫入 transcript 並落盤。模型回覆的 `message.end` 帶有思考內容時仍逐筆等待，
因為思考只存在於事件；沒有思考內容時同樣不另外等待。不等待的事件由下一筆其他事件的 fsync 一起落盤，順序不變。後端程序中止不會遺失
它們；斷電最多少掉最後一筆已落盤事件之後的這些事件，對話內容仍完整保存在 transcript，事件檔尾端只剩 NUL 的
未寫入區段會先備份再截掉。
模型串流的片段先由 Harness 合併：閒置後的第一個片段立即送出，之後 80 ms 內連續到達的同類片段
合併成一筆事件（累積 4 KB 即提前送出），其他事件或回覆結束前先送完。累積滿 80 ms 的內容由下一個到達的片段
順便送出，不另外喚醒程式；上游停頓時才由計時器在 200 ms 內送完。內容與順序不變，但一筆
`message.delta` 不再對應上游的一個片段；重送前一段內容的思考片段仍單獨送出，讓畫面能去除重複。
重播時每次最多讀取 256 筆（`RunEventPager.ListPage`），還有下一頁就立即繼續，因此重新連線到累積數萬筆
事件的長任務時，記憶體不隨事件總量增加。啟動時只讀每個事件檔的最後一筆來確認終止事件；檔尾不完整
才完整讀取並修復，中段損壞則在實際讀取或續寫該 Run 時隔離。
連續片段之間沿用同一個已開啟的檔案，下一筆需要落盤的事件寫完即關閉；每次寫入前仍核對路徑上的
檔案身分、大小與時間，檔案被替換或刪除時會重新開啟。

transcript 沒有尾筆修復，因此不延後落盤：返回成功前一定已 fsync。同一批工具的開始紀錄、結果與完成
紀錄各以一次寫入、一次 fsync 保存（`AppendEntries`），取代逐筆等待。單筆無法編碼時整批不寫入，
改為逐筆保存其餘內容。磁碟空間不足等原因使寫入中途失敗時，將檔案還原為這次寫入前的長度，釋出空間後
對話仍可繼續；只有檔案大小正好等於原長度加上這次已寫入的量才還原，來源不明的不完整尾筆仍拒絕追加並保留原檔。

緊接著必定還有另一筆寫入、其間沒有副作用也不等待外部的標記，會暫存在記憶體並與下一筆共用一次寫入
（`src/harness/held_records.go`）：`operation_started` 與使用者訊息、正常結束的 `turn_finished` 與下一筆
`turn_started` 或 `operation_finished`、`tool_started` 與 `tool_dispatched`。紀錄的內容與順序不變；派送意圖仍在
工具執行前落盤，模型回覆與工具結果仍在回報成功前落盤。`turn_finished` 與 `turn_started` 只供稽核，因此與模型請求同時寫入：
請求不等這次落盤，但兩者都完成後才處理回覆；壓縮之前會先寫入。標記寫不進去時取消請求並結束 Run，使用者取消時標記仍會寫入。只讀取本機資料、不會長時間等待的內建工具
（檔案、文件、記憶與工具結果）沒有副作用，派送意圖與結果一起寫入，平行讀取多個檔案時只等待一次；MCP、網路、
等待類與所有會變更資料的工具不適用。執行中斷時，模型回覆裡沒有結果的呼叫一律視為未確認，不依賴這筆意圖。等待人工核准前會先寫入暫存的標記；取消時由收尾寫入帶上。
程序若正好在兩者之間中止，少掉的只有那個標記，結果與在寫入它之前中止相同。

SSE 使用 event sequence 作為 `Last-Event-ID`。Browser Console 斷線後持續以最高 30 秒退避重連，
每次從最後完整事件補流並查詢 Run 狀態；斷線不是 Run 終態，不會因嘗試次數耗盡清除 active Run
或提早派送 outbox。只有 terminal event 或查詢確認終態才收尾，取消退避等待可即時中止。
後端重啟時，原本 queued/running/paused/waiting_approval Run 會標記為可重試的
`server_restarted` failure，啟動期也會補齊缺少的 terminal event。

Provider 失敗由 Adapter 實作 `domain.ProviderFailure` 回報原因分類，`domain.ClassifyProviderFailure` 從錯誤鏈取出後
直接作為 Run 的錯誤碼，並寫入 transcript 的 `operation_finished`（`error_code`），重新開啟對話時才能顯示相同的處理方式。
明確的 HTTP 狀態碼優先於上游錯誤碼，因為不少服務以通用的 `invalid_request_error` 搭配 401 或 429；
無法判斷時維持 `agent_run_failed`，不猜測原因。

事件儲存首次掃描後建立 sequence → 位移索引，每筆只保留 8 bytes 的位置。執行中的 Run 另保留最近 32 筆、
合計最多 64 KB 的本文供即時訂閱讀取，Run 結束即釋放。
增量重播直接 seek；檔案身分、大小或修改時間改變會重新驗證，讀取異常回到完整掃描與損壞隔離。
執行期間事件檔保持開啟，核對時查詢已開啟的檔案及其連結數，不必每筆重新走訪路徑；檔案被刪除或取代仍會發現，
Windows 無法取得連結數，維持查詢路徑。
SSE 直接送出檔案中的事件 JSON（`ports.RunEventRecorder`、`domain.EventRecord`），不先解碼再編碼；儲存層沒有實作時
退回逐筆編碼，兩者內容相同。
事件索引採 128 份檔案的 LRU 快取，序號直接由已驗證索引取得，不另外保留無界的序號 map。
application 與儲存層均依 Run 分條帶鎖定，避免所有 Run 共用一把磁碟寫入鎖。
終態保存與終止事件追加共用事件鎖；SSE 與 `WaitRun` 在同一同步邊界讀取狀態和事件，
不會因先讀到舊事件、後看到新終態而提前關閉。終止事件追加失敗仍喚醒等待者；重連時
依 durable Run 補齊缺少的終止事件，僅補事件、不重做任務。補寫前核對磁碟末筆，避免
Sync 回報錯誤但資料實際已寫入時產生重複終態。正常重播不取得全域准入鎖，只有修復
才依准入鎖 → 事件鎖重新讀取，避免與 Session 刪除交錯。矛盾或損壞紀錄不猜測覆寫。
完成工作的事件通道故障不改寫 Run 為失敗；磁碟持續故障仍可能無法補流，不保證 I/O 可用性。

Browser Console 允許使用者在目前 Run 尚未結束時繼續輸入。一般專案訊息會先寫入該 Browser profile
的 IndexedDB Durable Outbox，內容包含 Session、輸入、附件 File、固定 Idempotency-Key 與目前
送出狀態；等目前 SSE 收到 terminal event 後依序建立下一個 Run。只有收到 Run terminal event
才移除 outbox item，網路錯誤、UI 關閉或重新整理都會保留可重試資料；`sending` 狀態在 UI
重開時會恢復為 `pending`。隔離 Session 依 ID 揮發標記改用記憶體佇列，訊息與附件不寫入
IndexedDB，UI 重新載入即消失；啟動時先刪除舊版留下的隔離 outbox 項目，不恢復或重送。
一般專案的 outbox 不可用時停止送出並保留輸入，不靜默降級成記憶體佇列；交易操作發生例外
會中止整筆交易。佇列被 active Session 擋住時等待狀態變更喚醒，不做同步遞迴忙等。
一般專案附件上傳成功後也保存 Attachment ID，避免重送時重複上傳。後端仍
以 Session single-writer gate 最後保護，因此其他 Client 同時送入同一 Session 時也不會交錯寫入
transcript。

UI 啟動時先讀取目前 Workspace 的 queued／running／paused／waiting approval Run，透過恢復
視窗讓使用者勾選，確認後才掛接所選 Run 的 durable SSE；中斷且可重試的 Run 保留重試入口。恢復
視窗按下取消時只停止該 Session 的 UI 恢復，不取消後端背景 Run，並在目前 UI 生命週期內記住
這個 Session 的排除狀態。之後主動開啟該 Session 時會重新查詢並連線，讓使用者能看見真實
狀態及操作停止；真正停止執行仍須 Run cancel。取消恢復不等於取消後端工作。

長對話左側以提問建立段落刻度，可預覽與跳轉，少於兩則提問時隱藏。串流文字本身表示進度，
沒有新文字超過兩秒且 Run 仍在處理時，狀態列重新顯示處理動畫；等待人工核准時不套用此動畫。

## 工作管理與系統能力

管理功能共用同一個後端狀態來源，不在 Browser 端自行推導或保存權限結果。

### 異常恢復、通知與 Run 控制

Filestore 啟動時會檢查所有 queued、running、paused 與 waiting approval Run。這些狀態代表上一個
後端程序未正常完成，因此會被標記為 `failed`、錯誤碼 `server_restarted` 並保留
`retryable=true`；Application 會補齊缺少的 terminal event；啟用通知中心時才會產生一次可重試摘要。
原始 Run 與事件不被覆寫，使用既有 retry API 建立新的可追蹤 Run。

通知以 `NotificationRepository` 持久化，最多保留 1000 筆，支援未讀、單筆／全部已讀與清除
已讀。通知中心由 `notifications_enabled` 控制，預設關閉；關閉時不建立新的 Run、等待工具核准
或版本更新通知，前端也不顯示通知按鈕。開啟後 Run 完成、失敗、取消、等待工具核准及後端重啟
中斷都會建立通知；`DedupeKey` 防止重播或重啟時重複建立同一則通知，既有資料不因關閉而刪除。

Run 控制提供 `pause`、`resume` 與 `cancel-all`。暫停只設定 durable 狀態，Harness 在
目前 Provider request、工具執行與事件寫入完成後，於下一個安全回合邊界等待；不強制中止已送出
的 Provider HTTP request。取消則會先將 Run durable 標記為 `canceled` 並送出 terminal event，
因此 UI 不會因第三方 Provider 不理會 context 而一直顯示執行中；底層請求仍會收到取消訊號並在
背景收尾。Run 狀態與控制事件共用序列化鎖，避免 `run.paused`／`run.resumed` 與 terminal event
使用重複 sequence；取消後的 late event 也不會排在 `run.canceled` 之後。等待人工核准的 Run
不接受一般 pause，必須核准、拒絕或取消。

那道「不排在終止事件之後」的檢查需要先讀回 Run 目前的狀態，而**讀不到時跳過檢查、記一筆
WARN，不讓事件寫入失敗**。理由是優先序：去重是盡量不要寫出重複終止事件的保護，不是正確性
不變量；把它升級成硬失敗，等於讓一次暫時性的讀取失敗殺掉一個本來健康的 Run——事件是診斷
通道，Run 才是工作本身。曾經改成讀不到就回傳錯誤，結果是 Run 在進到 Engine 之前就被判失敗。
讀得到而且已終止時，去重照常生效。

### 診斷、搜尋、備份與權限中心

`DiagnosticsExport` 只輸出脫敏的管理摘要，移除 API token、DataDir 絕對路徑與憑證欄位；
不把對話全文放入診斷包。安全備份則保存 sessions、projects、workspaces、runs、events、
plans、attachments、memories、schedules、notifications 與非秘密的 service settings，明確
排除 Provider、OAuth、MCP 與 NetPass 憑證檔。還原先完整解壓至專屬 staging，拒絕非法路徑、
符號連結、重複項目、錯誤根目錄型別、超過 100,000 項或 512 MiB 的解壓內容，並驗證非秘密
服務設定。上傳成功只回傳 `pending=true`、`restart_required=true`，不改動運行中的資料。
下次啟動在任何 repository 或背景 worker 建立前，先保存 `backups/pre-restore-*.zip`，
再以交易日誌逐一替換備份內的資料根目錄（不是與舊目錄合併）。偵測到中斷時回滾並停止開機，
避免載入混合快照；下次啟動才重試。未列入備份的根目錄保持原狀。舊根目錄保留在
`.restore-stage-*/rollback` 供人工救援；此目錄與 pre-restore ZIP 都含使用者資料，需妥善保管。
目前保護的是程序中斷復原，不宣稱多檔案替換具有跨平台斷電原子性。
交易必須有合法階段；套用中與已提交階段須完整記錄每個根項目的原始存在狀態。
回滾先驗證所有根項目的 live／incoming／rollback 組合，僅接受正常交換或回滾中斷可達的
狀態；矛盾或缺件時保留資料與交易紀錄並停止啟動，不猜測或覆蓋現行檔案。
交易日誌與服務設定必須為普通檔案，資料根與救援備份目錄不得為符號連結。

備份掃描與檔案複製會檢查 context 取消，總資料量依實際複製 bytes 限制為 512 MiB，
ZIP 項目總數（含 manifest）不超過 100,000，避免產生自身無法還原的備份。來源持續增長
也不能超出限制。資料根目錄必須是真實目錄，`service-settings.json` 必須是普通檔案；
拒絕 FIFO、裝置等特殊檔案，目錄內既有 symlink 沿用略過政策。開檔後再次比對檔案身分，
錯誤或取消不回傳部分 ZIP。運行中備份仍非跨儲存庫的一致快照，亦不保證對抗本機程序的
惡意並行檔案替換。還原前的自動備份也套用相同限制；無法保留原資料時停止還原。

設定包是獨立的管理匯出，不是安全備份。`Runtime.ConfigBundle` 只讀取 `data_dir` 中已存在的
`providers.json`、`mcp-servers.json`、`netpass.json`、`service-settings.json`，依欄位名稱
遮蔽秘密，再加上 `manifest.json` 產生 ZIP。HTTP 層只提供 `GET /api/v1/admin/config-bundle`，
Console 從系統工具下載；不包含對話、附件、OAuth token 或環境變數，也沒有設定包專用匯入。
URL、帳號與命令列參數不是通用匿名化的對象，分享限制見 [安全設計](SECURITY.md)。

全域搜尋由後端掃描 Workspace、Project、Session、Message、Plan 與 Schedule，限制查詢 200
字元、最多 100 筆，只回傳 bounded snippet，不把完整訊息或檔案內容交給前端。唯讀權限中心
回傳後端 permission policy、工具的 standard/elevated 分類、可用性與待核准 Run 數量；不提供
修改 permission policy 或繞過 Approval 的 API。

版本更新檢查是固定目標的唯讀整合：只查詢 `VaderChen/NR-Intern` 官方 GitHub latest Release，
不允許 Client 提供任意 URL。Runtime 啟動後檢查一次並每 6 小時重查，管理 API 可要求立即檢查。
版本比較支援一般 semver 與本專案的 `1.YY.MMDDbHHmm`／`1.YY.MMDD build HHmm` 格式；啟用
通知中心時，新版本會透過現有 NotificationRepository 以 Release tag 去重，檢查失敗只更新狀態，
不影響 Agent 工作。

`GET /api/v1/admin/status` 同時回傳 `api_version`、`event_schema_version` 與後端
`capabilities`。Browser Console 在載入 Workspace 前檢查 API major version 與必要 capability；
缺少新能力時顯示可理解的不相容提示，不讓使用者在操作中才遇到單一端點 404。Run 建立時會
對 Session、輸入、附件 IDs、Provider 與 Model 產生持久化 Idempotency fingerprint；同一
Session 的同一 `Idempotency-Key` 只有在 fingerprint 相同時才回傳原 Run，內容不同則回傳
`409 Conflict`。

macOS 的 WKWebView 容器不會自動建立主選單，因此系統層級快捷鍵預設全部失效。桌面啟動時會補上
App 選單（⌘Q 結束、⌘H 隱藏、⌥⌘H 隱藏其他）、編輯選單（⌘Z／⇧⌘Z／⌘X／⌘C／⌘V／⌥⇧⌘V／⌘A）
與視窗選單（⌘M 最小化、⌘W 關閉）。安裝前以 selector 檢查是否已有同一動作，避免與 webview 版本
自帶的選單重複；⌘W 仍走既有的 `windowShouldClose:` 流程，工作進行中只隱藏視窗。Windows WebView2
與 Linux 瀏覽器由各自引擎處理 Ctrl 快捷鍵。

桌面生命週期方面，macOS 使用原生 status item；Windows 使用 Win32 Notify Icon，啟動就建立
Tray，左鍵開啟 UI、右鍵選單提供開啟與結束。通知區域的事件以 `NOTIFYICON_VERSION_4` 回報，
`lParam` 的低位字才是事件、高位字是圖示 UID——不遮蔽就永遠比不中，左右鍵都會失效。圖示以
`LoadIconW(GetModuleHandle(NULL), 1)` 從執行檔資源載入（`app_icon_windows_*.syso`），
取不到才退回系統通用圖示；Explorer 重啟時廣播的 `TaskbarCreated` 也會重新掛回圖示。
Windows 沒有可用原生視窗時，Tray 仍持有桌面
程序與 Browser fallback 的生命週期；再次啟動會對既有 UI listener 發送 restore，不建立第二個
桌面程序。

## Workspace、Project 與多前端

Workspace 是最上層持久化邊界，Project 必須屬於一個 Workspace，Session 同時保存 `workspace_id` 與可選的 `project_id`。後端不保存「目前選取 Workspace」這種全域狀態；Browser 每個分頁以自己的 `sessionStorage` 保存選擇，因此多開前端時可以同時操作不同 Workspace。

Workspace Provider 採「集合＋預設值」：

- `provider_ids`：該 Workspace 已納入的 Provider 集合。
- `default_provider_id`：目前未指定 Session／Run override 時使用的 Provider，必須存在於集合。
- `model`：Workspace 預設模型。

目前 Workspace 前端仍是 Provider 單選，會寫入單元素集合；資料與 API 已可直接擴充成多選。
Workspace 的集合只負責自身預設，不限制對話選項。Session／Run 的 `provider_id` override 可選擇
任一全域已啟用 Provider；留空時使用 Workspace 預設值。`model` 同樣可由 Session／Run
override。停用或刪除仍被 Session 明確引用的 Provider 會回傳 conflict，必須先將該對話切換至
其他 Provider 或恢復 Workspace 預設。Provider Router 依 ID 選擇 adapter；同一 Session 維持
single-writer，不同 Workspace／Session 可並行。

Workspace 與 Project 都可以保存「職務說明」（`instructions`）：使用者只寫一次的常駐工作規則，
每次 Run 由後端依 Session 所屬層級組成 `## 職務說明` 段落，接在 Host 環境提示之後注入。
順序固定為 Workspace → Project，範圍較小者優先；提示同時寫明與使用者本輪明確要求衝突時，
以本輪要求為準，避免常駐指示反過來蓋掉當下的指示。內容與 `sandbox_roots` 一樣是後端產生的
保留欄位：`StartRun` 會先移除呼叫端自帶的 `metadata.instructions`，任何 API client 都不能藉此
往提示注入內容。單一層級上限 8000 字，因為這段文字每一輪都會佔用 Context 預算。

排程（Schedule）與 Project 並列在 Workspace 之下，但刻意不與 Project 或 Session 建立關聯：
使用者要的是「每天九點做這件事」，不是「維護一個長對話」。每個排程自己保存交辦內容、週期與
`sandbox_roots`；到點時由排程執行器建立一個全新的 Session 再送出交辦內容，因此每次執行都是
乾淨的上下文。詳見 [排程](#排程)。

Project 與 Workspace 刪除都不做級聯操作：只要還有子 Project 或 Session 就回傳 conflict，避免 UI 管理動作隱含遺失對話。

Project 可保存多個 `sandbox_roots`。建立與更新時由後端解析實體路徑、確認目錄存在、去重並拒絕檔案系統根目錄；Run 開始時才依 Session 所屬 Project 產生不可由 Client 覆寫的 Sandbox metadata。檔案與 Shell 工具對絕對路徑逐一檢查是否位於任一根目錄，相對路徑固定以第一個根目錄為基準，且既有 symlink 解析後仍須留在允許範圍。未設定 Project Sandbox 時，維持 Session 私有 `workspace/`。

## 排程

排程是 Workspace 層級的獨立實體，儲存在 `data/ai-agent/schedules/schedules.json`。週期只提供
固定間隔、每日與每週三種結構化設定，不使用 cron 字串：桌面使用者要的是可以在 UI 上完整
回顯與驗證的週期，而不是一段容易寫錯的表達式。每日與每週採後端所在時區的牆上時間，跨日
使用日期加法而非固定加 24 小時，夏令時間切換時仍停在使用者設定的時刻。

`application.Service` 內只有一個排程迴圈，隨 Service 的 root context 一起結束，每 20 秒檢查
一次到期排程。到點後先透過儲存層 CAS 比對原到期時間，持久化推進 `next_run_at` 與
`dispatching` 狀態，成功認領後才建立 Session 與 Run。認領失敗不派送；派送結果寫入失敗
也不倒退時間軸或重送。同一到期點採 at-most-once 自動派送，並非 exactly-once：認領後崩潰
可能漏掉該次，保留 `dispatching` 與結果未知說明供人工確認。不同到期點仍可能重疊執行，
目前沒有跨次互斥政策。手動立即執行不改變下一次時間。失敗原因寫回 `last_status`／`last_error`。

錯過的時間點不補跑。後端重新啟動時，`next_run_at` 落後超過 15 分鐘寬限的排程會直接對齊到
下一次；關機一週再開機時，使用者要的是下一次執行，不是一次湧出的補償 Run。落在寬限內的
排程仍會照常執行，短暫重啟不會漏掉。

排程建立的 Session 不屬於任何 Project，metadata 帶有 `schedule_id` 與 `schedule_name`；沙箱則
由排程自己的 `sandbox_roots` 決定，經 `RunInput.SandboxRoots` 這個不解析 JSON 的後端專用欄位
傳入，Client 無法自行帶入。刪除排程不會刪除已經建立的 Session。

## Session 與資料

每個 session 使用獨立目錄：

```text
data/ai-agent/sessions/<session-id>/
├── session.json
├── entries.jsonl
├── prompt-state.json           # 讓重新啟動後的請求沿用相同開頭，只影響快取
├── images/                     # 送給模型的圖片，有圖片時才建立
├── file-history/               # 工具改動前的檔案內容，供還原
└── workspace/                  # Session 預設沙箱目錄，非管理層 Workspace

data/ai-agent/memory/
└── memories.json               # 跨 session 長期記憶與治理狀態

data/ai-agent/runs/
├── runs.json                   # Run 狀態與結果
├── runs-journal.jsonl          # 尚未併回 runs.json 的變更，正常關閉後不存在
└── events/<run-id>.jsonl       # 可重播的 Run event log

data/ai-agent/workspaces/
└── workspaces.json              # Workspace、Provider 集合與預設值

data/ai-agent/projects/
└── projects.json                # Project 與 Workspace 關聯

data/ai-agent/plans/
└── <session-id-encoded>.json    # version 2 有序計畫集合、步驟狀態與驗證證據
```

此處小寫 `workspace/` 只是**預設**沙箱：Session 所屬 Project 若設定了 `sandbox_roots`，
工具的範圍改由那些目錄決定，可以在 Session 目錄之外。詳見 `docs/ai-agent/SECURITY.md`
的「工具沙箱範圍」。

`entries.jsonl` 是 append-only transcript，序號單調遞增。append 不重寫 `session.json`；
`UpdatedAt` 於讀取時併入 transcript 的 mtime，避免一次 run 為了時間戳做十幾次完整檔案替換。

組裝 context 時只讀取上一次 compaction 之後的 entry：`ListEntriesAfter` 以 streaming decoder
取得每行的 `sequence` 與 `type`，只對真正需要的行做完整解碼。更早的內容已經在摘要裡，
每個 turn 重新解碼它們（尤其是數十 KB 的工具輸出）沒有用途，而那正是長 session 變慢的主因。
同一個 Run 內會保留已解碼的訊息（`run_transcript.go`），之後每輪只讀取新增的紀錄；壓縮使起點改變時重新載入，
Run 結束即釋放。

`ListEntriesAfter` 只供組成模型歷史：與歷史無關的紀錄只回傳序號與型別，訊息的附帶資料只解碼
`domain.HistoryMetadata` 列出的欄位。工具另外附上的明細（MCP 的結構化結果、搜尋的逐筆命中等）與正文重複，
體積卻常超過正文，不進入記憶體；檔案中的紀錄不變，`ListEntriesPage` 仍回傳完整內容。Harness 要從歷史讀取新的
附帶欄位時，必須先加入 `HistoryMetadata`。已移出提示的工具結果（見下文）以 `ports.WithOmittedContent` 列出序號，
儲存層連正文都不解碼；不支援的儲存層照常回傳全文，結果相同。

每一步都要估算整段歷史的字元與 token 數，並與上一個請求逐則比對以沿用已編碼的內容。訊息會記住自己的大小
（`domain/message_size.go`），載入後只計算一次；比對改用逐欄位的函式（`openaicompat/same_items.go`），不使用反射。
新增訊息或區塊的欄位時必須一併加入比對，`TestSameItemsCompareEveryField` 會檢查。組成視窗用的陣列在同一個 Run 內
重複使用；交給 Provider 的請求一律是新的陣列，因為 Provider 可能保留它。

最後一個 Run 結束 5 秒後，後端主動把用不到的記憶體歸還作業系統一次（`src/application/idle_memory.go`）。閒置時沒有
新的配置，Go 執行環境本來要等兩分鐘以上才開始歸還。期間又有新的 Run 就略過，閒置時沒有定期喚醒。

不論使用 Session 預設沙箱或 Project 的 `sandbox_roots`，既有 symlink 都會檢查實際目標是否逃逸。

JSONL 逐行讀取不使用 `bufio.Scanner` 的固定 token 上限。Provider 解碼後的 tool arguments
重新 JSON 跳脫時可能膨脹數倍；單筆合法 entry 不應讓整個 Session 在重啟後永久無法讀取或追加。

Harness 以「模型可用輸入預算」的 90% 為 soft limit。每輪組裝 context 時會比較本機估算值與
上一次 Provider 回報的 input usage，採較大者判斷；到達門檻後先送出
`context.compaction.started`，在同一 Run 事件序列中同步壓縮，再送出 `context.compacted`。
壓縮失敗則送出 `context.compaction.failed`，不會在背景工作與目前 Run 之間競爭事件順序。

到達門檻時先嘗試把已回答的舊工具結果移出提示（`cleared_results.go`）：正文換成一行說明與 `tool_result_read` 的呼叫方式，
需要時可以讀回原文；使用者的要求、模型的回答、呼叫與參數都原樣保留，也不必呼叫模型產生摘要。

- 只移出已經結束、而且不是最近一次的工作；最近的紀錄另依字元與 token 額度的四分之一保留。沒有回答就中斷的工作不算結束。
- 400 字以內的結果、計畫、提問、`find_tools` 與專案技能的內容不移出。
- 移出後的用量必須降到上限的四成以下（扣除固定指示與工具定義），否則直接產生摘要：每次改寫歷史都會讓後面的快取失效，
  只騰出一點空間很快又要再做一次。同一個工作進行中讀取的資料因此仍由摘要處理。
- 移出的清單寫入 `tool_results_cleared` 紀錄，並送出 `context.results_cleared` 事件。重新啟動後依清單還原出相同的歷史，
  日後調整判斷規則也不會改變已送出的內容。
- 移出位置之後的第一則工具結果是下一次最早會改動的地方，在它之前的最後一則使用者訊息標示快取點
  （`Message.CacheBoundary`），下一次移出時這一段仍可重用。

完整訊息仍保留在 `entries.jsonl`，模型 context 則改用「較早紀錄摘要＋近期完整訊息」。摘要會
留下 `compaction` entry、`through_sequence`、壓縮前後 token、保留訊息數與觸發比例；後續
compaction 在既有摘要上增量合併。`retain_messages` 是保留則數的上限：壓縮後的原文另以字元上限的
一半，以及扣除固定指示與工具後可用 token 的一半為準，替後續回合留下空間。壓縮後若仍貼著上限，
每個工具結果都會再觸發一次摘要請求。摘要輸入依時間採平方遞增的 recency 權重：越舊的內容分配
越少字元、壓縮越重，越新的工作狀態保留越多細節；模型摘要全部失敗時改用可重現的本機摘要，
避免單一摘要 Provider 的憑證或連線問題中止 Agent Run。

摘要專用輸入將工具呼叫與結果轉為標示來源的歷史文字，工具參數一併受總字元額度限制；
不回送原 Provider 的不透明 continuation，也不把裁切後的 JSON 當成原生工具協定。
這不改寫原始 transcript 或主模型的近期工具紀錄。摘要遭拒答、截斷或要求工具時，視為
該摘要路由失敗，改走下一路由或本機備援，不以拒答文字取代歷史。
獨立摘要請求的第一則與最後一則固定是使用者訊息：歷史常以模型回覆結尾，部分本機伺服器會把它當成未寫完的回答接著寫，而不是產生摘要；
壓縮後保留的歷史也可能從模型回覆開始，而不少模型的對話範本要求第一則是使用者訊息。

上游在同一個對話回報過快取命中，或是本機、區網的推論伺服器時，摘要改用「上一次送出的請求」，只在最後附上
摘要指示：前面的內容剛用過，都還在快取裡，模型也能看到未裁短的原文。Ollama 等伺服器會重用相同的開頭，但不一定
在用量中回報，因此不能只看用量判斷。之後才取得的模型回覆與工具結果還沒進快取，壓縮後也會原文保留，所以不送出，
指示中註明還有幾則沒有列出。小視窗依計畫工作的階段與沿用提示的規劃輪同樣適用；
專用規劃請求的指示與工具不同，仍用獨立請求。

摘要必須完整包在 `<context_summary>` 標記內；沒有標記、被截斷、改為呼叫工具或請求失敗時，改用上述的獨立摘要
請求，而且同一個對話不再嘗試。指定了摘要模型、請求放不進預算，或 Run 的 token 額度不足時，也使用獨立請求。
摘要指示最多可借用 1,000 tokens 的輸出保留，但不占用 Provider 已宣告的輸出上限。

固定指示占去大半的小視窗，壓縮往往只省下幾百個 token，下一步又會觸發。用量介於預算的 90% 與 100% 之間時，
至少要能騰出預算的八分之一才壓縮；超過預算時一定壓縮。

歷史字元超過上限時也會壓縮，但有一個例外：最新一組呼叫本身就超過上限（例如一次寫入很大的檔案），而較舊的內容不到上限的
八分之一。此時壓縮降不到上限以下，下一步還要再做一次，因此等它成為較舊的紀錄後一次處理。保留範圍的起點不落在工具結果上，
改從下一組完整的呼叫開始，否則會把放不下的大型呼叫整個留下來；送出前的裁切採用相同的規則。

`context.summary_provider_id` 與 `summary_model` 可把摘要路由到較便宜的 Provider／Model；未指定時
沿用 Session 的模型。模型宣告的 context window 若連輸出保留額都容納不下，後端會明確拒絕，
不會虛構最低輸入容量後再交給 Provider 失敗。

### Tool call 協定不變式

送入模型的訊息序列一律經過修復：帶 `tool_calls` 的 assistant 訊息，其每一個 tool call 都必須有對應的
tool result；沒有對應 tool call 的 tool 訊息會被丟棄。中斷、當機或寫入失敗留下的孤兒 tool call
會補上明確標示的合成結果（`metadata.synthesized=true`）。

這個不變式由 context 組裝負責，而不是由寫入端保證。原因是任何一次中斷都可能讓 transcript 停在
不合法的狀態，而 OpenAI-compatible Provider 會直接拒絕整段對話，使該 session 從此無法再使用。
原始 `entries.jsonl` 不受影響，修復只作用於送進模型的檢視。

**空的工具結果也要有內容。** 工具正常完成卻沒有輸出是常態（讀到空檔案、搜尋沒有命中），但
兩種協定的組裝器都會把空結果代換成明確的文字再送出，不送空字串。理由是實際事故：一則 0 byte
檔案的 `file_read` 結果進入保留窗口後，中間的相容代理用 `omitempty` 重組請求，空字串讓必填的
`output` 欄位整個消失，上游回 `400 Missing required parameter: 'input[N].output'`，該 session
的每一輪從此都送不出去。送出端無從得知對面經過幾層轉換，只能確保自己送出的每則工具結果都
有可辨識的內容；順帶讓模型看得出「這個工具沒有輸出」，而不是收到一段空白自己揣測。

### Provider 串流事件

`ports.Model` 的 `domain.ModelEvent` 是有型別的事件，不是單純的 `{type, text}`：
`text_delta`、`thinking_delta`、`tool_call_delta`（帶 `ToolCallDelta`）、`usage`、`progress`。
工具參數在 adapter 內部累積完才一次吐出時，前端無法顯示工具呼叫的形成過程；
thinking 與 usage 同樣需要能被獨立辨識。相容服務的思考欄位名稱不一致，
adapter 同時接受 `reasoning_content` 與 `reasoning`。

Provider 有回傳 reasoning 時，串流期間透過事件顯示，但不寫入 assistant message 或持久化
transcript；重新載入對話時沒有歷史 reasoning 記憶。工具決策與工具輸出仍維持內部資料，不混入
最終回答內容。
Provider 只有在尚未送出任何可見模型輸出時才可自行重試；text、thinking 或 tool-call delta
任一已送出後若串流中斷，必須直接回報錯誤，避免 durable event log 出現重複片段。

Harness 收到這種錯誤時，若屬於暫時性失敗（連線中斷、上游過載），會重新要求同一輪回覆：

- 已顯示的片段以內部 `message.end`（`phase=reply_interrupted`）收尾，Console 將它移出回答；片段不寫入對話紀錄，也不執行其中的工具。
- 送出的內容與中斷的那次相同，因此仍能使用上下文快取。
- 每次先等 1 秒，等待可取消。連續中斷最多重新要求兩次，仍失敗就結束 Run；成功收到一輪回覆後重新計數。
- 金鑰錯誤、額度用盡、內容格式錯誤等不屬於暫時性失敗，照舊直接回報。

### 模型能力與 Context 預算

Workspace、Session 與 Run 三層都能覆寫 model，而不同模型的 context window 相差一個數量級，
所以預算不能綁在單一全域設定值。`ports.ModelCatalog` 依 provider 與 model 回報宣告的限制，
`ContextManager` 以此推導預算：

```text
budget = context_window − max(context.reserved_output_tokens, model 的 max_output_tokens)
```

啟動、儲存 Provider 設定及更新模型列表時，會重新讀取模型目錄。相容來源若提供 `data[].meta.n_ctx`，依該模型實際載入的視窗計算預算；訓練容量 `n_ctx_train` 不作為執行容量。目錄的 `max_context_length`（例如 Mistral）也會採用；帶有載入狀態 `state` 的目錄除外，
那是模型支援的上限。

Chat Completions 協定的本機或區網伺服器若沒有在目錄回報視窗，會再向同一主機查詢實際載入的值：Ollama 的 `/api/ps`
（預設模型尚未載入時改查 `/api/show` 的 `serving_context_length`）、LM Studio 的 `/api/v1/models`、llama.cpp 的 `/props`
（目錄只有一個模型時）。每次查詢最多 2 秒、沿用 Provider 的認證、不跟隨重新導向；不支援的伺服器視為不提供。本機或區網指
loopback、私有與 link-local 位址、不含網域的主機名稱，以及 `.localhost`、`.local`、`.internal`；其他位址不會收到這些請求。
模型閒置卸載，或這些 API 一時沒有回應時，沿用上次確認的值。mlx-server 沒有可查詢的視窗，仍需設定 `context_window`。

`context_window` 未宣告（0）時採用 16,384 tokens 的規劃視窗，預留輸出後再以 `context.max_estimated_tokens` 限制輸入，預設可用 12,288 tokens。
啟動時透過 Router 在背景探索模型清單與限制，每個 Provider 各有 20 秒期限；探索失敗不阻擋啟動。各 adapter
依其能力來源、Provider 的 `context_window`／`max_output_tokens` 與個別 `model_limits` 合成
有效限制，不以模型名稱猜測容量。未宣告時 Run 日誌警告使用後備預算，Console 顯示實際輸入用量，容量與百分比顯示未知；Provider 表單另外顯示能力查詢值，不把人工欄位的 0 當成有效容量。

查不到容量時，後備預算會隨著上游實際接受的長度放寬（`harness/window_evidence.go`），不必一直停在 12,288 tokens：

- 以上游回報的輸入用量為準，每次最多放寬到已接受長度的 2 倍，不超過 `context.max_estimated_tokens`。沒有回報用量的伺服器維持後備預算。
- 超過後備預算的請求若被拒收（400、413、422）且尚未輸出任何內容，整理歷史後重送一次，並停止放寬一小時；不需要錯誤訊息帶有上限數字。
- 有些伺服器不拒收，而是默默截掉前面的內容。請求只在尾端增加、回報的用量卻沒有跟著增加時，視為內容被截斷：捨棄這次回覆，
  不執行其中的工具，整理歷史後重送一次。用量差距太小（少於 256 tokens）時不判斷。
- 模型以較小的視窗重新載入後，被拒收或截斷的長度會取代先前的紀錄。
- 重新啟動後，從同一對話上次以相同 Provider 與模型執行時記錄的用量取回。
- 已設定或查得到容量時完全不使用這項機制；`context_window` 的人工設定仍是最可靠的方式。

容量未知時只能使用很小的後備預算，既有對話會立刻被壓縮而且無法還原，工具與流程提示也會改用小視窗版本，
整份提示快取隨之失效。Run 開始前（`ContextManager.withKnownLimit`）因此依序採用：

1. 目前已知的容量。
2. 同一對話上次以相同 Provider 與模型執行時記錄的容量（`operation_started` 的 `context_window`）。
   目錄暫時無法讀取時沿用，不等待；上游若拒收，仍依既有流程改用回報的上限。
3. 目錄查詢的結果，最多等待 5 秒。同一 Provider 的 Run 共用一次查詢；第一次失敗後立即允許重試，
   之後由 30 秒起加倍退避，最長 10 分鐘。目錄成功回應但沒有容量時不再重查，直到 Provider 設定改變。
   本機伺服器在第一次請求時才載入模型，因此「尚未載入」會每隔至少 1 秒再查，Run 執行中也會補查，下一輪起採用查到的視窗。
   只更換一個 Provider（例如匯入新帳號）時，也會重新查詢該 Provider。

本機模型被拒收後，使用者通常會依提示用更大的視窗重新載入。因此容量來自拒收紀錄時，每個新的 Run 開始前會再向伺服器
確認一次，最多等 1 秒；查到更大的實際載入值就改用它。伺服器回報的值沒有改變卻仍被拒收時，以拒收的上限為準。

視窗裝不下固定指示與工具時 Run 直接失敗，訊息會列出目前視窗、需要與可用的 token 數；不裁掉指示勉強送出。

Claude 目錄的 `max_input_tokens` 作為 Context 視窗；`max_tokens` 是參數允許的最大值而非建議值，
只用來把設定的輸出上限降到模型可接受的範圍。

OpenAI-compatible adapter 的非零目錄回報值優先於人工設定；只有缺少相應回報欄位時才依
個別 `model_limits`、Provider 層級設定與 Context 後備預算決定。

### Token 估算

context 預算透過 `ports.TokenCounter` 估算，預設實作 `tokens.HeuristicCounter` 依字元類別加權：
CJK 字元約 1 token、ASCII 約 0.25 token。以英文為前提的 characters/4 對中文會低估 3～4 倍，
使 compaction 幾乎不觸發或讓請求超出 Provider 的 context window。估算涵蓋 system prompt、
摘要、訊息、tool call 參數，以及每次請求都會重送的工具 schema。低估的後果是請求被拒絕，
高估只會提早 compaction，因此預設權重刻意偏保守。

除了估算，也採用同一模型最近一次請求的實測輸入用量，再加上之後新增的內容。比對時使用送出請求的模型名稱：
上游常把別名換成有日期的版本，名稱不同時訊息另以 `requested_model` 記錄原本要求的名稱。

大型 tool result 只會在送入模型的 context view 中保留頭尾並縮減；原始工具輸出不會被改寫。若
固定提示與工具定義已佔滿 context window，ContextManager 會明確拒絕請求；固定指示不得頭尾裁切。
一般壓縮後仍不足時只縮摘要，不裁當前訊息，也不把歷史／工具內容升格合併到 system prompt。
仍超額則要求縮小工作範圍。每次 Run、Turn 與 Tool execution
另有 operation records，供當機診斷與後續復原使用。

## 紀錄與可觀測性

核心層以注入的 `*slog.Logger` 記錄，未注入時退回 `slog.Default()`。Run 範圍的 logger 帶有
`operation_id`、`run_id` 與 `session_id`，工具與 turn 的紀錄再加上 `turn`、`tool_name` 與 `duration_ms`。

紀錄刻意只包含名稱、狀態、時間與大小，**不包含工具參數、工具輸出或訊息內容**：
那些可能含有憑證與使用者資料，而且體積會淹沒紀錄。需要完整內容時看 session transcript。

每次送出模型請求時另記一行 `provider request shape`：協定、模型、項目數，以及一份只有形狀
的摘要——索引、角色或項目型別、截斷過的 call_id，以及每個工具結果是有值還是空的。同樣不含
任何內容。**不做成「失敗才記」**，因為失敗不一定看得出來：實測遇過中間的相容代理把上游的
400 包成 200 加一段錯誤文字回傳，Harness 判定為一次成功的回答，事後沒有任何線索可查，而
上游的錯誤只給得出索引（`input[40].output`），索引本身說不出那一項是什麼。一行約 150 位元組。

主要紀錄點：run 生命週期與 panic（過去 panic 被完全吞掉，只留下一筆沒有原因的 failed run）、
每次 turn 的 stop reason 與 token 使用量、工具執行結果、context compaction、
Provider 重試、以及被拒絕的高權限工具呼叫（屬於安全事件）。

## 每輪提示的固定成本

`system`、`host`、`tools`、`phase`、`context` 這幾段在每一次模型請求都會重送，因此它們的長度
就是每一輪的固定思考負擔。Harness 只送與本輪實際可用能力相關的內容：

- 工具目錄依「工具供應階段」公開的集合產生，辦公文件家族留到備援階段。
- 探索與收斂策略依本輪公開的工具挑段落：沒有文件工具就不送辦公文件流程，沒有 SSH 工具就不送
  遠端部署驗證，沒有內建寫入工具就不送寫入生命週期。MCP 工具的副作用由遠端服務定義；唯讀
  例外遵守 `trust_annotations`，其餘仍套用 permission profile 與人工 Approval。
- Session 還沒有任何計畫時，計畫規則只送一句「簡單工作不必建立計畫」，完整的五步生命週期等到
  真的有計畫時才送。

以一句話的查詢為例（第一階段、無計畫），這幾段從 4,226 字降到 2,424 字；工具目錄同時從 18 個
工具（6,621 字）降到 12 個（4,574 字）。省下的不只是 token：多送的每一段都在鼓勵模型多想一輪。

## 提示快取與 Harness 註記

上游的提示快取只重用位元組完全相同的開頭，因此已送出的內容在整個對話中都應該維持不變：

- `system`、`host`、`tools`、`phase`、`context` 只放固定的規則。收斂規則從第一輪就在 `phase` 內，以文字限定
  「已取得工具結果後」才適用，不含回合數等每輪改變的資料。完整的計畫規則與分段產出規則取決於當時有沒有
  計畫，改以註記附加。小視窗模型把計畫規則寫在 `phase`，內容在 Run 開始時決定，計畫建立、執行與結束時都不變。
- 計畫進度、回憶、附件清單、重複操作防護、完成度追問與失敗回憶改為 `<harness_note>` 註記，以 `user`
  角色附在歷史中產生它的位置。註記只追加、不回改，內容沒變就不重送；新的一則取代同類的舊內容。
- 註記標明由 Harness 附加、不是使用者發言，不寫入 transcript，也不出現在對話畫面；執行期間只存在記憶體，
  重新啟動後的處理見下。
- 下一個 Run 沿用原位置的註記，內容沒變的狀態不重送。先前 Run 留下、新的 Run 沒有再確認的狀態，會附註
  「屬於先前的工作，不再是目前狀態」，例如停止副作用操作的限制不會延續。記憶 1 小時後失效，之後
  從頭附加，只影響快取，不影響正確性。
- 對話的註記、工具目錄名稱與快取判斷另存於該對話目錄的 `prompt-state.json`（`conversation_state.go`），每個 Run 結束時
  更新，執行中每 30 秒最多更新一次。重新啟動後第一次使用該對話時才讀取，因此不論正常關閉、當機或強制結束，第一個請求都
  沿用上次的開頭。沿用期限是 1 小時；本機推論伺服器會保留最近的內容直到被其他請求取代，期限為 24 小時。
  隔離專案不寫入；單一對話上限 1 MiB，超過時不更新。檔案損壞、版本不同或超過期限時直接忽略，從頭附加。寫入以暫存檔取代，
  不等待落盤，不影響執行速度；刪除對話時一併移除，不包含在安全備份裡。
- 過期註記最多保留 12,000 字或上一次輸入 token 數的 1/4（取較大者，且不超過歷史字元上限的一成），超過才一次
  移除；小視窗不保留。移除會讓後面的歷史重新計算，過期註記只佔一小部分時並不划算，對話越長重算越貴。
  這一輪換了模型或工具目錄時，歷史本來就要重算，趁機移除；壓縮時也會一併移除。
- 計畫註記依變動頻率分成三則：大綱（步驟 ID 與標題，建立後不變）、目前步驟的說明與驗證條件（每步一次）、
  進度（狀態、檢查點與證據，每次更新）。更新狀態時只重送進度。
- 今天的日期、星期與時區也是註記，每段對話每天附加一次。模型不知道目前時間，遇到「今天」「本週」只能猜測；
  寫進固定指示則會在換日時讓整份快取失效。日期以執行 Harness 的主機時區為準。
- 專案說明檔也是註記（`project_document.go`）。每個 Run 開始時讀取 Project 或排程目錄根層的 `AGENTS.md`，沒有時採用
  `CLAUDE.md`；內容沒變就不重送，改過只追加新的一則。全部目錄合計最多 16,000 字，且不超過輸入預算的八分之一，放不下時
  只提供開頭並註明行號。由 `project_documents` 開關（預設開啟）；對話專屬沙箱裡的檔案是 Agent 寫的，不讀取。
- 專案技能的清單也是註記（`project_skills.go`），採用 [Agent Skills](https://agentskills.io/specification) 格式。每個 Run
  開始時讀取 Project 目錄下的 `.agents/skills/*/SKILL.md` 與 `.claude/skills/*/SKILL.md`，只附上位置、名稱與描述；符合描述時
  由模型以既有的檔案工具讀取全文，因此沒有新增工具，沒用到的技能也不占用 Context。清單不超過輸入預算的 1/32 與 6,000 字，
  放不下時先縮短描述；約 9,600 token 以下的視窗不附上。同名時採用先找到的；沒有描述或標示
  `disable-model-invocation: true` 的不列出，`allowed-tools` 不採用。與專案說明檔共用 `project_documents` 開關，
  沒有讀檔或命令工具時不附上，也不讀取使用者家目錄的技能（在沙箱之外）。
- 只有第一則註記帶完整說明，之後的只標明來源；規則本身在固定指示中。
- 工具結果後面的註記以「所屬的 assistant 訊息＋呼叫 ID」定位。有些上游每一輪都從相同的呼叫 ID 重新開始，
  只看呼叫 ID 會把註記移到後面另一批結果之間。註記依附的訊息被壓縮後，仍有效的狀態移到歷史最前面。
- Claude 要求工具呼叫 ID 只含英數字、底線與連字號，而且整段對話不重複。同一個對話先用其他模型、再改用 Claude 時，
  重複或含其他字元的 ID 會在組請求時轉換，呼叫與結果一起改；合法且第一次出現的 ID 不變。轉換只取決於 ID 與先後順序，
  不改動對話紀錄、送往其他上游的內容，也不影響快取前綴。
- 工具仍在時，已成功的操作由歷史中的工具結果佐證；工具停用、歷史被壓縮或裁切後，才附上「已確認的
  工具執行事實」。
- 沒有寬裕預算的模型不預付收斂規則，取得工具結果後才以註記附加一次。
- 這次的使用者要求在 Run 中途被壓縮或裁切掉時，放回保留內容的最前面，不移到最後。保留下來的都是它
  之後的進度，順序因此與實際相同；放在最後會讓模型以為使用者又問了一次，前綴也會每輪改變。要求本身
  很長而歷史超過字元上限時，最多占用上限的一半。之後的 Run 也保留在原位，直到後面的進度被再次壓縮、裁切
  或收回。
- 使用者重新提問時，若被收回的訊息已經壓縮，保留下來的後續進度全部不再送給模型；已寫入摘要的內容無法移除。

- 思考程度屬於提示的一部分，對話中途改變請求層級的設定會讓整份快取失效。上游支援時（Claude 官方端點與 OpenAI 官方 Responses API），
  切換只追加一則註記，請求維持對話開始時的設定，由轉接層在註記之後標示新的程度，從該次回覆起生效；重新啟動後沿用。
  切回「自動」、從「關閉思考」改為開啟，以及不支援的上游，仍直接改變請求層級的設定。

- 可用的目錄範圍排在歷史之前。目錄改變時（修改專案的目錄，或建立[對話分支](#對話分支)）沿用原本的開頭，以註記說明
  新的範圍；換了模型或工具目錄時，歷史本來就要重算，才更新開頭。實際的限制由工具執行端檢查，與提示無關。

工具回合達到 `max_autonomous_tool_turns`，或同一個呼叫連續失敗而停滯時，Harness 要求模型以現有結果回答（強制收斂）。
上游能重用開頭時，這一輪保留原本的工具目錄與指示，只在最後附上一則註記；模型若仍呼叫工具，不會派送也不通知畫面，
下一輪改用不含工具的請求，並記住同一對話的這個模型不再嘗試。沒有回報過快取命中的上游，以及只剩最後一個回合時，
直接使用不含工具的請求。

改用專用規劃請求、不含工具的收斂請求與歷史壓縮仍會讓快取失效。第一次需要新工具（含 `find_tools` 取回）時，
[官方端點](#在對話中途新增工具官方端點)與 `instruction` 模式在歷史後面追加定義，不影響快取；
其他上游必須更換目錄，Claude 相容端點可開啟下述的延後載入。

快取點的位置依協定而異：Claude 由各區段結尾的斷點決定；OpenAI 官方端點上 GPT-5.6 以後的模型只自動快取到最後一則
訊息，因此另外標示固定指示的結尾，歷史壓縮或開啟新對話後仍可重用工具與指示。移出過舊工具結果的對話，兩者都再標示
移出時不會改動的位置。規則、適用範圍與拒收時的處理見
[開發文件](DEVELOPMENT.md#prompt-caching)。

`turn.usage` 事件的 `prompt_prefix` 說明這次請求與同一 Session 前一次請求的關係：`status` 為 `first`、
`extended`（前一次請求完整成為開頭）或 `changed`；改變時 `section` 指出第一個不同的區段，工具清單的
增減另列名稱。Log 的 `model request` 也有 `prefix` 與 `prefix_changed_section`。這是由送出的內容推算，
不是上游回報；是否命中仍以快取用量為準。比對只保留雜湊於記憶體，1 小時後失效。
`turn.usage`、Run 與 Session 用量的 `cache_read_tokens`／`cache_write_tokens` 可用來確認命中情況；
Claude 的斷點位置見 [開發文件](DEVELOPMENT.md#prompt-caching)。

Claude 官方端點可另外開啟[訊息執行緒](DEVELOPMENT.md#訊息執行緒)：轉接層（`claude_thread.go`）仍依整段歷史組出請求並計算前綴摘要，
確認開頭、上一則回覆與固定設定都沒有改變後，才只送出新增的訊息。Harness 與對話紀錄不受影響，任何不符都退回整段重送。

複合問題（「有多少部門跟人員」）需要兩份彼此獨立的資料。instruction 協定原本限制一輪只能輸出
一個 JSON object，模型只能先花一輪規劃怎麼分次查；實際執行端本來就支援一輪多個工具呼叫
（唯讀且免核准的會並行），因此協定放寬為可在同一輪輸出多個 `tool_use` object 或一個 JSON
陣列，上限沿用 `maxParallelTools`。批次中只要有一個工具名稱不存在，整批進入協定修正，不會
只執行一半。彼此有相依關係的呼叫仍應分輪，先取得前一個結果再決定下一個。

使用者不會每次都指名「使用某某 MCP」。為了讓模型不必靠英文工具名跨語言猜測，工具供應階段
會列出本輪可呼叫的 MCP 工具與其說明（`mcp__mars-mes__query_work_orders：查詢製令`），
instruction 模式的工具目錄也帶上 `label`（MCP 的 title），並明確要求「直接呼叫語意最接近的
工具，不要因為使用者沒有指名服務就改成詢問或先描述計畫」。說明品質取決於 MCP Server 自己
宣告的 title 與 description；Server 什麼都沒宣告時只能顯示工具名。

Server instructions 屬於整個 MCP Server，過去在 instruction 模式被複製到該 Server 的每一個
工具定義裡（20 個工具就是同一段文字出現 20 次），現在改為每個 Server 只列一次。

native 模式下工具清單已經走 OpenAI-compatible 的 `tools` 欄位，文字提示只補「必須透過
tool_calls 呼叫、不可要求使用者代為執行」這類規則，不再重列一次工具名稱與說明——同一份
資訊送兩次，對小型與本機模型只是多一份要讀的內容。Server instructions 不在 `tools` 欄位裡，
仍會保留。

`## 使用者可見的工作進度` 只在這次 Run 可能產生 reasoning 時才送出；thinking 設為 `none`
時整段略過，避免多送一段用不到的寫作規範，也不會誘使模型額外生成進度文字。

模型看到的工具目錄只保留挑選與呼叫工具需要的欄位（name、label、description、input_schema、
output_schema、read_only、requires_permission）。`platforms` 與 `capabilities` 是工具目錄 UI
用的中繼資料，留在 `domain.ToolDefinition` 供管理介面使用，但不進提示——六個內建工具實測可省
734 字（4,661 → 3,927），工具越多省得越多。

工具結果本身也是每一輪的成本。宣告 output schema 的 MCP Server 會依規格同時回傳
`structuredContent` 與內容相同的 text block；兩份都收進工具結果，等於同一筆資料在 transcript
存兩次、之後每一輪都重讀兩次。`mcpclient` 只在文字區塊沒有涵蓋同一份 JSON 時才附加結構化結果，
結構化資料仍完整保留在工具結果的 metadata 供介面使用。

`src/harness/mars_scenario_smoke_test.go` 用真的 MCP Server 重現實際情境並量出每一輪送出的字數：
先問製令數量再換題目問部門、複合問題一輪送出兩個工具、清單型查詢回傳 500 筆機台、
超大結果被 context 預算截斷、以及同一輪兩個需要核准的工具。改動提示、工具結果格式或協定時，
這組測試會直接顯示成本變化。

單一工具結果進入模型前受 `context.max_tool_result_characters`（預設 24,000 字）限制；截斷時附上
的說明會要求模型縮小查詢範圍或加上篩選條件再查一次，而不是憑半份資料推測整體。清單型查詢
（「列出所有機台」）即使被截斷也不會讓提示無限膨脹，但每一輪仍要重讀這 24,000 字——真正的
解法是讓 MCP 工具支援統計或分頁，而不是回傳整份資料集。

## 圖片輸入

使用者附加的圖片、`file_read` 讀到的圖片檔（依內容判斷，不看副檔名）與 MCP 工具回傳的圖片，會隨訊息送給模型。
由 `image_input` 開關，預設開啟；實作在 `harness/images.go`、`adapters/openaicompat/images.go` 與 `internal/imagefit`。

- **先縮小一次**：長邊縮到 2,000 像素以內，之後每一步的上傳量與 token 都較少。尺寸合適的 PNG 與 JPEG 沿用原檔；
  其餘輸出 PNG，超過 1.5 MB 時改用 JPEG。照片依 EXIF 方向轉正。模型需要看清楚細節時，可用工具裁切原檔後再讀取。
- **歷史不變動**：圖片存在 `sessions/<session_id>/images`，以內容的 SHA-256 命名。訊息只記錄代號與尺寸，同一張圖片
  每次送出的位元組都相同，前綴快取因此持續有效。帶圖片的使用者訊息從第一個請求起就整則放在歷史最後，不拆成 `UserPrompt`。
- **送出時才讀取**：訊息的編碼只含代號，傳送本文時才逐塊讀檔並轉成 base64，同時核對雜湊。圖片不會整張停留在記憶體，
  逐則編碼的沿用與 Claude 前綴摘要也不必處理圖片。
- **三種協定相同**：圖片放在文字之前。Chat Completions 的工具結果只能放文字，因此工具附帶的圖片一律接在整批工具結果之後，
  以一則 `user` 訊息送出，並註明不是使用者輸入。
- **不接受圖片時**：不依模型名稱猜測。上游以錯誤訊息指出不支援圖片時，記住該模型一小時，移除圖片後立即重送，不扣除重試次數；
  訊息改為註明圖片沒有送出，模型才不會以為自己看得到。若只有個別圖片被拒收，則只略過那些圖片。
- **圖片遺失或被改動**：同樣改以文字註明後重送，對話不會因此無法繼續。
- **數量上限**：一次請求最多 20 張、合計 24 MB，超過時從最舊的開始一次省略 10 張；逐張省略會讓每一步都改變歷史中段，
  使快取失效。單則訊息的圖片超過可用 Context 的一半時也省略，因為最新的訊息不能壓縮。
- 圖片的 token 以 28×28 像素為一個單位估算；壓縮後，被摘要取代的訊息不再帶有圖片。

以上只以模擬上游驗證，尚未以真實模型確認辨識效果。依據：
[Claude 圖片輸入](https://platform.claude.com/docs/en/build-with-claude/vision)、
[OpenAI 圖片輸入](https://developers.openai.com/api/docs/guides/images-vision)。

## PDF 直接輸入

使用者附加的 PDF，以及 `document_read` 讀到、但沒有文字層的頁面（例如掃描檔），可以用原本的畫面送給模型。由 `pdf_input` 開關，
**預設關閉**：每頁約 1,500～4,500 token，而且之後每一步都會重新送出。沒有開啟時，文件工具仍可讀取有文字層的 PDF。
內容的保存、送出時才讀取、三種協定的排列與歷史不變動，都與[圖片輸入](#圖片輸入)共用同一條路徑；不同之處如下。

- **格式**：Claude 使用 `document` 區塊並以 `title` 帶檔名；Responses 使用 `input_file`；Chat Completions 使用 `file`。
- **原檔送出**：不重新編碼。有密碼保護、損毀或沒有頁面的檔案上游都會拒收，保存前就排除；這些檔案仍留在附件清單，可用工具處理。
- **只附需要的頁面**：`document_read` 只附上這次選取的頁面，不附整份檔案。有文字層的頁面不附，模型已經有文字。
- **相同內容只附一次**：相同的檔案或頁面只留在歷史中最早的那一則，之後的以文字註明。取出的頁面每次重新組合，位元組都不同，
  因此以原檔的雜湊與頁碼（`ImageRef.Source`）判斷是否相同。
- **上限**：一次請求合計 100 頁、12 MB，並計入圖片的 24 MB 總量；超過時由舊到新省略。視窗小於 100 萬 token 的 Claude 模型上限為 100 頁。
  放不進 Context 時先省略 PDF，圖片放得下就保留。每頁以 4,500 token 估算，低估會讓請求超出模型的容量。
- **不接受時**：與圖片分開記錄。錯誤訊息提到檔案、文件或頁數，或請求過大（413）時，先只移除 PDF 重送；仍被拒收才移除圖片。
  接受圖片但不接受 PDF 的模型不會因此失去圖片。

以上只以模擬上游驗證，尚未以真實模型確認辨識效果與實際用量。依據：
[Claude PDF](https://platform.claude.com/docs/en/build-with-claude/pdf-support)、
[OpenAI 檔案輸入](https://developers.openai.com/api/docs/guides/file-inputs)。

## 還原檔案

內建的檔案與文件工具改動檔案之前，先保存原本的內容，使用者可以把檔案還原到某個 Run 之前。由 `file_history` 開關，
預設開啟；實作在 `adapters/filestore/file_history.go`、`application/file_restore.go` 與 `harness/restored_files.go`。

- **保存時機**：新內容已寫入暫存檔、即將取代目標之前（`toolutil.BeforeWrite`），因此失敗的寫入不會保存。同一個 Run 對同一個檔案
  只保存第一次；之後只記錄寫入後的 SHA-256。保存失敗時只記錄警告，工具照常寫入。
- **存放位置**：`sessions/<session_id>/file-history`，內容以 SHA-256 命名，`records.jsonl` 依序記錄每次寫入。
  單一檔案上限 32 MiB、每個對話 256 MiB（RAM disk 為 2／16 MiB），超過時移除最久沒有用到的內容。沒有另外等待落盤，
  還原時會核對雜湊值，不完整的內容不會寫回。
  備份不包含這個目錄：容量可能超過備份上限，而使用者的原始檔案也不在備份內。
- **還原範圍**：從指定的 Run 起，包含之後所有 Run 改過的檔案；當時新建的檔案會移除。工具寫入之後，或兩次執行之間又被其他程式
  改過的檔案，要另外同意才會還原。只處理對話目前工作目錄內的檔案，經由 `os.Root` 操作。
- **可以取消**：還原前先保存目前的內容，並以 `restore_id` 記錄；以它當成 Run ID 再還原一次就會回到還原之前。
- **告知模型**：下一個 Run 以一則註記列出被還原的檔案，只提供一次。沒有這則註記時，模型會以為檔案仍是先前寫入的內容。
  註記附加在歷史之後，不影響已快取的前綴。
- **不包含**命令（`shell_exec`、`shell_job`、SSH）與 MCP 工具修改的檔案；後端無法得知它們改了什麼。

## 對話分支

使用者可以從某則回答建立新的對話，換一個方向繼續，原本的對話不受影響。實作在 `application/session_fork.go`、
`adapters/filestore/session_fork.go` 與 `harness/session_fork.go`。

- **範圍**：到指定訊息所在的 Run 結束為止；只複製到一半會留下沒有結果的工具呼叫。沒有指定訊息時是整段對話。
- **複製的內容**：對話紀錄、已送給模型的圖片、對話專屬資料夾的檔案，以及模型、思考程度、權限 profile 與所屬專案。
  專案目錄本來就由各對話共用，不複製。符號連結略過；資料夾超過 20,000 個檔案或 512 MB 時不建立分支。
- **不複製的內容**：計畫、還原檔案用的備份、Run 與用量、釘選、永久核准與排程的關聯。永久核准必須重新同意。
- **內容維持原樣**：改寫文字會讓提示快取失效，也會讓上游拒收綁定內容的思考區塊，因此只更新對話 ID 與 metadata 中的檔案位置。
  先前的內容提到來源的資料夾時，以一則註記說明檔案的新位置。來源記在 `metadata.forked_from`，由後端寫入，呼叫端不能指定。
- **快取**：分支沿用來源的註記與工具目錄，第一個請求能重用來源已建立的快取。分支之後才出現的註記與工具不帶入。
- 來源有排隊或執行中的 Run 時不接受。失敗時移除已複製的內容，不留下只有一部分的對話。

## 子任務

模型可以用 `subtask_run` 把「需要查閱大量資料、只需要結論」的工作交給獨立的對話。查閱的內容留在子任務中，主要對話只收到結論，
之後的每一輪不必再重複送出這些內容。由 `subtasks` 開關，**預設關閉**：工具說明會進入每一次請求，子任務也會另外呼叫模型。
實作在 `harness/subtask.go` 與 `harness/subtask_transcript.go`。

- **只能讀取**：可用的工具是檔案、文件、記憶與續讀結果中的唯讀工具，以及受信任（`trust_annotations`）的唯讀 MCP 工具。
  不能改檔案、執行命令、詢問使用者、等待、控制計畫，也不能再建立子任務。目錄先過濾一次，執行前再確認一次。
  工具以主要對話的身分執行，工作目錄與權限不變。
- **看不到主要對話**：只收到 `task` 的說明與相同的系統指示、專案說明檔。同一輪可以交付多個，最多同時進行 3 個，其餘排隊。
- **計入同一個 Run**：token、工具次數與各模型的用量都算在主要工作上。每個子任務最多使用剩餘額度的三分之一；時間上限與取消直接沿用。
  單一子任務最多 30 回合，接近上限時會要求交出目前的結論。
- **紀錄**：子任務的對話只在記憶體中，結束後釋放；結果的 `details` 保留用量與查過哪些對象（最多 60 則，不含內容）。
  沒有完成時回報為工具失敗，不會把中途內容當成結論。只讀取資料，中斷後可以直接重做。
- **快取**：子任務的指示固定，識別碼在每個對話的 3 個之間輪流，先後的子任務可以重用同一份上游快取。不受影響的是主要對話：
  它的開頭不變，只在尾端增加結論。
- **不適合單一 slot 的本機伺服器**：一次只保留一個對話的伺服器執行子任務後，必須重新計算主要對話，總運算量反而增加；
  量測見[執行與開發](DEVELOPMENT.md#2026-12-26-視窗未知的模型與子任務)。

## 工具集與工具呼叫協定的開關

工具目錄每一輪都會整份進入提示，工具越多，小型與本機模型越慢也越容易挑錯。因此有三個
可在管理介面即時切換、不需重啟後端的開關：

- **擴充工具集**（`extended_tools`，預設關閉）：關閉時只公開精簡集合——`shell_exec`、`shell_job`、
  `file_read`、`directory_list`、`file_search`、四個文件工具（`document_inspect`、
  `document_read`、`document_create`、`document_convert`）、`tool_result_read` 與三個計畫控制工具，取設定檔
  `allowed_tools` 的交集，不會放大原本的授權範圍。需要寫入、編輯、SSH 或記憶工具時再打開。
  檢索（下一項）會在這個結果之上再過濾一次。

  文件工具原本不在精簡集合裡。實際後果是使用者說「把結果轉成 Excel」時，Agent 只剩
  `shell_exec` 可用，於是寫了一個沒有 UTF-8 BOM 的 CSV——Excel 打開全是亂碼，而且那也
  不是使用者要的格式。精簡集合當初是為了壓低提示大小，這件事現在由工具檢索處理，
  沒有必要再用「拿掉能力」來換。
- **工具檢索**（`tool_retrieval`，預設開啟）：見下一節。內建工具與 MCP 工具都適用。
- **工具呼叫協定**（`tool_call_mode`，預設 `native`）：多數推論引擎會以 grammar 約束
  `tool_calls` 輸出，比要求模型自行輸出 JSON 指令可靠得多；Provider 不支援原生工具呼叫時
  才切到 `instruction`。Provider 設定頁的「測試」會回報該 endpoint 是否支援。
  有些模型在 Chat 端點不接受「工具＋思考」，也不接受關閉思考；兩者都被明確拒絕後，該 Run 自動改用
  `instruction`。程式會記住這個模型與思考程度，之後的 Run 直接使用文字協定，不再先送必定被拒絕的請求；
  換成其他思考程度、修改 Provider 設定或重新啟動後會重新嘗試原生工具。

三者都寫入 `service-settings.json`，設定檔提供的值是初始值。切換後下一個 Run 生效，
執行中的 Run 保留啟動時的設定。

## 工具檢索

外掛型 MCP Server 動輒公開數十上百個工具。工具定義（名稱、說明、JSON schema）每一次請求
都整份送出，實測有 Server 讓一句「HELLO」變成 111,172 tokens——本機模型光是預填提示就跑
不完。精簡工具集那個開關幫不上忙：它砍的是 7 個內建工具，佔比不到 1%。

問題也不是「哪些工具用不到」——使用者通常全部都要用——而是「這一輪用得到哪些」。
因此 `harness.toolRetriever` 在每個 Run 開始時對工具目錄做一次檢索。內建工具同樣納入：
擴充工具集打開後有近二十個內建工具，`document_*`、`ssh_*` 的 schema 都不小，而任何一次需求
通常只會用到其中一兩個。核心工具（`coreToolNames`：Shell、讀檔、原始碼寫入、列目錄、搜尋、續讀工具結果與計畫控制）不參與檢索——
階段提示直接點名它們，少了任何一個模型會先卡一輪。

`wait_for` 與 `ssh_wait` 刻意**不是**核心工具。它們一度被列入，理由只是「階段提示提到
它們」——那是錯的理由：這兩個工具會實際阻塞（`wait_for` 單次最長 30 分鐘），而且是唯讀
工具、不需要人工核准。永遠掛在目錄裡的結果是小模型隨手呼叫一次，整個 Run 就安靜停住，
畫面上與當機無法區分。需要等待時由檢索帶出來即可。

1. **第一層過濾**：以這次的使用者輸入、加上同一個 session 最近幾則使用者訊息為查詢，
   取相關度最高的工具（上限 `mcpRetrievalLimit`）
   進入模型目錄。工具名稱、標題與說明建立索引；ASCII 取詞、CJK 取 bigram，因此中文問題
   不需要斷詞就能對上中文說明。出現在 60% 以上工具裡的共通詞權重歸零，避免外掛型 Server
   一律叫 `*_query` 的命名讓任何問題都命中整份目錄。目錄在 `mcpRetrievalThreshold`
   （12 個工具）以下時完全不啟動，小型 Server 行為不變。
2. **沒被選中的工具照樣存在**：模型可呼叫 `find_tools`，以關鍵字取回工具名稱與參數
   schema（過大的 schema 會降級成只保留形狀，而不是截斷成無法解析的 JSON），取回後即可
   直接呼叫。這是檢索失準時的退路，因此這個工具永遠在目錄裡，且提示會明講「目錄沒列出
   不代表做不到」。
3. **目錄與可呼叫集合刻意不同**：目錄決定模型看得到什麼，執行端接受的是完整工具集合。
   模型若已從 history 或使用者指名知道工具名稱，直接呼叫就會執行，不必多花一輪重新檢索。
   呼叫過與取回過的工具會留在該 Run 的目錄裡，連續使用同一個工具不會每輪重找。
4. **同一對話沿用目錄**：工具定義排在提示最前面，換掉任何一個工具都會讓整段歷史無法重用快取。
   新的 Run 以上一個 Run 的目錄為基礎；這則提問本身最相關的工具都已在其中時完全不更換，出現新的
   相關工具時才合併，最多 16 個可選工具。「建立、整理、繼續、再試一次」這類通用詞，以及常駐工具的名稱與標題
   已有的詞（例如「檔案、目錄、計畫」）不算新主題。名稱只存在記憶體，保留 1 小時、最多 256 個對話；
   已停用或移除的工具不會因沿用而重新公開。
5. **必須更換時一次補足**：目錄一旦更換，整段歷史就要重新計算，因此一併帶入之後可能用到的工具，避免每換一次
   主題就重算一次。順序是與這次主題相關的工具、目錄裡已有的 MCP Server、內建工具；後兩者整組放得下才補。
   補入的定義不超過上一次請求的輸入量與輸入預算的 1/16，可選工具合計最多 48 個。`wait_for`、`ssh_wait`
   與尚未用到的 MCP Server 不補。整組公開過的 Server 或內建工具因這次更換而移出時，則能放回幾個就放回幾個，
   否則目錄會縮回 16 個，回到原本的主題又要重算。Shell 失敗而公開備援工具時，若目錄因此改變，也在同一次補足。只在上游回報過快取命中、`native` 模式且未採用延後載入時進行；新對話仍從精簡目錄開始。

### 延後載入（Claude）

`openai_compatible.defer_tool_loading`（預設關閉，只適用於 `use_claude`）讓新工具不再改變提示開頭：

- 目錄維持不變；其餘工具以 `defer_loading: true` 宣告，上游不把它們放進前綴。`find_tools` 的結果改以
  `tool_reference` 回傳，上游在該處展開定義，模型即可直接呼叫。
- 新的 Run 不把相關的新工具併入目錄，改以註記列出名稱，由模型用 `find_tools` 載入；因此切換主題時會多
  一次很小的請求。第一則提問沒有對上任何工具、目錄是空的時也一樣。工具載入後，所屬 MCP Server 的操作說明也以註記附加。
- 引用所在的訊息被壓縮或裁掉後，工具改列入目錄；此時前綴本來就已改變。
- 規劃回合與不含工具的收斂回合、防重送移除寫入工具後、`instruction` 模式、未達檢索門檻，以及 context window 未知或偏小的模型
  不採用，維持原本行為。
- 執行端的權限、Approval 與契約檢查不變；宣告不代表核准。

需要上游支援 `defer_loading`（Claude 4.5 以後的模型）；相容代理可能拒絕，因此預設關閉。開啟後若上游以 400 拒收，
改為直接列出工具並重送一次，已載入的工具仍可使用；同一模型在程式結束前不再嘗試。

### 在對話中途新增工具（官方端點）

Claude 官方端點與 OpenAI 官方 Responses API 可以在對話中途接受新的工具定義，因此第一次需要新工具時不必更換開頭的目錄
（`harness/added_tools.go` 與 `openaicompat/added_tools.go`）：

- 對話期間沿用同一份開頭目錄。之後才公開的工具（`find_tools` 取回的、Shell 失敗後的備援、新的 Run 才相關的）以註記附上，
  轉接層分別轉成 Claude 的 `tool_addition` 與 Responses 的 `additional_tools`。每則只帶當時新增的部分，重新啟動後仍維持原位。
- 提供過的工具必須移除或定義改變，或換了模型時，重建整份目錄；這些情況歷史本來就無法重用。
- 只看端點，不以模型名稱判斷是否支援。上游以 400 拒收時，改為直接列在工具清單並重送，同一模型在程式結束前不再嘗試。
- Chat Completions、Codex、相容服務與小視窗模型不採用：非官方端點可能忽略這些內容，模型就看不到工具。
- `defer_tool_loading` 開啟時以延後載入為準。執行端的權限、Approval 與契約檢查不變。

依據：Claude 的[對話中途的 system 訊息](https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages)、
OpenAI 的[工具搜尋](https://developers.openai.com/api/docs/guides/tools-tool-search)。

### 以註記新增工具（`instruction` 模式）

文字工具協定的目錄只是提示中的一段文字，不需要上游支援就能做到同樣的效果（`text_catalog.go`）：

- 同一個對話沿用提示開頭的目錄。之後才公開的工具（`find_tools` 取回的、Shell 失敗後的備援）以註記附上完整定義，
  接在當時的對話後面；新類別或新 MCP Server 的操作說明也一併以註記附加。跨 Run 與正常重新啟動後都維持不變。
- 目錄中有工具必須移除、換了模型，或新增的定義超過重新計算量的一半時，重建整份目錄並註明先前的註記已併入。
- 只在上游能重用開頭，而且不是小視窗時採用；規劃專用與不含工具的收斂回合維持原本的精簡目錄。
- 被上游拒收的原生工具請求不會進入快取，因此不列入前綴比對，那一輪對註記的整理也會還原。

實測（`tool_retrieval_smoke_test.go`）：67 個工具的目錄，工具負載從 30,210 字降到 1,399 字。

### 工具執行前後的檢查程式

設定檔的 `tool_hooks` 可以指定在工具執行前後與 Run 結束前執行的程式，例如禁止特定命令、在寫檔後檢查格式，或在修改程式後跑完測試才結束。
預設沒有設定，不增加任何成本：

```json
{
  "tool_hooks": [
    {"event": "before_tool", "tools": ["shell_exec", "ssh_exec"], "command": ["/usr/local/bin/check-command"], "timeout_seconds": 5},
    {"event": "after_tool", "tools": ["file_write", "file_edit"], "command": ["/usr/bin/python3", "/opt/checks/format.py"]},
    {"event": "before_finish", "tools": ["file_write", "file_edit"], "command": ["/opt/checks/test.sh"], "timeout_seconds": 300}
  ]
}
```

- `tools` 可使用 `*` 與 `?`（例如 `mcp__*`），省略時適用全部工具，包含子任務使用的工具；Harness 自己的 `find_tools` 不檢查。
  `command` 是絕對路徑與參數，不經過 shell 解析。`timeout_seconds` 預設 10，最多 120。同一事件有多個程式時依序執行。
- 程式從標準輸入收到一個 JSON：`event`、`session_id`、`project_id`、`working_directory`、`tool_call_id`、`tool_name`、
  `arguments`，執行後另有 `result`（`content`、`is_error`、`execution_state`）。工作目錄是對話的預設資料夾。

  | 結束碼 | 執行前 | 執行後 |
  |---|---|---|
  | 0 | 放行 | 標準輸出有內容時附在結果後面 |
  | 2 | 不執行，標準錯誤的內容作為原因交給模型 | 結果標為錯誤，附上標準錯誤的內容 |
  | 其他、逾時、無法啟動 | 不執行，請模型告知使用者 | 保留結果，並註明未經檢查 |

- 執行前的檢查排在人工核准與派送意圖之前，被擋下的呼叫標為 `not_dispatched`，不會跳出核准。執行後的檢查只能補充或判為不合格，
  不能取代結果、改變執行狀態或撤銷失敗。沒有派送的呼叫不執行「執行後」的檢查。
- 說明最多 4 KB，只附在新的工具結果，不影響提示快取。檢查程式故障時的輸出只寫入日誌，不交給模型。
- 每次檢查都會啟動一個程序：實測最小的程式約 6 ms、`/bin/sh` 約 17 ms、`python3` 約 60 ms，另加程式本身的時間。請以 `tools` 限定需要的工具。
- 並行的唯讀工具會同時執行檢查，程式必須能同時執行多份。設定有誤時無法啟動，不會略過。權限見 [SECURITY.md](SECURITY.md#內建與-mcp-工具)。

`before_finish` 在模型給出最終回答、準備結束時執行：

- `tools` 的意義不同：這次 Run 執行過其中任一工具才檢查，省略時每次都檢查，包含一般聊天。被擋下、沒有派送的呼叫不算。`timeout_seconds` 最多 600。
- 標準輸入的 JSON 為 `event`、`session_id`、`project_id`、`working_directory`、`run_id`、`answer`、`tools_used`，以及先前不合格的次數 `objections`。
- 結束碼 0 代表可以結束。結束碼 2 代表不合格：標準錯誤的內容交給模型，讓它繼續使用工具處理，這次的回答改列為處理過程。多個程式的原因一次回報。
- 最多要求 3 次；模型沒有再使用任何工具就回答、已到最後一輪或工具已停用時也不再要求。這時照常結束，並在回答後附上未通過的原因。
- 逾時、無法啟動與其他結束碼不會擋住結束，回答後會註明未經檢查。
- 每次判定都送出 `run.finish_check` 事件，最後的判定在 Run 結果的 `completion.finish_check`。計畫尚未完成、模型拒絕回答、執行失敗或取消時不檢查，子任務也不檢查。

### 手動壓縮

自動壓縮的門檻是以「送出前會不會爆掉」為準。使用者知道自己接下來要貼一大段東西時，
那個門檻剛好擋住他——上下文用量彈窗的「立即壓縮」把決定權交回去
（`POST /api/v1/sessions/{id}/context:compact`）。執行期間沿用與自動壓縮相同的
「正在壓縮上下文」指示器：按鈕在彈窗裡，沒有這個提示，對話區完全沒有反應。

與自動壓縮共用同一條 `compactMessages`，摘要格式、transcript 紀錄與後續讀取完全一致，
只有 `reason` 標為 `manual` 而不是 `context_budget`。兩個保護條件：

- **Session 有進行中的工作時拒絕**：壓縮會寫入 transcript，而 Run 正在同一份 transcript
  上讀寫，兩邊同時動會讓那一輪送給模型的歷史跟畫面上的對不起來。
- **壓完不會變小時保持原狀**：短對話的摘要可能比被摘要的訊息還長。自動壓縮遇不到這件事
  （它只在 context 已經很大時觸發），但手動按鈕沒有那層保護；判斷在寫入 transcript 之前，
  因此放棄是乾淨的，對話完全沒有被動過。

## 對話歷史的字元上限

歷史整理有兩個獨立觸發條件：token 使用量達到輸入預算的 90%，或整形後的歷史字元數超過
`context.max_history_characters`（預設 60,000；Codex 與 Claude、OpenAI 官方網址為 200,000）。後者用來補足 JSON、代碼與識別碼等內容的
token 估算誤差；單則工具結果會先套用 `max_tool_result_characters`，避免單一超大結果誤觸發。
token 估算、保留則數與摘要也使用同一份截短後的內容。每則結果在一個 Run 內只截短一次，記憶體只留截短後的文字，
原文仍在 transcript；模型視窗改變使上限不同時，從 transcript 重新讀取。
中小視窗另外依預算縮小這個上限：16K 以下為預算的四分之一，其餘為預算的一半（以字元計），約 52K 以上的視窗不受影響。

字元數包含**工具呼叫的參數**，不只訊息本文。`file_write` 的整份檔案與 `apply_patch` 的整段
diff 都在 `arguments` 裡，那種 assistant 訊息的 `content` 反而是空的；只算本文的話，一輪寫了
三個大檔的歷史對每一道閘門都等於零，於是該壓縮的時候看起來還很空。實測整份對話紀錄，
參數佔全部字元的 12%。工具結果的 `max_tool_result_characters` 上限只作用在本文，不套用在參數。

字元條件超量時會把保留的原文縮到上限的一半以內，再依既有摘要流程壓縮。組合 prompt 前的
`Runner.enforceHistoryCharacterLimit` 再檢查一次，必要時由舊而新移除模型可見的歷史，
與壓縮共用 assistant tool call／連續 results 的完整邊界，不先丟掉呼叫再移除孤立結果。
兩道檢查使用當次實際 Provider／Model 的宣告值，並計入 continuation 大小。
它不刪除持久化 transcript，也不改變 Run 的累計 token、
工具呼叫或 wall-clock 預算。

這不是整份模型請求的硬性上限：至少保留最新一則或完整工具群組，且 system prompt、工具 schema、當前輸入
與配對修補仍可能增加大小。因此仍需依 Provider 能力設定預算，不應把字元上限當成容量保證。
最新完整群組即使超量也不拆散；超過最終 token 預算時明確停止，避免失去剛取得的執行證據後重做副作用。

每輪送出前的 `model request` 日誌提供 `tools`、`tool_chars`、`steering_chars`、
`history_messages`、`history_chars`、`user_chars` 與工具名稱，不記錄本文。歷史被最後防線
裁切時另有 WARN，供區分模型回應慢與請求負載過大。

## 設定的匯出與匯入

設定的搬運是一組對稱的動作，兩端各自有一個預設立場，而且都把狀態講在明面上。

**匯出保守。** 設定包與單一項目匯出預設遮蔽憑證，只有 `include_secrets=true` 能帶出明文；
帶了之後檔名附加 `-with-secrets`、`manifest.json`／回應的 `contains_secrets` 標為 `true`。
決定權放在按下按鈕的人手裡，而不是預設值——這是唯一一條能造成明文外流的路徑，要看得見。

**匯入寬鬆。** 檔案帶了憑證就直接採用，不再要求使用者自己補。原本一律清空是為了「設定檔
不該帶密碼」，但實際要用匯入的人往往連金鑰是什麼都不知道，清空之後他就卡在那一格，功能
等於不存在。`${VARIABLE}` 佔位符仍然不收：那不是憑證，是一個沒有值的引用。

兩邊格式相同，**匯出的檔案必須匯得回去**。單一項目匯出直接讀 `data_dir` 的設定檔而不是管理
API 的記憶體檢視——後者是脫敏過的，從那裡匯出永遠拿不到明文。

這組設計服務的是一種具體情境：設定的人與使用的人不是同一位，而使用的人不熟電腦。他要做的
只有兩件事——把檔案拖進來、按確認。代價由匯出的人承擔，因此代價要在匯出那一端講清楚：
**帶憑證的設定檔本身就是一份活的憑證**。

## 工具呼叫相容性

原生模式沒有 `tool_calls`、卻在回答中輸出疑似工具參數時，Harness 會依可呼叫工具的 schema
比對 JSON 物件或陣列，進入有限次數的協定修正，要求模型改用工具呼叫欄位。修正耗盡會以
部分完成收尾；JSON 文字本身不代表檔案已建立或工具已執行。這是啟發式偵測，不是語意理解保證。

指令模式在派送前驗證完整批次：不完整 object／array、無效 JSON、不可用工具或重複 call ID
均進入有限的協定修正，不先執行合法前段。每組最多並行 8 筆只是併行上限，不會靜默丟棄第 9 筆
以後的呼叫；實際數量仍受 Run 工具預算約束。JSON 數字保留原精度，工具名稱對齊目錄的確切拼寫；
一般 `name`／非工具 `type` 資料不自行推定為工具指令。Run 內目錄仍可更新，但檢索開關保留啟動快照。

參數校正集中在 `src/schemaargs`，原生工具（`tools.Registry`）與 MCP 呼叫共用同一份。
先前兩邊各有一份幾乎相同的實作然後開始分岔——原生端陸續補上布林、數字與巢狀遞迴，
MCP 端停在只處理最上層的物件／陣列，於是同一個模型犯同一個錯，走原生會被救回來、
走 MCP 就失敗；這種差異從各自的檔案裡看不出來，抽成同一份才不會再飄。

校正依 schema **遞迴**進行，只往下走 `object.properties` 與 `array.items` 兩種語意明確的
構造（不處理 `$ref`／`oneOf`：猜錯會默默改壞一個本來正確的參數）。宣告為字串的位置接受
數字、布林與 null（表格的數量欄寫成 `264` 而不是 `"264"` 是最自然的寫法）；宣告為數字或
布林的位置接受 `"2"`、`"true"`。選填欄位宣告成 `anyOf`／`oneOf` 且除了 null 只有一種型別時同樣校正，
並保留合法的 null；真正多選一的宣告不猜。字串化的物件與陣列會被解回結構，並對部分非標準 JSON
嘗試格式修復（尾逗號、單引號、裸鍵、Python 字面值、彎引號、缺少或結尾多出的右括號，上限各四個）。
結尾多出的部分只要不全是右括號就不修復，避免默默少做一段。

工具參數的數字保留原始寫法，從模型回應、對話紀錄到送往工具都一致。超過 2^53 的整數（例如 19 位數的 ID）
不經過 `float64`，否則會變成另一筆資料的 ID，工具卻照樣執行；`NaN` 與無限大不是合法的 JSON 數字，不轉換。
沒有參數的呼叫一律送出空物件 `{}`：對話紀錄會省略空的 `arguments`，讀回後不可編碼成 `null`。

**結構寫錯不轉**：一列表格寫成物件不是型別問題，硬轉只會把錯誤藏進文件內容裡；
這類情況保留原值交由工具驗證，並由工具回報可以照抄的正確寫法。`document_create` 的標題與段落夾帶
`rows`（只有 table 會用到）時，內容已在 `text` 就忽略；有 `text` 沒有的內容則在寫檔前回報，不默默丟棄。`cell_updates` 整張工作表都沒有位置、
每筆以 `|` 分欄且欄數一致時依序成列；欄數不一致或混用位置時仍回報錯誤。純文字欄位不因看起來
像 JSON 而轉型。校正不改變 allowlist、權限、Sandbox 與輸入大小限制。

## 實驗性回憶空間

`memory_space` 預設關閉，透過 Config、service settings 與 Console「實驗性功能」頁保存，
Runtime 以原子開關即時套用至 `memory.Manager`。Agent 的記憶工具統一經過 Manager，啟用時
套用種類／秘密樣式檢查、近似去重、Project → Workspace 的預設 scope 與召回排序。
明確的 `memory_scope` 優先，唯一例外是記憶體隔離 Session（見下方 RAM disk 一節）；仍遵守既有
`memory.enabled`、`auto_recall` 與 `allow_writes`。

自動召回預設最多 6 筆、1200 UTF-8 bytes（包含包裝說明），依文字相關度、新鮮度與 confidence
排序；初始召回留在後續 context，符合工具重複失敗條件時另補一次、只注入下一輪。
`memory.recalled` 帶引用 ID、筆數與截斷狀態，失敗觸發另有 `trigger=tool_failure`，Console
以筆數與原因顯示。模型主動查詢不受這個自動注入窗口限制。

同 scope active 記憶以 500 筆為整理目標，超量時軟性淘汰較低價值內容。種類與憑證樣式可由
程式檢查，可重用性、可推導性與矛盾則不能完全自動判斷；明確取代使用 `supersedes`。
實作、參數、限制與 30 天失效記憶保留規則見 [回憶空間](MEMORY_SPACE.md)。

## 長對話索引與儲存保留

`SessionRepository` 的記憶體索引只存每筆 entry 的 sequence、type 與 byte offset，首次掃描
header，後續以二分搜尋及 seek 讀取指定頁。append 同步更新索引；檔案身分、大小或修改時間
不同即重建，不以「較大的舊索引」覆蓋截短後的新狀態。取號與查詢使用同一份已驗證索引，
沒有獨立且可能過期的序號快取。讀取／追加／刪除共用固定 64 個 Session 鎖分片，不在
全域索引 map 鎖內做磁碟 I/O；索引記錄的身分來自實際掃描的檔案，掃描前後必須一致。
Session 與 Run 事件各保留最近使用的 128 份索引，淘汰只移除記憶體參照，不刪除原始紀錄；
再次讀取或追加會依原檔重建，仍核對檔案身分、時間、序號與損毀。這是快取檔案數上限，
不是整個程序的記憶體上限：單一大型 transcript 的索引與進行中的讀取仍按檔案筆數佔用空間。
合法尾筆缺換行時先補分隔；不完整尾筆拒絕追加並保留原檔，不靜默略過。讀取索引不可用時
仍可退回掃描，不掩蓋真正的 JSON 損毀。`ListEntriesPage` 從 HTTP 經 application、agent
一路傳到 Repository，避免每翻一頁都完整解碼 transcript；既有游標契約不變。
`ListConversationPage` 讀取相同範圍，但只保留畫面需要的內容（`domain.SessionEntry.ForConversation`）：
略過的紀錄只讀到行首的型別，工具結果全文不解碼也不送出。`ListMessages` 同樣略過工具執行紀錄，
因為訊息裡已有同一份結果；被略過的紀錄只檢查行首，本文損毀時由讀取完整稽核紀錄的路徑回報。
逐行讀取沿用同一塊緩衝區，內容只在處理該行期間有效。
上述同步限同一 Repository 實例；不支援多程序共同寫入或惡意保留相同身分／時間戳的外部改寫。

前端訊息查找直接使用 ID 屬性選擇器，處理計時只查當前 operation 的節點；段落刻度保存目標
節點參照，減少長對話捲動時的重複查找。載入對話時，段落刻度與用量面板各只更新一次；捲動時以二分搜尋
找出目前段落，不逐一量測每則提問。
訊息與 Run 清單逐筆編碼後送出，不在記憶體中另放一份完整的 JSON。全域搜尋取得足夠結果後即停止讀取其餘對話。

需要整份 transcript 的操作（訊息清單、對話匯出、全域搜尋、`tool_result_read` 的搜尋）改為邊讀邊處理（`ports.TranscriptVisitor`）：
依索引每次讀取 256 KB，只有讀檔時持有對話的鎖，記憶體用量不再隨對話長度增加。內容以開始時的狀態為準，期間新增的訊息不會混入；
檔案被取代或截短時回報錯誤。搜尋先比對原始位元組，不可能符合的訊息不解碼。索引無法使用時退回整份讀取。
全域搜尋先掃過每個對話的原文，一定沒有搜尋文字的對話不建立索引也不解析（`transcript_filter.go`）；原文含有無法確定的跳脫字元時
一律視為可能符合。因此與搜尋文字無關的損毀紀錄也不會讓整次搜尋失敗。

`session.json` 解碼後保留在記憶體（最多 1,024 筆），檔案的識別、長度或修改時間不同才重新讀取，外部修改仍會生效。對話清單以一次
查詢取得所有對話的用量，不再逐一走過全部 Run。

啟動時會為事件檔不完整的 Run 補上終止事件。超過事件保留數量（50 個）又沒有事件檔的 Run 是依保留期清除的，不再補寫；
真的有人讀取時才補齊。
第一個位元組送出之前發生的錯誤仍回傳一般的錯誤格式；之後才發生時中斷連線，呼叫端不會把不完整的內容當成完整結果。

高頻文字與搜尋路徑採以下記憶體界線，不改變工具授權、認證、事件落盤或原始 transcript：

- 程式最多使用一半的處理器（4～8 個）執行 Go 程式碼，減少執行環境依核心數保留的記憶體；Shell 等子程序
  不受影響，環境變數 `GOMAXPROCS` 可覆寫。
- 組裝 Context 時只替換整則訊息的欄位，不逐步深層複製歷史；工具結果未截短且未壓縮時，沿用第一次的 token 估算。
- 請求本文逐則編碼訊息後一次組成（`request_body.go`），不再讓編碼緩衝由小加倍到整份大小；Claude 直接沿用
  計算前綴摘要時的編碼，只重新編碼加上快取斷點的訊息。輸出與整份編碼逐位元組相同。
- 同一個 Run 的相鄰步驟中，工具定義等固定部分的編碼、各階段提示的組合結果與壓縮紀錄都沿用上一步；內容改變，
  或紀錄裡出現新的壓縮時才重新產生。歷史中的工具參數也沿用上一步相同位置、內容相同的編碼（`call_encoder.go`），
  三種協定共用；與每次從頭編碼的結果逐位元組相同。
- 逐行讀取 transcript 與事件檔共用兩份 64 KB 緩衝區。寫入前確認對話存在時只查詢檔案，不解碼 `session.json`。
- Claude 思考綁定的前綴摘要逐則累加，並在編碼請求時一併算出；不再為每則 assistant 訊息重算整段前綴，也不在回應後重新解碼請求本文。摘要格式不變。
- 思考與推理的續接狀態以 `scope` 限制在相同的端點與憑證（API key 與額外標頭）。範圍以安裝專屬金鑰
  `data_dir/provider-state.key` 計算 HMAC，重啟或調整無關設定後維持相同，舊思考區塊可繼續回送，提示快取也不會中斷；
  OAuth 帳號可能在執行中切換，仍為每次重新產生。Claude 另須通過前綴摘要與模型的檢查。
- 上游以 400 拒收續接狀態時（Claude 的簽章錯誤、Responses 的 `invalid_encrypted_content`），移除狀態後重送一次，
  並在同一個程序內不再送出那些狀態；尚未輸出內容才會重送，對話紀錄不變。
- 請求結構摘要的日誌只保留最後 1 KiB；較早的項目已出現在先前請求的紀錄中。
- 摘要預算二分搜尋只重新估算變動的 system prompt；同一次搜尋內，工具 schema 與歷史訊息只估算一次。
- 文字中段截斷只掃描要保留的 UTF-8 邊界，截斷結果不持有大型原文的底層儲存；保留原本字數、標記與無效 UTF-8 的處理語意。
- instruction 串流只辨識協定前綴；確認需整段保留後，由 Provider 的最終內容負責解析，不再於過濾層重存全文。一般文字的大括號以游標前移，不反覆複製剩餘內容。
- 記憶搜尋以大小為 `limit` 的 heap 保留最佳候選，最多 100 筆，最後才複製回傳值；詞彙命中標記由單次搜尋重用。相關度與更新時間排序不變，同分同時間時依 ID 穩定排序。scope、種類、標籤、取消與回傳容器隔離仍維持。
- 字型覆蓋檢查以有界 `ReaderAt` 讀取所需字型表，開檔後先驗證一般檔案及 64 MiB 上限，不整份載入大型字型。
- 前端去重先建立段落比對鍵與候選位置；相同內容略過 Markdown／清理器／數學式重繪，串流思考渲染合併到同一畫面幀。收尾同步沖出最後一幀；快取採 WeakMap，原始思考輸入在收尾清除，不改變清理器與連結安全規則。
- 串流中的 Markdown 分段繪製（`rich-text.js` 的 `renderStream`）：空白行之前、且後面已有另外兩個區塊的內容視為定稿，
  節點留在畫面上，只重新解析、清理與排版尾端。連結定義會改變前文，出現時改為整份重畫；`<br>` 以外的 HTML 標籤
  可能跨區塊，從該處起留在尾端。每一段都經過同一套清理器。收尾仍完整解析一次，與分段結果逐字相同才保留既有節點，
  否則整份替換，因此最後畫面不依賴分段判斷是否正確。單一很長的清單或程式碼區塊無法分段，成本與整份重畫相同。

函式級的額外界線：

- `Registry.ResolveDefinition` 直接定位單一原生工具，每次仍檢查白名單、啟用狀態、提權策略與當前契約指紋；不以跨 Run 快取取代派送前重驗。
- 正式組裝時 `RegistryConfig.ReuseDefinitions` 沿用原生工具的定義與契約指紋，不必每次重建整份 schema；白名單、啟用狀態
  與提權策略仍逐次檢查。定義會在執行期間改變的工具必須實作 `tools.VariableDefinition` 回報目前版本，目前只有
  `memory_remember`（說明隨回憶空間開關改變）。`TestReusedDefinitionsFollowServiceSettings` 核對變更設定後與重新啟動的
  契約相同；新增可在執行期間調整定義的設定時，請一併加入。未啟用時每次都重新產生。
- 工具檢索未啟用或目錄不超過 12 個可選工具時，不建立詞彙索引。啟用時於公開 retriever 前初始化；直接搜尋未啟用的 retriever 則以 `sync.Once` 補建。名稱集合不再重存整份定義，搜尋只保留前 `limit` 個候選，保留分數、名稱及同名原始次序。
- 工具／回憶空間共用 UTF-8 游標分詞；保留 CJK bigram、單字與原有非 CJK 英數規則，索引僅複製實際新增的詞彙，不藉子字串持有大型輸入。filestore 記憶搜尋原有的另一套比對規則不變。
- `Remember`、`Forget`、`PurgeInactive` 的失敗回復只記錄本次受影響項目，仍在同一鎖內提交或回復；檔案原子替換、隔離資料過濾與回傳值複製維持原流程。沒有變動時不複製整庫，也不寫入檔案。
- Run 留存未超過門檻時直接返回；超過後只為可淘汰的終態項目配置 ID／建立時間排序資料。配額仍包含未終態與受保護項目，持久／揮發分組與淘汰順序不變。
- 桌面日誌改為逐步擴充、最多 `maxBytes` 的環狀緩衝（預設 512 KiB），暖機後重用配置；超大單次寫入只複製有效尾段。超限換行截斷規則不變，`String` 回傳獨立快照。保留已配置容量供後續使用，不保證每次清空內容就釋放記憶體。
- XLSX 的固定規則只編譯一次；列／欄插入位置找到首個合適候選即停止，不收集整份 XML 的所有 matches。動態儲存格定位、樣式、維度與封裝流程不變。
- 導覽每次渲染只分組 Session 一次，排序位置只轉成數字一次；不新增跨次快取，不改變釘選、未分類、同位置排序或原始資料陣列。

合成基準與限制見 [開發文件的效能檢查](DEVELOPMENT.md#效能與記憶體檢查)。

RunRepository 在啟動與 Save 時，以持久／揮發兩組各 500 筆為整理基準，依建立時間淘汰最舊範圍中已結束的
Run，未終態一律保留，所以不是硬性上限。Runtime 啟動後及每 30 分鐘另清理事件檔：保留最新
50 筆 Run 與所有未終態 Run 的事件，其餘及孤兒事件檔移除。非 active 且 UpdatedAt 早於
30 天前的記憶也會永久移除，與回憶空間開關無關。

這些固定保留值目前不接受配置。Session transcript 與精簡用量快照不因維護而刪除，但舊 Run
API、事件重播與失效記憶稽核資料可能不再可用；升級前須備份，長期稽核另存匯出。
事件清理在 Application 的准入鎖內重新核對 Run 與 active 執行緒；新建 Run、未終態與取消收尾
中的工作不清理，快照之後才建立的 Run 留待下一輪計算。
Run 從建立到執行緒與計畫接續判斷結束，都持有 Repository 保留保護；即使已寫成 canceled／
completed，也不會在收尾尚需讀取它時遭淘汰。取消、暫停與恢復的控制請求也受准入鎖協調。
核准回呼重新檢查取消意圖與終態；終態競爭只有首次保存成功者發送終止事件，晚到的失敗不改寫
已取消／完成狀態，僅補上不倒退的最後用量。找不到 Run 的事件寫入直接拒絕，避免重建孤兒事件。

事件 JSONL 只自動修復「無換行且 JSON 未完成」的最後一筆；完整尾筆缺換行則補齊。
修改前把完整原檔備份到同目錄 `.recovery-*.bak`，RAM 紀錄不搬到磁碟，備份保留供人工查證。
中段毀損、身分或序號異常不跳過、不改原檔，並失效序號快取以阻止繼續寫入；
啟動恢復按 Run 隔離錯誤，不因單一壞事件檔讓整個服務無法啟動。

工具副作用前先持久化 `tool_dispatched` 派送意圖，結果再保存 `execution_state`：
`not_dispatched`、`succeeded`、`failed`、`unknown` 或 MCP 的 `awaiting_input`。
派送意圖不代表遠端已收到，工具失敗也不代表沒有副作用。結果遺失／取消時保守標為未知；
新 Run 從原始分頁稽核紀錄恢復未知呼叫指紋，不依賴模型摘要。相同未知副作用不自動重送，
先唯讀查證，再由使用者逐次決定是否接受重試風險。
恢復掃描支援取消；頁面序號不遞增或宣告有下一頁卻回傳空頁時明確停止，不無限重讀或忽略剩餘紀錄。
已保存的未知結果不因晚到的同 ID 成功訊息而消失。

## 完成度判定

Harness 過去只看「這一輪有沒有 tool_calls」就接受模型的完成宣告。模型可以在工具失敗之後
直接產出一段聽起來已完成的文字，而後端沒有任何機制察覺宣稱與實際狀態不一致。

`completionTracker` 追蹤本次 run 內尚未解決的工具失敗，判定完全來自執行記錄，不解讀模型文字：
逐 call 保留失敗，只由同一工具契約、目標資源及操作策略的成功解決；沒有資源契約時使用完整參數指紋。
寫入 B 成功不能清除寫入 A 失敗，略過不能當成功，未知結果不自動被成功覆蓋。
內部失敗索引以觀察次序區分，Provider 跨回合重用 call ID 不會覆蓋較早的未知或其他目標失敗。
MCP 追加輸入只透過 Runtime 驗證的續接關係替換前一個 `awaiting_input` 紀錄。

模型給出不含 tool_calls 的最終回覆時，若仍有未解決的失敗，Harness 會：

1. 寫入 `completion_check` transcript entry 並發出 `run.completion_check` 事件。
2. 把追問內容注入**下一輪的 system prompt**（不是偽裝成使用者訊息，避免污染對話記錄）。
3. 繼續迴圈，讓模型面對事實後重新決定要繼續工作還是誠實說明未完成的部分。

未執行工具本身不代表任務失敗；純聊天與不依賴外部狀態的回答可直接完成，
不再因工具可用而強制追問或將回答標為內部思考。未完成計畫與未解決工具失敗
仍由各自的完成度閘門處理。工具失敗追問由 `max_completion_checks` 限制
（預設 1，設為 0 停用），避免無止境拉扯。

Chat 相容請求略過無正文、無工具、無 continuation 的空 assistant 訊息，
並合併相鄰的純文字 assistant 回答；工具呼叫、工具結果及 continuation 邊界保持不變。

追問與否必須在寫入 assistant 訊息**之前**決定：被追問的那一段只是中間產物，會標記
`internal=true`、`phase=completion_check` 保留在稽核 transcript，但不出現在對話裡。
少了這個順序，使用者會看到兩份幾乎一樣的答案——被追問的那份，加上重新產生的那份。
計畫完成度閘門原本就是這個作法。

System prompt 另外約束回答格式：多筆項目、逐項清單或每筆有多個可比較欄位時優先用 Markdown
表格（Console 已支援表格渲染與橫向捲動），並說明是否還有未列出的項目；只有一兩筆或每筆只有
單一值時不必硬做表格。

每輪提示要求以使用者熟悉的業務語言描述能力與來源，不直接列出內部工具識別字、函式名或
API 端點；只有使用者明確詢問工具或整合方式時才揭露。這是表達規則，不是機密過濾機制。

收斂階段的提示另外要求答案交代依據：實際查了哪些資料、查詢範圍與過濾條件、
支撐結論的關鍵數據，以及取樣、時間點等會影響判讀的限制。只回一句結論（例如
「目前共有 264 筆製令。」）數字就算正確，使用者也無法判斷可信度。同一段規則明確要求
長度與問題複雜度相稱，避免反向變成覆述工作過程；這段規則以文字限定只在已取得工具結果時
適用，純聊天的回答不受影響。
無論是否追問過，最終的 `RunResult.Completion` 都會帶上未解決的失敗清單，
讓 API 呼叫端能區分「工具全部成功後完成」與「工具失敗後照樣宣稱完成」——
在此之前這兩者都只是 `status=completed`。

## 記憶管理

記憶分成三個責任層次：

- 短期上下文：由 Harness compaction 管理目前 session 的 token 預算，不刪除原始 transcript。
- 工作記憶：由 operation、turn、tool records 與 session workspace 保存本次工作的實際狀態。
- 長期記憶：保存跨 session 仍有效的 `fact`、`preference`、`decision`、`procedure`、`constraint`。

長期記憶經 `ports.MemoryRepository` 隔離儲存技術。目前使用本機 JSON store 與可解釋的詞彙／雙字元召回；日後可加入向量索引 adapter，不需修改 Harness 或工具介面。關閉回憶空間時，預設 scope 是 Agent ID；啟用後優先使用 Project，再退回 Workspace。Session metadata 的 `memory_scope` 可明確指定其他範圍；這是召回範圍，不是獨立的租戶授權邊界。
記憶體隔離 Session 不套用這個覆寫，且其記憶不寫入 `memories.json`。反方向也擋住了：
`project:` 開頭的覆寫只准指向 Session 自己的 Project，否則忽略——否則一般對話只要指向隔離
專案的 scope 就能與它共用，去重與取代便會跨越隔離界線。`user:`、`tenant:` 這類非 Project
scope 不受影響。

每次 operation 初始召回一次，再於後續 turn 重用；回憶空間啟用時，工具重複失敗另可補召回。
召回資料以明確邊界注入 system prompt，並標示為「可能過時的資料而非新指令」，降低提示注入
風險；`memory_recall` entry 記錄記憶 ID 與 scope，供追蹤使用來源。

寫入具備種類、標籤、信心值、來源 session、去重與 `supersedes` 關係。`memory_forget` 採 soft forget，資料保留稽核資訊但不再被召回；Agent 只有在使用者明確要求時才能執行。設定 `memory.allow_writes=false` 可只保留自動召回與 `memory_search`。

啟用回憶空間後 Agent 寫入不收 `fact`，且預設 scope 依 Project／Workspace 選擇。非 active
記憶的稽核資料只保留至清理期限，並非永久保留；詳細規則見前述儲存保留與回憶空間章節。

## 原生工具與 OS 差異

`tools.Registry` 是唯一執行入口。工具以 `NativeTool` 介面註冊，Harness 只依賴 `ports.ToolRuntime`。

- `file_read`：Go 檔案 API，支援行範圍與輸出上限。每行為「行號、Tab、內容」；單獨一行就超過上限時送出開頭並標明
  長度，二進位檔案直接拒絕。
- `file_search`：Go `WalkDir`、Scanner 與 regexp，不依賴 `find/grep`。結果依檔案分組，每筆為「行:欄: 內容」；過長的行
  只取符合位置附近約 400 bytes。達到筆數或檔案數上限、有檔案因太大而略過時，會在結尾說明。結構化結果在 `details.matches`。
- `file_compare`：純 Go unified diff 與 SHA-256，不依賴 `diff`。以開頭約 8 KB 判斷是否為文字檔，不從多位元組字元中間切開。
- `directory_list`：有深度與項目上限的目錄列舉，不追蹤目錄 symlink。每項一行（類型、大小、修改時間、路徑）；
  沒有權限的子目錄略過並在結尾註明，不影響其他結果。
- 寫入工具（`file_write`、文件建立與轉換）遇到上層目錄不存在或檔案已存在時，錯誤會說明可用 `create_parent=true` 或
  `overwrite=true` 重試；兩者預設仍為 false。訊息不含隨機的暫存檔名，重複失敗才能被辨識。
- `plan_create`、`plan_step_update` 只回報計畫位置與變更的步驟，不重複整份計畫；完整內容由 `plan_get` 提供。
- `tool_result_read`：續讀已截短的工具結果。過長的結果送給模型時只保留頭尾，但完整內容仍在 transcript；
  截短處會附上可直接使用的 `result_id`、`offset`、`limit`。也可用 `query` 尋找文字位置。只能讀取目前
  Session 自己的工具結果，每次最多 50,000 字，不會重新執行原本的工具。
- `directory_create`：在 workspace 內建立單層或多層目錄。
- `file_write`：限制輸入大小，預設不覆寫；先完成同目錄暫存檔與 sync，再原子發布或替換。不覆寫時 Unix 使用硬連結、Windows 使用不帶 replace 標誌的 MoveFileEx，既有目標不可被取代；不支援硬連結的 Unix 檔案系統明確失敗，不降級成會曝光半成品的直接寫入。
- `file_edit`：讀取、前置條件、替換與寫回共用程序內路徑鎖，跨 Session 的內建原子寫入不交錯。`expected_replacements` 只檢查替換數；可用 `expected_sha256` 檢查完整檔案版本。讀取與產出大小皆有限制，保留 mode 後原子寫回。這不是跨程序鎖，不能阻止外部 Shell 或編輯器同時修改。只替換第一處時，結果會列出其他相同文字的行號；找不到 `old_text` 時說明可能原因（只差縮排、誤帶 `file_read` 的行號、後續內容不同）。檔案使用 CRLF 而參數使用 LF 時，沿用檔案的換行。
- `document_inspect`：檢視 PDF、DOCX、XLSX、PPTX 的格式、中繼資料、頁數、區段、工作表或投影片；不將二進位內容直接送給模型。
- `document_read`：PDF／PPTX 依頁、DOCX 依區段與段落、XLSX 依工作表與列分段抽取文字；保留 Excel 儲存格座標與公式。掃描型 PDF 不內建 OCR。
  - XLSX 與 DOCX 邊解壓邊解析。XLSX 起始列之前的列與用不到的共用字串、DOCX 的格式設定直接以位元組比對跳過，不經過 XML 解析；讀完需要的範圍，或內容已超過截斷位置就停止。解析的內容仍以 64 MB 為限，跳過的部分不計入，但單一部件解壓總量不得超過 512 MB。`document_compare` 需要完整範圍，不提早停止。
  - PDF 以文字座標判斷換行、空格與表格欄位（Tab），並讀取表單物件（Form XObject；`pdf_pages` 合併或擷取的頁面都放在其中）。字型依內容識別，不依名稱共用，因為不同頁的同名字型可能是不同字型。字元對照表自行解析：函式庫換算範圍時只遞增最後一個位元組，中文會讀成其他文字。
  - PDF 字型沒有 Unicode 對照時（例如部分日文、韓文 PDF），以 U+FFFD 標示並在內容附上警告，不輸出看似文字的內容。警告寫在內容中，因為 `details` 不會送給模型。
- `document_compare`：以相同範圍抽取兩份支援文件的可見文字並產生 bounded unified diff，同時回傳原始檔 SHA-256；內容相同不等同版面相同。
- `document_validate`：唯讀驗證 Open XML 容器、XML、Content Types、內部關聯、必要部件與格式特有結構；掃描 XLSX 公式錯誤，辨識巨集、外部關聯與嵌入物件，並回報視覺渲染後端狀態。
- `document_fonts`：唯讀探索應用程式、使用者與系統 TrueType 字型，使用 SFNT cmap 驗證指定文字的字形覆蓋率；輸出不揭露絕對路徑。
- `ask_user`：工作進行到一半需要使用者做抉擇時跳出選單，選項之外一律附自訂輸入欄。
  阻塞在工具裡而不是結束 Run 再開一輪——需要抉擇時 Agent 正做到一半，中斷再重來會讓它
  把已經確認過的事重新查一遍；對模型來說這只是一個比較慢的工具。等待狀態只在記憶體裡
  （`src/question`），工具每五秒重送一次事件讓重新連線的介面把對話框叫回來，逾時（預設
  10 分鐘）與取消都回傳「未回答」而不是錯誤：使用者沒有義務回答，把它當失敗會讓迴圈防護
  開始計數。同一輪不與其他工具並行，因為使用者一次只看得到一個對話框。
- `document_create`：以結構化輸入建立 DOCX、XLSX、PPTX、PDF、Markdown、TXT、CSV 或 HTML。純文字格式沿用同一組輸入結構（blocks 對應 Markdown／TXT／HTML，sheets 對應 CSV），不另開工具——它們原本沒有第一級建立路徑，會被 Shell 優先政策推到 heredoc，中文與引號在那裡最容易出錯。也可指定同格式 `template_path`，在不重建版面的情況下以 replacements、cell_updates 或 annotations 填入既有範本。Unicode PDF 優先使用指定字型，未指定時自動選擇完整覆蓋的系統 TTF。
  工作表逐列寫進壓縮檔，不先組出整份 XML；PDF 只從字型檔讀取用到的字形（`font_subset.go`），嵌入的字型與排版
  和載入整個字型時逐位元組相同，字型結構不符合預期時才載入整個檔案。
- `document_edit`：來源與輸出路徑分離，保留原檔。DOCX/PPTX 可跨相鄰文字 run 精確替換，XLSX 可更新指定工作表儲存格或文字，PDF 則保留原頁並疊加文字、線段或方框。
  同一張工作表的儲存格更新在一次走訪中全部套用（`worksheet_update.go`），以元素為單位處理：Excel 會把只有格式的
  空白格與空白列寫成自我結束的 `<c …/>`、`<row …/>`，用「找下一個結尾標記」取代會連後面的儲存格一起刪掉。
- `document_convert`：elevated 工具；由固定探索的 LibreOffice 將 Office／OpenDocument 文件轉成 PDF，或將舊式 DOC／XLS／PPT 與 ODT／ODS／ODP／RTF 遷移到同家族 Open XML。來源與輸出不可為同一路徑。
- `pdf_pages`：elevated 工具；以純 Go PDF 匯入器完成合併、擷取、重排與分批拆分，保留來源檔與各頁尺寸，單次最多 500 頁。
- `document_render`：elevated 工具；PDF 由 Poppler 輸出逐頁 PNG，Office 文件先用獨立 LibreOffice profile 轉成 PDF。後端只從固定環境變數、PATH、封裝資源與標準安裝位置探索，不接受模型指定任意 executable。
- `shell_exec`：必要高權限工具；Unix 使用 process group；Windows 先以 suspended 建立程序，成功加入 Job Object 才恢復執行，建立管理失敗即要求中止，不退回無管理執行。取消或逾時會嘗試終止所管理子程序樹。輸出管線使用 2 秒 WaitDelay，取消或管理失敗後清理最多等待 3 秒；尚未回收時回報 cleanup_pending。這不保證能終止已脫離管理的程序。子程序只繼承必要 OS 環境，另有不經 shell 的 direct 模式。
  命令結束時，它留在背景的子程序（例如結尾加上 `&`）會一併終止，並在結果註明目前沒有在執行。先前這種寫法會回報
  成功或等待管線逾時的錯誤，模型因此誤以為伺服器仍在執行。
- **背景命令**：`shell_exec` 加上 `background=true` 時，啟動後最多等 0.3 秒就回傳 `job_id`；這段時間內就失敗的命令直接回報
  結束碼與輸出。`shell_job` 讀取上次之後的新輸出、等待命令結束或指定文字出現（最長 10 分鐘），或停止命令。
  - 背景命令屬於啟動它的 Run（`ports.RunResources`）。Run 完成、取消、逾時或後端關閉時，都在記錄 Run 結束之前終止：先送出
    結束要求，2 秒後仍未結束就強制終止。因此開發伺服器不會在 Run 結束後繼續執行；後端程序異常終止時，背景程序可能殘留。
  - 每個 Run 最多同時 8 個，每個保留最後 256 KB 輸出。相同命令仍在執行時回傳原本的 `job_id`，停止後可以重新啟動。
  - 啟動命令照常需要核准；`shell_job` 只能查看或停止這次 Run 已核准的命令，不需要再核准，沒有 Shell 權限的對話看不到它。
- `ssh_exec`：使用 Go SSH client；連線憑證只存在後端 profile，模型只取得 profile 名稱。初始連線預設最多三次並使用 keepalive；工作中斷線不自動重跑遠端命令，以免重複副作用。
- `wait_for`：不執行命令的可取消等待，具有最大秒數與進度事件；適合讓非同步上傳或服務啟動完成後再進行下一次檢查。
- `ssh_wait`：預期只用於唯讀、冪等檢查，但任意 command 無法由系統證明唯讀，因此 `ReadOnly=false`，套用寫入型 Approval 與重複操作防護，不參與唯讀並行批次。核准範圍包含有界輪詢；任何一次派送後結果未知立即停止，不再輪詢。支援預期 exit code、stdout 比對與連續穩定檢查；逾時不代表部署成功。

  SSH 的 context 取消涵蓋連線後建立 Session、執行命令與 keepalive，不讓遠端不回應
  channel-open 的等待繞過執行預算。輪詢取消與逾時分開記錄，保留最後一次檢查資料；
  尚未派送、已確認失敗及結果未知分別保存。`ssh_wait` 成功以符合指定的退出碼／輸出為準，
  預期非零退出碼亦可成功；原命令狀態另存 `command_execution_state`，避免驗收狀態互相矛盾。

- `http_fetch`：唯一由 Agent 直接指定任意網址的內建工具。以 Go `net/http` 讀取 http／https 資源，回傳文字內容；HTML 會先轉成純文字再送進上下文。回應大小、逾時與轉址次數都有上限，localhost 與私有網段預設允許，並且可由管理介面即時關閉。
- `memory_search`：查詢目前 scope 的有效長期記憶。
- `memory_remember`：保存耐久資訊並支援去重與取代舊記憶。
- `memory_forget`：依明確要求軟性遺忘，保留稽核狀態。

`http_fetch` 是唯一可由模型自行決定目標網址的內建對外工具，因此多一層閘門：`NativeTool` 可選擇實作 `tools.ToggleableTool`，
關閉時工具不會出現在模型的工具清單，執行請求也直接拒絕。開關存在 `ServiceSettings`，由管理介面
即時套用，不需要改設定檔或重啟後端——工具留在清單上但保證失敗，只會讓模型反覆重試。
私有網段的判斷放在 Dial 階段而不是網址解析階段，因此 DNS 重新綁定與轉址都由同一條規則攔下；
Client 也刻意不使用系統 Proxy 設定，避免實際連線目標與網址主機不一致而讓檢查失效。
即時設定異動會原子替換政策與整個 HTTP Client／Transport，關閉舊閒置連線，避免撤銷私網存取
後新請求沿用 keep-alive 舊連線。已派送請求仍依原 context／deadline 收尾，不宣稱回溯撤銷。

Shell、SSH、HTTP 工具共用執行狀態語意：未派送為 `not_dispatched`；已派送但因逾時、取消、
斷線或讀取失敗而無法確認結果為 `unknown`。收到明確退出狀態／完整回應才可標示成功或失敗；
`unknown` 不能被當成安全重跑依據，也不能充作計畫驗收證據。

Shell 與 SSH 必須同時符合：後端 `allow_elevated_tools=true`、工具在 allowlist、session permission profile 屬於
`permissions.elevated_profiles`。profile 由後端 `permissions` 策略指派，預設不接受 API request 指定；
未宣告任何 elevated profile 時 fail closed。詳見 `docs/ai-agent/SECURITY.md`。

`document_inspect`、`document_read`、`document_compare`、`document_validate`、`document_fonts` 是 read-only；`document_create`、`document_edit`、`document_convert`、`pdf_pages`、`document_render` 是 elevated 寫入工具，須通過 allowlist、permission profile 與單次 Approval。所有模型提供的文件、範本、字型與輸出路徑都必須通過 Project／Session Sandbox。單一文件預設上限 128MB，Open XML 單一解壓項目上限 64MB，文字讀取／驗證／比較輸出沿用 `max_tool_output_bytes`，建立／編輯／PDF 頁面整理的結構化參數沿用 `max_file_input_bytes`。PDF 頁面操作單次最多 500 頁，渲染單次最多 200 頁、最高 300 DPI、總輸出上限 512MB。文件寫入先在記憶體或隔離暫存目錄完成格式驗證，再以同目錄暫存檔原子替換；編輯與轉換工具禁止來源與輸出使用同一路徑。

工具參數、格式差異與範例見 `docs/ai-agent/DOCUMENT_TOOLS.md`。

大型文件應先呼叫 `document_inspect`，再縮小頁面、段落、工作表列或投影片範圍；舊式二進位 DOC／XLS／PPT 不由原生 reader 直接讀取，可先透過 `document_convert` 遷移。Open XML 編輯與範本填入只重寫被修改的 XML part，其餘 ZIP part 原樣帶入新檔。PDF 文字抽取使用純 Go reader；沒有文字層時回報需要 OCR，不臆測掃描影像內容。PDF 建立／文字標註若含非 ASCII 字元，會先驗證指定 Sandbox `.ttf`，未指定時從固定的應用程式／系統字型目錄探索完整覆蓋的 TTF；找不到就拒絕輸出缺字文件。既有 PDF 的「編輯」採頁面匯入後疊加標註；頁面合併、擷取、重排與拆分則由 `pdf_pages` 明確處理，不宣稱能原地重排既有 PDF 文字。

結構驗證與視覺驗證是兩個獨立階段。`document_validate` 的 `valid=true` 只代表沒有結構 error，回傳 `visual_check=not_run`；成功呼叫 `document_render` 並檢查所有 PNG 後，呼叫端才可宣稱排版已驗證。LibreOffice／Poppler 不存在時，建立、讀取、編輯與結構驗證仍可使用，但視覺交付閘門不可標記為通過。

`directory_create`、`file_write`、`file_edit`、`document_create`、`document_edit`、`document_convert`、`pdf_pages`、`document_render` 都屬於寫入型高權限工具，使用相同閘門。`ResolvePath` 除了檢查目標，也會解析最深的既有父路徑；即使新檔尚不存在，仍不能藉父層 symlink 寫出 workspace。Unix 與 Windows 的檔案替換分別使用原生 rename／MoveFileEx 語意。

## MCP Client 與外部工具

`mcpclient.Manager` 讓主系統作為 MCP Host，支援本機 `stdio`、舊版 `sse` 與遠端
`streamable-http`。OpenAI-compatible Provider 預設使用原生 `tools`／`tool_calls` 欄位，
因此 MCP 工具會直接交給模型選擇，不再只依賴文字指令格式。
已啟用的 Server 會在背景暖機，完成 `initialize` 與 `tools/list` 後，把遠端工具轉為
`domain.ToolDefinition`；Server 通知工具清單變動時會重新載入。公開工具名稱會加入 Server
命名空間，過長時以穩定雜湊截短，避免不同 Server 的同名工具互相覆蓋。

MCP 工具與原生工具進入同一個 `ports.ToolRuntime`。原生工具受 elevated permission profile 控制，
MCP 工具依 Server 啟用狀態、契約與人工 Approval 控制，不將 RAM 儲存視為遠端沙箱。
唯讀工具是否免逐次人工 Approval 取決於 Server 宣告的 `readOnlyHint` 與管理者設定的
`trust_annotations`；這個選項**預設開啟**（設定檔未提供時採預設值，明確設為 false 則沿用）。
未信任的 Server 或非唯讀工具仍須逐次核准。豁免會發出 `run.approval_skipped`
（`reason=read_only_or_isolated_workspace`）留下紀錄，`trust_annotations` 同時仍用於唯讀並行排程。

記憶體隔離專案僅在單一 `sandbox_roots` 且工具具後端 `workspace-contained` 能力時豁免，
例如原生檔案寫入／編輯、建立目錄與文件建立／編輯；Shell、SSH、MCP、外部轉換與渲染不因此豁免。
`ephemeral_project` 與 `sandbox_roots` 是後端保留欄位，Client 夾帶值先清除。額外掛入持久根目錄
時也不適用此例外；豁免不把副作用工具改成可並行。

Server 的資源（resources）由唯讀工具 `mcp__<server>__resources_read` 讀取（`mcpclient/resources.go`）：帶入 `uri` 時回傳內容，
省略時列出可讀取的資源與 URI 範本。工具結果中的資源連結會附上 URI、類型、大小與說明，並註明以這個工具讀取；只提供資源、沒有工具的
Server 也因此可以使用。工具定義會進入每一次請求，所以 Server 確實列出資源或範本，或曾在工具結果中回傳連結時才公開。它在 Server 設定的
工具清單中名為 `resources/read`，可以和其他工具一樣取消勾選，已限定工具的 Server 不會自動加入。逾時、重試、核准與輸出上限與一般工具相同；
URI 不存在時回報錯誤，不中斷連線。圖片資源會附上圖片，其他二進位內容只說明類型與大小；不支援訂閱與 prompts。

進度通知轉成 `tool.execution.update`，一般結果文字受全域工具輸出上限約束。
MCP 需要追加輸入時，模型取得輸入請求與 `_mcp_continuation_id`，保留原始業務參數並提供
`_mcp_input_responses`。opaque `requestState` 只保存在 Runtime 記憶體，不送給模型或 transcript。
續接綁定 Session、Server、工具、原參數指紋與契約版本，單次消耗、24 小時到期，最多保留 512 筆，
單筆狀態上限 64 KiB。同操作仍待輸入時拒絕重開；重啟後舊 ID 失效，不自動重做原操作。

Harness 每輪刷新工具目錄，將模型看到的契約指紋綁定該次呼叫；核准前與 Runtime 派送前再次比對。
隱藏工具若在本 Run 尚未公開契約，先拒絕派送並於下一輪公開；不能直接把記憶中的舊名稱綁到新定義。
指紋包含 schema、讀寫／授權屬性及來源版本；MCP 重新連線後也再次比對，變更時停止派送並要求
重新確認，不能以舊唯讀快照執行新副作用。來源版本用不透明 ID，不將憑證內容放入指紋。
這只能核對 Client 可取得的契約，不能保證遠端實作與其宣告一致。

連線壽命由三層機制維持，長時間執行的 Session 不必靠使用者手動重新連線：

- Client 端 keepalive 每 30 秒 ping 一次（容忍一次失敗），避免閒置連線被伺服器或反向代理
  默默回收；連線真的結束時，`session.Wait()` 的監看會立即清掉狀態與工具快取。
- 每次使用前先確認連線可用：已結束的連線直接重建；閒置超過 20 秒的連線會先 ping 再使用。
  ping 沒有副作用，因此這個檢查對所有工具都安全。
- 呼叫失敗時區分「未派送」與「可能已執行」。只有 SDK 的連線已關閉型別錯誤或本機 dial
  失敗，才當作未派送而允許重連重試；不以 `session not found` 等一般錯誤文字判定安全重送。
  其餘連線層錯誤維持只有 Server 宣告 idempotent 的工具才重試，
  避免同一個副作用執行兩次。

`call_timeout_seconds` 是「沒有回應或進度更新」的容忍時間，不是總時長上限：MCP Server 只要
持續送出進度通知就能繼續執行，長時間的遠端工作不會在固定秒數被砍掉；整體時間仍由 Run 的
wall-clock 預算控制。停滯逾時的訊息會明確說明是多久沒有回應，而不是回報一個籠統的
context 錯誤。

延長不是無限的：單次呼叫另有絕對上限（閒置視窗的 4 倍，最多 24 小時）。Server 一直送進度卻
永遠不回結果時仍會收斂，並在錯誤訊息附上期間收到幾次進度，避免畫面上出現永遠轉不完的圈。
等待期間每 15 秒送出一次 `tool.execution.update`（`phase=mcp_waiting`），內容包含是哪一個
MCP、已等待多久、收到幾次進度；等待人工核准時同樣每 30 秒回報一次
（`phase=waiting_approval`）。核准對話框可能因為切換對話而沒被看到，這兩個回報讓「到底卡在
哪一段」直接出現在執行過程裡，而不是只有一個沒有說明的轉圈圈。

stdio 子程序只繼承必要的 OS 環境與該 Server 明確設定的變數。SSE 與 Streamable HTTP 可加入
Bearer Token、Basic Auth 與自訂 headers，並有啟動／呼叫逾時。這些秘密只寫入權限限制檔案；管理 API 僅回傳
`has_api_key`、`has_environment` 與 `has_headers`，不讀回明文。

因為明文不會回傳，管理 API 另外回報 `auth_mode`（`none`／`bearer`／`basic`／`headers`），
也就是後端這一刻實際會送出的驗證方式；憑證被拒絕時，錯誤訊息會直接指出送出的是哪一種
（例如「HTTP 401 Unauthorized；目前送出的驗證方式是 Basic Auth（帳號 xxx）」），
使用者不必猜「金鑰到底有沒有被使用」。優先順序是 Bearer Token → Basic Auth → 自訂 headers；
`stdio` 不使用 HTTP 驗證，憑證請放在該 Server 的環境變數。

## Provider Router、Chat Completions 與 Codex Responses

`modelrouter.Router` 實作 `ports.ProviderCatalog`，以 Provider ID 路由至任意 `ports.Model`。
設定以 `providers.<id>.type` 選擇 bootstrap adapter 工廠；目前實作兩種 type：

- `openai-compatible`：OpenAI-compatible Chat Completions，可連遠端或本機相容服務。
- `openai-codex-responses`：固定使用 Codex Responses 協定，透過 ChatGPT／Codex OAuth 取得認證。

Provider 可透過管理頁右上角的啟用 Switch 或 `providers.<id>.enabled` 停用。停用只會從 Router、Workspace、Session 與對話選單移除，原設定與憑證仍保留，管理頁也仍可測試連線。為保持資料一致，系統預設 Provider 及仍被 Workspace 使用的 Provider 不可停用；舊設定未提供 `enabled` 時視為啟用。

OpenAI-compatible adapter 行為如下：

- system/developer、user、assistant、tool message。
- function tools schema。
- assistant `tool_calls`。
- tool result `tool_call_id`；空的工具結果代換成明確文字後才送出，見「Tool call 協定不變式」。
- SSE 文字、refusal 與 tool call arguments 串流累積，支援多行 SSE 與常見 NDJSON 相容輸出。
- `stream_options.include_usage` 可設定；不支援串流或 `tool_choice` 的相容服務可分別停用。
- 初始連線（包含 connection refused）、408/409/429 與暫時性 5xx（含 520–524 與 529，三種協定相同）依 `max_attempts` 最多嘗試三次；未提供有效 `Retry-After` 時，分別等待 10、20 秒再重連。有效 `Retry-After` 優先使用，上限 30 秒；Chat 與 Codex Responses 共用退避規則。等待期間 Console 透過 `agent.progress` 顯示重試狀態；等待結束以空進度訊息清除提示。停止操作或 Run 時間預算可中止等待，不重新建立 Run 或重跑先前工具。已送出回答文字、思考或工具呼叫 delta 就不在這一層重送，改由 Harness 重新要求這一輪；次數耗盡後回報失敗。
- 與上游的閒置連線最多沿用 90 秒。這個期限另以實際時間判斷：電腦睡眠時單調時鐘會暫停，喚醒後的第一個請求若沿用已失效的連線，最久要等到回應標頭逾時（預設 2 分鐘）才會重試，因此改用新連線。沿用的連線若在收到任何回應之前就被對方關閉，立即改用新連線重送，不進入 10 秒退避；新建立的連線失敗仍依上述規則等待。
- Chat 與 Codex 串流事件的截斷 JSON 轉為可重試 Provider 錯誤，仍受已送出內容與嘗試次數限制；完整但格式錯誤的 JSON 不自動重試。Console 在累積緩衝區辨識 SSE 換行，支援跨網路封包的 CRLF，並依 sequence 跳過重複事件。
- 收到完整的 Chat `[DONE]` 或 Codex `response.completed` 後停止讀取，不再等待連線 EOF；Chat 的 `finish_reason` 之後仍讀取可能的 usage，直到 `[DONE]` 或 EOF。Responses 單獨的 `[DONE]`、或缺少 response 物件的 completed 不代表完成，不將尚未確認完成的工具呼叫交給 Harness 執行。Codex completed 補齊工具呼叫時沿用輸出陣列的真實索引，不以工具數量推算位置，避免稀疏索引相撞。
- Console 收到 Run 終態或查詢確認終態時，透過共用清理立即停止草稿處理狀態與等待提示；後續等待計時不會重新啟用，無須等待 SSE 關閉。
- 串流中的錯誤封包若含上游自己的重試建議（`you can retry your request`）或通用暫時性錯誤措辭，視為可重試。上游對這次失敗性質的宣告比從訊息文字猜測可靠，而金鑰錯誤、額度用盡、權限不足這類永久性失敗不會這樣寫。
- 每次請求送出 `X-Client-Request-Id`，並將 Provider 回傳的 `x-request-id` 保存於 assistant message 與 turn record；API key 不會出現在診斷資料。
- Provider HTTP 錯誤解析為 status、code、request ID、可重試狀態與受限長度訊息。
- 串流錯誤同樣辨識暫時過載與服務不可用；Responses 失敗會讀取 `response.error`，而非將整個事件當成錯誤文字。相容舊代理時，以代理模型與保留的 refusal response ID 識別「成功封包內的上游失敗」，保留跨封包身分，收集最多 16 KiB 的分段原因，到終態或 EOF 才分類；不送出這些回答 delta，也不以一般回答中的文字判定失敗。可重試錯誤沿用次數上限與退避，其他拒絕直接結束 Run，不進入空回答補問流程。

Codex Responses adapter 將 Responses 的 message、reasoning 與 function call item 轉成相同的
Harness 事件與 transcript 結構，工具結果也會在下一輪完整回送。`store=false` 時保存上游的
`reasoning.encrypted_content` item，與 assistant 訊息一起複製、計入上下文預算並回送後續工具輪。
不透明狀態只限同一 Provider 設定實例與模型；設定重建、切換實例或服務重啟後不再回送，
因此不宣稱加密推理狀態跨重啟連續，普通文字／工具歷史仍保留。`response.refusal.delta/done`
與 completed-only refusal 都會產生可見拒答並標記 `stop_reason=refusal`，不執行伴隨工具、
不解析文字內指令、不觸發完成度追問，計畫 LOOP 暫停。
此處依據官方 [Reasoning](https://developers.openai.com/api/docs/guides/reasoning) 與
[Streaming Responses](https://developers.openai.com/api/docs/guides/streaming-responses) 協定。
它不依賴 `/models` 目錄；管理
介面無法取得清單時顯示 `-`，仍允許使用者指定模型名稱。Codex 額度只讀取帳號 API
`GET https://chatgpt.com/backend-api/wham/usage`，沿用 OAuth Bearer Token 與 ChatGPT-Account-Id；
不發送模型探測請求，也不再從推論回應的 Header 更新帳號配額。解析方式參考 LoadBalanceProvider
的帳號用量實作：要求兩個視窗欄位（允許其中一個明確為 null），百分比必須介於 0 與 100，
零用量是有效值。已知的五小時／七天視窗按實際時長歸位，不假設 primary 永遠是五小時。
完整驗證後同時替換兩個視窗；null 會清除舊值。一般查詢失敗保留舊快照與原 UpdatedAt，
授權失效則清除快照。沒有資料顯示 `-`，不推測為 100%。後端啟動時立即刷新一次，之後每
3 分鐘背景更新；Provider 設定異動後也會要求刷新，同一 Model 的刷新序列化。
這是目前 ChatGPT 帳號後端的相容整合，不宣稱為 OpenAI Platform 公開且穩定的帳務 API。

同一份用量回應也帶有帳號可用的「用量上限重置」次數（`reset_credits.count`）。但**到期時間
一律以 `/wham/rate-limit-reset-credits` 明細端點為準**：用量回應的 `credits` 欄位不完整，有時
整個缺席，有時只帶一筆摘要。有額度時就多打一次明細端點；次數為 0 不打——沒有東西會到期。
明細端點讀不到時才退回用量回應那份。

這個順序是踩過兩次的地方：只讀用量回應時到期時間永遠是空的（顯示「上游未提供」），而
「用量有給就不問明細」則會顯示成比實際更晚的到期時間，且看起來完全正常、不會有任何錯誤。
`fetchEarliestResetCredit` 會以 debug 等級記下候選筆數與選中的那一筆，方便核對。

`next_expires_at` 取的是**最早到期的可用額度**。已兌換或已過期的即使時間更早也不列入：拿它
顯示會讓使用者以為快過期，拿它兌換則會失敗。兌換時挑選 `credit_id` 用的是同一套篩選。

有額度時，Provider 設定會出現一張可收合的面板，**逐筆**列出可用額度與各自的到期時間，
每筆一顆兌換按鈕。只給總數與一顆按鈕等於替使用者決定用掉哪一筆——各筆到期時間不同，
那個選擇應該留給他。按下仍需二次確認，確認框寫明是哪一筆。時間以當地時區顯示、不附時區
位移：使用者看的是自己機器的時間，GMT 位移只是雜訊。兌換會消耗帳號有限
額度且無法還原，因此只由 `POST /api/v1/providers/{id}/usage/reset` 觸發，不掛任何排程；重送
沿用同一個 `Idempotency-Key`，避免連線中斷後扣掉兩次。`available=false` 代表上游沒有回報這項
功能，介面完全不顯示入口——顯示成「0 次」會讓使用者誤以為自己用完了。

模型清單來自 Codex model manifest，而 manifest **依 client version 分流**：
`codexManifestClientVersion` 太舊會拿到舊清單、新模型不會出現，而且沒有任何錯誤訊息。
新模型對不到時先檢查這個常數。

ChatGPT／Codex OAuth 使用 authorization-code + PKCE。驗證期間只啟動 loopback callback
server，登入與帳號選擇在 Browser 完成；access token、refresh token 與 PKCE verifier 不經管理
API 回傳，Token 另存於權限限制檔案。這是 NR-Intern 的 Provider 整合流程，不代表一般
OpenAI-compatible Provider 會自動取得相同登入能力。

OpenAI 官方協定參考：[Chat Completions API](https://developers.openai.com/api/reference/cli/resources/chat/subresources/completions)、[Responses API](https://developers.openai.com/api/reference/cli/resources/responses/methods/create)；request ID 診斷參考：[OpenAI API Overview](https://developers.openai.com/api/reference/overview#debugging-requests)。

## 記憶體隔離 Project 與 RAM disk 生命週期

Project 建立時可設定不可變更的 `ephemeral=true` 與 `ram_disk_size_mb`。`bootstrap.RAMDiskPool`
以 Project ID 建立互不共用的揮發性工作空間；Application 在 Run 開始前取得該 Project 的可信任
根目錄並放在 Sandbox 第一順位。Project 刪除前先檢查所有 Session 是否仍有 active 工作，
即使 force=true 也不繞過此檢查；確認可刪除後共用 Session 的計畫、Run／用量與事件清理流程，
最後才刪除 Session 與卸載磁碟。建立 Session／Project、啟動 Run 與刪除共用准入鎖。
事件刪除另依事件檔自身的 Session 歸屬掃描，涵蓋 Run 明細已淘汰的檔案；既有通知也一併刪除。
事件檔損壞而無法確認歸屬時不猜測刪除，回報錯誤並保留 Session 的重試入口。
`Runtime.Close` 則在 Application、MCP
與其他子程序都關閉後清理剩餘磁碟。啟動期間任一步驟失敗也會回滾已建立的磁碟。

- macOS：以參數陣列直接呼叫 `hdiutil attach -nomount` 與 `diskutil eraseVolume`，不經 Shell；
  正常卸載失敗時才使用強制 detach。
- Linux：在 `/dev/shm` 建立專用掛載點，以獨立 tmpfs 的 `size` 選項強制限制容量，權限 `0700`。
  需掛載命名空間中的 `CAP_SYS_ADMIN`；缺少權限直接報錯，不退回無配額子目錄。
  卸載忙碌時保留磁碟供重試，不遞迴刪除仍掛載的內容。tmpfs 仍受主機 swap 政策影響。
  掛載內容與底層掛載點各有所有權標記，卸載後清理失敗仍能辨識與重試；初始化回滾使用獨立的
  有期限 context，並回報卸載失敗，不因原請求取消而略過清理。
- Windows：以 ImDisk 的 `vm` backing store 建立 NTFS RAM disk，自動挑選未使用的磁碟代號；找不到
  `imdisk.exe` 時明確拒絕啟動，不會靜默落到硬碟。此路徑仍標示為待 x64／ARM64 實機驗證。
- 其他平台：使用可清理的系統暫存目錄，但 `Volatile()` 回報 false，呼叫端不得把它呈現成 RAM disk。

殘留清理由固定名稱前綴、結構化專用標記、平台種類與建立程序 PID 共同判定。仍活著的程序一律略過；
缺少標記、標記格式不符或裝置名稱不合法時也不處理，以免卸載使用者自行建立的磁碟。

Pool 依配置容量計算本程序所有 Project 的總額，上限為實體記憶體 75%；卸載成功才釋放額度。
這是容量准入限制，不代表預先保留實體 RAM，也不涵蓋其他程序的用量；配置失敗仍回報平台錯誤。

能不能新建記憶體隔離 Project 由服務設定 `memory_isolated_projects` 控制，**預設開啟**——
與仍在設計中的實驗性功能不同，這是已完成的能力。關閉只擋新建（回 409）：既有隔離 Project
的 RAM disk、對話與關閉時清理都照常，一次誤關不會讓使用者手上的專案失效。在缺少 RAM disk
支援的環境（Windows 需安裝 ImDisk）可以整個關掉，讓建立對話框不再提供註定失敗的選項。

記憶體隔離 Project 的設定本身持久化，但其 Session 只在目前程序生命週期內存在。重啟後 Project 仍在，
但底下不會恢復任何對話。隔離類型與容量建立後不可 PATCH，避免尚未實作搬移時產生資料保留語意不一致。

### 執行期間就不落地

對話資料在**寫入當下**就走向該 Project 的 RAM disk，而不是先寫進 `dataDir` 再靠清理補救。
歸屬編碼在 ID 裡：隔離對話的 Session ID 為 `session_v<projectHex>_<random>`，Run ID 沿用同一個
代碼。因為對話建立後不能換 Project（`Service.validateEphemeralSessionMove`），這個代碼永遠成立，
路徑解析只需要字串處理，不必查詢狀態，也沒有需要失效的快取。

建立 Session 的 ID factory 使用呼叫端 context 查詢 Project；查詢失敗直接中止，不得以一般
Session ID 降級寫入 `dataDir`。隔離 ID 找不到 RAM disk 時，即使尚未注入根目錄解析器，
也必須拒絕存取。Sandbox 路徑大小寫對齊只接受檔案系統確認存在且指向同一項目的別名，
不把不存在的拼法猜成另一個檔案。

| 資料 | 作法 | 解析依據 |
| --- | --- | --- |
| Session／transcript | 目錄建在 RAM disk 上 | Session ID |
| 計畫 | 同上，`<disk>/store/plans` | Session ID |
| 附件 | 同上，Session 目錄底下 | Session ID |
| Run 事件 | `<disk>/store/runs/events` | Run ID |
| Run 紀錄（`runs.json`、`runs-journal.jsonl`） | 只留在記憶體，不寫入檔案 | `Run.SessionID` |
| 通知（`notifications.json`） | 只留在記憶體，不寫入檔案 | `Notification.SessionID` |
| 回憶（`memories.json`） | 只留在記憶體，不寫入檔案 | `Memory.SourceSessionID` |

前四項各自有獨立路徑，所以按根目錄分流（`filestore.ProjectRoots`）。後兩項是**單一檔案存放全部
紀錄**、每次寫入整份重寫，沒有可分流的路徑，因此改在寫入時濾掉——記憶體中仍然完整，本次執行
期間的顯示、查詢與已讀狀態都不受影響，程序結束就消失，與 RAM disk 上的對話語意一致。

回憶另有一項前提：隔離對話一律使用專案專屬 scope（`memory.ScopeForSessionWithSpace`），
且不接受 session metadata 的 `memory_scope` 覆寫。去重與取代邏輯只在同一個 scope 內生效，
共用 scope 時一筆即將消失的記憶會就地改寫、或標記取代掉持久記憶——寫入時過濾反而會把
一般對話記住的東西一起帶走。分開 scope 之後，過濾只會動到本來就要消失的那些。

磁碟不在時**擋下，不退回硬碟**。ID 宣告自己屬於某個隔離專案、卻找不到對應的 RAM disk 時，
根目錄解析回傳 `ErrNotFound`（`filestore.resolveVolatileRoot`），讀寫一律失敗。退回 `dataDir`
會讓對話靜靜落在硬碟上，沒有任何錯誤訊息——磁碟不在，就當那份資料不存在。為了不讓
「磁碟剛好沒掛」擋住使用者開新對話，`Service.CreateSession` 會先 `Prepare`（與 `StartRun` 相同），
真的掛不起來才回錯誤。`SessionRepository.PurgeVolatileResidue` 負責清掉舊版本退回 `dataDir` 時
留下的殘留——那些目錄現在 List 看不到。

`runs.json` 與 `notifications.json` 的保留上限**揮發與持久分兩組各自計算**。混在一起算的話，
根本不會落地的紀錄會把該落地的擠出檔案，使用者在隔離專案跑得越多，一般專案的歷史消失得
越快，而且完全看不出原因。

RAM disk 分成 `workspace` 與 `store` 兩層：Sandbox 只拿到 `workspace`，上述後端資料全部放在
`store`，Agent 因此讀不到自己的 transcript 與計畫。磁碟未掛載（重開機後必然如此）時解析回到預設
根，該對話自然變成「找不到」——這正是揮發語意要的結果。

`purgeEphemeralProjectSessions` 保留一輪作為升級路徑，清掉舊版留在 `dataDir` 的殘留，下一版移除。

## 程序拓樸

```text
HTTP Client ─────────────────────────→ server :8787 ─→ Provider
Browser ─→ desktop :8790 ───────────→ server :8787 ─→ MCP Server
                    │                         │
                    │                         └─→ NetPassClient（選用的對外通道）
                    └─ 僅管理自己啟動的 backend child
```

`desktop` 不會停止或重啟已存在的外部後端。桌面 reverse proxy 會在 server 設有 Bearer token
時代為加入，不將 token 暴露給 Browser JavaScript。NetPass 只轉送 backend port，不轉送 desktop
UI；它是獨立、選用的 Runtime，啟動前必須由使用者明確接受公開網路風險。桌面自行啟動的
backend child 以標準輸入與桌面程式相連：桌面程式關閉它就代表要求停止，當機時系統也會自動關閉，child 收到後立即正常收尾，
不留下孤兒後端，也不必每秒檢查父程序。Windows 沒有可用的中斷訊號，同樣由此通知，不再等到逾時後強制結束。連線無法建立時，
退回每秒檢查父程序 PID。

macOS 原生視窗啟動時就安裝狀態列項目，提供顯示主視窗、隱藏主視窗與結束程式。對話進行中按下
關閉會詢問是否隱藏 UI 並讓後端 Run 繼續；對話進行中會向 macOS 宣告工作狀態，避免視窗隱藏時被 App Nap
降速，但不阻止電腦閒置後睡眠；狀態列項目與 Dock reopen 都能恢復同一個視窗。若使用者
再次啟動程式而本機 desktop port 已被既有 NR-Intern 使用，新程序會先驗證 identity endpoint，再
要求既有程序顯示 UI，不會啟動第二套後端。這項原生狀態列生命週期目前只在 macOS 實作。

畫面擷取是 desktop-local 能力，不屬於對外後端 API。macOS adapter 只啟動 Apple 的
`Screenshot.app`，由系統完成互動式區域選取並寫入剪貼簿；desktop bridge 監看剪貼簿中的 PNG，
再交給 WebView 內的 Canvas 標註編輯器。這條路徑不讓 NR-Intern 直接讀取整個顯示器，也不公開
桌面擷取端點到 NetPass 反向代理。Windows adapter 則啟動系統剪取 URI；兩個平台最後都以系統
剪貼簿作為圖像交接邊界。編輯器的方框、直線與文字操作只存在前端記憶體，使用者按複製或關閉
後才輸出合成 PNG。


### 上游 Context 容量拒收與小視窗恢復

OpenAI-compatible HTTP 400／413 明確回報 context 容量時，Adapter 會依模型保存實際較小限制，
僅存於 Provider 實例，不改寫本機設定；重建 Provider 後重新探測。Harness 在尚未送出任何
文字、思考或工具 delta、且未取消時，每個模型最多重建請求一次，仍受原 Run 預算約束，不重做既有工具。
已輸出內容、未知容量或再次拒收時不自動重送。
容量早就知道卻仍被拒收，代表估算偏低：重送前一律先壓縮，否則會送出相同的內容再失敗一次。

16K 以下視窗使用精簡的 Harness 流程提示；原始系統指令、使用者需求、Host／權限約束、
工具契約與計畫均保留。歷史透過既有 ContextManager 依新預算整理；固定約束仍放不下時
明確失敗，需調大上游模型的實際 Context 容量或縮小工具範圍，不能只調高本機宣告值。
未明確設定的輸出保留額為 4096 與視窗四分之一的較小值；明確設定及 Provider 的
MaxOutputTokens 仍受尊重。文字工具協定的 schema 已在 ToolPrompt 內，不重複加入預算估算。


### 原生工具參數不完整的收尾

Chat 串流與 JSON 回覆先判斷 `finish_reason=length`，不解析或派送該批工具，
讓 Harness 使用既有的有界截斷恢復流程。Responses 的 `response.incomplete` 若原因是 `max_output_tokens`，
同樣視為輸出截斷並保留文字與用量；其他原因（例如 `content_filter`）仍是錯誤。若上游宣告完成、但原生工具參數 JSON
仍回報 EOF／unexpected EOF，Chat、Responses 與 Claude 轉接層回傳 `tool_arguments_incomplete`，
保留文字與用量、清空整批工具及 continuation，不推測實際截斷原因。
同一段工作未取得新進展時，Harness 最多要求重新產生一次較小且完整的操作；不得補括號、續接半截 JSON，
也不得先執行批次中已完整的工具。再次失敗時明確收尾；其他 JSON 語法錯誤仍直接回報。


### 小模型依既有計畫分段執行

計畫 Context 以註記保留計畫索引、目標、各步驟狀態及目前步驟的完整描述與驗證條件，只重送有變動的部分，
不重複傳送所有步驟的詳細內容；完整計畫仍保留在原儲存庫，可透過 plan_get 取得。
Session 的計畫鎖定／多份計畫選取規則不變。模型每輪應只執行目前步驟的一個小型操作，
遵循既有 in_progress → verifying → completed 與證據核對，再依 current_step_id 前進。
這是使用既有計畫狀態的執行指示，並非新增可判讀任意工具是否符合步驟語意的驗證器。

狀態更新不必單獨佔一輪：in_progress 可與該步驟的工作同輪，verifying 可與驗證工具同輪，上一步的 completed 可與下一步的
in_progress 同輪。completed 若排在同一輪的工作工具之後，且沒有以 `evidence_tool_call_ids` 引用先前輪次的結果，Harness 不派送它，
也不派送排在它後面的呼叫，因為模型送出時還沒有看到查證結果。小視窗與分段產出時，每輪仍只接受一個操作。
固定指示另要求彼此獨立的讀取與查詢在同一輪提出，連續的唯讀呼叫會平行執行。

有進行中計畫、小 Context 或本 Run 曾截斷時，持續提供有界檔案產出策略：每次 content／new_text
以 1000 字元為初始分段目標，先建立帶唯一插入標記的骨架，再使用 file_edit 精確替換，完成後移除標記與驗證。
小視窗累計兩次工作工具操作（含同批呼叫）後，下一輪進入規劃。若既有結果已滿足需求，可直接回答。

規劃輪有兩種送法。上游能重用開頭時（回報過快取命中，或是本機、區網的推論伺服器），沿用上一輪的提示與工具目錄，只在最後以
註記附上規劃指示；目錄仍列出全部工具，但 Harness 只派送 `plan_create`、`plan_get` 與 `plan_step_update`，其他呼叫一律退回，
不執行也不計入停滯。模型仍呼叫其他工具時，同一段對話改用專用的規劃請求，不再嘗試，重新啟動後沿用這個判斷；換了模型則重新
判斷。上游不能重用開頭、必須先建立計畫、重複操作防護已介入，或使用文字工具協定時，直接使用專用請求：只列計畫工具，相容 Chat
上游以文字傳送計畫契約，避免套用新目錄的生成文法時失敗。

工具輸出截斷，或模型在規劃輪要求使用未開放的工具時，Harness 會要求先建立或選取計畫。文字規劃保留已執行的工具結果，略去過期的呼叫範例。規劃輸出截斷，或必要規劃回合仍只回覆文字時，若沒有進行中的計畫且尚未嘗試建立，Harness 會透過原有權限與預算控管的 `plan_create` 建立兩個步驟：先產出並查證最小成果，再逐段補齊並驗收。每一步須引用驗證階段的工具證據或取得使用者明確確認；備援計畫未完成時，一般文字不能將 Run 標為成功。

小視窗或截斷恢復期間，模型依目前步驟狀態決定下一個操作，每輪只派送一個。成功建立、更新同一計畫的歷史工具結果在送給模型時縮為 ID 與狀態，工具配對、失敗訊息與儲存的完整紀錄照常保留。成功操作的呼叫 ID 與工具提供的路徑、雜湊會記入目前步驟，供壓縮後繼續。分段中仍遇截斷時把生成目標減半，最低 128 字元。完整的單筆寫入或編輯依檔案工具的位元組上限、版本條件與權限派送。含有檔案寫入或編輯的多呼叫批次仍整批退回。成功寫入或驗證後可再次處理截斷，純工具搜尋不會重置重試次數。
計畫無進展時，不能沿用模型宣稱完成的文字，改為明確告知計畫尚未完成與可續作位置。

Chat 相容請求會傳送明確設定的 max_output_tokens 為 max_tokens；未設定則省略，不把模型
目錄中的最大能力直接當作輸出要求。這不會擴大上游實際 Context 容量。
