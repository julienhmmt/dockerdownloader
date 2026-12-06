// Command dockerdownloader is a TUI for downloading a list of container images
// and bundling them for airgapped infrastructure.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/julienhmmt/dockerdownloader/internal/tui"
	"github.com/julienhmmt/dockerdownloader/pkg/bundle"
	"github.com/julienhmmt/dockerdownloader/pkg/config"
	"github.com/julienhmmt/dockerdownloader/pkg/imagelist"
	"github.com/julienhmmt/dockerdownloader/pkg/log"
	"github.com/julienhmmt/dockerdownloader/pkg/pipeline"
	"github.com/julienhmmt/dockerdownloader/pkg/version"
)

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "verify":
			runVerify(os.Args[2:])
			return
		case "diff":
			runDiff(os.Args[2:])
			return
		case "batch":
			os.Exit(runBatch(os.Args[2:]))
		case "version", "-version", "--version":
			fmt.Println(version.String())
			return
		}
	}
	configPath := flag.String("config", config.DefaultPath(), "path to config file")
	imagesPath := flag.String("images", "", "override the image list file (default: images_file from config)")
	values := registerDownloadFlags(flag.CommandLine)
	theme := flag.String("theme", "", "TUI theme: auto (default, follow terminal), light, dark, high-contrast, ocean, or matrix")
	flag.Parse()

	cfg, err := loadConfig(flag.CommandLine, *configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		os.Exit(1)
	}
	if *imagesPath != "" {
		cfg.ImagesFile = *imagesPath
	}
	cfg = applyProxyEnv(applyDownloadFlags(cfg, *values, flag.CommandLine))
	cfg, err = resolveWorkDir(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if *theme != "" {
		cfg.Theme = *theme
	}
	cfg.Theme = config.NormalizeTheme(cfg.Theme)

	if err := bundle.ValidateCompression(cfg.Compression); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if err := config.ValidateTheme(cfg.Theme); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if err := config.ValidateProxy(cfg.HTTPSProxy); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	logger := createLogger(cfg)

	// Preflight the image list before opening the TUI: an invalid list must fail
	// with a clear message rather than surface after the user commits to a
	// download. Same fail-closed check the batch path uses, except that a
	// missing file still opens the TUI so the user can add images or purge the
	// work-dir cache.
	imgs, notice, err := loadImagesForTUI(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	if err := tui.Run(cfg, logger, imgs, notice); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// loadImagesForTUI reads and validates the configured image list for the
// interactive path. A missing file is tolerated — the TUI opens with an empty
// list and a notice, so the user can add images or purge the work-dir cache —
// but any other failure (unreadable file, malformed YAML, unknown key, invalid
// reference, duplicate destination) still fails closed: the list is the trust
// boundary, and nothing is pulled until it validates.
func loadImagesForTUI(cfg config.Config) (imgs []imagelist.Image, notice string, err error) {
	imgs, err = loadImages(cfg)
	if err == nil {
		return imgs, "", nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Sprintf("No image list at %s. Press 'a' to add one, or 'p' to purge cached images.", cfg.ImagesFile), nil
	}
	return nil, "", err
}

// loadImages reads and validates the configured image list, including the
// check that no two entries retag to the same destination reference.
func loadImages(cfg config.Config) ([]imagelist.Image, error) {
	imgs, err := imagelist.Load(cfg.ImagesFile)
	if err != nil {
		return nil, err
	}
	if err := imagelist.ValidateDest(imgs, cfg.RegistryPrefix); err != nil {
		return nil, err
	}
	return imgs, nil
}

// loadConfig loads the config at path. When -config was explicitly passed on
// fs, a missing file is an error (a typo'd path must not silently fall back to
// defaults); otherwise the default-path probe tolerates a missing file.
func loadConfig(fs *flag.FlagSet, path string) (config.Config, error) {
	if flagPassed(fs, "config") {
		return config.LoadRequired(path)
	}
	return config.Load(path)
}

func registerDownloadFlags(fs *flag.FlagSet) *config.Config {
	values := new(config.Config)
	fs.StringVar(&values.OutputDir, "output", "", "override output directory for bundles")
	fs.StringVar(&values.BundleName, "name", "", "override the bundle name (output file <name>-bundle.tar.<ext>)")
	fs.StringVar(&values.WorkDir, "work-dir", "", "override work directory for intermediate files (image tarballs)")
	fs.StringVar(&values.TempDir, "temp-dir", "", "override the parent directory for temporary work dirs (default: system temp dir, e.g. /tmp)")
	fs.IntVar(&values.Concurrency, "concurrency", 0, "override max parallel image downloads (default 4)")
	fs.IntVar(&values.Retries, "retries", -1, "override retry attempts per failed image pull (default 2)")
	fs.StringVar(&values.RegistryPrefix, "registry-prefix", "", "override the private registry prefix")
	fs.StringVar(&values.Platform, "platform", "", "override the image platform (e.g. linux/amd64)")
	fs.BoolVar(&values.Resume, "resume", false, "reuse image tarballs already present in a persistent work dir")
	fs.BoolVar(&values.RegistryAuth, "registry-auth", false, "enable authenticated pulls from private registries using the default Docker keychain ($DOCKER_CONFIG or ~/.docker/config.json)")
	fs.StringVar(&values.Compression, "compression", "", "bundle compression: gzip (default) or zstd")
	fs.IntVar(&values.MinFreeDiskMB, "min-free-mb", -1, "minimum free disk space in MiB before download (0 disables)")
	fs.StringVar(&values.HTTPSProxy, "proxy", "", "override proxy URL (e.g. http://proxy.domain.local:3128)")
	fs.BoolVar(&values.Verbose, "v", false, "enable verbose logging (shortcut for --log-level=debug)")
	fs.StringVar(&values.LogLevel, "log-level", "", "set log level: silent, info, or debug (default: info)")
	fs.StringVar(&values.LogFile, "log-file", "dockerdownloader.log", "path for log output")
	return values
}

func applyDownloadFlags(cfg, values config.Config, fs *flag.FlagSet) config.Config {
	if values.OutputDir != "" {
		cfg.OutputDir = values.OutputDir
	}
	if values.BundleName != "" {
		cfg.BundleName = values.BundleName
	}
	if values.WorkDir != "" {
		cfg.WorkDir = values.WorkDir
	}
	if values.TempDir != "" {
		cfg.TempDir = values.TempDir
	}
	if values.Concurrency > 0 {
		cfg.Concurrency = values.Concurrency
	}
	if values.Retries >= 0 {
		cfg.Retries = values.Retries
	}
	if values.RegistryPrefix != "" {
		cfg.RegistryPrefix = values.RegistryPrefix
	}
	if values.Platform != "" {
		cfg.Platform = values.Platform
	}
	if values.Resume {
		cfg.Resume = true
	}
	if values.RegistryAuth {
		cfg.RegistryAuth = true
	}
	if values.Compression != "" {
		cfg.Compression = values.Compression
	}
	if values.MinFreeDiskMB >= 0 {
		cfg.MinFreeDiskMB = values.MinFreeDiskMB
	}
	if values.HTTPSProxy != "" {
		cfg.HTTPSProxy = values.HTTPSProxy
	}
	if values.Verbose {
		cfg.Verbose = true
		cfg.LogLevel = "debug"
	}
	if values.LogLevel != "" {
		cfg.LogLevel = values.LogLevel
		cfg.Verbose = true
	}
	if cfg.LogFile == "" || flagPassed(fs, "log-file") {
		cfg.LogFile = values.LogFile
	}
	return cfg
}

func flagPassed(fs *flag.FlagSet, name string) bool {
	var passed bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			passed = true
		}
	})
	return passed
}

