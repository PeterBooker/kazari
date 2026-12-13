// Command kazari is the Kazari server and client CLI; commands live in internal/cli.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/config"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// The first signal lets the command say what it left behind; a second ends the
	// process.
	context.AfterFunc(ctx, stop)
	code := cli.Run(ctx, os.Args[1:], processEnv())
	stop()
	os.Exit(code)
}

func processEnv() cli.Env {
	return cli.Env{
		Stdin:         os.Stdin,
		Stdout:        os.Stdout,
		Stderr:        os.Stderr,
		LookupEnv:     clientEnv(),
		IsTerminal:    cli.IsTerminal,
		DefaultConfig: cli.DefaultConfigPath,
		Systemd:       cli.HostSystemd(),
	}
}

// clientEnv loads $KAZARI_ENV_FILE for the client's KAZARI_* variables; the
// environment wins. ./.env is never read: a URL from someone else's directory would
// receive the stored credentials.
func clientEnv() func(string) (string, bool) {
	path := os.Getenv("KAZARI_ENV_FILE")
	if path == "" {
		return os.LookupEnv
	}
	dotenv, err := config.LoadEnvFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "kazari: %v\n", err)
		}
		return os.LookupEnv
	}
	return config.EnvLookup(dotenv)
}
