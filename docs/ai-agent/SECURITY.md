# 安全與權限邊界

## 網路邊界

- `listen_address` 是 loopback 時可不設 token；監聽非 loopback 位址時，啟動設定必須提供 `api_token`，否則後端拒絕啟動。
- 除 `/healthz`、`/readyz` 與 CORS preflight 外，設定 token 後所有 API（包含 diagnostics、OpenAPI 與 SSE）都需要 Bearer token。
- 未設定 `allowed_origins` 時只允許 loopback Browser origin；跨來源白名單不等同認證。若使用萬用 Origin，必須同時設定 API token。
- HTTP request body 有大小上限、JSON 拒絕未知欄位與多個根值；request ID 只接受長度不超過 128 的安全字元。
- 回應加入 `nosniff`、`no-referrer` 與禁止 frame 的安全標頭。
- 桌面 listener 的 `/backend/` 代理與 `/desktop/api/` 共用控制 cookie 驗證，不能因代理持有
  後端 Bearer 而匿名代送。所有桌面請求先驗證 loopback Host、同源 Origin 與 Fetch Metadata；
  只有主頁導航可取得控制 cookie，其他 API 不會核發。`/desktop/identity` 與原生喚回入口
  保留免 cookie 相容行為，但仍受來源檢查。此邊界防範瀏覽器跨站／DNS rebinding，不隔離
  同一使用者權限下的惡意本機程序。
- 伺服器內部錯誤只對 Client 回傳通用訊息與 request ID；詳細原因寫入後端紀錄，避免暴露檔案路徑或內部狀態。

後端有四類對外連線，信任來源不同，不能共用同一套假設：

- Provider endpoint 只來自後端管理設定；模型無法自行新增或改寫 endpoint。API Key 與 OAuth Token
  不會進入 Prompt、診斷回應或 Browser JavaScript。
- 遠端 MCP endpoint 也只由管理者設定，但目前只驗證 http／https URL，**不套用**
  `http_fetch` 的私有網段阻擋。這是刻意允許連接內部 MCP Server 的管理能力，因此能修改 MCP
  設定的 Client 與後端管理員同等受信任。
- `http_fetch` 是唯一可由模型自行決定任意目標網址的內建工具，套用下列額外限制。
- NetPassClient 是選用的對外通道，會把 backend API port 暴露到公共網路；它不公開 desktop UI，
  但也不會代替後端 Bearer 認證。

`http_fetch` 的限制如下：

- 工具必須同時通過 allowlist、elevated permission profile、適用的 Approval 政策，以及 `ServiceSettings.http_fetch.enabled` 開關；管理介面關閉後工具立即從模型的工具清單消失，不需重啟後端。
- 私有網段預設允許：`allow_private_networks` 預設為 `true`，因此 localhost、loopback、RFC1918、link-local（含 `169.254.169.254` 這類雲端 metadata 位址）、CGNAT 與 multicast 都可連線；設為 `false` 時全部拒絕。判斷在 Dial 階段執行，因此 DNS 重新綁定與轉址無法繞過。若不需要存取私有服務，建議由管理介面關閉此開關。
- 設定更新會一起替換 HTTP 政策與 Transport，並關閉舊閒置連線；新請求不能透過既有
  keep-alive 連線繞過撤銷。更新前已派送的請求不回溯取消，仍受原逾時與 context 約束。
- 不使用系統 Proxy 設定，避免實際連線目標與網址主機不一致而讓上述檢查失效。可另外以 `http_fetch.allowed_hosts` 限制成白名單，`blocked_hosts` 一律優先拒絕。
- 只允許 http／https 與 GET、HEAD、POST；`Host`、`Content-Length`、`Connection` 等由 Transport 管理的 header 不可覆寫，帶換行的 header 值直接丟棄。回應大小、逾時與轉址次數都有上限，非文字內容不會送進上下文。
- Approval 對話框會顯示 `url`、`method`、`headers` 與 `body`，讓使用者在送出前確認實際會離開本機的內容。

ChatGPT／Codex OAuth 使用 authorization-code + PKCE，callback server 只監聽 loopback 且只在驗證期間
存在。access token、refresh token 與 verifier 不透過管理 API 回傳；狀態 API 只提供連線狀態與可顯示
的帳號資訊。

帳號檔匯入必須由使用者先選檔，再於 DLG 明確選擇帳號；沒有預設路徑或自動掃描。
瀏覽器只將選取的 File 傳送至既有管理 API，後端解析後只回傳帳號摘要，不回傳憑證。
列表解析不寫入磁碟；取消後 UI 釋放檔案參照與列表。確認匯入才將選取項目寫入權限為 `0600`
的 Token 儲存，不修改來源檔案。上傳限制為 8 MiB／1000 筆，錯誤訊息不引用檔案原文。
上傳檔案含敏感憑證；若 Console 連接遠端後端，憑證會傳到該後端，須使用受信任的安全連線。
Token 的本機結構與到期時間檢查不等於上游驗證；來源帳號的 refresh token 可能輪替，來源檔不會同步更新。

NetPass 連線前必須保存自己的 API Key 並明確接受使用政策；這只保護 NetPass 通道的建立，不保護
通道後方的 HTTP API。啟動前必須另外設定後端 `api_token`，並將公開網址與該 Token 視為同等敏感。
目前 NetPass 啟動流程不會強制檢查 `api_token` 是否存在，因此這項部署檢查由操作人員負責。

