//go:build unix

package gitsteps

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func runGitProcess(cmd *exec.Cmd) (bool, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	err := cmd.Run()
	if cmd.Process == nil {
		return true, err
	}
	// Helpers normally exit before Git does. Kill the process group if a
	// helper is still present, including when output limiting aborts a read.
	pgid := cmd.Process.Pid
	killErr := syscall.Kill(-pgid, syscall.SIGKILL)
	if errors.Is(killErr, syscall.ESRCH) {
		return true, err
	}
	if killErr != nil {
		return false, errors.Join(err, killErr)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
			return true, err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false, errors.Join(
		err,
		errors.New("git process cleanup unconfirmed"),
	)
}
