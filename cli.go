package main

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

//go:embed install.sh
var installer string

var release = "dev"

func command(args []string) error {
	if len(args) == 0 || (len(args) != 1 && !(len(args) == 2 && args[0] == "start")) {
		return fmt.Errorf("usage: dood CONFIG | start [CONFIG] | stop | status | reload | restart | update | version")
	}
	scope := []string{}
	if os.Geteuid() != 0 {
		scope = append(scope, "--user")
	}
	var cmd *exec.Cmd
	switch args[0] {
	case "version":
		fmt.Println("dood", release)
		return nil
	case "update", "start":
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		if args[0] == "update" {
			cmd = exec.Command("bash", "-c", installer, "dood-update", bin)
			break
		}
		path := "/etc/dood/config.yaml"
		if len(args) == 2 {
			abs, err := filepath.Abs(args[1])
			if err != nil {
				return err
			}
			path = abs
		} else if os.Geteuid() != 0 {
			dir, err := os.UserConfigDir()
			if err != nil {
				return err
			}
			path = filepath.Join(dir, "dood", "config.yaml")
		}
		if _, err := readConfig(path); err != nil {
			return err
		}
		kill, err := exec.LookPath("kill")
		if err != nil {
			return err
		}
		cmd = exec.Command("systemd-run", append(scope, "--unit=dood", "--collect",
			"--property=ExecReload="+kill+" -HUP $MAINPID", bin, path)...)
	case "stop", "status", "reload", "restart":
		cmd = exec.Command("systemctl", append(scope, args[0], "dood.service")...)
	default:
		return run(args[0])
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