桌面 Console 只允許監聽 loopback。桌面控制 API 使用 HttpOnly、SameSite=Strict cookie；Browser 不會取得後端 Bearer token，reverse proxy 只在送往後端時加入。`/.well-known/nr-intern-desktop` 與 `/desktop/restore` 只用於本機第二次啟動時辨識並恢復既有視窗，未暴露到 NetPass 通道。

## Workspace、Session 與 Run

- Workspace 是管理與 Provider 預設值的邊界；不是後端全域切換狀態。每個 Browser 分頁可獨立選取 Workspace。
- Project 必須屬於 Workspace；Session 的 `workspace_id` 與 `project_id` 必須一致。
- 啟動時會檢查已持久化的 Workspace／Project／Session 關聯與 Provider 引用；資料不一致時 fail fast，不在背景靜默搬移或改寫。
- Workspace／Project 只允許在沒有子項目時刪除，不做隱含級聯刪除。
- Session 有 queued/running/paused/waiting_approval Run 時，僅允許更新非空的模型名稱與有效的 Thinking 程度（可合併），且 Run 必須使用相同 Provider；於下一回合邊界生效。Provider、工具權限、workspace path、其他欄位及刪除操作仍受限制，混合更新不會部分套用。
- Session 的工具沙箱根目錄由後端在建立 Session 時寫入，request 帶入的 `metadata.workspace_root` 會被覆寫。
- 職務說明（Workspace／Project 的 `instructions`）由後端依 Session 所屬層級注入提示；`StartRun` 會先移除呼叫端自帶的 `metadata.instructions`，避免 Client 直接對提示注入內容。單一層級上限 8000 字。
- 專案說明檔（`AGENTS.md`／`CLAUDE.md`）只從 Project 或排程的 `sandbox_roots` 根層讀取，透過 `os.Root` 開檔，指向目錄外的
  symlink 會被拒絕。內容以 `user` 角色的註記提供，標明優先順序低於系統指示、職務說明與使用者要求，且不能改變權限；
  權限、核准與沙箱仍由程式檢查，不依賴模型遵守。檔案內容仍可能影響模型的判斷，處理來源不明的專案時應關閉 `project_documents`。
- 專案技能（`.agents/skills`、`.claude/skills` 中的 `SKILL.md`）適用相同的限制與開關。清單只含位置、名稱與描述，名稱含控制字元的
  目錄不列出；全文由模型自行讀取。技能宣告的 `allowed-tools` 不採用，附帶的腳本仍須經過沙箱與核准。
- 圖片輸入（`image_input`，預設開啟）會把使用者附加的圖片、`file_read` 讀取的圖片檔與 MCP 工具回傳的圖片送給目前選用的
  Provider，並在之後每一步隨歷史重送；圖片不適合離開本機時應關閉，或改用本機模型。送出的複本存在
  `sessions/<session_id>/images`，位於工具沙箱之外，刪除對話時一併移除，並包含在完整備份內。帶有 EXIF 或 XMP 的 JPEG
  （通常是相機照片，可能含拍攝地點）會重新編碼，不送出這些資料；尺寸合適的 PNG 沿用原檔，內嵌的文字資訊仍會保留。
  圖片中的文字與其他工具結果一樣屬於不可信任的內容。
- PDF 直接輸入（`pdf_input`，預設關閉）會把使用者附加的 PDF 原檔，以及 `document_read` 讀到、沒有文字層的頁面送給目前選用的
  Provider，並隨歷史重送。原檔的中繼資料、註解與隱藏內容會一併送出。複本的位置、刪除與備份方式與圖片相同。
- 檔案還原（`file_history`，預設開啟）會把工具改動前的檔案內容複製到 `sessions/<session_id>/file-history`，敏感程度與原檔相同。
  目錄權限 `0700`、檔案 `0600`，位於工具沙箱之外，刪除對話時一併移除，不包含在備份內；記憶體隔離專案只存在 RAM disk。
  工具刪改敏感資料後，原本的內容仍會留在這裡，直到對話刪除或超過容量上限；不希望保留時應關閉。還原只限對話目前的工作目錄，
  經由 `os.Root` 操作，路徑中途被換成連結也不會寫到目錄外；模型沒有可以觸發還原的工具。
- 子任務（`subtasks`，預設關閉）只能使用唯讀工具，以主要對話的工作目錄與權限執行，不能改檔案、執行命令或詢問使用者。唯讀 MCP 工具
  須先對該 Server 開啟 `trust_annotations`。子任務讀到的內容同樣會送給目前選用的模型，但只保留在記憶體；
  寫入對話紀錄的只有結論、用量，以及查過的檔案路徑或搜尋文字。
- 圖片在解碼之前先檢查宣告的尺寸（最多 5,000 萬像素、單邊 65,535），避免很小的檔案耗盡記憶體；附件讀取不跟隨指向目錄外的連結。

## 工具沙箱範圍

工具能觸及的檔案系統範圍**不侷限於 Session 目錄**，而是由 Session 所屬 Project 的
`sandbox_roots` 決定：

- Project 沒有設定 `sandbox_roots` 時，沙箱是該 Session 專屬的 `sessions/<id>/workspace/` 目錄。
- Project 設定了 `sandbox_roots` 時，沙箱是那些目錄；工具可以讀寫其中任何路徑。

`sandbox_roots` 是**後端根據 Project 實體產生的保留欄位**，呼叫端無法自行擴權。
`metadata.sandbox_roots` 在三處被剝除：建立 Session（`application.Service.CreateSession`）、
建立 Run（`StartRun`，剝除後才從 Project 填入）、以及持久化層（`filestore.SessionRepository.Create`）。