// applyProxyEnv fills cfg.HTTPSProxy from HTTP_PROXY/HTTPS_PROXY when it was not
// set via CLI or config, returning the updated copy.
func applyProxyEnv(cfg config.Config) config.Config {
	if cfg.HTTPSProxy != "" {
		return cfg
	}
	if envProxy := os.Getenv("HTTP_PROXY"); envProxy != "" {
		cfg.HTTPSProxy = envProxy
	} else if envProxy := os.Getenv("HTTPS_PROXY"); envProxy != "" {
		cfg.HTTPSProxy = envProxy
	}
	return cfg
}

// resolveWorkDir validates the configured work dir (creating it if needed), or,
// when none is set, resolves a writable base for temporary work dirs — the same
// preflight the interactive path uses, so batch behaves identically. Any
// fallback warning is printed to stderr; the updated copy is returned.
func resolveWorkDir(cfg config.Config) (config.Config, error) {
	if cfg.WorkDir != "" {
		if err := config.EnsureWritableDir(cfg.WorkDir); err != nil {
			return cfg, fmt.Errorf("work dir is not usable: %w", err)
		}
		return cfg, nil
	}
	resolvedTemp, warn, err := config.FindWritableTempDir(cfg.TempDir)
	if err != nil {
		return cfg, err
	}
	if warn != "" {
		fmt.Fprintln(os.Stderr, warn)
	}
	cfg.TempDir = resolvedTemp
	return cfg, nil
}

