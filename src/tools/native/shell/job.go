package shell

import (
	"AgenticService/src/ports"
	"AgenticService/src/tools/native/internal/toolutil"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// maxRunningJobs 避免模型反覆啟動伺服器而忘了停止。
	maxRunningJobs = 8
	// maxJobOutput 是每個背景命令保留的最近輸出。
	maxJobOutput = 256 * 1024
	// startGrace 是啟動後先觀察的時間；命令不存在、連接埠被占用等錯誤通常立刻發生。
	startGrace = 300 * time.Millisecond
	// stopGrace 是要求程式自行結束後，強制終止之前的等待時間。
	stopGrace = 2 * time.Second
)

type jobsKey struct{}

// jobs 是一次 Run 之內的背景命令，隨 Run 結束全部終止。
type jobs struct {
	mu     sync.Mutex
	items  []*job
	closed bool
}

// runJobs 回傳這次 Run 的背景命令；不在 Run 之內時為 nil。
func runJobs(ctx context.Context) *jobs {
	value, _ := ports.RunResourcesFrom(ctx).Load(jobsKey{}, func() io.Closer { return &jobs{} }).(*jobs)
	return value
}

func (j *jobs) find(id string) *job {
	j.mu.Lock()
	defer j.mu.Unlock()
	if index := slices.IndexFunc(j.items, func(item *job) bool { return item.id == id }); index >= 0 {
		return j.items[index]
	}
	return nil
}

// describe 列出背景命令，讓模型在編號錯誤時不必猜測。
func (j *jobs) describe() string {
	if j == nil {
		return "這次 Run 沒有背景命令；先前 Run 啟動的背景命令已隨該次 Run 結束。"
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.items) == 0 {
		return "這次 Run 沒有背景命令；先前 Run 啟動的背景命令已隨該次 Run 結束。"
	}
	lines := make([]string, 0, len(j.items))
	for _, item := range j.items {
		lines = append(lines, item.status())
	}
	return "這次 Run 的背景命令：\n" + strings.Join(lines, "\n")
}

// start 啟動命令並登記。signature 相同且仍在執行時回傳既有的命令。
func (j *jobs) start(signature string, timeout time.Duration, launch func(io.Writer) (*exec.Cmd, processGroup, error)) (started *job, existing bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil, false, errors.New("Run 已結束，無法啟動背景命令")
	}
	running := 0
	for _, item := range j.items {
		if item.finished() {
			continue
		}
		if item.signature == signature {
			return item, true, nil
		}
		running++
	}
	if running >= maxRunningJobs {
		return nil, false, fmt.Errorf("同時最多 %d 個背景命令；請先用 shell_job 停止不需要的命令", maxRunningJobs)
	}
	item := &job{id: fmt.Sprintf("job_%d", len(j.items)+1), signature: signature, startedAt: time.Now(), done: make(chan struct{})}
	command, group, err := launch(&item.output)
	if err != nil {
		return nil, false, err
	}
	item.command, item.group = command, group
	item.timer = time.AfterFunc(timeout, func() { item.terminate(jobTimedOut) })
	go item.wait()
	j.items = append(j.items, item)
	return item, false, nil
}

// Close 終止全部仍在執行的背景命令。
func (j *jobs) Close() error {
	j.mu.Lock()
	j.closed = true
	items := j.items
	j.mu.Unlock()
	var waiter sync.WaitGroup
	for _, item := range items {
		waiter.Go(func() { item.stop(jobStopped) })
	}
	waiter.Wait()
	return nil
}

type jobEnding int

const (
	jobExited jobEnding = iota
	jobStopped
	jobTimedOut
)

type job struct {
	id        string
	signature string
	command   *exec.Cmd
	group     processGroup
	startedAt time.Time
	timer     *time.Timer
	output    jobOutput
	done      chan struct{}

	mu       sync.Mutex
	ending   jobEnding
	closed   bool // 程序群組已釋放，識別碼可能被其他程序重新使用，不可再送出訊號。
	endedAt  time.Time
	exitCode int
}

func (j *job) wait() {
	_ = j.command.Wait()
	j.timer.Stop()
	j.mu.Lock()
	j.endedAt, j.exitCode = time.Now(), -1
	if j.command.ProcessState != nil {
		j.exitCode = j.command.ProcessState.ExitCode()
	}
	_ = j.group.Close()
	j.closed = true
	j.mu.Unlock()
	close(j.done)
}

func (j *job) finished() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// signal 在程序仍存在時執行 send，並記下結束的原因。
func (j *job) signal(ending jobEnding, send func() error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return
	}
	if j.ending == jobExited {
		j.ending = ending
	}
	_ = send()
}

func (j *job) terminate(ending jobEnding) { j.signal(ending, j.group.Terminate) }

// stop 先要求程式自行結束，逾時才強制終止。
func (j *job) stop(ending jobEnding) {
	if j.finished() {
		return
	}
	j.signal(ending, j.group.Interrupt)
	timer := time.NewTimer(stopGrace)
	defer timer.Stop()
	select {
	case <-j.done:
		return
	case <-timer.C:
	}
	j.terminate(ending)
	timer.Reset(3 * time.Second)
	select {
	case <-j.done:
	case <-timer.C:
	}
}

func (j *job) status() string { return j.statusWhen(j.finished()) }

