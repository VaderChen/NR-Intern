package main

import (
	"os"
	"testing"
)

func TestParentProcessAlive(t *testing.T) {
	if !parentProcessAlive(os.Getpid()) {
		t.Fatal("current process was reported as dead")
	}
	if parentProcessAlive(1<<30 - 1) {
		t.Fatal("nonexistent process was reported as alive")
	}
}