// Batch exit codes. exitPartial means a bundle was written but some images
// failed and are missing from it, so CI must not treat the run as a success.
const (
	exitOK      = 0
	exitError   = 1
	exitUsage   = 2
	exitPartial = 3
)

// runBatch runs the batch subcommand: `dockerdownloader batch [-config path] <images.yaml>`.
// It downloads every image in the YAML list headlessly. Download and logging
// flags override the config file with the same precedence as the TUI path;
// the image list remains a positional argument. It returns the process exit
// code instead of calling os.Exit, so the deferred work-dir cleanup always runs.
func runBatch(args []string) int {
	fs := flag.NewFlagSet("batch", flag.ExitOnError)
	configPath := fs.String("config", config.DefaultPath(), "path to config file")
	values := registerDownloadFlags(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	rest := fs.Args()
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "usage: dockerdownloader batch [-config path] <images.yaml>")
		return exitUsage
	}

	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		return exitError
	}
	cfg.ImagesFile = rest[0]
	cfg = applyProxyEnv(applyDownloadFlags(cfg, *values, fs))
	if err := bundle.ValidateCompression(cfg.Compression); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitError
	}
	if err := config.ValidateProxy(cfg.HTTPSProxy); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitError
	}
	cfg, err = resolveWorkDir(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitError
	}
	// Fail fast before downloading anything: an unwritable output dir would
	// otherwise sink the whole run at bundle time, after the pulls are done.
	if err := config.EnsureWritableDir(cfg.OutputDir); err != nil {
		fmt.Fprintf(os.Stderr, "error: output dir is not usable: %v\n", err)
		return exitError
	}
	logger := createLogger(cfg)

	imgs, err := loadImages(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitError
	}
	refs := imagelist.Refs(imgs)
	fmt.Printf("downloading %d image(s) for %s\n", len(refs), cfg.Platform)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pl := pipeline.New(cfg, logger)
	session, err := pl.NewSession()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitError
	}
	removeWorkDir := func() {
		if session.TempWorkDir {
			_ = os.RemoveAll(session.WorkDir)
		}
	}
	defer removeWorkDir()

	entries, failures, err := pl.Download(ctx, session, refs, batchProgress, nil)
	// Read before stop(), which cancels ctx. Then restore default signal
	// handling: Bundle ignores ctx, so a second Ctrl-C must kill the process
	// rather than be swallowed.
	interrupted := ctx.Err() != nil
	stop()
	exitOnSignalDuringBundle(removeWorkDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "batch: %v\n", err)
		return exitError
	}
	// An interrupted run holds only the images pulled so far; bundling them
	// would ship a silently incomplete archive.
	if interrupted {
		fmt.Fprintln(os.Stderr, "batch: interrupted, no bundle written")
		return exitError
	}
	for _, f := range failures {
		fmt.Fprintf(os.Stderr, "failed: %s: %v\n", f.Ref, f.Err)
	}
	if len(entries) == 0 {
		fmt.Fprintln(os.Stderr, "batch: no images downloaded")
		return exitError
	}
	path, err := pl.Bundle(entries)
	if err != nil {
		fmt.Fprintf(os.Stderr, "batch: %v\n", err)
		return exitError
	}
	fmt.Printf("bundle: %s\n", path)
	if len(failures) > 0 {
		fmt.Fprintf(os.Stderr, "batch: %d image(s) failed and are missing from the bundle\n", len(failures))
		return exitPartial
	}
	return exitOK
}

