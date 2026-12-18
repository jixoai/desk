package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/service"
)

func runServe(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// Must run before any window/monitor/capture API. A DPI-unaware process
	// reports virtualized coordinates, which would make capture_bounds and
	// action coordinates disagree with physical pixels.
	if err := desktop.SetDPIAwareness(); err != nil {
		fmt.Fprintln(stderr, "desk-cu:", err)
		return 1
	}
	set := flag.NewFlagSet("desk-cu serve", flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	port := set.Int("port", -1, "fixed loopback port (default: dynamic; DESK_CU_PORT is honored)")
	debug := set.Bool("debug", false, "enable debug logging")
	if ok, code := parseFlagSet(set, args, stderr); !ok {
		return code
	}
	stateDir, configDir, err := resolveDirs(flags)
	if err != nil {
		fmt.Fprintln(stderr, "desk-cu:", err)
		return 1
	}

	selectedPort := 0
	if *port >= 0 {
		selectedPort = *port
	} else if raw := strings.TrimSpace(os.Getenv("DESK_CU_PORT")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 65535 {
			fmt.Fprintln(stderr, "desk-cu: DESK_CU_PORT must be an integer between 1 and 65535")
			return 2
		}
		selectedPort = parsed
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	cdpConfig, err := cdpConfigFromEnv()
	if err != nil {
		fmt.Fprintln(stderr, "desk-cu:", err)
		return 2
	}
	server, err := service.New(service.Config{
		StateDir:     stateDir,
		ConfigDir:    configDir,
		Port:         selectedPort,
		Logger:       logger,
		ParentPipe:   stdin,
		AllowOrigins: os.Getenv("DESK_CU_ALLOW_ORIGIN"),
		CDP:          cdpConfig,
	})
	if err != nil {
		fmt.Fprintln(stderr, "desk-cu:", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	if err := server.Serve(); err != nil {
		fmt.Fprintln(stderr, "desk-cu:", err)
		return 1
	}
	return 0
}

// cdpConfigFromEnv reads the optional CDP endpoint overrides. The observer is
// still gated by the Profile observe chain; this only configures where to look
// when a Profile explicitly enables it.
func cdpConfigFromEnv() (cdp.Config, error) {
	config := cdp.Config{Endpoint: strings.TrimSpace(os.Getenv("DESK_CU_CDP_ENDPOINT"))}
	raw := strings.TrimSpace(os.Getenv("DESK_CU_CDP_PORTS"))
	if raw == "" {
		return config, nil
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' '
	})
	for _, field := range fields {
		port, err := strconv.Atoi(field)
		if err != nil || port < 1 || port > 65535 {
			return config, fmt.Errorf("DESK_CU_CDP_PORTS entry %q is not a TCP port", field)
		}
		config.Ports = append(config.Ports, port)
	}
	if len(config.Ports) == 0 {
		return config, fmt.Errorf("DESK_CU_CDP_PORTS must list at least one port")
	}
	return config, nil
}
