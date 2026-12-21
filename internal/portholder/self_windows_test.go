//go:build windows

package portholder

import "testing"

func lookupSelf(t *testing.T) { t.Skip("covered by the netstat/tasklist parser tests") }