// exitOnSignalDuringBundle makes Ctrl-C/SIGTERM during the bundle step, which
// ignores ctx, stop the process at once while still removing the temporary
// work dir; os.Exit would otherwise skip the deferred cleanup. The handler
// lives until the process exits, which is right after the bundle step.
func exitOnSignalDuringBundle(cleanup func()) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigs
		fmt.Fprintln(os.Stderr, "batch: interrupted while bundling, no bundle written")
		cleanup()
		os.Exit(130)
	}()
}

// batchProgress prints one line per finished image to stdout.
func batchProgress(current, total int, ref string, err error) {
	status := "ok"
	if err != nil {
		status = "FAILED"
	}
	fmt.Printf("[%d/%d] %s %s\n", current, total, status, ref)
}

func createLogger(cfg config.Config) *log.Logger {
	// verbose is the primary switch; an explicit log_level: debug in the config
	// also enables logging, so the config-only batch path can turn on logs
	// without a -v flag (info stays gated so default runs write no log file).
	if !cfg.Verbose && cfg.LogLevel != "debug" {
		return log.Discard()
	}
	level := parseLogLevel(cfg.LogLevel)
	// 0o600 so image refs and proxy hosts in logs are not world-readable.
	f, err := os.OpenFile(cfg.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: cannot open log file %s: %v\n", cfg.LogFile, err)
		return log.Discard()
	}
	return log.New(f, level)
}

func parseLogLevel(level string) log.Level {
	switch level {
	case "silent":
		return log.LevelSilent
	case "debug":
		return log.LevelDebug
	case "info":
		return log.LevelInfo
	default:
		fmt.Fprintf(os.Stderr, "warning: unknown log level %q, using info\n", level)
		return log.LevelInfo
	}
}

// runVerify runs the verify subcommand: `dockerdownloader verify <bundle>`.
func runVerify(args []string) {
	if len(args) != 1 {
		fmt.Fprintf(os.Stderr, "usage: dockerdownloader verify <bundle.tar.gz>\n")
		os.Exit(2)
	}
	if err := bundle.Verify(args[0]); err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		os.Exit(1)
	}
	if _, err := os.Stat(bundle.SidecarPath(args[0])); err == nil {
		fmt.Printf("ok: %s is intact (archive checksum verified)\n", args[0])
		return
	}
	fmt.Printf("ok: %s is intact (no .sha256 sidecar; archive checksum not checked)\n", args[0])
}

// runDiff runs the diff subcommand: `dockerdownloader diff <a> <b>`.
func runDiff(args []string) {
	if len(args) != 2 {
		fmt.Fprintf(os.Stderr, "usage: dockerdownloader diff <bundle-a> <bundle-b>\n")
		os.Exit(2)
	}
	result, err := bundle.Diff(args[0], args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "diff: %v\n", err)
		os.Exit(1)
	}
	printDiff(result)
}

func printDiff(r bundle.DiffResult) {
	if len(r.Added) == 0 && len(r.Removed) == 0 && len(r.Changed) == 0 {
		fmt.Println("no image differences")
		return
	}
	for _, ref := range r.Added {
		fmt.Printf("+ %s\n", ref)
	}
	for _, ref := range r.Removed {
		fmt.Printf("- %s\n", ref)
	}
	for _, c := range r.Changed {
		fmt.Printf("~ %s\n", c.Ref)
		if c.FromDest != c.ToDest {
			fmt.Printf("    dest %s -> %s\n", c.FromDest, c.ToDest)
		}
		fmt.Printf("    %s -> %s\n", digestOrNone(c.FromDigest), digestOrNone(c.ToDigest))
	}
}

func digestOrNone(d string) string {
	if d == "" {
		return "(none)"
	}
	return d
}
