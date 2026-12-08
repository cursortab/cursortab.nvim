package main

import "syscall"

// processQueryLimitedInformation is the PROCESS_QUERY_LIMITED_INFORMATION access right.
const processQueryLimitedInformation = 0x1000

// stillActive is the exit code of a process that has not exited.
const stillActive = 259

// processRunning reports whether a process with pid exists.
func processRunning(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	return syscall.GetExitCodeProcess(h, &code) == nil && code == stillActive
}
