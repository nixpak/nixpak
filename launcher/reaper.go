package main

import (
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"

	"golang.org/x/sys/unix"
)

// Children whose exit status is collected by exec.Cmd.Wait. The reaper must not
// reap them, or Wait fails with ECHILD.
var waited = struct {
	sync.Mutex
	pids map[int]bool
}{pids: map[int]bool{}}

// startWaited starts a command that has to be waited for with waitWaited.
func startWaited(cmd *exec.Cmd) error {
	// held across Start, so the reaper cannot see the child before it is listed
	waited.Lock()
	defer waited.Unlock()

	if err := cmd.Start(); err != nil {
		return err
	}
	waited.pids[cmd.Process.Pid] = true
	return nil
}

func waitWaited(cmd *exec.Cmd) error {
	err := cmd.Wait()

	waited.Lock()
	defer waited.Unlock()
	delete(waited.pids, cmd.Process.Pid)
	return err
}

type ChildReaper struct {
	Signals chan os.Signal
}

func StartChildReaper() (reaper ChildReaper) {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, uintptr(1), 0, 0, 0); err != nil {
		panic(err)
	}

	reaper.Signals = make(chan os.Signal, 1)
	reaper.Open()

	go func() {
		for {
			<-reaper.Signals
			reapOrphans()
		}
	}()

	return
}

func (reaper *ChildReaper) Open() {
	signal.Notify(reaper.Signals, unix.SIGCHLD)
}

// reapOrphans reaps every exited child that nobody else waits for. wait4(-1)
// cannot leave children out, so each process is tried by its pid.
func reapOrphans() {
	waited.Lock()
	defer waited.Unlock()

	processes, err := os.ReadDir("/proc")
	if err != nil {
		panic(err)
	}
	for _, process := range processes {
		pid, err := strconv.Atoi(process.Name())
		if err != nil || waited.pids[pid] {
			continue
		}
		// returns ECHILD for processes which are not our children
		var status unix.WaitStatus
		unix.Wait4(pid, &status, unix.WNOHANG, nil)
	}
}

func (reaper *ChildReaper) ReapChild() bool {
	for {
		var status unix.WaitStatus
		var err error
		pid, err := unix.Wait4(-1, &status, 0, nil)
		switch err {
		case nil:
			return pid > 0
		case unix.ECHILD:
			return false
		case unix.EINTR:
			continue
		default:
			panic(err)
		}
	}
}

func (reaper *ChildReaper) WaitAndReapAllChildren() {
	reaper.Close()
	for reaper.ReapChild() {
	}
	reaper.Open()
}

func (reaper *ChildReaper) Close() {
	signal.Stop(reaper.Signals)
}