Project 的 `sandbox_roots` 可以經由 `POST /api/v1/projects` 與 `PATCH /api/v1/projects/{id}` 設定，
並在寫入前驗證：必須是絕對路徑、解析 symlink 後必須存在且為目錄、不得是檔案系統根目錄、
重複值會去除。儲存的是解析後的實體路徑，與 `ResolvePath` 的比較形式一致。

多根沙箱下，相對路徑以第一個根目錄為基準；絕對路徑必須落在任一根之內，
否則回報 `path is outside the project sandbox`。每個根各自套用單根的逃逸檢查
（解析最深既有父路徑與 symlink），多根不會放寬單根的限制。

範圍比對是字串比對（`filepath.Rel`），因此對兩種情況會有**假警報**：呼叫端給的
大小寫與磁碟不同（macOS 的 APFS 預設不分大小寫，`EvalSymlinks` 會成功但原樣保留
呼叫端的大小寫），或路徑位於 symlink 之後而沙箱根已被解析過。兩者都是「真的在
沙箱裡卻被判定逃逸」——實際踩過：沙箱根是 `FastChIME`、工具要求 `FastCHIME`，
檔案打得開卻拿不到內容。因此比對失敗時會先把候選路徑解析並對齊成磁碟上的真實
大小寫（`alignPathCase`）再比一次。

**這不會放寬檢查**：重比仍然用 `Within`，真正的逃逸照樣擋下；在分大小寫的檔案
系統上逐層只會找到完全相同的名稱，結果與修改前一致。對齊只在第一次比對失敗時
執行——每一層都要讀一次目錄，放在正常路徑上太貴。忽略大小寫後仍不在根目錄內的路徑
不可能因對齊而落入沙箱，直接拒絕，不再列出目錄。

多根沙箱的失敗**要回報真正的原因**。`ResolvePathInRoots` 過去把所有失敗都換成
「不在沙箱內」，包括「檔案不存在」。實測後果：Agent 拿到錯的原因，就一再改寫路徑的
大小寫與前綴去修正一個根本不存在的問題，每次工具呼叫都要先失敗一輪。現在只有
「超出範圍」才靜默換下一個根重試，其餘原因原樣回傳。這不影響邊界本身——
真正在所有根之外時仍然回報 `path is outside the project sandbox`。

排程（Schedule）保存自己的 `sandbox_roots`，套用與 Project 完全相同的寫入前驗證。排程建立的
Session 不屬於任何 Project，沙箱只來自該排程；路徑經 `RunInput.SandboxRoots` 這個 `json:"-"`
的後端專用欄位傳入，HTTP 呼叫端無法自行帶入或擴權。後端重新啟動時，儲存的沙箱目錄若已不存在，
該排程會被停用並記錄原因，而不是讓後端起不來。

**這代表在單一共用 Bearer token 的信任模型下，任何通過驗證的 Client 都能建立
指向機器上任意既有目錄的 Project，並讓 Agent 在其中讀寫。** 這是刻意的設計
（使用者要指定 Agent 的工作目錄），但也表示 token 的保護範圍等同於這些目錄的存取權。
需要更窄的邊界時，用作業系統帳號權限限制後端程序本身能觸及的範圍。
- 同一 Session 的 Run 經 single-writer gate 序列化，不同 Session 可並行。

### Run 異常恢復與控制

- 後端重啟時，原本 queued、running、paused 或 waiting approval 的 Run 會標記為 `failed`，錯誤碼為
  `server_restarted` 且可重試；不會假裝恢復未完成的 Provider 或工具副作用。原 Run 保留，重試
  必須建立新的 Run 並以 `metadata.retry_of` 追溯來源。
- pause 只在安全回合邊界生效，不能用來強制切斷已送出的 Provider request；waiting approval
  Run 必須先完成核准流程或取消。pause／resume／terminal transition 共用狀態與事件序列化，
  避免舊快照覆蓋較新的 terminal 狀態。
- 啟用通知中心時只保存工作狀態摘要，不保存完整 prompt、工具參數或工具輸出；去重鍵避免重播
  事件造成重複通知。通知資料仍屬使用者資料，應依一般執行資料的生命週期保護；關閉通知中心
  時不建立新的通知，既有資料保留。

### 續接狀態範圍

- 續接狀態只保存在對話紀錄，不寫入事件檔與 Run 紀錄。
- 刪除對話時，`runs.json` 與 `runs-journal.jsonl` 裡的提問與回覆一併移除；異動檔無法清除時回報錯誤，可再次刪除以重試。
- 對話紀錄中的 `continuation.scope` 由 `data_dir/provider-state.key`（隨機 32 bytes，權限 0600）對端點與憑證
  計算 HMAC-SHA256 並截短，不能用來還原或比對 API key。金鑰遺失或損毀時會重新建立，只影響舊思考區塊的回送。
- 各對話目錄的 `prompt-state.json`（權限 0600）保存附加在對話中的註記，可能包含計畫、附件清單與回憶到的記憶，敏感程度與
  transcript 相同，刪除對話時一併移除；隔離專案不寫入，也不包含在安全備份裡。

### 診斷與安全備份

- Diagnostics export 會移除 DataDir、API token 與其他憑證欄位，且不輸出對話全文；正常的管理
  diagnostics endpoint 仍可能包含管理者排障所需的本機設定，因此只應交給受信任的管理者。
- 安全備份排除 `providers.json`、`provider-oauth-tokens.json`、`mcp-servers.json`、`netpass.json`、
  `provider-state.key` 與供還原檔案使用的 `sessions/*/file-history`，但不是匿名資料包：sessions、transcript、附件、記憶與排程可能含使用者
  個資，Session metadata 也可能包含本機工作目錄資訊。備份檔應存放在受限位置，不應直接上傳
  公開服務或版本庫。
