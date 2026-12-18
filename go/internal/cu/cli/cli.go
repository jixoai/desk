// Package cli implements the desk-cu command line surface.
package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
)

// Run executes one desk-cu invocation and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:], stdin, stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "stop":
		return runStopResume(args[1:], true, stdout, stderr)
	case "resume":
		return runStopResume(args[1:], false, stdout, stderr)
	case "pair":
		return runPair(args[1:], stdout, stderr)
	case "token":
		return runToken(args[1:], stdout, stderr)
	case "idempotency":
		return runIdempotency(args[1:], stdout, stderr)
	case "profile":
		return runProfile(args[1:], stdout, stderr)
	case "exec":
		return runExec(args[1:], stdin, stdout, stderr)
	case "grant":
		return runGrant(args[1:], stdout, stderr)
	case "macro":
		return runMacro(args[1:], stdout, stderr)
	case "version", "--version", "-version":
		fmt.Fprintln(stdout, DefaultVersion)
		return 0
	case "help", "--help", "-h":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "desk-cu: unknown command %q\n", args[0])
		printUsage(stderr)
		return 2
	}
}

// DefaultVersion mirrors the service default.
const DefaultVersion = "0.1.0"

func printUsage(out io.Writer) {
	fmt.Fprint(out, `desk-cu - local AI-native computer-use service

usage:
  desk-cu serve [--state-dir DIR] [--config-dir DIR] [--port N] [--debug]
  desk-cu status [--json]
  desk-cu stop
  desk-cu resume
  desk-cu exec -            (computer-adapter/0.1: one command object on stdin)
  desk-cu grant show|requests|apps --json
  desk-cu pair [--for NAME] [--scopes a,b] [--ttl SECONDS] [--json]
  desk-cu token list|rotate [ID]|revoke ID [--json]
  desk-cu idempotency reset [--json]
  desk-cu profile list|show ID|examples|history|validate FILE|set FILE|delete ID|rollback REV [--json]
  desk-cu macro list|show NAME|validate FILE|set FILE [--json]
  desk-cu version
`)
}

type commonFlags struct {
	stateDir  string
	configDir string
}

func addCommonFlags(set *flag.FlagSet, flags *commonFlags) {
	set.StringVar(&flags.stateDir, "state-dir", "", "override the desk state directory")
	set.StringVar(&flags.configDir, "config-dir", "", "override the desk config directory")
}

func resolveDirs(flags commonFlags) (string, string, error) {
	stateDir := strings.TrimSpace(flags.stateDir)
	if stateDir == "" {
		stateDir = strings.TrimSpace(os.Getenv("DESK_CU_STATE_DIR"))
	}
	if stateDir == "" {
		resolved, err := cudirs.StateDir()
		if err != nil {
			return "", "", err
		}
		stateDir = resolved
	}
	configDir := strings.TrimSpace(flags.configDir)
	if configDir == "" {
		configDir = strings.TrimSpace(os.Getenv("DESK_CU_CONFIG_DIR"))
	}
	if configDir == "" {
		resolved, err := cudirs.ConfigDir()
		if err != nil {
			return "", "", err
		}
		configDir = resolved
	}
	return stateDir, configDir, nil
}

func parseFlagSet(set *flag.FlagSet, args []string, stderr io.Writer) (bool, int) {
	set.SetOutput(stderr)
	set.Usage = func() {
		fmt.Fprintf(stderr, "usage: %s\n", set.Name())
		set.PrintDefaults()
	}
	if err := set.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return false, 0
		}
		return false, 2
	}
	return true, 0
}

func writeJSONOutput(out io.Writer, value any) {
	encoded, err := json.Marshal(value)
	if err != nil {
		fmt.Fprintln(out, `{"ok":false,"code":"E_INTERNAL","message":"encode output"}`)
		return
	}
	fmt.Fprintln(out, string(encoded))
}

func writeCLIError(out io.Writer, code, message string, detail map[string]any, jsonOutput bool) {
	if jsonOutput {
		writeJSONOutput(out, map[string]any{
			"ok":      false,
			"code":    code,
			"message": message,
			"detail":  detail,
		})
		return
	}
	fmt.Fprintf(out, "%s: %s\n", code, message)
}

func parseScopes(raw string) ([]string, error) {
	var scopes []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			scopes = append(scopes, trimmed)
		}
	}
	if len(scopes) == 0 {
		return nil, fmt.Errorf("at least one scope is required")
	}
	return scopes, nil
}

func parseInt(value string) (int, bool) {
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	return parsed, err == nil
}

// orderFlags moves flags before positional arguments so callers may write
// "profile set FILE --mode ensure". valueFlags names flags that consume the
// next argument.
func orderFlags(args []string, valueFlags map[string]bool) []string {
	flags := make([]string, 0, len(args))
	positional := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if !strings.HasPrefix(argument, "-") || argument == "-" {
			positional = append(positional, argument)
			continue
		}
		flags = append(flags, argument)
		name := strings.TrimLeft(argument, "-")
		if strings.Contains(name, "=") {
			continue
		}
		if valueFlags[name] && index+1 < len(args) {
			index++
			flags = append(flags, args[index])
		}
	}
	return append(flags, positional...)
}

func formatTime(value time.Time) string { return value.UTC().Format(time.RFC3339) }
