package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
)

// errNotConfirmed is the answer "no": nothing was changed.
var errNotConfirmed = errors.New("aborted: nothing was changed")

// confirmYes asks a yes or no question on stderr, so that --json output on
// stdout stays JSON. An input that ends without an answer (a script, a closed
// pipe) is an error that names --yes, not a "no" with exit code 0
// (GitHub #1541).
func confirmYes(question string) error {
	_, _ = fmt.Fprint(os.Stderr, question+" [y/N]: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	case "":
		if err != nil {
			return errors.New("no answer could be read; pass --yes to go on without the question. Nothing was changed")
		}
	}
	return errNotConfirmed
}

// confirmOnTerminal asks before a command that cannot be undone, when a person
// is at the terminal and did not pass --yes. A script is not asked: these
// commands had no question before, and a script must not start to fail.
func confirmOnTerminal(yes bool, question string) error {
	if yes || !stdinIsTerminal(os.Stdin) {
		return nil
	}
	return confirmYes(question)
}

// noteCut says on stderr that a list may be cut: it holds as many rows as it
// asked for. Without it, "Total: 100" under a hundred rows of three hundred
// read as all there is (GitHub #1541). task list knows its real total.
func noteCut(shown, limit int) {
	if limit > 0 && shown >= limit {
		fmt.Fprintf(os.Stderr, "Showing %d rows, as many as were asked for; there may be more (--limit N).\n", shown)
	}
}