- 備份拒絕根目錄與 `service-settings.json` 的符號連結，以及 FIFO、裝置等特殊檔案；
  目錄內 symlink 不跟隨。掃描／複製可取消，實際資料總量不得超過 512 MiB，項目總數
  含 manifest 不超過 100,000；錯誤不回傳部分備份。這些限制也適用還原前的救援備份。
  備份仍需在受信任的本機檔案環境執行；開檔身分檢查不是惡意並行替換的完整隔離措施。
- 還原只允許固定資料目錄白名單，拒絕不安全路徑、符號連結、重複項目、錯誤根型別、超過
  100,000 項或 512 MiB 的解壓內容。先完整驗證並存入 staging，運行中的資料不變；下次啟動
  在 repository／背景工作建立前保存 pre-restore backup 並套用交易，中斷時回滾並停止啟動。
  備份內的根目錄整體替換，不與舊檔混合；缺少的根目錄不動。pre-restore ZIP 與
  `.restore-stage-*/rollback` 保留舊資料供救援，不自動刪除。這是程序中斷復原，不是跨平台
  斷電原子性保證；還原來源仍須可信，合法格式不代表內容或計畫指令值得信任。
  交易紀錄缺少原始狀態、未知階段或檔案存在狀態矛盾時停止啟動並保留資料，避免回滾
  誤覆蓋。日誌、待還原設定與根節點、救援備份目錄另作型別與符號連結檢查；此檢查
  不保證抵抗本機程序在檢查後惡意替換路徑。
- Permission center 是唯讀資訊頁；它不接受修改 profile、elevated allowlist 或 Approval
  狀態的請求。任何高權限操作仍須同時符合後端 policy 與本次人工核准。

## Provider 與秘密

### 設定包的分享邊界

`GET /api/v1/admin/config-bundle` 與其他管理 API 共用 Bearer 認證，權限等同受信任的管理者。
匯出僅讀取 `data_dir` 四種設定檔與產生的 manifest，不遍歷對話資料，也不讀 OAuth token 檔。
這與安全備份不同：安全備份保留使用者資料；設定包保留 Provider、MCP、NetPass 與服務設定結構。

預設模式下，秘密名稱比對會清除 API Key、token、password 等字串值與字串陣列；
Header／environment／env 物件保留鍵但清空值。數字與布林值不清除，避免誤傷 `max_tokens`
等上限。`manifest.json` 只記錄被遮蔽的欄位名稱，不保存其原值。

`?include_secrets=true` 會改為原樣帶出明文憑證，且**只有這個參數能造成明文外流**——省略、
空白或任何非 `true` 的值一律走遮蔽路徑。這條路存在的理由是：遮蔽之後收到設定包的人得自己補
金鑰，而實際需要設定包的人往往正是不知道金鑰是什麼的那一位。代價由匯出者承擔，因此設計上
把決定權放在按下按鈕的人手裡，而不是預設值：介面要另外勾選、檔名改為
`nr-intern-config-with-secrets.zip`、`manifest.json` 的 `contains_secrets` 標為 `true`，
讓收到檔案的人不必逐一開啟每個 JSON 就知道該不該把它當密碼保管。

**帶憑證的設定包等同一組密碼。** 以安全管道傳遞、用完刪除，不要放進版本庫或群組信件；
配合短期、可撤銷、範圍最小的憑證使用。

### 單一項目匯出

`GET /api/v1/admin/provider-settings/{provider_id}/export` 與
`GET /api/v1/admin/mcp-settings/{mcp_id}/export` 匯出單一項目，遮蔽規則與設定包**完全一致**：
預設清除，只有 `include_secrets=true` 能帶出明文，回應的 `contains_secrets` 據實標示。

這兩個端點直接讀 `data_dir` 的設定檔，而不是走管理 API 的記憶體檢視——後者是脫敏過的，
金鑰不在裡面。因此它們與其他管理 API 一樣屬於受信任管理者權限，不可交給一般使用者。

匯出檔名由 id 產生，只保留英數與 `-`／`_`，其餘一律換成 `-`：id 由使用者自訂，直接放進
`Content-Disposition` 會讓引號或換行破壞整個標頭。

**設定包不是匿名資料包，也不是任意文字的秘密掃描器。** URL 中的 userinfo／query、帳號、
本機絕對路徑、command／args、非標準名稱的文字欄位都可能保留。金鑰應使用專用秘密欄位，
不要嵌入 URL 或命令列；匯出檔僅供受信任管理者參考，分享前仍須人工檢查，不應直接公開。
目前沒有設定包專用匯入流程，不能當成完整備份還原。

### 憑證管理

- Provider adapter 只由後端設定註冊，模型不能新增 endpoint。Workspace 只能引用已註冊 Provider ID。
- Workspace 保存自己的 `provider_ids` 集合與其中一個 `default_provider_id`，用來提供新對話及未指定 override 時的預設值；Session／Run override 可選擇任一全域已啟用 Provider。仍被 Workspace 或 Session 引用的 Provider 不可停用或刪除。
- Provider 管理 API 只以 `has_api_key`／`has_oauth_token` 表示憑證狀態；Diagnostics 只回傳 endpoint、協定、預設模型、串流能力與是否已設定憑證，不回傳 API Key、額外 header、access token 或 refresh token。
- OpenAI-compatible API Key、ChatGPT／Codex OAuth Token、MCP Bearer Token／headers／environment 與 NetPass Key 都應只存在環境變數或權限受限的設定檔；不要把真實秘密提交到版本控制。
- Provider 與 MCP 的完整集合更新使用「省略即保留」語意，避免管理頁讀不到明文後又以空值覆寫；清除必須使用各欄位定義的明確空值或 `clear_*` 操作。

