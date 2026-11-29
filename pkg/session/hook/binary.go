package hook

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// ErrBinaryNotFound means no captain-hook binary is installed next to the
// running executable or on PATH.
var ErrBinaryNotFound = errors.New(Binary + " not found next to the running executable or on PATH; install it with `task install`")

// ResolveBinary finds the captain-hook the installed hooks should run: the one
// built alongside the running executable, else the first on PATH.
func ResolveBinary() (string, error) {
	if self, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(self), Binary)
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return sibling, nil
		}
	}
	// A relative PATH entry (e.g. ".bin") makes LookPath return ErrDot with
	// the match; the user put it on PATH, and the hooks get its absolute path,
	// so it keeps working from any directory the agent runs in.
	if found, err := exec.LookPath(Binary); err == nil || errors.Is(err, exec.ErrDot) {
		absolute, err := filepath.Abs(found)
		if err != nil {
			return "", fmt.Errorf("resolving %s: %w", found, err)
		}
		return absolute, nil
	}
	return "", ErrBinaryNotFound
}
