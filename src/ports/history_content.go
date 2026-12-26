package ports

import "context"

type omittedContentKey struct{}

// WithOmittedContent 讓儲存層讀取歷史時可以略過這些序號的訊息正文。只供之後一定會以其他文字取代它們的呼叫端
// 使用；儲存層不支援時照常回傳全文，結果相同。
func WithOmittedContent(ctx context.Context, sequences []int64) context.Context {
	if len(sequences) == 0 {
		return ctx
	}
	omitted := make(map[int64]struct{}, len(sequences))
	for _, sequence := range sequences {
		omitted[sequence] = struct{}{}
	}
	return context.WithValue(ctx, omittedContentKey{}, omitted)
}

// OmittedContent 回傳可以略過正文的訊息序號；沒有時為 nil。
func OmittedContent(ctx context.Context) map[int64]struct{} {
	omitted, _ := ctx.Value(omittedContentKey{}).(map[int64]struct{})
	return omitted
}
