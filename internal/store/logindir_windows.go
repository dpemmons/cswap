//go:build windows

// logindir_windows.go — cswap login is refused on Windows (DESIGN A30), so a
// sign-in profile is never created there and every liveness probe answers
// "unknown", which the callers treat as live (never swept, never pruned).

package store

import (
	"errors"
	"os"
)

var errLoginLockUnsupported = errors.New("cswap login is not supported on Windows")

func openLoginLock(string) (*os.File, error) { return nil, errLoginLockUnsupported }

func tryLockLoginFile(*os.File) (bool, error) { return false, errLoginLockUnsupported }

func unlockLoginFile(*os.File) {}