## 權限 profile 與信任模型

後端目前只有單一共用 Bearer token，沒有呼叫端身分。因此**任何通過 token 驗證的 Client 都是同等信任的**，
Session 的 permission profile 不能被當成對抗 API 呼叫端的防線，只能是後端自己設定的邊界。

`permissions` 設定區塊是唯一決定 profile 的地方：

- `default_profile`：未指定時套用的 profile。
- `elevated_profiles`：後端承認為 elevated 的 profile 名稱。**空集合代表沒有任何 profile 能使用高權限工具**（fail closed）。
- `allow_client_choice`：API request 是否可以指定 `permission_profile`，預設 `false`。

`allow_client_choice=false` 時，`POST /sessions` 或 `PATCH /sessions/{id}` 只要帶入非預設的
`permission_profile` 就會得到 400，而不是靜默忽略——「要求提權但沒有生效」必須是可見的錯誤。
需要在本機取得完整權限時，正確做法是把 `default_profile` 設成 `elevated_profiles` 之一
（等於宣告整個後端受信任），或明確開啟 `allow_client_choice`；兩者都是後端設定寫出來的決定。

`allow_elevated_tools=false` 一律優先，任何 profile 都拿不到高權限工具。

## 內建與 MCP 工具

- 原生工具必須同時通過後端 allowlist 與 Session permission profile；profile 本身由上述後端策略指派。MCP 則使用下述獨立的 Server、契約與 Approval 邊界。
- 精簡工具集已包含文件建立與轉換；進入目錄或被 `find_tools` 找到不代表核准，仍須通過原有
  Sandbox、elevated policy、輸入大小與 Approval 檢查。Schema 導向參數正規化只處理型別／格式，
  不授予額外工具或路徑權限；MCP 參數與結果仍視為外部不受信任資料。
- 寫檔、Shell 與 SSH 是 elevated tools；還需要 `allow_elevated_tools=true`。
- elevated tool 在實際執行前還要經過 Approval 判斷；除下述唯讀、受限隔離工作區或有效 Session 永久核准外，須逐次人工確認。permission profile 是資格邊界，不等於已核准具體參數的副作用。
- Approval decision 必須攜帶目前 `approval_id`；後端拒絕過期或不相符的決策，避免舊 UI 操作誤套到下一個工具呼叫。
- Session 永久核准只能在有效 pending approval 上以 `approve + permanent` 開啟，不能透過一般 Session PATCH 提權；拒絕、過期 approval 或其他 Session 都不會繼承。
- Approval 對外參數會移除 `content`、`old_text`、`new_text`、`patch` 等本文欄位，只顯示路徑、操作模式與前置條件等判斷副作用所需資料。
- 檔案工具會解析最深既有父路徑與 symlink，限制在目前 Session 的沙箱根目錄集合內（見上節「工具沙箱範圍」）。
- 文件工具同樣受 Sandbox 限制，並限制來源檔案、範本、結構化輸入、輸出文件、PDF 操作頁數／總量、渲染頁數／大小與 Open XML 解壓項目大小；不執行 PDF、DOCX、XLSX、PPTX 中的巨集、外部關聯或嵌入物件。`document_create`、`document_edit`、`document_convert`、`pdf_pages`、`document_render` 屬於 elevated tools；編輯與轉換必須另存新檔。模型指定的 TTF 必須位於 Sandbox；自動字型探索只讀固定的應用程式與作業系統字型目錄，回傳結果不揭露絕對路徑。LibreOffice／Poppler 只從固定環境變數、PATH、封裝資源與標準安裝位置探索，不接受工具參數指定任意 executable，且子程序只繼承 PATH、HOME、暫存目錄、語系與必要的作業系統環境，不繼承 Provider API key 或後端 token。Approval 對外參數會隱藏 blocks、sheets、slides、replacements、cell_updates、annotations、sources 與 pages 的實際本文。
- `http_fetch` 是唯一可由模型自行指定任意 URL 的內建工具，邊界見上節「網路邊界」；關閉後不會出現在模型的工具清單。
- 原生工具受 elevated profile 控制；MCP 工具依 Server 啟用狀態、契約與人工 Approval 控制，不宣稱受同一個本機檔案沙箱保護。
- **唯讀工具可免逐次 Approval，但不是無條件豁免。** MCP 工具只有在管理者信任 `readOnlyHint` 時才算唯讀。豁免紀錄為 `run.approval_skipped`，`reason=read_only_or_isolated_workspace`。
- **記憶體隔離專案的對話在執行期間就不落地。** transcript、計畫、附件與 Run 事件在寫入當下即
  指向該 Project 的 RAM disk；`runs.json`（含異動檔 `runs-journal.jsonl`）與 `notifications.json` 是單一檔案無法分流，改為只留在
  記憶體、不寫入。歸屬編碼在 Session／Run ID 裡，磁碟未掛載時該對話即視為不存在。
  磁碟不在時解析回傳 `ErrNotFound`、讀寫一律失敗，不會退回 `dataDir`。
  模型主動寫入回憶空間（`memory_remember`）的內容同樣不落地，且隔離對話一律使用專案專屬
  記憶 scope、不接受 `memory_scope` 覆寫——共用 scope 會讓一筆隨程序結束消失的記憶就地改寫或
  取代掉持久記憶。
  **邊界**：`shell_exec` 啟動的是真實子行程，仍可寫到 RAM disk 以外的路徑；管理者透過記憶 API
  直接寫入該專案 scope 的內容（非對話產生、無來源 Session）仍會持久化。作業系統的分頁檔、
  當機傾印與外部備份也不在本功能的控制範圍內。
