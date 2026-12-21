//go:build !windows

package portholder

import (
	"context"
	"net"
	"os"
	"os/exec"
	"testing"
)

func lookupSelf(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not installed")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("cannot listen")
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	h, ok := Lookup(context.Background(), port)
	if !ok || h.PID != os.Getpid() {
		t.Fatalf("Lookup(%d) = %+v, %v; want this process (%d)", port, h, ok, os.Getpid())
	}
}
