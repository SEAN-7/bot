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
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/SEAN-7/bot/internal/chat"
	"github.com/SEAN-7/bot/internal/cli"
	"github.com/SEAN-7/bot/internal/daemon"
	"github.com/SEAN-7/bot/internal/fsio"
	"github.com/SEAN-7/bot/internal/layout"
	"github.com/SEAN-7/bot/internal/osuser"
	"github.com/SEAN-7/bot/internal/plugin"
	"github.com/SEAN-7/bot/internal/proto"
)

func main() {
	// The installer links bot to this binary.
	if filepath.Base(os.Args[0]) == "bot" {
		if err := bot(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "bot:", err)
			os.Exit(1)
		}
		return
	}
	e := env{l: layout.Default(), euid: os.Geteuid(), out: os.Stdout}
	if err := run(os.Args[1:], e); err != nil {
		fmt.Fprintln(os.Stderr, "agent:", err)
		os.Exit(1)
	}
}

// bot is the human's chat command (internal/chat). Inboxes and journals are
// open to root only, so it runs itself again with sudo when it has to.
func bot(args []string) error {
	info, err := os.Stdin.Stat()
	e := chat.Env{
		Layout: layout.Default(), In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
		Terminal: err == nil && info.Mode()&os.ModeCharDevice != 0,
		Poll:     200 * time.Millisecond, Patience: 10 * time.Second,
	}
	if os.Geteuid() != 0 {
		e.BecomeRoot = func() error {
			self, err := exec.LookPath(os.Args[0])
			if err != nil {
				return err
			}
			if self, err = filepath.Abs(self); err != nil {
				return err
			}
			sudo, err := exec.LookPath("sudo")
			if err != nil {
				return errors.New("run as root")
			}
			return syscall.Exec(sudo, append([]string{"sudo", "--", self}, args...), os.Environ())
		}
	}
	return chat.Run(context.Background(), args, e)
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
	case "daemon", "export", "import":
		if !e.root() {
			return fmt.Errorf("%s must run as root", args[0])
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		cfg := daemon.DefaultConfig(self)
		cfg.Layout = e.l
		if args[0] == "export" {
			if info, err := os.Stdout.Stat(); len(args) != 1 || err == nil && info.Mode()&os.ModeCharDevice != 0 {
				return errors.New("usage: agent export | gzip > FILE")
			}
			return cfg.Export(ctx, e.out)
		}
		var file *os.File
		if args[0] == "import" {
			if len(args) != 2 && len(args) != 4 {
				return errors.New("usage: agent import FILE [PROVIDER MODEL]")
			}
			if file, err = os.Open(args[1]); err != nil {
				return err
			}
			defer file.Close()
			if len(args) == 2 {
				text, err := cfg.CheckExport(file)
				if err == nil {
					fmt.Fprintln(e.out, text)
				}
				return err
			}
		}
		// The daemon must not run while agents are being put in place.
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
		config := plugin.Config{Provider: args[2], Model: args[3]}
		providers, err := plugin.LoadProviders(e.l.ProvidersCache())
		if err != nil {
			return err
		}
		if _, err := plugin.Validate(config, providers); err != nil {
			return err
		}
		return cfg.Import(file, config)
	case "provider":
		if len(args) != 4 || args[1] != "install" {
			return errors.New("usage: agent provider install NAME FILE")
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

// install installs the plugin binary from a local file as name.
func install(ctx context.Context, l layout.Layout, name, source string) error {
	r, err := runner(l)
	if err != nil {
		return err
	}
	return cli.Install(ctx, name, source, cli.InstallOptions{
		Layout:        l,
		Output:        os.Stdout,
		ProviderGroup: "agent-provider",
		Prompt:        prompt,
		Runner:        r,
	})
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
