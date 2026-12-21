package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Aareevs/Kestrel-CLI/internal/app"
	"github.com/Aareevs/Kestrel-CLI/internal/output"
	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// appErr maps use-case errors to exit codes.
func appErr(err error) error {
	var ue *app.UsageError
	if errors.As(err, &ue) {
		return &ExitError{Code: ExitUsage, Err: err, Next: ue.Next}
	}
	return err
}

func newRunCmd(g *globals) *cobra.Command {
	var (
		name  string
		svcs  []string
		grace time.Duration
	)
	cmd := &cobra.Command{
		Use:     "run [flags] -- <command> [args...]",
		Aliases: []string{"r"},
		Short:   "Run a command under Kestrel with no config: capture, classify, probe, record",
		Long: "Wrap one command (or several with --svc). Kestrel captures and classifies its output, redacts\n" +
			"secrets, probes any port it announces, and stops its whole process tree on Ctrl-C.\n\n" +
			"Examples:\n" +
			"  kestrel run -- npm run dev\n" +
			"  kestrel run --svc api=\"go run ./cmd/api\" --svc web=\"npm run dev\"",
		Args: cobra.ArbitraryArgs,
		RunE: runE(func(cmd *cobra.Command, args []string) error {
			var named []app.NamedCommand
			for _, s := range svcs {
				n, c, ok := strings.Cut(s, "=")
				if !ok || strings.TrimSpace(n) == "" || strings.TrimSpace(c) == "" {
					return usageErr(fmt.Errorf("--svc %q: use name=\"command\"", s))
				}
				named = append(named, app.NamedCommand{Name: strings.TrimSpace(n), Command: c})
			}
			a, err := g.app()
			if err != nil {
				return err
			}
			cwd, err := g.streams.Getwd()
			if err != nil {
				return err
			}
			return g.supervise(cmd.Context(), func(o app.SuperviseOptions) (*app.Outcome, error) {
				return a.RunCommands(cmd.Context(), cwd, args, named, name, o)
			}, grace, false)
		}),
	}
	// Everything after the command is passed to it untouched.
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().StringVarP(&name, "name", "n", "", "service name for the command (default: program name)")
	cmd.Flags().StringArrayVarP(&svcs, "svc", "s", nil, "additional service as name=\"shell command\" (repeatable)")
	cmd.Flags().DurationVar(&grace, "grace", 5*time.Second, "time to wait after SIGTERM before SIGKILL on shutdown")
	return cmd
}

func newWatchCmd(g *globals) *cobra.Command {
	var (
		grace        time.Duration
		plain        bool
		runPreflight bool
	)
	cmd := &cobra.Command{
		Use:     "watch [service...]",
		Aliases: []string{"w", "start"},
		Short:   "Supervise configured services (and their dependencies) with live status",
		Long: "Start the services from kestrel.yaml in dependency order (all of them, or the ones named plus\n" +
			"what they depend on), stream their classified output, and report readiness changes.\n" +
			"Services without a command are probed only, never started. Ctrl-C stops everything Kestrel started.",
		RunE: runE(func(cmd *cobra.Command, args []string) error {
			a, err := g.app()
			if err != nil {
				return err
			}
			if runPreflight {
				r, err := a.Preflight(cmd.Context(), args...)
				if err != nil {
					return configErr(err)
				}
				switch {
				case g.json():
					if !r.OK { // nothing on success: stdout stays the event stream
						if err := output.WriteJSON(g.streams.Out, r); err != nil {
							return err
						}
					}
				default:
					output.PreflightGate(g.streams.Err, r, output.TextOptions{Style: g.style, Quiet: g.quiet, Width: output.TerminalWidth(g.streams.Err)})
				}
				if !r.OK {
					return &ExitError{Code: ExitFailure}
				}
			}
			return g.supervise(cmd.Context(), func(o app.SuperviseOptions) (*app.Outcome, error) {
				return a.Watch(cmd.Context(), args, o)
			}, grace, !plain)
		}),
	}
	cmd.Flags().BoolVar(&runPreflight, "preflight", false, "check commands, ports and env first (like `kestrel preflight`) and stop if anything would fail")
	cmd.Flags().DurationVar(&grace, "grace", 5*time.Second, "time to wait after SIGTERM before SIGKILL on shutdown")
	cmd.Flags().BoolVar(&plain, "plain", false, "stream log lines only, without the pinned status table")
	return cmd
}

