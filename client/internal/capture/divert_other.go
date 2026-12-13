//go:build !windows

package capture

import "errors"

// NewDivert is only available on Windows.
func NewDivert(processNames []string) (Capture, error) {
	return nil, errors.New("automatic game capture needs Windows (WinDivert); use --forward on this OS")
}
