package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type addon struct {
	Name string `yaml:"name"`
	ID   int    `yaml:"project_id"`
}

type config struct {
	AddonsDir string  `yaml:"addons_dir"`
	Addons    []addon `yaml:"addons"`
}

func loadConfig(path string) (config, error) {
	var cfg config
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return cfg, errors.New("expected exactly one YAML document")
	}
	if strings.TrimSpace(cfg.AddonsDir) == "" || len(cfg.Addons) == 0 {
		return cfg, errors.New("addons_dir and at least one addon are required")
	}
	if !filepath.IsAbs(cfg.AddonsDir) {
		cfg.AddonsDir = filepath.Join(filepath.Dir(path), cfg.AddonsDir)
	}
	ids := make(map[int]bool)
	for _, a := range cfg.Addons {
		if a.ID <= 0 || strings.TrimSpace(a.Name) == "" || ids[a.ID] {
			return cfg, fmt.Errorf("invalid addon name or duplicate/invalid project ID %d", a.ID)
		}
		ids[a.ID] = true
	}
	return cfg, nil
}

func run(ctx context.Context, args []string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("go-wow-plugins-updater", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "config.yaml", "path to the YAML configuration")
	dryRun := flags.Bool("dry-run", false, "show updates without downloading or installing")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	key := strings.TrimSpace(os.Getenv("CURSEFORGE_API_KEY"))
	if key == "" {
		return errors.New("set CURSEFORGE_API_KEY")
	}
	api := curseForge{
		base: "https://api.curseforge.com",
		key:  key,
		client: &http.Client{
			Timeout:       45 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		downloads: &http.Client{
			Timeout: 3 * time.Minute,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.URL.Scheme != "https" || len(via) >= 10 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
	}
	return update(ctx, api, cfg, filepath.Join(filepath.Dir(*configPath), "addons.lock.json"), *dryRun, out)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
