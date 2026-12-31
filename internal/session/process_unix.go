//go:build !windows

package session

import (
	"os/exec"
	"syscall"
)

// process to osobna grupa procesów, bo aws uruchamia plugin jako proces potomny.
type process struct{ pgid int }

func startProcess(cmd *exec.Cmd) (*process, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &process{pgid: cmd.Process.Pid}, nil
}

func (p *process) kill()    { syscall.Kill(-p.pgid, syscall.SIGKILL) }
func (p *process) release() {}
