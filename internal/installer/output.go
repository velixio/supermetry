package installer

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// attachedRunner runs a command with its output on the installer's own
// terminal, for long commands and for sudo. The command reads in, or the
// installer's own input when in is nil.
type attachedRunner interface {
	RunAttached(ctx context.Context, in io.Reader, out io.Writer, name string, args ...string) error
}

func (commandRunner) RunAttached(ctx context.Context, in io.Reader, out io.Writer, name string, args ...string) error {
	command := exec.CommandContext(ctx, name, args...)
	if in == nil {
		in = os.Stdin
	}
	command.Stdin, command.Stdout, command.Stderr = in, out, os.Stderr
	return command.Run()
}

func runAttached(ctx context.Context, runner Runner, in io.Reader, out io.Writer, name string, args ...string) error {
	if attached, ok := runner.(attachedRunner); ok {
		return attached.RunAttached(ctx, in, out, name, args...)
	}
	output, err := runner.Run(ctx, name, args...)
	printLogs(out, output)
	return err
}

// runCommand runs a command and puts its output in the error, because an exit
// status alone does not tell an operator what to fix.
func runCommand(ctx context.Context, runner Runner, name string, args ...string) error {
	output, err := runner.Run(ctx, name, args...)
	if err == nil {
		return nil
	}
	command := strings.Join(append([]string{name}, args...), " ")
	if text := redact(strings.TrimSpace(string(output))); text != "" {
		return fmt.Errorf("%s: %s: %w", command, text, err)
	}
	return fmt.Errorf("%s: %w", command, err)
}

var (
	setupToken  = regexp.MustCompile(`([?&]token=)[^\s"&]+`)
	urlPassword = regexp.MustCompile(`(://[^\s:/@]*:)\S+@`)
)

// redact hides setup tokens and URL passwords in command output and logs.
func redact(text string) string {
	return urlPassword.ReplaceAllString(setupToken.ReplaceAllString(text, "${1}<hidden>"), "${1}<hidden>@")
}

func printLogs(out io.Writer, logs []byte) {
	if text := strings.TrimRight(redact(string(logs)), "\n"); text != "" {
		fmt.Fprintln(out, text)
	}
}

// printFinish tells the operator what to do next. The setup link is a one-time
// credential that the server prints at every start until an account exists, so
// the installer shows how to read it instead of repeating it.
func printFinish(out io.Writer, goos, baseURL string, adminExists bool, logCommand string) {
	baseURL = strings.TrimRight(baseURL, "/")
	if adminExists {
		fmt.Fprintf(out, "Open %s/app and sign in with your existing admin account\n", baseURL)
		return
	}
	fmt.Fprintln(out, "Create the first account with the one-time setup link from the server log.")
	if logCommand == "" {
		fmt.Fprintln(out, "Supermetry prints the link in its output when it starts.")
	} else if goos == "windows" {
		fmt.Fprintf(out, "Show the link in PowerShell:\n  %s | Select-String -SimpleMatch 'setup?token=' | Select-Object -Last 1\n", logCommand)
	} else {
		fmt.Fprintf(out, "Show the link:\n  %s | grep 'setup?token=' | tail -n 1\n", logCommand)
	}
	fmt.Fprintf(out, "Then open it. It starts with %s/setup?token= and only the newest link works: every restart prints a new one.\n", baseURL)
}

var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=-]+$`)

func shellQuote(word string) string {
	if plainShellWord.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}
