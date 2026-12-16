//go:build !darwin && !windows

package updater

import (
	"context"
	"fmt"
)

// PreparedUpdate is unsupported on non-desktop platforms.
type PreparedUpdate struct{}

// Prepare returns an unsupported-platform error on non-darwin/non-windows hosts.
func Prepare(_ context.Context, _ *ReleaseInfo, _ ProgressFunc) (*PreparedUpdate, error) {
	return nil, fmt.Errorf("当前平台暂不支持应用内自动替换")
}

// ApplyAndRelaunch is a no-op stub on unsupported platforms.
func (*PreparedUpdate) ApplyAndRelaunch(_ []string) error {
	return fmt.Errorf("当前平台暂不支持应用内自动替换")
}

// Cleanup is a no-op stub on unsupported platforms.
func (*PreparedUpdate) Cleanup() {}
