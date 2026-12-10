//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

var managedContainerBinary = regexp.MustCompile(`^(/data/\.molr-managed/([a-f0-9]{24}))/(?:bin/molr|next)$`)

// Pin the PID before checking its executable. If the child exits and Linux
// reuses its PID, the signal still refers only to the original process.
func stopManagedContainerNode(ctx context.Context) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	match := managedContainerBinary.FindStringSubmatch(exe)
	if match == nil {
		return fmt.Errorf("managed container node required")
	}
	base := match[1]
	real, err := filepath.EvalSymlinks(base)
	if err != nil || real != base {
		return fmt.Errorf("invalid instance path")
	}
	identity, err := os.ReadFile(filepath.Join(base, "instance"))
	if err != nil || strings.TrimSpace(string(identity)) != match[2] {
		return fmt.Errorf("node ownership mismatch")
	}
	data, err := os.ReadFile(filepath.Join(base, "pid"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return fmt.Errorf("invalid node PID")
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot pin node process: %w", err)
	}
	defer unix.Close(fd)
	path, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || path != filepath.Join(base, "bin", "molr") {
		return fmt.Errorf("node process identity changed")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); errors.Is(err, unix.ESRCH) {
		return nil
	} else if err != nil {
		return err
	}
	for {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 5000)
		if errors.Is(err, unix.EINTR) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("node shutdown timed out")
		}
		return nil
	}
}