func (j *job) statusWhen(finished bool) string {
	if !finished {
		return fmt.Sprintf("%s：執行中（%d 秒）", j.id, int(time.Since(j.startedAt).Seconds()))
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	seconds := int(j.endedAt.Sub(j.startedAt).Seconds())
	switch j.ending {
	case jobStopped:
		return fmt.Sprintf("%s：已停止（%d 秒）", j.id, seconds)
	case jobTimedOut:
		return fmt.Sprintf("%s：超過時間上限，已終止（%d 秒）", j.id, seconds)
	default:
		return fmt.Sprintf("%s：已結束，exit_code: %d（%d 秒）", j.id, j.exitCode, seconds)
	}
}

func (j *job) details() map[string]any {
	details := map[string]any{"job_id": j.id, "running": !j.finished(), "output_bytes": j.output.written()}
	if j.finished() {
		j.mu.Lock()
		details["exit_code"], details["duration_ms"] = j.exitCode, j.endedAt.Sub(j.startedAt).Milliseconds()
		details["timed_out"], details["stopped"] = j.ending == jobTimedOut, j.ending == jobStopped
		j.mu.Unlock()
	}
	return details
}

// await 等到命令結束、輸出出現 text，或超過 limit。回傳 text 是否出現。
func (j *job) await(ctx context.Context, text string, limit time.Duration) (found bool, err error) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		// 先取得通知再檢查內容，兩者之間的輸出才不會漏掉。
		changed := j.output.changed()
		finished := j.finished()
		if text != "" && j.output.contains(text) {
			return true, nil
		}
		if finished {
			return false, nil
		}
		if text == "" {
			changed = nil
		}
		select {
		case <-changed:
		case <-j.done:
		case <-timer.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// jobOutput 依先後順序保存 stdout 與 stderr，只保留最近的 maxJobOutput。
type jobOutput struct {
	mu     sync.Mutex
	data   []byte
	total  int64 // 全部輸出的長度；data 的結尾對應這個位置。
	read   int64 // 已交給模型的位置。
	seen   int64 // shell_job 已回報的位置；啟動時顯示的輸出不算，等待就緒訊息才不會錯過。
	search int64 // 已搜尋過的位置。
	notify chan struct{}
}

func (o *jobOutput) Write(value []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.total += int64(len(value))
	o.data = append(o.data, value[max(0, len(value)-maxJobOutput):]...)
	// 累積到兩倍才搬移一次，不必每次寫入都整理。
	if len(o.data) >= 2*maxJobOutput {
		o.data = append(make([]byte, 0, maxJobOutput+maxJobOutput/4), o.data[len(o.data)-maxJobOutput:]...)
	}
	if o.notify != nil {
		close(o.notify)
		o.notify = nil
	}
	return len(value), nil
}

func (o *jobOutput) written() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.total
}

func (o *jobOutput) changed() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notify == nil {
		o.notify = make(chan struct{})
	}
	return o.notify
}

// from 回傳 position 之後仍保留的內容；呼叫端必須持有鎖。
func (o *jobOutput) from(position int64) []byte {
	return o.data[max(0, int64(len(o.data))-(o.total-position)):]
}

// contains 判斷 shell_job 尚未回報的輸出是否出現 text；只搜尋上次之後新增的部分。
func (o *jobOutput) contains(text string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	start := max(o.seen, o.search-int64(len(text))+1)
	if bytes.Contains(o.from(start), []byte(text)) {
		return true
	}
	o.search = o.total
	return false
}

// markSeen 記下目前為止的輸出都已由 shell_job 回報。
func (o *jobOutput) markSeen() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seen, o.search = o.read, 0
}

// take 回傳尚未讀取的輸出。命令仍在執行時，結尾不完整的字留到下次。
func (o *jobOutput) take(finished bool) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	value := o.from(o.read)
	omitted := o.total - o.read - int64(len(value))
	if len(value) > maxJobOutput {
		omitted += int64(len(value) - maxJobOutput)
		value = value[len(value)-maxJobOutput:]
	}
	o.read = o.total
	if !finished {
		for cut := 1; cut < utf8.UTFMax && cut <= len(value); cut++ {
			if start := len(value) - cut; utf8.RuneStart(value[start]) {
				if !utf8.FullRune(value[start:]) {
					value = value[:start]
					o.read -= int64(cut)
				}
				break
			}
		}
	}
	if omitted == 0 {
		return string(value)
	}
	for range utf8.UTFMax - 1 {
		if len(value) == 0 || utf8.RuneStart(value[0]) {
			break
		}
		value = value[1:]
		omitted++
	}
	return fmt.Sprintf("[省略較早的 %d bytes]\n", omitted) + string(value)
}

// report 組成交給模型的狀態與新輸出。
func (j *job) report(note string) string {
	finished := j.finished()
	output := strings.TrimSpace(j.output.take(finished))
	if output == "" {
		output = "[沒有新的輸出]"
	}
	lines := []string{j.statusWhen(finished)}
	if note != "" {
		lines = append(lines, note)
	}
	return strings.Join(append(lines, output), "\n")
}

func jobSignature(arguments map[string]any, workingDirectory string) string {
	return fmt.Sprintf("%q %q %q %q %v", toolutil.String(arguments, "mode"), toolutil.String(arguments, "command"),
		toolutil.StringSlice(arguments, "args"), workingDirectory, arguments["env"])
}
