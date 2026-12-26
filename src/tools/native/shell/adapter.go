package shell

import (
	"os/exec"
)

type processGroup interface {
	// Interrupt 要求程式自行結束；平台不支援時直接終止。
	Interrupt() error
	// HasMembers 回報主程序結束後是否還有子程序；平台無法判斷時為 false。
	HasMembers() bool
	Terminate() error
	Close() error
	Name() string
}

type platformAdapter interface {
	ShellCommand(string, string) (*exec.Cmd, error)
	Prepare(*exec.Cmd)
	Attach(*exec.Cmd) (processGroup, error)
	DefaultShell() string
}
