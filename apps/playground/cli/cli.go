package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/defos-ai/commander/apps/playground/internal/adminhost"
	"github.com/defos-ai/commander/apps/playground/internal/local"
	"github.com/defos-ai/commander/apps/playground/internal/state"
	"github.com/defos-ai/commander/apps/playground/internal/ui"
	"github.com/mattn/go-isatty"
	"github.com/muesli/termenv"
)

func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (result error) {
	if handled, err := runSubcommand(ctx, args, stdout, stderr); handled {
		return err
	}
	caller := ctx
	config, err := configuration(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	profile, err := config.openState()
	if err != nil {
		return err
	}
	if profile != nil {
		defer func() { result = errors.Join(result, profile.Close()) }()
	}
	if err := config.attachLocal(ctx); err != nil {
		return err
	}
	if config.AllInOne {
		fmt.Fprintln(stderr, "Starting local Commander…")
		session, err := local.StartWithOptions(ctx, localOptions(profile))
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, session.Close()) }()
		if config.Headless {
			return startHeadless(caller, session, stdout, stderr)
		}
		ctx = session.Context
		config.configureLocalSession(session)
	} else {
		admin := adminhost.New(ctx, io.Discard, config.adminUpstream())
		defer func() { result = errors.Join(result, admin.Close()) }()
		config.configureClientAdmin(admin.Start)
	}
	restoreTerminal, err := config.prepareTerminal(stdout)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, restoreTerminal()) }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	model := ui.New(ctx, config.Config, stdout)
	defer func() { result = errors.Join(result, model.Close()) }()
	program := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(stdin), tea.WithOutput(stdout), tea.WithAltScreen())
	_, err = program.Run()
	return programResult(ctx, caller, config.AllInOne, err)
}

// runSubcommand runs a named subcommand and reports whether args selected one.
func runSubcommand(ctx context.Context, args []string, stdout, stderr io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "setup":
		return true, showSetup(ctx, args[1:], stdout, stderr)
	case "start", "stop":
		return true, manageLocal(ctx, args[0], args[1:], stdout, stderr)
	case "status":
		return true, showStatus(ctx, args[1:], stdout, stderr)
	case "credentials":
		if err := ctx.Err(); err != nil {
			return true, err
		}
		return true, showCredentials(args[1:], stdout)
	}
	return false, nil
}

func localOptions(profile *state.Profile) local.Options {
	options := local.Options{}
	if profile != nil {
		options.Directory = filepath.Join(profile.Directory, "local")
	}
	return options
}

func startHeadless(caller context.Context, session *local.Session, stdout, stderr io.Writer) error {
	if session.AdminURL == "" {
		fmt.Fprintf(stderr, "Admin UI unavailable; see %s for details.\n", filepath.Join(session.Directory, "hosts.log"))
	}
	return runHeadless(caller, session, stdout)
}

func (c *config) adminUpstream() string {
	if c.localConnection {
		return c.API.URL
	}
	return ""
}

// prepareTerminal disables color for non-terminal output, or enables terminal
// processing and alternate scrolling. Call the returned restore function on
// exit once it succeeds; a failed mode write still needs restoring.
func (c *config) prepareTerminal(stdout io.Writer) (func() error, error) {
	file, ok := stdout.(*os.File)
	if !ok || !isatty.IsTerminal(file.Fd()) {
		c.NoColor = true
		return func() error { return nil }, nil
	}
	restore, err := termenv.EnableVirtualTerminalProcessing(termenv.NewOutput(file))
	if err != nil {
		return nil, err
	}
	// Alternate scrolling sends wheel/trackpad movement as arrow keys,
	// leaving drag selection and copying with the terminal. Restore its mode
	// on exit so the surrounding shell keeps its original scroll behavior.
	cleanup := func() error {
		_, err := io.WriteString(stdout, "\x1b[?1007r")
		return errors.Join(err, restore())
	}
	if _, err := io.WriteString(stdout, "\x1b[?1007s\x1b[?1007h"); err != nil {
		return nil, errors.Join(err, cleanup())
	}
	return cleanup, nil
}

func programResult(ctx, caller context.Context, allInOne bool, err error) error {
	if allInOne && ctx.Err() != nil && caller.Err() == nil {
		if errors.Is(context.Cause(ctx), local.ErrStopRequested) {
			return nil
		}
		return context.Cause(ctx)
	}
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return nil
	}
	return err
}

func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := Run(ctx, args, stdin, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "commander:", err)
		return 1
	}
	return 0
}
