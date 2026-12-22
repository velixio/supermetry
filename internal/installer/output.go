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
// terminal, for long commands and for sudo.
type attachedRunner interface {
	RunAttached(ctx context.Context, out io.Writer, name string, args ...string) error
}

func (commandRunner) RunAttached(ctx context.Context, out io.Writer, name string, args ...string) error {
	command := exec.CommandContext(ctx, name, args...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, out, os.Stderr
	return command.Run()
}

func runAttached(ctx context.Context, runner Runner, out io.Writer, name string, args ...string) error {
	if attached, ok := runner.(attachedRunner); ok {
		return attached.RunAttached(ctx, out, name, args...)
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

var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=-]+$`)

func shellQuote(word string) string {
	if plainShellWord.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}
