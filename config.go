// config.go — Config struct, flag parsing, dependency checks, internet check.
package main

import (
	"bufio"    // bufio.Scanner for the optional brew install prompt
	"flag"     // Parse command-line flags
	"fmt"      // formatted prints
	"net/http" // HTTP client for connectivity probe
	"net/url"  // url.Parse to extract host from course URL
	"os"       // os.Args, os.Exit, os.Stat
	"os/exec"  // exec.LookPath to find binaries on $PATH
	"strings"  // strings.ToLower for prompt input
	"time"     // time.Second for HTTP timeout

	"github.com/mattn/go-isatty" // detect interactive terminal for prompts
)

// version + commit are baked at build time via -ldflags.
var (
	version = "dev"
	commit  = "none"
)

// Config holds all runtime settings parsed from flags + resolved tool paths.
type Config struct {
	CourseURL   string // The course page URL given by the user (optional → TUI picker)
	OutputDir   string // Root directory where course subdirectory will be created
	CDPPort     int    // Chrome DevTools Protocol port the browser listens on
	Workers     int    // Number of parallel browser tabs for the extraction phase
	BrowserPath string // Absolute path to the chromium-based browser binary
	YtDlpPath   string // Resolved absolute path to yt-dlp binary
	FFmpegPath  string // Resolved absolute path to ffmpeg binary
	AssumeYes   bool   // Skip interactive prompts (assume "yes")
}

// ── Flag parsing ──────────────────────────────────────────────────────────────
func parseFlags() Config {
	outputDir := flag.String("output-dir", ".", "Root output directory for downloads")
	workers := flag.Int("workers", 4, "Parallel browser tabs for extraction (max 10)")
	cdpPort := flag.Int("cdp-port", 9222, "Chrome DevTools Protocol port")
	browser := flag.String("browser", "", "Path to a chromium-based browser binary (auto-detected if empty)")
	assumeYes := flag.Bool("yes", false, "Skip prompts (assume yes)")
	showVersion := flag.Bool("version", false, "Print version and exit")

	flag.Parse()

	if *showVersion {
		fmt.Printf("cnbc-dl %s (commit %s)\n", version, commit)
		os.Exit(0)
	}

	args := flag.Args()
	courseURL := ""
	if len(args) > 0 {
		courseURL = args[0]
	}

	if *workers < 1 {
		*workers = 1
	}
	if *workers > 10 {
		*workers = 10
	}

	if *browser != "" {
		if _, err := os.Stat(*browser); err != nil {
			fatalf("Browser binary not found: %s", *browser)
		}
	}

	return Config{
		CourseURL:   courseURL,
		OutputDir:   *outputDir,
		CDPPort:     *cdpPort,
		Workers:     *workers,
		BrowserPath: *browser,
		AssumeYes:   *assumeYes,
	}
}

// resolveBrowser fills cfg.BrowserPath. If the user passed -browser, that wins.
// Otherwise scan candidates: 0 → error and exit; 1 → use it; ≥2 → TUI picker,
// or first candidate when -yes / non-TTY.
func resolveBrowser(cfg *Config) {
	if cfg.BrowserPath != "" {
		return
	}

	found := detectBrowsers()
	if len(found) == 0 {
		fatalf("No chromium-based browser found.\nTried:\n  %s\nInstall Brave/Chrome/Chromium/Edge/Arc, or pass -browser=/path/to/binary.",
			strings.Join(candidateBrowserPaths(), "\n  "))
	}
	if len(found) == 1 {
		cfg.BrowserPath = found[0].Path
		return
	}

	if cfg.AssumeYes || !isatty.IsTerminal(os.Stdin.Fd()) {
		cfg.BrowserPath = found[0].Path
		return
	}

	picked, err := pickBrowser(found)
	if err != nil {
		fatalf("Browser picker: %v", err)
	}
	if picked == "" {
		fmt.Fprintln(os.Stderr, "No browser selected — exiting.")
		os.Exit(1)
	}
	cfg.BrowserPath = picked
}