- **用量上限重置會消耗帳號的有限額度且無法還原。** 只由使用者在 Provider 設定按下按鈕觸發，
  前端二次確認、後端不掛任何排程或預先擷取。重送沿用同一個 `Idempotency-Key`，因為連線中斷時
  無法分辨「沒送出」與「送出了但沒收到回應」，換鑰匙會扣掉第二次。額度不足與先前已兌換都以
  正常結果回覆，不當成錯誤重試。
- **RAM 儲存不代表外部副作用已隔離。** 只有單一隔離根目錄且具後端 `workspace-contained`
  能力的工具可免逐次 Approval；Shell、SSH、MCP、外部轉換／渲染與額外持久根目錄不適用。
  `ephemeral_project` 與 `sandbox_roots` 仍是後端保留欄位，不採信 Client 自行宣告。
- **結果未知必須與未派送區分。** 副作用前先保存派送意圖，取消或結果未保存時標為未知；
  同批工具已返回的結果先盡力保存，再發送展示事件；單筆事件或儲存失敗不直接丟棄後續觀察。
  派送前故障及取消時尚未進入群組的呼叫保存 `not_dispatched`；預算耗盡也先保存整批未派送結果，
  再送展示事件。結果 hook 前即確立狀態，不得抹除未派送／未知／確認失敗或等待輸入的事實，
  亦不得撤銷既有錯誤與停止訊號。派送意圖保存後再次檢查取消；無效或空白核准決策不得派送。
  相同未知操作不自動重送，只允許逐次人工核准。`one_time_only=true` 時前後端皆禁止永久授權，
  既有永久授權也不能略過。核准代表接受重複副作用風險，不保證恰好執行一次。
  工具呼叫的 panic 同樣依派送邊界分類，派送後不冒充確定失敗，也不自動解鎖 Shell
  備援階段。異常訊息與日誌不包含原始 panic 值，以免帶出工具參數、結果或憑證。
  核准／問答取消會喚醒等待者；舊等待者不得刪除新請求，已取消 context 不消費排隊決策。
  內建工具在 Runtime 派送前的取消、停用、契約或權限拒絕標記為 `not_dispatched`，不冒充
  工具已執行失敗。既有工具目錄、沙箱、核准與認證規則不變。
  原始稽核恢復要求分頁序號遞增；資料頁不完整時停止，不猜測後續是否有副作用。
  跨回合重用 call ID 或晚到重複成功結果，均不得抹除已保存的未知執行事實。
- Context 不裁掉固定約束，也不將歷史／工具資料合併提升為系統指令；超出可容納範圍即明確停止。
  歷史裁切以完整工具呼叫／結果為單位；摘要輸入的工具參數也受額度約束，原 Provider 的不透明
  狀態不送往摘要路由。拒答或截斷的摘要不作為可用歷史。
- 工具指令整批驗證後才派送；截斷、無效陣列、重複 ID 或後段不可用工具不允許先執行前段。
  同步模型 panic 與終態寫入失敗不得被 `agent.end` 誤報為成功，panic 原值不寫入 Harness 稽核。
- `trust_annotations` **預設開啟**：MCP Server 由管理者自己加入，唯讀查詢逐次核准只會增加不必要的操作負擔。設定檔沒有這個欄位時採預設值；明確設為 `false` 時保存並沿用該決定，不會被預設值蓋掉。對不完全信任的 Server 應主動關閉——關閉後該 Server 的所有工具都逐次核准。
- MCP stdio 子程序只繼承必要 OS 環境以及管理者明確設定的變數；SSE 與 Streamable HTTP 的 Bearer Token、Basic Auth 與 headers 不會顯示於工具定義、Prompt 或管理 API 回應。管理 API 只回傳 `auth_mode`（實際送出的驗證方式），讓使用者能確認憑證有被採用而不必顯示明文。
- MCP 允許重連，但只有 SDK 明確指出派送前已關閉或本機 dial 失敗，才視為未派送；一般錯誤文字不構成安全重送證據。其餘連線錯誤只對宣告 idempotent 的工具重試。
- MCP 追加輸入的 opaque state 只保存在 Runtime 記憶體；模型使用綁定 Session、Server、工具、原參數及契約的單次續接 ID。目錄、核准及派送時再次核對契約，變更後不得沿用舊唯讀或授權快照。
- MCP 資源只在模型呼叫 `resources/read` 時讀取，由該 Server 自行解讀 URI，後端不會依 URI 連線到其他位置；資源內容同樣是外部不受信任資料。
- MCP Server 回傳的工具描述、schema 與內容屬於外部不受信任資料。Harness 可用它來定義及執行工具，但不應把描述文字視為高於使用者要求、權限政策或 Host 指示的系統命令。
- MCP 提示範本由使用者在輸入框選用，內容只放進輸入框，不會自動送出，也不提供給模型的工具目錄。送出前請先檢視：範本同樣是外部不受信任資料。
- 工具執行前後與 Run 結束前的檢查程式（`tool_hooks`）以後端的身分執行，因此只能寫在啟動時指定的設定檔：沒有對應的 HTTP 設定，不從資料目錄、
  設定匯入或專案目錄讀取，`command` 必須是絕對路徑。工具參數經由標準輸入傳遞，不出現在命令列或環境變數；程式只繼承必要 OS 環境，
  逾時、取消或結束時終止整個程序群組。執行前的檢查沒有正常完成時一律不放行；結束前的檢查只能要求繼續處理，不能阻止 Run 結束。檢查通過不等於核准，原有的權限、契約與 Approval 仍然適用；
  它看到的是呼叫參數，無法保證辨識出 Shell 命令的所有等效寫法，不能取代權限設定。
