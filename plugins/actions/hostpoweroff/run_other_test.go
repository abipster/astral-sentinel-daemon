//go:build !linux

package hostpoweroff

import (
	"context"
	"testing"
)

func TestUnsupportedRunner_Fails(t *testing.T) {
	if err := defaultRunner().Run(context.Background(), "sync"); err != errLinuxOnly {
		t.Errorf("err = %v", err)
	}
}
