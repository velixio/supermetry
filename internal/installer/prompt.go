package installer

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

// Prompter asks line-oriented installer questions.
type Prompter struct {
	in     io.Reader
	out    io.Writer
	reader *bufio.Reader
}

// NewPrompter creates a Prompter using in and out.
func NewPrompter(in io.Reader, out io.Writer) *Prompter {
	return &Prompter{in: in, out: out, reader: bufio.NewReader(in)}
}

// Ask prompts until validate accepts the answer. An empty answer keeps def.
func (p *Prompter) Ask(label, def string, validate func(string) error) (string, error) {
	return p.askShowing(label, def, def, validate)
}

// askShowing is Ask with a different text in place of the default, for defaults
// that contain a password.
func (p *Prompter) askShowing(label, def, shown string, validate func(string) error) (string, error) {
	for {
		if def == "" {
			fmt.Fprintf(p.out, "%s: ", label)
		} else {
			fmt.Fprintf(p.out, "%s [%s]: ", label, shown)
		}
		answer, err := p.readLine()
		if err != nil {
			return "", err
		}
		if answer == "" {
			answer = def
		}
		if validate != nil {
			if err := validate(answer); err != nil {
				fmt.Fprintln(p.out, err)
				continue
			}
		}
		return answer, nil
	}
}

// AskSecret asks for a secret without printing its current value. On a
// terminal, the typed text is not shown either.
func (p *Prompter) AskSecret(label, def string) (string, error) {
	marker := ""
	if def != "" {
		marker = " [keep]"
	}
	fmt.Fprintf(p.out, "%s%s: ", label, marker)
	answer, err := p.readHiddenLine()
	if err != nil {
		return "", err
	}
	if answer == "" {
		return def, nil
	}
	return answer, nil
}

// Choose asks for one of options.
func (p *Prompter) Choose(label string, options []string, def string) (string, error) {
	allowed := make(map[string]struct{}, len(options))
	for _, option := range options {
		allowed[option] = struct{}{}
	}
	return p.Ask(fmt.Sprintf("%s (%s)", label, strings.Join(options, "/")), def, func(value string) error {
		if _, ok := allowed[value]; !ok {
			return fmt.Errorf("choose one of: %s", strings.Join(options, ", "))
		}
		return nil
	})
}

// Confirm asks a yes/no question.
func (p *Prompter) Confirm(label string, def bool) (bool, error) {
	defaultText := "y/N"
	if def {
		defaultText = "Y/n"
	}
	for {
		fmt.Fprintf(p.out, "%s [%s]: ", label, defaultText)
		answer, err := p.readLine()
		if err != nil {
			return false, err
		}
		switch strings.ToLower(answer) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		default:
			fmt.Fprintln(p.out, "answer yes or no")
		}
	}
}

// readHiddenLine reads a line with terminal echo off. Input that is not a
// terminal is read as usual.
func (p *Prompter) readHiddenLine() (string, error) {
	file, ok := p.in.(*os.File)
	if !ok {
		return p.readLine()
	}
	restore, err := disableEcho(file)
	if err != nil {
		return p.readLine()
	}
	// Ctrl+C must not leave the shell without echo.
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-interrupted:
			restore()
			fmt.Fprintln(p.out)
			os.Exit(130)
		case <-done:
		}
	}()
	defer func() {
		signal.Stop(interrupted)
		close(done)
		restore()
		fmt.Fprintln(p.out)
	}()
	return p.readLine()
}

func (p *Prompter) readLine() (string, error) {
	if p == nil || p.in == nil {
		return "", errors.New("installer needs a prompt input")
	}
	if p.reader == nil {
		p.reader = bufio.NewReader(p.in)
	}
	line, err := p.reader.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
