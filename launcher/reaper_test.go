package main

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func lookPath(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStartPastaWithChildReaper(t *testing.T) {
	reaper := StartChildReaper()
	defer reaper.Close()

	exe := lookPath(t, "true")
	conf := Config{Pasta: OptionalToolConfig{Enable: true, Exe: &exe, Args: &SlothList{}}}

	// StartPasta panics if it cannot collect the exit status of pasta. Running
	// several at once keeps the reaper busy, so that it often gets there first.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				StartPasta(conf, os.Getpid())
			}
		}()
	}
	wg.Wait()
}

func TestBwrapExitStatusWithChildReaper(t *testing.T) {
	reaper := StartChildReaper()
	defer reaper.Close()

	conf := Config{Bwrap: ToolConfig{Exe: lookPath(t, "false")}}

	bwrap := StartBwrap(conf, FlatpakMetadata{}, WaylandProxy{})
	defer bwrap.Close()

	// give the reaper time to notice that bwrap has exited
	time.Sleep(200 * time.Millisecond)

	err := bwrap.WaitUntilParentExit()
	if exiterr, ok := err.(*exec.ExitError); !ok || exiterr.ExitCode() != 1 {
		t.Fatalf("expected exit status 1, got: %v", err)
	}
}

func TestChildReaperReapsOrphans(t *testing.T) {
	reaper := StartChildReaper()
	defer reaper.Close()

	// the shell exits first, so that its background job is reparented to us
	out, err := exec.Command(lookPath(t, "sh"), "-c", "sleep 0.2 >/dev/null 2>&1 & echo $!").Output()
	// the reaper may get to the shell first, only its output is needed here
	if err != nil && !errors.Is(err, syscall.ECHILD) {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}

	// signal 0 keeps succeeding for as long as the process is a zombie
	for deadline := time.Now().Add(10 * time.Second); syscall.Kill(pid, 0) != syscall.ESRCH; {
		if time.Now().After(deadline) {
			t.Fatalf("orphan %d was not reaped", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