// canPin reports whether the status table can be pinned above the log: output
// is an interactive terminal that understands cursor control, and the user
// asked for neither JSON nor quiet. Windows is left out until it is tested
// there, since the console needs virtual-terminal mode switched on.
func (g *globals) canPin() bool {
	return g.streams.OutIsTTY && !g.json() && !g.quiet && runtime.GOOS != "windows" && g.streams.Getenv("TERM") != "dumb"
}

// supervise renders a run/watch session and maps its outcome to an exit code.
// With pin, a status table is held at the top of the terminal while it runs.
func (g *globals) supervise(ctx context.Context, start func(app.SuperviseOptions) (*app.Outcome, error), grace time.Duration, pin bool) error {
	var live *output.Live
	defer func() {
		if live != nil {
			live.Close() // always give the terminal back
		}
	}()
	o := app.SuperviseOptions{
		StopGrace: grace,
		Warn: func(msg string) {
			fmt.Fprintf(g.streams.Err, "%s %s\n", g.style.Yellow("kestrel: warning:"), msg)
		},
		OnSession: func(id string, names []string) {
			live = output.NewLive(g.streams.Out, g.style, g.quiet, g.json(), names)
			if cols, _ := g.termSize(); cols > 0 && !g.json() {
				home, _ := os.UserHomeDir()
				live.Tidy(cols, g.projectRoot(), home)
			}
			if pin && g.canPin() {
				live.Pin(output.NewPane(g.streams.Out, g.style, names, g.termSize, time.Now))
			}
			if !g.json() && !g.quiet {
				head := fmt.Sprintf("%s session %s · %s · Ctrl-C to stop", g.style.Bold("kestrel"), id, strings.Join(names, ", "))
				plain := fmt.Sprintf("kestrel session %s · %s · Ctrl-C to stop", id, strings.Join(names, ", "))
				if cols, _ := g.termSize(); cols > 0 && len([]rune(plain)) > cols {
					// A narrow terminal: services on their own line.
					head = fmt.Sprintf("%s session %s · Ctrl-C to stop\n  %s", g.style.Bold("kestrel"), id, strings.Join(names, ", "))
				}
				fmt.Fprintln(g.streams.Out, head)
			}
		},
	}
	o.Sink = sinkFunc(func(ev api.Event) { live.Emit(ev) })

	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-ctx.Done():
			if !g.json() {
				fmt.Fprintln(g.streams.Err, "kestrel: stopping services (press Ctrl-C again to force quit)…")
			}
		case <-finished:
		}
	}()

	out, err := start(o)
	if live != nil {
		live.Close() // before the summary, so it lands below the table
	}
	if err != nil {
		return appErr(err)
	}
	if !g.json() && !g.quiet {
		fmt.Fprintf(g.streams.Out, "\n%s session %s ended\n", g.style.Bold("kestrel"), out.SessionID)
		output.StatusTable(g.streams.Out, out.Services, g.text())
		if out.Dropped > 0 {
			fmt.Fprintf(g.streams.Out, "%s %d debug/info lines were dropped under load; no errors were dropped\n", g.style.Yellow("!"), out.Dropped)
		}
		if out.Recorded {
			fmt.Fprintf(g.streams.Out, "%s saved as session %s  %s\n", g.style.Green("✓"), out.SessionID, g.style.Dim("(kestrel sessions show last)"))
		}
		if out.Retention != nil {
			fmt.Fprintf(g.streams.Out, "%s retention removed %d older session(s)\n", g.style.Dim("·"), len(out.Retention.Removed))
		}
	}
	if out.Failed {
		return &ExitError{Code: ExitFailure}
	}
	return nil
}

type sinkFunc func(api.Event)

func (f sinkFunc) Emit(ev api.Event) { f(ev) }

func newStatusCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Aliases: []string{"s", "stat"},
		Short:   "Liveness and readiness per service (live session, or a one-off probe of kestrel.yaml)",
		Args:    cobra.NoArgs,
		RunE: runE(func(cmd *cobra.Command, _ []string) error {
			a, err := g.app()
			if err != nil {
				return err
			}
			rep, err := a.Status(cmd.Context())
			if err != nil {
				return appErr(err)
			}
			if g.json() {
				if err := output.WriteJSON(g.streams.Out, rep); err != nil {
					return err
				}
			} else {
				if rep.Note != "" {
					output.Paragraph(g.streams.Out, rep.Note, g.text(), g.style.Dim)
				}
				if len(rep.Services) > 0 {
					output.StatusTable(g.streams.Out, rep.Services, g.text())
				}
			}
			for _, s := range rep.Services {
				if s.Liveness == api.LivenessCrashed || s.Readiness == api.ReadinessNotReady {
					return &ExitError{Code: ExitFailure}
				}
			}
			return nil
		}),
	}
}
