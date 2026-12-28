package filescanner

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestScannerDarwinSocketOwnership(t *testing.T) {
	dir, err := os.MkdirTemp("/private/tmp", "im-socket-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "scanner local.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	ctx := context.Background()
	pid := strconv.Itoa(os.Getpid())
	if err := verifyDarwinSocket(ctx, pid, path); err != nil {
		t.Fatal("listener was not recognized", err)
	}
	if verifyDarwinSocket(ctx, pid, path+".other") == nil {
		t.Fatal("accepted a different socket")
	}
	if verifyDarwinSocket(ctx, strconv.Itoa(os.Getppid()), path) == nil {
		t.Fatal("accepted another process")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if verifyDarwinSocket(cancelled, pid, path) == nil {
		t.Fatal("accepted missing process evidence")
	}
}