// ── Dependency checking ───────────────────────────────────────────────────────
// checkDependencies verifies that yt-dlp and ffmpeg are present and prints
// which browser will be used. Missing tools trigger a clear install hint and,
// when running interactively with brew available, an optional auto-install.
func checkDependencies(cfg *Config) {
	logf("Checking dependencies...")
	logf("  ✓ %-8s %s", "browser", cfg.BrowserPath)

	missing := []string{}
	cfg.YtDlpPath = resolveOrMark("yt-dlp", &missing)
	cfg.FFmpegPath = resolveOrMark("ffmpeg", &missing)

	if len(missing) == 0 {
		return
	}

	hint := "brew install " + strings.Join(missing, " ")
	fmt.Fprintf(os.Stderr, "\n[ERROR] Missing required tool(s): %s\n", strings.Join(missing, ", "))
	fmt.Fprintf(os.Stderr, "        Install with: %s\n\n", hint)

	if !canPromptBrew(cfg) {
		os.Exit(1)
	}

	if !confirm(fmt.Sprintf("Install with Homebrew now? (%s) [y/N]: ", hint)) {
		os.Exit(1)
	}

	args := append([]string{"install"}, missing...)
	cmd := exec.Command("brew", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fatalf("brew install failed: %v", err)
	}

	for _, name := range missing {
		p, err := exec.LookPath(name)
		if err != nil {
			fatalf("brew install completed but %s still not on PATH. Open a new shell and re-run.", name)
		}
		switch name {
		case "yt-dlp":
			cfg.YtDlpPath = p
		case "ffmpeg":
			cfg.FFmpegPath = p
		}
		logf("  ✓ %-8s %s", name, p)
	}
}

// resolveOrMark returns the absolute path for name, or "" and appends name to
// missing if it can't be found on $PATH.
func resolveOrMark(name string, missing *[]string) string {
	if p, err := exec.LookPath(name); err == nil {
		logf("  ✓ %-8s %s", name, p)
		return p
	}
	*missing = append(*missing, name)
	return ""
}

// canPromptBrew returns true iff stdin is a TTY, -yes wasn't passed, and brew
// is on $PATH.
func canPromptBrew(cfg *Config) bool {
	if cfg.AssumeYes {
		return false
	}
	if !isatty.IsTerminal(os.Stdin.Fd()) {
		return false
	}
	if _, err := exec.LookPath("brew"); err != nil {
		return false
	}
	return true
}

// confirm prints prompt to stderr and returns true on y/yes.
func confirm(prompt string) bool {
	fmt.Fprint(os.Stderr, prompt)
	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(sc.Text()))
	return ans == "y" || ans == "yes"
}

// notLoggedInExit prints a friendly first-run message and exits 0 — a fresh
// install with no login is an expected state, not an error.
func notLoggedInExit(targetURL string) {
	host := targetURL
	if u, err := url.Parse(targetURL); err == nil && u.Host != "" {
		host = u.Scheme + "://" + u.Host
	}
	fmt.Println()
	fmt.Println("Please log in to " + host + " in the browser window that just opened,")
	fmt.Println("then re-run cnbc-dl.")
	fmt.Println()
	fmt.Println("(Your session is saved to:")
	fmt.Println("  " + browserProfileDir())
	fmt.Println("so you only need to do this once.)")
	os.Exit(0)
}

// ── Internet + speed check ────────────────────────────────────────────────────
// checkInternet verifies the site is reachable and measures latency.
func checkInternet(courseURL string) {
	logf("Checking internet connectivity...")

	u, err := url.Parse(courseURL)
	if err != nil {
		fatalf("Invalid course URL: %v", err)
	}
	probeURL := u.Scheme + "://" + u.Host

	client := &http.Client{Timeout: 10 * time.Second}

	start := time.Now()
	resp, err := client.Get(probeURL)
	elapsed := time.Since(start)

	if err != nil {
		fatalf("Cannot reach %s: %v\nCheck your internet connection.", probeURL, err)
	}
	defer resp.Body.Close()

	logf("  ✓ %s reachable (%.0fms)", probeURL, float64(elapsed.Milliseconds()))

	if elapsed > 5*time.Second {
		logf("  ⚠ Slow connection (%.1fs). Downloads will take longer.", elapsed.Seconds())
	}
}
