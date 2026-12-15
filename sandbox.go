package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type TestRun struct {
	Side    string `json:"side"`
	Image   string `json:"image"`
	Command string `json:"command"`
	Exit    int    `json:"exit"`
	Output  string `json:"last_4KiB"`
}

func sandbox(ctx context.Context, dir, side, image, command string) (TestRun, error) {
	// A private writable copy lets tests create build products without
	// changing either the snapshot or the developer's checkout.
	name := "wiff-" + digest([]byte(dir + side))[:16]
	src := filepath.Join(dir, side)
	if strings.Contains(src, ",") {
		return TestRun{}, errors.New("Docker mount path contains a comma")
	}
	const setup = `mkdir /tmp/repo && cp -R /src/. /tmp/repo/ && cd /tmp/repo && chmod -R u+w . || exit 125
exec /bin/sh -c "$1"`
	cmd := exec.CommandContext(ctx, "docker", "run", "--pull=never", "--name", name, "--rm",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges",
		"--pids-limit=256", "--memory=1g", "--cpus=2",
		"--tmpfs", "/tmp:rw,exec,nosuid,size=768m,mode=1777",
		"--mount", "type=bind,src="+src+",dst=/src,readonly",
		"--env", "HOME=/tmp", "--entrypoint", "/bin/sh", image, "-c", setup, "wiff", command)
	var output tail
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	if ctx.Err() != nil {
		kill, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = exec.CommandContext(kill, "docker", "rm", "-f", name).Run()
		return TestRun{}, ctx.Err()
	}
	if err != nil && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() >= 125 || cmd.ProcessState.ExitCode() < 0) {
		return TestRun{}, fmt.Errorf("sandbox: %w %s", err, clean(string(output)))
	}
	return TestRun{side, image, command, cmd.ProcessState.ExitCode(), string(output)}, nil
}
