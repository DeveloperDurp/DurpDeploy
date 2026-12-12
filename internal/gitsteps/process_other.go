//go:build !unix

package gitsteps

import (
	"errors"
	"os/exec"
)

func runGitProcess(_ *exec.Cmd) (bool, error) {
	return true, errors.New("git polling requires Unix process isolation")
}
