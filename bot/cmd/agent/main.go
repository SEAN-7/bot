// Command agent is the harness: the daemon and its operator commands.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/SEAN-7/bot/internal/cli"
	"github.com/SEAN-7/bot/internal/daemon"
	"github.com/SEAN-7/bot/internal/fsio"
	"github.com/SEAN-7/bot/internal/layout"
	"github.com/SEAN-7/bot/internal/osuser"
	"github.com/SEAN-7/bot/internal/plugin"
	"github.com/SEAN-7/bot/internal/proto"
)

func main() {
	e := env{l: layout.Default(), euid: os.Geteuid(), out: os.Stdout}
	if err := run(os.Args[1:], e); err != nil {
		fmt.Fprintln(os.Stderr, "agent:", err)
		os.Exit(1)
	}
}

// env is what run takes from the process, so tests can supply their own.
type env struct {
	l    layout.Layout
	euid int // 0 for root
	out  io.Writer
}

func (e env) root() bool { return e.euid == 0 }

func run(args []string, e env) error {
	if len(args) == 0 {
		io.WriteString(e.out, cli.Usage)
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "daemon", "identities":
		if !e.root() {
			return fmt.Errorf("%s must run as root", args[0])
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		cfg := daemon.DefaultConfig(self)
		cfg.Layout = e.l
		// Offline inventories and daemon reconciliation must never overlap.
		lock, err := os.Open(e.l.Credentials())
		if err != nil {
			return err
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return fmt.Errorf("stop agent first: %w", err)
		}
		if args[0] == "daemon" {
			return daemon.Run(ctx, cfg)
		}
		if len(args) == 2 {
			switch args[1] {
			case "export":
				return cfg.ExportIdentities(e.out)
			case "restore":
				return cfg.RestoreIdentities(os.Stdin)
			}
		}
		return errors.New("usage: agent identities export|restore")
	case "provider":
		if len(args) != 4 || args[1] != "install" {
			return errors.New("usage: agent provider install NAME FILE|URL")
		}
		if !e.root() {
			return errors.New("agent provider install needs root (sudo)")
		}
		return install(ctx, e.l, args[2], args[3])
	case "_fsio":
		return fsio.Serve(os.Stdin, os.Stdout)
	case "help", "-h", "--help":
		io.WriteString(e.out, cli.Usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n%s", args[0], cli.Usage)
}

func runner(l layout.Layout) (*plugin.Runner, error) {
	cred, err := osuser.Lookup("agent-provider")
	if err != nil {
		return nil, err
	}
	return &plugin.Runner{PluginDir: l.Plugins(), CredDir: l.Credentials(), User: cred, Timeout: 2 * time.Minute, Stderr: os.Stderr}, nil
}

// install installs the plugin binary at source, a file or a URL, as name.
func install(ctx context.Context, l layout.Layout, name, source string) error {
	r, err := runner(l)
	if err != nil {
		return err
	}
	err = cli.Install(ctx, name, source, cli.InstallOptions{
		Layout:        l,
		ProviderGroup: "agent-provider",
		Prompt:        prompt,
		Runner:        r,
	})
	if err == nil {
		fmt.Println("Installed. Models:")
		return cli.Describe(ctx, l, r, os.Stdout)
	}
	return err
}

// prompt asks on the terminal, even when stdin is a pipe (curl | sh).
// Secrets are read with echo turned off.
func prompt(s proto.Setting) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", fmt.Errorf("%s is not set and there is no terminal to ask on", s.Name)
	}
	defer tty.Close()
	fmt.Fprintf(tty, "%s (%s): ", s.Name, s.Description)
	if s.Secret {
		stty := func(arg string) {
			cmd := exec.Command("stty", arg)
			cmd.Stdin = tty
			cmd.Run()
		}
		stty("-echo")
		defer func() { stty("echo"); fmt.Fprintln(tty) }()
	}
	line, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
