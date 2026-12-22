package installer

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// openTerminal returns both ends of a pseudo-terminal: what the user types and
// sees, and what the program reads.
func openTerminal(t *testing.T) (user, program *os.File) {
	t.Helper()
	user, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	t.Cleanup(func() { user.Close() })
	if err := unix.IoctlSetPointerInt(int(user.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(int(user.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	program, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { program.Close() })
	return user, program
}

func TestAskSecretDoesNotEchoOnTerminal(t *testing.T) {
	user, program := openTerminal(t)
	echoes := func() bool {
		state, err := unix.IoctlGetTermios(int(program.Fd()), unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		return state.Lflag&unix.ECHO != 0
	}
	if !echoes() {
		t.Fatal("the terminal does not echo to begin with")
	}
	type answer struct {
		value string
		err   error
	}
	answers := make(chan answer, 1)
	go func() {
		value, err := NewPrompter(program, program).AskSecret("Database password", "")
		answers <- answer{value, err}
	}()
	for deadline := time.Now().Add(5 * time.Second); echoes(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("echo stayed on while the password was asked")
		}
	}
	if _, err := user.WriteString("typed-password\n"); err != nil {
		t.Fatal(err)
	}
	got := <-answers
	if got.err != nil || got.value != "typed-password" {
		t.Fatalf("AskSecret() = %q, %v", got.value, got.err)
	}
	if !echoes() {
		t.Fatal("echo was not restored")
	}
	if _, err := program.WriteString("end\n"); err != nil {
		t.Fatal(err)
	}
	var seen bytes.Buffer
	for scanner := bufio.NewScanner(user); scanner.Scan(); {
		seen.WriteString(scanner.Text() + "\n")
		if scanner.Text() == "end" {
			break
		}
	}
	if bytes.Contains(seen.Bytes(), []byte("typed-password")) || !bytes.Contains(seen.Bytes(), []byte("Database password: ")) {
		t.Fatalf("terminal showed %q", seen.String())
	}
}
