package plugins

import "os/exec"

func lookPathDefault(file string) (string, error) { return exec.LookPath(file) }