- Shell 子程序只繼承必要 OS 環境，避免無條件洩漏 Provider API key 或後端 token；timeout/cancel 會終止程序樹。
- 背景命令（`background=true`）與一般命令使用相同的核准、環境與工作目錄限制，核准一次即可執行到這次 Run 結束或逾時（預設最長 30 分鐘）。
  Run 結束、取消或後端正常關閉時會終止整個程序群組。自行脫離程序群組的程式，以及後端異常終止時仍在執行的程式，不保證能終止。
- SSH 憑證只存在後端 profile。正式環境應設定 known_hosts 或 SHA-256 host key；`insecure_ignore_host_key` 只供明確接受風險的隔離環境。
- SSH 初始連線最多三次；遠端命令執行中斷線不自動重跑，避免重複副作用。
- `ssh_wait` 預期用於唯讀、冪等命令，但系統無法保證任意 command 唯讀，故標為 `ReadOnly=false`，
  走寫入型授權與重複操作防護；人工核准包含有界輪詢。任何派送後結果未知立即停止輪詢。
  上傳／部署命令不得放入輪詢 command，避免因重試造成重複副作用。
- SSH 取消會關閉該次專屬連線，涵蓋尚在等待 channel-open 的 Session 建立；不只取消命令
  執行。輪詢的取消與逾時分開保存，取消不丟棄最後檢查紀錄；本機取消仍不能證明遠端命令
  沒有執行，已派送卻未確認者維持 `unknown`。
- Shell／SSH／HTTP 在派送後逾時、取消、斷線或無法完整讀取結果時，保存 `execution_state=unknown`，
  不把可能已完成的副作用宣稱為單純失敗。Windows shell 必須先加入 Job 才恢復 suspended 程序；
  管理失敗會要求終止並回報清理狀態，不退回無程序樹管理執行。Windows 行為仍需實機 Smoke 驗證。
- 模型可提供工具驗收證據，或沿用明確標示的 `agent_confirmation`；不得自行填寫
  `user_confirmation` 冒充人工驗收。後者只接受受信任管理 API，並非多使用者身分驗證機制。
- `wait_for` 不執行 Shell 命令，只在 Run context 與最大等待時間內暫停並發出進度；等待完成本身不構成遠端部署成功證據。

Provider 串流的傳輸結束不等於任務完成：Responses 必須有完整的 `response.completed`
事件與 response 物件，單獨 `[DONE]` 不會交付工具呼叫。已送出文字、思考或工具 delta
後不自動重送。舊代理拒絕只依代理模型加保留 ID 識別，先組合分段錯誤再分類；正常回答
引用「過載」不會被當成 Provider 失敗。這不改變登入、Token、核准或工具權限規則。

## 用量與成本資料

- Codex 帳號額度只經 OAuth 授權的唯讀帳號 API 查詢；不讀本機 Codex 對話日誌，不用推論請求
  探測，也不自動兌換重置額度。API 使用既有 Token source 與帳號 ID，不另存憑證。
- 帳號 API 限制請求時間與回應大小且拒絕重新導向；非成功回應只回傳 HTTP 狀態，不外洩可能包含帳號資訊的
  上游錯誤本文。401／403 會清除快照，一般網路或格式錯誤不把舊資料標記為剛更新。

- Run 的 token 用量只採信後端 Provider adapter 回報的 usage；Application 在單一 Run 收尾時
  保存快照，不從可被 Client 修改的事件或 transcript 反推，避免重播造成重複統計。
- `model_prices` 是非秘密的後端設定，但只由設定檔載入，Run request 與模型輸出不能自行提供
  價格。成本目前只接受 USD，沒有對應價格時 API 只回傳 token，不假造金額。
- 快速模式（`fast_mode`）的單價較高，只由使用者在 Provider 設定開啟；匯入的 Provider 設定不會帶入這個選項。是否以快速模式執行
  依上游回報記錄，沒有設定 `fast_multiplier` 時不估算這部分的成本。
