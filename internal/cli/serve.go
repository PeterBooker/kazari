package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"strings"

	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/preflight"
	"github.com/PeterBooker/kazari/internal/telemetry"
)

// Each command adds its own --local, whose help differs.
type serverFlags struct {
	Config  string `help:"Configuration file (default: $KAZARI_CONFIG, then /etc/kazari/kazari.yaml if it exists, else the environment alone)." placeholder:"PATH" xor:"source"`
	EnvFile string `name:"env-file" help:"Dotenv file with the secrets (default: $KAZARI_ENV_FILE, then kazari.env beside the configuration file, then the dotenv file in the working directory, which beside a configuration file only fills references)." placeholder:"PATH"`
}

func (f *serverFlags) load(r *runner, local bool, cmd string) (cfg config.Config, origin config.Origin, err error) {
	envFile := f.EnvFile
	if envFile == "" {
		envFile = r.env("KAZARI_ENV_FILE")
	}
	if local {
		cfg, origin, err = config.LoadLocal(envFile)
		return cfg, origin, r.wrapConfig(err, origin, cmd)
	}
	path := f.Config
	if path == "" {
		path = r.env("KAZARI_CONFIG")
	}
	if path == "" {
		path = r.existingDefaultConfig()
	}
	cfg, origin, err = config.Load(path, envFile)
	return cfg, origin, r.wrapConfig(err, origin, cmd)
}

// Makes a configuration error exit 2, with what may explain it: an unreadable
// dotenv, no configuration file, a docs pointer.
func (r *runner) wrapConfig(err error, origin config.Origin, cmd string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return clix.Usagef("%s", err.Error())
	}
	var notes []string
	if origin.Unreadable != "" {
		notes = append(notes, fmt.Sprintf("%s was skipped; run kazari %s as root, or name a readable file with --env-file", origin.Unreadable, cmd))
	}
	if origin.File == "" && origin.Preset == "" {
		none := "no configuration file: none was named with --config or $KAZARI_CONFIG"
		if r.defaultConfig != "" {
			none += ", and " + r.defaultConfig + " does not exist"
		}
		notes = append(notes, none+"; to try Kazari on this machine, run kazari "+cmd+" --local")
	}
	see := "see https://kazari.io/docs/configuration/"
	if cmd != "check" {
		see += " or run kazari check"
	}
	notes = append(notes, see)
	return clix.Usagef("%s\n(%s)", err.Error(), strings.Join(notes, ")\n("))
}

type ServeCmd struct {
	serverFlags
	Local bool `help:"Serve http://<slug>.kazari.localhost:8080/ with the data in ./.data: no DNS, certificate or token needed. KAZARI_* variables still apply." xor:"source"`
}

func (c *ServeCmd) Run(r *runner) error {
	if err := serverOnly("serve"); err != nil {
		return err
	}
	cfg, origin, err := c.load(r, c.Local, "serve")
	if err != nil {
		return err
	}
	logger := cfg.Logger(r.Stderr, journald(r.env("JOURNAL_STREAM"), r.Stderr))
	telemetry.CaptureLibraryLogs(logger)
	a, err := app.New(r.Ctx, cfg, app.Options{Logger: logger, Origin: origin, Stderr: r.Stderr})
	if err != nil {
		return err
	}
	return a.Run(r.Ctx)
}

// The Windows build is the client: the server's directory lock, file modes and
// admin socket are written for Linux and macOS.
func serverOnly(cmd string) error {
	if runtime.GOOS == "windows" {
		return clix.Usagef("kazari %s does not run on Windows, where kazari is the client; run the server on Linux or macOS, or in Docker or WSL", cmd)
	}
	return nil
}

type CheckCmd struct {
	serverFlags
	Local      bool `help:"Check the --local preset of kazari serve: http://<slug>.kazari.localhost:8080/ with the data in ./.data. KAZARI_* variables still apply." xor:"source"`
	ConfigOnly bool `name:"config-only" help:"Stop after loading and validating the configuration, without the other checks."`
}

func (c *CheckCmd) Run(r *runner) error {
	if err := serverOnly("check"); err != nil {
		return err
	}
	cfg, origin, err := c.load(r, c.Local, "check")
	if err != nil {
		return err
	}
	return r.preflight(cfg, origin, c.ConfigOnly)
}

var errChecksFailed = errors.New("preflight checks failed")

func (r *runner) preflight(cfg config.Config, origin config.Origin, configOnly bool) error {
	findings := []preflight.Finding{{Check: "config", Status: preflight.OK, Detail: preflight.Describe(cfg, origin)}}
	findings = append(findings, preflight.Sources(origin)...)
	if !configOnly {
		tel := app.TelemetryOptions(cfg)
		findings = append(findings, preflight.Run(r.Ctx, cfg, preflight.Options{Telemetry: &tel})...)
	}
	preflight.Write(r.Stdout, findings)
	if preflight.Failed(findings) {
		return errChecksFailed
	}
	return nil
}
