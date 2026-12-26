package domain

import "encoding/json"

// ModelContinuation 只保存 Provider 回傳的不透明推理狀態，不來自工具或使用者參數。
// 與訊息一起保留／壓縮；Scope 限制只能回送原 Provider 設定實例。
type ModelContinuation struct {
	Protocol string `json:"protocol"`
	Scope    string `json:"scope"`
	Model    string `json:"model"`
	// PrefixHash 綁定原始請求前綴；空值不代表可安全重播舊 Claude 狀態。
	PrefixHash string            `json:"prefix_hash,omitempty"`
	Items      []json.RawMessage `json:"items"`
	// ReplyHash 只在 Items 是整則回覆時才有，用來確認訊息的文字與工具呼叫沒有改變。
	ReplyHash string `json:"reply_hash,omitempty"`
	// Repeated 是 Items 中與訊息的文字及工具呼叫重複的位元組，估計上下文時不可重複計算。
	Repeated int `json:"repeated,omitempty"`
}

// WithoutContinuation 用於事件與 Run 結果。續接狀態只有組出下一次請求時需要，並且只從對話紀錄讀取；
// 每一步可達數 KB，附在事件裡會多寫一次檔案，再送到畫面。
func (m Message) WithoutContinuation() Message {
	m.Continuation = nil
	return m
}

func (s *ModelContinuation) Clone() *ModelContinuation {
	if s == nil {
		return nil
	}
	result := *s
	result.Items = make([]json.RawMessage, len(s.Items))
	for i, item := range s.Items {
		result.Items[i] = append(json.RawMessage(nil), item...)
	}
	return &result
}

// Bytes 是續接狀態在訊息本身以外增加的內容。
func (s *ModelContinuation) Bytes() int {
	if s == nil {
		return 0
	}
	count := -s.Repeated
	for _, item := range s.Items {
		count += len(item)
	}
	return max(0, count)
}
