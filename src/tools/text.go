package tools

import "AgenticService/src/internal/textutil"

// AppendLower 供個別工具做不分大小寫的搜尋；結果與 strings.ToLower 相同，寫進呼叫端的緩衝區。
func AppendLower(destination, value []byte) []byte { return textutil.AppendLower(destination, value) }