- 訊息執行緒（`message_threads`）開啟後，Anthropic 會在記憶體中以加密方式暫存對話內容，最後一次使用後最多一小時刪除，不寫入永久儲存；
  不適用於零資料保留（ZDR）與 HIPAA，有這類要求的組織不可開啟。預設關閉，匯入的 Provider 設定不會帶入這個選項。
  依據：[Message threads](https://platform.claude.com/docs/en/build-with-claude/message-threads)。
- 網路搜尋（`web_search`）開啟後，模型會依對話內容自行決定搜尋的文字，並交由 Anthropic 執行，不經過工具核准；對話含有不宜外流的內容時應關閉。
  搜尋結果是外部資料，可能含有誤導模型的指示；它不會提高工具權限，執行工具仍依原本的核准規則。每一次搜尋另外計費，
  一個回合最多 5 次。預設關閉，匯入的 Provider 設定不會帶入這個選項；沒有設定 `web_search_per_thousand` 時不估算這部分的成本。
- Session 用量依已保存的 Run 快照即時彙總，不落盤到 `session.json`；取消、失敗與重試都保留
  各自的 Run 紀錄。成本估算不代表 Provider 的帳單，仍應以 Provider 官方帳務為準。
- 精簡用量快照以 Run ID 去重，與 Run 狀態在同一檔案原子替換，不隨明細淘汰而刪除；
  刪除 Session 才清除其快照。隔離 Session 的用量不落盤，舊版已淘汰資料無法還原。
  這仍不是不可刪除的帳務或稽核總帳。

## 本機資料

記憶體隔離 Project 的掛載只接受後端驗證為至少 256 MB、且不超過主機實體記憶體 75% 的容量與程式產生的名稱，不把使用者
輸入拼成 Shell 指令。每個 Project 使用獨立 RAM disk，不能以共用根目錄讀取其他隔離專案。
macOS 殘留磁碟、Linux tmpfs 掛載點與 Windows ImDisk 磁碟都必須同時通過固定前綴、專用 JSON
標記、平台種類及建立程序存活檢查才會清理；裝置名稱另做格式限制。正常卸載失敗才嘗試強制卸載。
Windows 找不到 ImDisk 時直接回報相依套件缺失，不以硬碟暫存目錄冒充 RAM disk。ImDisk 的驅動
安裝、提權方式、現代 Windows 與 ARM64 支援仍待實機驗證，因此目前不屬於已驗證的安全保證。

本程序全部 Project 的配置容量總額不得超過實體記憶體 75%。Linux 使用獨立 tmpfs `size`
配額並要求掛載權限（CAP_SYS_ADMIN）；失敗不降級，忙碌時不強制刪除掛載內容。
配額不是實體 RAM 預留或跨程序總額保證，tmpfs 仍可能依主機設定換出至 swap。

Console 的隔離 Session 待送訊息與附件只存記憶體，不寫 IndexedDB；啟動時刪除舊版隔離
outbox 項目且不恢復它們。邏輯刪除不保證清除檔案系統或瀏覽器先前留下的實體區塊／備份。
一般專案在 outbox 不可用時拒絕送出，不把未保存的內容當成可恢復資料；交易例外會 abort，
避免部分刪除／寫入仍被提交。隔離 Session 不受 IndexedDB 是否可用影響。
Project 強制刪除仍須先通過所有 Session 無 active 工作的檢查；不在 Run 收尾時卸載磁碟。
刪除 Session 時一併移除通知及已淘汰 Run 留下的可辨識事件；未知或損壞的事件歸屬不猜測。
執行中的 Run 持有明細保留保護到收尾完成；取消意圖與終態在控制鎖內判斷，晚到的核准／失敗
不能復活 Run。一般事件追加在 Run 暫時讀取失敗時仍沿用既有的診斷容錯並記警告，不宣稱
這是跨程序的資料隔離；終止事件修復則必須重新取得 durable Run，並與 Session 刪除序列化。

`ephemeral=true` 時，Run 的 Project Sandbox 會導向 RAM disk，且 API 不接受同時指定主機
`sandbox_roots`。執行期間 transcript、附件、計畫與 Run 資料仍由既有 Repository 管理；正常關閉
會清除，異常退出則在下次啟動、HTTP Handler 對外服務前補做。Project 設定本身保留，因此重啟後
只留下空的隔離 Project。隔離旗標與容量不提供 PATCH，避免未實作資料搬移前產生錯誤承諾。

啟用 `memory_space` 時，Agent 記憶工具透過 Manager 檢查種類與常見憑證樣式，預設 scope
收斂到 Project，沒有 Project 時退回 Workspace；明確 `memory_scope` 優先。此為檢索範圍
約定，不是多租戶存取控制。本文樣式檢查不涵蓋所有憑證、個資或任意欄位，可重用性也仍由模型
判斷，不能宣稱敏感內容一定不會寫入。詳見 [回憶空間](MEMORY_SPACE.md)。

已認證的記憶管理 API 仍直接使用 Repository，包含手動寫入；它不套用 Agent 的 Manager
准入／去重／scope 淘汰規則，應只提供給同等受信任的管理者。

### 儲存保留與永久移除

目前保留值固定在程式內，沒有設定開關。RunRepository 啟動與 Save 時以 500 筆為整理基準，
從最舊項目起淘汰已結束且未受執行緒保護的 Run；跳過受保護項目後繼續掃描，直到達標或
只剩不可淘汰項目。未終態與正在收尾的 Run 保留，必要時可超過上限；用量快照不隨明細淘汰。
Runtime 啟動後及每 30 分鐘只保留最新 50 筆 Run
與所有未終態 Run 的事件檔；孤兒與較舊事件檔永久刪除。非 active 且 UpdatedAt 早於 30 天前
的記憶也會永久清理，不受回憶空間開關影響。
若仍有 Run 明細但事件已清理，後續 SSE 查詢最多依明細重建終止事件，不恢復已刪除的過程本文。

Session transcript 與精簡用量快照不因上述維護而刪除，但不能從對話文字完整還原 Run metadata
或 SSE 事件序列。升級前應備份，長期稽核需另存匯出；沒有備份的清理資料無法恢復。

上下文字元限制只縮減模型所見的歷史，不會清除持久化 transcript，也不是資料保留／刪除政策。
新 `model request` 日誌只記工具名稱、訊息數與字元數，不記錄提示或參數本文。

Filestore 目錄預設使用 owner/group 受限權限，記憶、Workspace 與 Project snapshot 使用 `0600`。
Provider、OAuth、MCP 與 NetPass 的持久化秘密同樣使用權限限制檔案，且管理 API 只回傳脫敏狀態。
實際保護仍取決於作業系統帳號、父目錄 ACL、備份與磁碟加密。Session transcript、工具結果、
附件與長期記憶可能含敏感內容，應按資料生命週期管理。
